package engine_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync/atomic"
	"testing"

	natsjs "github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// EVERY NODE RECORDS ITS CAPTURE STAMP VERSION BEFORE IT CLAIMS PRESENCE, at
// Start, which every node runs whatever its roles, so the media gate reads the
// version once the node is offline; a node whose record cannot be written does
// not start, and holds no presence to settle a run under.
//
// Mutation: write no record at Start, or write it after the node claims
// presence, and it goes red.
func TestEveryNodeRecordsItsCaptureStampBeforeItClaimsPresence(t *testing.T) {
	t.Parallel()
	e := newEngine(t, engine.Options{})
	if err := e.Start(t.Context()); err != nil {
		t.Fatalf("start: %v", err)
	}
	nodes, err := e.Backends().Fleet.NodeRecords(t.Context(), coord.NodeRecordsRead{CaptureStamps: true})
	got := nodes.CaptureStamps
	if err != nil || len(got) != 1 || got[0].CaptureStampVersion != sandbox.CaptureStampVersion {
		t.Errorf("the started node's records read %+v, %v, want its own at this build's %d", got, err,
			sandbox.CaptureStampVersion)
	}

	b := bootstrap(t, func(b *config.Bootstrap) {
		brokertest.StoreIn(&b.Stream, filepath.Join(brokertest.TempDir(t), "stream"))
	})
	back, err := openBackends(t, b)
	if err != nil {
		t.Fatalf("OpenBackends: %v", err)
	}
	t.Cleanup(func() { back.Close(context.Background()) })
	borrowed := *back
	unrecorded := &unrecordedStamps{stampedFleet: back.Fleet}
	borrowed.Fleet = unrecorded
	refused := newEngine(t, engine.Options{Bootstrap: b, Backends: &borrowed})
	if err := refused.Start(t.Context()); err == nil {
		t.Fatal("a node whose capture stamp record could not be written started")
	}
	if n := unrecorded.asked.Load(); n != 1 {
		t.Errorf("the refused record was asked %d times, want once: a refusal is an answer, "+
			"and asking again only holds the start", n)
	}
	held, err := refused.Backends().Coord.ListLive(t.Context(), coord.ClassNode)
	if err != nil || len(held) != 0 {
		t.Errorf("a node whose record could not be written holds presence %+v (%v), want none", held, err)
	}
}

// unrecordedStamps is a fleet whose capture stamp records cannot be written.
type unrecordedStamps struct {
	stampedFleet
	asked atomic.Int32
}

// stampedFleet names the embedded fleet so the field is not called Fleet,
// which is one of the interface's own methods.
type stampedFleet = coord.Fleet

func (f *unrecordedStamps) PutCaptureStamp(context.Context, coord.CaptureStampRecord) error {
	f.asked.Add(1)
	return errors.New("the store did not answer")
}

// A START WAITS OUT A MEMBER OF THE BROKER RESTARTING, as one does under each
// node of a rolling upgrade: a write its stream had no leader to take is asked
// again, and so is one whose leader went before it acknowledged.
//
// Mutation: write the record with a plain put, take the client's "no response
// from stream" for an answer, or ask again only where no leader is named, and
// this is red.
func TestAStartWritesItsCaptureStampThroughABrokersRestart(t *testing.T) {
	t.Parallel()
	for name, unanswered := range map[string]error{
		"no leader":               natsjs.ErrNoStreamResponse,
		"an acknowledgement lost": context.DeadlineExceeded,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			startsOnceItsStampIsAnswered(t, unanswered)
		})
	}
}

// startsOnceItsStampIsAnswered starts a node whose first capture stamp write
// comes back with unanswered.
func startsOnceItsStampIsAnswered(t *testing.T, unanswered error) {
	t.Helper()
	b := bootstrap(t, func(b *config.Bootstrap) {
		brokertest.StoreIn(&b.Stream, filepath.Join(brokertest.TempDir(t), "stream"))
	})
	back, err := openBackends(t, b)
	if err != nil {
		t.Fatalf("OpenBackends: %v", err)
	}
	t.Cleanup(func() { back.Close(context.Background()) })
	electing := &electingStamps{stampedFleet: back.Fleet, unanswered: unanswered}
	borrowed := *back
	borrowed.Fleet = electing
	e := newEngine(t, engine.Options{Bootstrap: b, Backends: &borrowed})
	if err := e.Start(t.Context()); err != nil {
		t.Fatalf("a start whose capture stamp's first write was not answered = %v, want it asked again", err)
	}
	nodes, err := e.Backends().Fleet.NodeRecords(t.Context(), coord.NodeRecordsRead{CaptureStamps: true})
	got := nodes.CaptureStamps
	if err != nil || len(got) != 1 || got[0].CaptureStampVersion != sandbox.CaptureStampVersion {
		t.Errorf("the started node's records read %+v, %v, want its own at this build's %d", got, err,
			sandbox.CaptureStampVersion)
	}
	if n := electing.asked.Load(); n < 2 {
		t.Errorf("the record was written in %d asks, want the unanswered one asked again", n)
	}
}

// electingStamps is a fleet whose first capture stamp write nobody answers, in
// the client's own words.
type electingStamps struct {
	stampedFleet
	unanswered error
	asked      atomic.Int32
}

