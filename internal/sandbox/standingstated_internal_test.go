package sandbox

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/memory"
)

// EVERY WRITE OF A RUN STATES ITS STANDING: the launch's create, and every
// change after it, a lease claimed and a status moved included. A write
// stating none leaves the record judged on its value, read whole, so a
// change that forgot it costs every later listing of a seat a read.
//
// Mutation: drop the standing from writeFound's change, and the claim's
// write leaves the record stating none.
func TestEveryWriteOfARunStatesItsStanding(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	fleet := memory.NewFleet()
	store := NewCoordStore(fleet, fleetOf(time.Now))
	seat := uuid.New()
	want := coord.StandingOf(seat, "swe")
	stands := func(after string) {
		t.Helper()
		stood, err := fleet.SandboxRunStandings(ctx)
		if err != nil || len(stood) != 1 || stood[0].Standing == nil || *stood[0].Standing != want {
			t.Fatalf("after %s the run stands as %+v (%v), want swe's", after, stood, err)
		}
	}
	if _, err := store.BeginLaunch(ctx, PendingRun{TurnID: "t1", AgentID: seat.String(), AgentHandle: "swe",
		Harness: "claude-code"}, Fence{Owner: "n1", Epoch: 3}); err != nil {
		t.Fatalf("BeginLaunch: %v", err)
	}
	stands("the launch")
	if won, err := store.ClaimOwnership(ctx, "t1", "n2", 7); err != nil || !won {
		t.Fatalf("ClaimOwnership = (%v, %v), want it won", won, err)
	}
	stands("the claim")
	if err := store.SetStatus(ctx, "t1", StatusRunning, Fence{Owner: "n2", Epoch: 7}); err != nil {
		t.Fatalf("SetStatus: %v", err)
	}
	stands("a status moved")
}
