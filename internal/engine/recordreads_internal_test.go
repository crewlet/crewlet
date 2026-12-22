package engine

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	natsjs "github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/executordomain"
)

// A RUNNING NODE HAS SAID WHAT ITS BUILD READS ON EVERY LOG, exactly: one
// missing says nothing of the node, and one naming a field the build does not
// read would let a record of that field past it.
//
// Mutation: leave a log out of [stateLog.recordReads], or record another
// log's fields, and this is red.
func TestARunningNodeHasSaidWhatItReadsOnEveryLog(t *testing.T) {
	t.Parallel()
	e, _ := aRunningNode(t)
	for _, domain := range registeredDomains() {
		name := domain.Name()
		says, err := e.backends.Fleet.RecordReads(t.Context(), name)
		if err != nil {
			t.Fatalf("read who reads what on %s: %v", name, err)
		}
		if len(says) != 1 || says[0].NodeID != e.selfNode() ||
			!slices.Equal(says[0].Fields, domain.RecordFields().Names()) {
			t.Errorf("the %s log's records read %+v, want this node's own naming exactly "+
				"what its build reads, %q", name, says, domain.RecordFields().Names())
		}
	}
}

// A REGISTER THAT LOST ITS RECORDS UNDER A RUNNING NODE HAS THEM AGAIN ON THE
// NEXT BEAT, with no restart; so does one saying something else, which an older
// build started under this node's id would have left.
//
// The writes are refused while the records are gone, so this node's own
// heartbeat cannot repair them before they are read missing.
//
// Mutation: write the records at boot alone, or skip a log that already has a
// record whatever it says, and this is red.
func TestALostRecordOfWhatANodeReadsIsWrittenAgainByTheNextBeat(t *testing.T) {
	t.Parallel()
	refused := &refusedReads{}
	e, js := aRunningNodeOver(t, nativeCleanupCompany, Options{}, func(b *Backends) {
		refused.stampedStore = b.Fleet
		b.Fleet = refused
	})
	ctx, s, self := t.Context(), e.core.Load().log, e.selfNode()

	refused.down.Store(true)
	register, err := js.KeyValue(ctx, "crewlet_statelog_positions")
	if err != nil {
		t.Fatalf("open the register's bucket: %v", err)
	}
	for _, domain := range registeredDomains() {
		if err := register.Purge(ctx, coord.RecordReadsKey(domain.Name(), self)); err != nil {
			t.Fatalf("remove this node's record for %s: %v", domain.Name(), err)
		}
	}
	s.publishPositions(ctx)
	for _, domain := range registeredDomains() {
		if got, said, err := e.backends.Fleet.RecordReadsOf(ctx, domain.Name(), self); err != nil || said {
			t.Fatalf("with its writes refused %s's record reads %+v (%v, %v), want none",
				domain.Name(), got, said, err)
		}
	}

	refused.down.Store(false)
	s.publishPositions(ctx)
	saysThisBuilds(t, e, "a beat after its record was lost")

	if err := refused.stampedStore.PutRecordReads(ctx, coord.RecordReads{
		Log: executordomain.Domain{}.Name(), NodeID: self, Fields: []string{}}); err != nil {
		t.Fatalf("leave an older build's record: %v", err)
	}
	s.publishPositions(ctx)
	saysThisBuilds(t, e, "a beat after an older build's record stood")
}

// saysThisBuilds holds every log's record of this node to what its build reads.
func saysThisBuilds(t *testing.T, e *Engine, when string) {
	t.Helper()
	for _, domain := range registeredDomains() {
		got, said, err := e.backends.Fleet.RecordReadsOf(t.Context(), domain.Name(), e.selfNode())
		if err != nil || !said || !got.Says(domain.RecordFields().Names()) {
			t.Errorf("%s %s's record reads %+v (%v, %v), want this build's",
				when, domain.Name(), got, said, err)
		}
	}
}

// A NODE THAT CANNOT SAY WHAT IT READS DOES NOT START, and says so: started
// anyway under a newer build's id, it would apply while its record still said the
// newer's fields. It has published no position either, so
// nothing counts it, and made no log: the records come before the logs, and the
// logs before their appliers.
//
// Mutation: log the failure and go on, or write the records after the logs are
// provisioned or the appliers launched, and this is red.
func TestANodeThatCannotSayWhatItReadsDoesNotStart(t *testing.T) {
	t.Parallel()
	refused := &refusedReads{}
	refused.down.Store(true)
	var back *Backends
	_, err := aNodeBooted(t, nativeCleanupCompany, Options{}, nil, func(b *Backends) {
		back = b
		refused.stampedStore = b.Fleet
		b.Fleet = refused
	})
	if err == nil {
		t.Fatal("a node whose records could not be written started")
	}
	if !strings.Contains(err.Error(), "which fields this node's build reads") ||
		!errors.Is(err, errReadsRefused) {
		t.Errorf("the start answers %v, want it to say what could not be recorded and why", err)
	}
	rows, err := refused.stampedStore.Positions(t.Context())
	if err != nil || len(rows) != 0 {
		t.Errorf("a node that did not start published %+v (%v), want no position", rows, err)
	}
	js := jetStreamOf(t, back)
	for _, domain := range registeredDomains() {
		name := domain.Stream().Name
		if _, err := js.Stream(t.Context(), name); !errors.Is(err, natsjs.ErrStreamNotFound) {
			t.Errorf("a node that never said what it reads made the log %s (%v): its records "+
				"come before every log, or an applier runs before them", name, err)
		}
	}
}

// errReadsRefused is what [refusedReads] answers a write while it is down.
var errReadsRefused = errors.New("the store did not answer")

