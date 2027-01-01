package engine

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/meet"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// askStore is what the coordination store answers ask, once it answers: a
// rig's own read or claim, in a poll or outside one, is no claim about how
// fast a loaded runner's store is. Any other error fails the test at once.
func askStore[T any](t testing.TB, what string, ask func(context.Context) (T, error)) T {
	t.Helper()
	got, err := pastUnavailable(t.Context(), ask)
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	return got
}

// pastUnavailable is ask's first answer other than UNAVAILABLE
// ([coord.ErrUnavailable]), the store's "cannot tell", which says nothing of
// what was asked. It asks again until ctx ends, with no bound of its own: but
// not a store that has closed ([queue.ErrNotLive]), which never answers again.
func pastUnavailable[T any](ctx context.Context, ask func(context.Context) (T, error)) (T, error) {
	for {
		got, err := ask(ctx)
		if !errors.Is(err, coord.ErrUnavailable) || errors.Is(err, queue.ErrNotLive) {
			return got, err
		}
		select {
		case <-ctx.Done():
			return got, fmt.Errorf("%w while the store did not answer: %w", ctx.Err(), err)
		case <-time.After(20 * time.Millisecond): //fixedwait:liveness
		}
	}
}

// storedRun is turnID's row as store holds it, which the case says it does.
func storedRun(t testing.TB, store sandbox.PendingStore, turnID string) sandbox.PendingRun {
	t.Helper()
	return askStore(t, "the run row of "+turnID, func(ctx context.Context) (sandbox.PendingRun, error) {
		run, found, err := store.Get(ctx, turnID)
		if err == nil && !found {
			err = errors.New("the store holds no such run")
		}
		return run, err
	})
}

// briefOutage answers one ask unavailable each time it is armed, as a loaded
// runner's store does one whose deadline passed.
type briefOutage struct{ armed atomic.Bool }

func (o *briefOutage) answer() error {
	if !o.armed.CompareAndSwap(true, false) {
		return nil
	}
	return fmt.Errorf("%w: %w", coord.ErrUnavailable, context.DeadlineExceeded)
}

// brieflyOutFleet is a fleet store whose reads a rig makes go through out.
type brieflyOutFleet struct {
	*memoryFleet
	out *briefOutage
}

func (f brieflyOutFleet) SandboxRun(ctx context.Context, turnID string) (coord.Record, bool, error) {
	if err := f.out.answer(); err != nil {
		return coord.Record{}, false, err
	}
	return f.memoryFleet.SandboxRun(ctx, turnID)
}

func (f brieflyOutFleet) Meet(ctx context.Context, id uuid.UUID) (coord.Meet, bool, error) {
	if err := f.out.answer(); err != nil {
		return coord.Meet{}, false, err
	}
	return f.memoryFleet.Meet(ctx, id)
}

func (f brieflyOutFleet) Holds(ctx context.Context) ([]coord.TrimHold, error) {
	if err := f.out.answer(); err != nil {
		return nil, err
	}
	return f.memoryFleet.Holds(ctx)
}

// brieflyOutLeases is a lease store whose claims and reads go through out.
type brieflyOutLeases struct {
	coord.Backend
	out *briefOutage
}

func (l brieflyOutLeases) TryAcquire(ctx context.Context, resource string, opts coord.AcquireOptions) (
	*coord.Lease, coord.Refusal, error) {

	if err := l.out.answer(); err != nil {
		return nil, "", err
	}
	return l.Backend.TryAcquire(ctx, resource, opts)
}

func (l brieflyOutLeases) Get(ctx context.Context, resource string) (*coord.Lease, error) {
	if err := l.out.answer(); err != nil {
		return nil, err
	}
	return l.Backend.Get(ctx, resource)
}

