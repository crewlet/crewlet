package sandbox_test

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord/kv/kvtest"
	"github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/sandboxtest"
)

// THE NEXT LEASE'S NUMBER IS ABOVE THE LAST ONE'S EVEN WHERE THEIR RECORD WAS LOST, for a run and for its passes.
//
// Mutation: count on from the record alone.
func TestTheNextLeaseIsTheLaterOneAcrossALoss(t *testing.T) {
	t.Parallel()
	older, newer := kvtest.AcrossALoss(t)
	ctx := t.Context()
	store := sandbox.NewCoordStore(memory.NewFleet(), unmeasuredFleet)
	if _, err := store.BeginLaunch(ctx, sandbox.PendingRun{TurnID: "t1", AgentID: uuid.NewString(), AgentHandle: "swe",
		Harness: "claude-code"}, sandbox.Fence{Owner: "one", Epoch: older}); err != nil {
		t.Fatalf("BeginLaunch: %v", err)
	}
	launch := sandboxtest.JobOf(t, store, "t1")
	if ok, err := store.MarkSuspended(ctx, "t1", sandbox.Suspension{Launch: launch, State: []byte(`{"version":4}`), Iteration: 1}); err != nil || !ok {
		t.Fatalf("MarkSuspended = %v, %v", ok, err)
	}
	if _, ok, err := store.MarkFinishing(ctx, "t1", launch, []sandbox.HarnessPass{sandbox.PassMemory}, time.Hour); err != nil || !ok {
		t.Fatalf("MarkFinishing = %v, %v", ok, err)
	}
	collect := func(id, owner string, epoch int64) (bool, error) {
		_, won, err := store.ClaimPasses(ctx, "t1", launch, sandbox.PassCollector{ID: id, Owner: owner, Epoch: epoch})
		return won, err
	}
	if won, err := collect("c1", "one", older); err != nil || !won {
		t.Fatalf("the first lease's collection of its own run's passes: %v, %v", won, err)
	}
	if won, err := store.ClaimOwnership(ctx, "t1", "two", newer); err != nil || !won {
		t.Errorf("the next lease, at %d over %d, takes the run: %v, %v", newer, older, won, err)
	}
	if won, err := collect("c2", "two", newer); err != nil || !won {
		t.Errorf("the next lease, at %d over %d, takes the passes over: %v, %v", newer, older, won, err)
	}
	if won, err := store.ClaimOwnership(ctx, "t1", "one", older); err != nil || won {
		t.Errorf("the first lease takes the run back: %v, %v", won, err)
	}
	if won, err := collect("c3", "one", older); !errors.Is(err, sandbox.ErrSeatNotHeld) || won {
		t.Errorf("the first lease takes the passes back: %v, %v", won, err)
	}
}