func (f *electingStamps) PutCaptureStamp(ctx context.Context, r coord.CaptureStampRecord) error {
	if f.asked.Add(1) == 1 {
		return fmt.Errorf("%w: %w", coord.ErrUnavailable, f.unanswered)
	}
	return f.stampedFleet.PutCaptureStamp(ctx, r)
}

// A STOP LANDING IN THE CAPTURE STAMP'S WRITE ENDS THE START AS A STOP, as one
// anywhere else in the start does: the record is written, the host's drain
// begins before the node claims presence, and Start returns nil, so the
// process exits as a stopped node rather than as a start that failed.
//
// Mutation: write the record on Start's own context, and the stop's
// cancellation fails the start.
func TestAStopDuringTheCaptureStampsWriteEndsTheStartAsAStop(t *testing.T) {
	t.Parallel()
	b := bootstrap(t, func(b *config.Bootstrap) {
		brokertest.StoreIn(&b.Stream, filepath.Join(brokertest.TempDir(t), "stream"))
	})
	back, err := openBackends(t, b)
	if err != nil {
		t.Fatalf("OpenBackends: %v", err)
	}
	t.Cleanup(func() { back.Close(context.Background()) })
	start, stop := context.WithCancel(t.Context())
	defer stop()
	borrowed := *back
	borrowed.Fleet = stoppedWhileStamping{stampedFleet: back.Fleet, stop: stop}
	e := newEngine(t, engine.Options{Bootstrap: b, Backends: &borrowed})
	if err := e.Start(start); err != nil {
		t.Fatalf("a start stopped during its capture stamp's write = %v, want it ended as a stop", err)
	}
	nodes, err := e.Backends().Fleet.NodeRecords(t.Context(), coord.NodeRecordsRead{CaptureStamps: true})
	got := nodes.CaptureStamps
	if err != nil || len(got) != 1 || got[0].CaptureStampVersion != sandbox.CaptureStampVersion {
		t.Errorf("the stopped start's records read %+v, %v, want its own at this build's %d", got, err,
			sandbox.CaptureStampVersion)
	}
	held, err := e.Backends().Coord.ListLive(t.Context(), coord.ClassNode)
	if err != nil || len(held) != 0 {
		t.Errorf("a node stopped during its start holds presence %+v (%v), want none", held, err)
	}
}

// stoppedWhileStamping is a fleet whose capture stamp write is where the
// start's stop lands: it cancels the start, then writes on the context given.
type stoppedWhileStamping struct {
	stampedFleet
	stop context.CancelFunc
}

func (f stoppedWhileStamping) PutCaptureStamp(ctx context.Context, r coord.CaptureStampRecord) error {
	f.stop()
	return f.stampedFleet.PutCaptureStamp(ctx, r)
}

// A STOP ENDS THE WAIT FOR A STORE THAT DOES NOT ANSWER THE CAPTURE STAMP, and
// is still a stop: nothing asks again after it, Start returns nil, and the node,
// whose version nobody recorded, has claimed no presence.
//
// Mutation: ask under a context the stop does not end, and the write is asked
// until its own bound; return the unwritten record as a failure, or start the
// node without it, and this is red.
func TestAStopEndsTheWaitForTheCaptureStampAsAStop(t *testing.T) {
	t.Parallel()
	b := bootstrap(t, func(b *config.Bootstrap) {
		brokertest.StoreIn(&b.Stream, filepath.Join(brokertest.TempDir(t), "stream"))
	})
	back, err := openBackends(t, b)
	if err != nil {
		t.Fatalf("OpenBackends: %v", err)
	}
	t.Cleanup(func() { back.Close(context.Background()) })
	start, stop := context.WithCancel(t.Context())
	defer stop()
	silent := &silentWhileStamping{stampedFleet: back.Fleet, stop: stop}
	borrowed := *back
	borrowed.Fleet = silent
	e := newEngine(t, engine.Options{Bootstrap: b, Backends: &borrowed})
	if err := e.Start(start); err != nil {
		t.Fatalf("a start stopped while nobody answered its capture stamp = %v, want it ended as a stop", err)
	}
	if n := silent.asked.Load(); n != 1 {
		t.Errorf("the record was asked %d times, want none after the stop", n)
	}
	held, err := e.Backends().Coord.ListLive(t.Context(), coord.ClassNode)
	if err != nil || len(held) != 0 {
		t.Errorf("a node stopped before its version was recorded holds presence %+v (%v), want none", held, err)
	}
	if _, beating := e.Node().Host().Beat(); beating {
		t.Error("a node stopped before its version was recorded was started")
	}
}

// silentWhileStamping is a fleet whose capture stamp write nobody answers and
// is where the start's stop lands.
type silentWhileStamping struct {
	stampedFleet
	stop  context.CancelFunc
	asked atomic.Int32
}

func (f *silentWhileStamping) PutCaptureStamp(context.Context, coord.CaptureStampRecord) error {
	f.asked.Add(1)
	f.stop()
	return fmt.Errorf("%w: %w", coord.ErrUnavailable, natsjs.ErrNoStreamResponse)
}