// A STORE THAT DOES NOT ANSWER ONCE FAILS NO RIG: every helper the package's
// polls read the coordination store through, and the presence a rig's boot
// claims, ask again, and answer what the store holds.
//
// Mutation: fail any one helper on the first error it is answered, and its row
// goes red.
func TestARigAsksAgainWhatTheStoreCouldNotAnswer(t *testing.T) {
	t.Parallel()
	ctx, now := t.Context(), time.Now().UTC()
	out := &briefOutage{}
	fleet := brieflyOutFleet{memoryFleet: coordmem.NewFleet(), out: out}
	leases := brieflyOutLeases{Backend: coordmem.New(), out: out}
	runs := sandbox.NewCoordStore(fleet, unmeasuredFleet)
	if _, err := runs.BeginLaunch(ctx, sandbox.PendingRun{TurnID: "t1", AgentHandle: "swe", Role: "SWE",
		Harness: "claude-code", CreatedAt: now}, sandbox.Fence{}); err != nil {
		t.Fatalf("BeginLaunch: %v", err)
	}
	called := coord.Meet{ID: uuid.New(), Summary: "the release plan",
		Caller: coord.MeetCaller{Seat: "lead", TurnID: "lead-turn", LaunchID: "launch-1"}, Depth: 1, Budget: 16,
		Participants: []coord.MeetParticipant{
			{Seat: "lead", Needed: true, State: "joined", How: "run", LaunchID: "launch-1", At: now},
			{Seat: "swe", Needed: true, State: "called", At: now},
		}, OpenedAt: now, LastAt: now}
	if created, err := fleet.CreateMeet(ctx, called); err != nil || !created {
		t.Fatalf("CreateMeet = %v, %v", created, err)
	}
	if err := fleet.PutHold(ctx, coord.TrimHold{Owner: coord.HoldOwner("node-0", joinHoldPurpose),
		Streams: map[string]coord.Position{"LOG": {Stream: "LOG", Generation: 1, Seq: 1}}}); err != nil {
		t.Fatalf("PutHold: %v", err)
	}
	claimPresences(t, leases, map[string][]string{"node-0": {"data"}})

	drain := &drainRig{}
	e := &Engine{backends: &Backends{Fleet: fleet, Coord: leases}, meets: meet.NewStore(fleet)}
	meets := &meetRig{e: e, rt: &sandboxRuntime{pending: runs}}
	for name, holds := range map[string]func(t *testing.T) bool{
		"a run":                  func(t *testing.T) bool { return drain.run(t, e, "t1").TurnID == "t1" },
		"a run not over yet":     func(t *testing.T) bool { return !drain.settled(t, e, "t1") },
		"a run that is over":     func(t *testing.T) bool { return drain.settled(t, e, "t2") },
		"a meet's run":           func(t *testing.T) bool { return meets.row(t, "t1").TurnID == "t1" },
		"a meet's participant":   func(t *testing.T) bool { return meets.participant(t, called.ID, "swe").Seat == "swe" },
		"a join's holds":         func(t *testing.T) bool { return len(joinHolds(t, fleet, "node-0")) == 1 },
		"a lease":                func(t *testing.T) bool { return held(t, leases, coord.NodeResource("node-0")) != nil },
		"the presence of a boot": func(t *testing.T) bool { presentAsDataNode(t, e, "node-1"); return true },
	} {
		// One after another: they share the one outage.
		t.Run(name, func(t *testing.T) {
			out.armed.Store(true)
			if !holds(t) {
				t.Error("the helper answered other than what the store holds")
			}
			if out.armed.Load() {
				t.Error("the helper never met the outage, so this case shows nothing")
			}
		})
	}
	if lease, err := leases.Get(ctx, coord.NodeResource("node-1")); err != nil || lease == nil {
		t.Errorf("node-1's presence is %v, %v, want it claimed", lease, err)
	}
}

// ONLY "UNAVAILABLE" IS ASKED AGAIN, AND ONLY WHILE THE TEST RUNS: any other
// error is an answer, returned after one ask, a closed store's as well, and the
// test's end returns what the store last said.
//
// Mutation: ask again on any error, or a store that has closed, and the first
// half goes red; ignore the context between two asks, and the second never ends.
func TestOnlyAnUnavailableStoreIsAskedAgain(t *testing.T) {
	t.Parallel()
	for name, final := range map[string]error{
		"a failed read":  errors.New("the record does not decode"),
		"a closed store": fmt.Errorf("%w: %w", coord.ErrUnavailable, queue.ErrNotLive),
	} {
		asks := 0
		if _, err := pastUnavailable(t.Context(), func(context.Context) (int, error) {
			if asks++; asks > 1 {
				return 0, nil
			}
			return 0, final
		}); !errors.Is(err, final) || asks != 1 {
			t.Errorf("%s answered %v after %d asks, want its error after one", name, err, asks)
		}
	}

	ctx, end := context.WithCancel(t.Context())
	defer end()
	_, err := pastUnavailable(ctx, func(context.Context) (int, error) {
		end()
		return 0, coord.ErrUnavailable
	})
	if !errors.Is(err, context.Canceled) || !errors.Is(err, coord.ErrUnavailable) {
		t.Errorf("a store that never answered gave %v, want the context's end and its last answer", err)
	}
}