// stampedStore names the embedded fleet so the field is not called Fleet, which
// is one of the interface's own methods.
type stampedStore = coord.Fleet

// A STORE THAT DOES NOT ANSWER STOPS THE BOOT HERE AS IT DOES A STEP LATER: one
// line naming what the node was doing, the store unavailable, and the cause,
// from the same call. Whoever watches a node start reads one refusal, whichever
// of the two reads met the outage.
//
// Mutation: join every log's failure, or drop the engine's name or the store's
// own error from the refusal, and this is red.
func TestAnUnreachableStoreStopsTheBootInOneWordingAtEitherRead(t *testing.T) {
	t.Parallel()
	said := regexp.MustCompile(`^engine: [^\n]+: ` +
		regexp.QuoteMeta(coord.ErrUnavailable.Error()+": "+errNoAnswer.Error()) + `$`)
	for step, words := range map[string]string{
		"reads": "which fields this node's build reads",
		"join":  "read the fleet's published positions",
	} {
		t.Run(step, func(t *testing.T) {
			t.Parallel()
			_, err := aNodeBooted(t, nativeCleanupCompany, Options{}, nil, func(b *Backends) {
				b.Fleet = &silentStore{stampedStore: b.Fleet, step: step}
			})
			if err == nil {
				t.Fatal("a node whose coordination store did not answer started")
			}
			if !errors.Is(err, coord.ErrUnavailable) || !errors.Is(err, errNoAnswer) ||
				!strings.Contains(err.Error(), words) || !said.MatchString(err.Error()) {
				t.Errorf("the start answers %q, want one line: the engine, %q, the store "+
					"unavailable and why", err, words)
			}
		})
	}
}

// A STORE THAT NEVER ANSWERS ENDS THE BOOT WITH ITS BRING-UP WINDOW, in the same
// one line, the deadline its cause: the step takes no time of its own, so whoever
// allows a boot its longest time allows for this one too.
//
// The store is the real one, asked under a window that has just ended: the boot's
// context expires when the test says so, never by time passing.
//
// Mutation: record the fields outside the window, under a context that does not
// end or a term of the step's own, and this is red.
func TestAStoreThatHangsEndsTheBootWithItsWindow(t *testing.T) {
	t.Parallel()
	ended := make(chan struct{})
	hung := &hungStore{expire: sync.OnceFunc(func() { close(ended) })}
	_, err := aNodeBootedUnder(t, func(ctx context.Context) context.Context {
		return &expiringContext{Context: ctx, ended: ended}
	}, nativeCleanupCompany, Options{}, nil, func(b *Backends) {
		hung.stampedStore = b.Fleet
		b.Fleet = hung
	})
	if err == nil {
		t.Fatal("a node whose coordination store never answered started")
	}
	if hung.outside.Load() {
		t.Error("the read of what the node records was given no deadline: it is outside the window")
	}
	said := regexp.MustCompile(`^engine: [^\n]*which fields this node's build reads[^\n]+: ` +
		regexp.QuoteMeta(coord.ErrUnavailable.Error()) + `: [^\n]*` +
		regexp.QuoteMeta(context.DeadlineExceeded.Error()) + `$`)
	if !errors.Is(err, coord.ErrUnavailable) || !errors.Is(err, context.DeadlineExceeded) ||
		!said.MatchString(err.Error()) {
		t.Errorf("the start answers %q, want one line: the engine, what it was recording, the "+
			"store unavailable and the deadline", err)
	}
}

// hungStore is a fleet store whose read of what a node records waits until the
// caller's context ends, which it brings about.
type hungStore struct {
	stampedStore
	expire  func()
	outside atomic.Bool
}

func (f *hungStore) RecordReadsOf(ctx context.Context, log, node string) (coord.RecordReads, bool, error) {
	if _, set := ctx.Deadline(); !set {
		f.outside.Store(true)
	}
	f.expire()
	<-ctx.Done()
	return f.stampedStore.RecordReadsOf(ctx, log, node)
}

// expiringContext is a context whose deadline passes when ended closes.
type expiringContext struct {
	context.Context
	ended chan struct{}
}

func (c *expiringContext) Done() <-chan struct{} { return c.ended }

func (c *expiringContext) Err() error {
	select {
	case <-c.ended:
		return context.DeadlineExceeded
	default:
		return nil
	}
}

// errNoAnswer is why [silentStore] does not answer.
var errNoAnswer = errors.New("no responders")

// silentStore is a fleet store that does not answer one step's read.
type silentStore struct {
	stampedStore
	step string
}

func (f *silentStore) RecordReadsOf(ctx context.Context, log, node string) (coord.RecordReads, bool, error) {
	if f.step == "reads" {
		return coord.RecordReads{}, false, fmt.Errorf("%w: %w", coord.ErrUnavailable, errNoAnswer)
	}
	return f.stampedStore.RecordReadsOf(ctx, log, node)
}

func (f *silentStore) Positions(ctx context.Context) ([]coord.NodePositions, error) {
	if f.step == "join" {
		return nil, fmt.Errorf("%w: %w", coord.ErrUnavailable, errNoAnswer)
	}
	return f.stampedStore.Positions(ctx)
}

// refusedReads is a fleet store that refuses to record what a node reads while
// it is down, and does everything else.
type refusedReads struct {
	stampedStore
	down atomic.Bool
}

func (f *refusedReads) PutRecordReads(ctx context.Context, r coord.RecordReads) error {
	if f.down.Load() {
		return errReadsRefused
	}
	return f.stampedStore.PutRecordReads(ctx, r)
}
