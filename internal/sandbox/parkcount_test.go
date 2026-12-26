package sandbox_test

import (
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/sandboxtest"
)

// A PARK IS COUNTED FROM WHEN ITS TURN PARKED, OR FROM WHEN ANOTHER HOLDER TOOK
// THE RUN OVER, WHICHEVER IS LATER: the park's write dates it at the parking
// segment's end, a claim by a new owner dates the takeover, and a claim by the
// same owner moves nothing. Mutation: date every claim, or leave the park
// undated, and a check fails.
func TestAParkIsCountedFromItsParkOrItsTakeOver(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	claim := time.Date(2026, 9, 23, 11, 0, 0, 0, time.UTC)
	store := sandbox.NewCoordStore(memory.NewFleet(), unmeasuredFleet).WithClock(func() time.Time { return claim })
	if _, err := store.BeginLaunch(ctx, sandbox.PendingRun{TurnID: "t1", AgentHandle: "swe"},
		sandbox.Fence{Owner: "node-a:1", Epoch: 3}); err != nil {
		t.Fatal(err)
	}
	parked := time.Date(2026, 9, 23, 9, 0, 0, 0, time.UTC)
	if ok, err := store.MarkSuspended(ctx, "t1", sandbox.Suspension{Launch: sandboxtest.JobOf(t, store, "t1"),
		State: []byte(`{}`), At: parked}); err != nil || !ok {
		t.Fatalf("park: %v %v", ok, err)
	}
	run, _, err := store.Get(ctx, "t1")
	if err != nil {
		t.Fatal(err)
	}
	if park, ok := run.CountedPark(claim); !ok || !park.Since.Equal(parked) {
		t.Fatalf("the parked run counts %+v (%v), want from its park at %s", park, ok, parked)
	}
	if ok, err := store.ClaimOwnership(ctx, "t1", run.Owner, run.OwnerEpoch); err != nil || !ok {
		t.Fatalf("re-claim: %v %v", ok, err)
	}
	if run, _, _ = store.Get(ctx, "t1"); !run.ClaimedAt.IsZero() {
		t.Errorf("a claim by the run's own owner dated a takeover at %s", run.ClaimedAt)
	}
	if ok, err := store.ClaimOwnership(ctx, "t1", "node-b:1", run.OwnerEpoch+1); err != nil || !ok {
		t.Fatalf("take over: %v %v", ok, err)
	}
	run, _, _ = store.Get(ctx, "t1")
	if park, ok := run.CountedPark(claim); !ok || !park.Since.Equal(claim) {
		t.Errorf("a run taken over counts %+v (%v), want from the takeover at %s", park, ok, claim)
	}
}

// A PARK'S WAIT ON A PERSON RUNS FROM THE QUESTION TO THE ANSWER RECORDED, OR
// TO NOW WHILE IT STILL WAITS, and a wait the engine answers is none.
// Mutation: count a wait on another run as a person's, or an answered wait to
// now.
func TestAParksWaitOnAPersonIsItsQuestionToItsAnswer(t *testing.T) {
	t.Parallel()
	at := func(h int) time.Time { return time.Date(2026, 9, 23, h, 0, 0, 0, time.UTC) }
	base := sandbox.PendingRun{ParkedAt: at(9), AskedAt: at(10), Status: sandbox.StatusAwaiting}
	for name, c := range map[string]struct {
		run  func(sandbox.PendingRun) sandbox.PendingRun
		want types.TurnPark
	}{
		"waiting on a person": {func(r sandbox.PendingRun) sandbox.PendingRun { return r },
			types.TurnPark{Since: at(9), PersonFrom: at(10), PersonTo: at(12)}},
		"answered": {func(r sandbox.PendingRun) sandbox.PendingRun {
			r.Status, r.Answer = sandbox.StatusAnswered, &sandbox.RecordedAnswer{RecordedAt: at(11)}
			return r
		}, types.TurnPark{Since: at(9), PersonFrom: at(10), PersonTo: at(11)}},
		"waiting on another run": {func(r sandbox.PendingRun) sandbox.PendingRun {
			r.WaitsFor = &sandbox.RunWait{}
			return r
		}, types.TurnPark{Since: at(9)}},
		"running in its box": {func(r sandbox.PendingRun) sandbox.PendingRun {
			r.Status = sandbox.StatusRunning
			return r
		}, types.TurnPark{Since: at(9)}},
	} {
		got, ok := c.run(base).CountedPark(at(12))
		if !ok || got != c.want {
			t.Errorf("%s: the park counts %+v (%v), want %+v", name, got, ok, c.want)
		}
	}
	if _, ok := (sandbox.PendingRun{Status: sandbox.StatusRunning}).CountedPark(at(12)); ok {
		t.Errorf("a run with no park instant counts a park")
	}
}
