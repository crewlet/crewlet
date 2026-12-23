package node_test

import (
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/node"
	"github.com/crewlet/crewlet/internal/seat/placement"
)

// A SEAT GIVEN UP WITH A TURN OF ITS AT WORK HERE.
//
// The seat package holds the rule, and the fleet suite the mailbox's own turn. These are
// what the node adds: which turns it counts as at work, and a turn that was let in before
// the seat was given up and starts after it.

// moving is a gatedNode of ceo and cto, and the switch that pins ceo to a node that is
// not in the fleet, so the next pass gives it up and none takes it back.
func moving(t *testing.T, ceiling int) (*gatedNode, *atomic.Bool) {
	t.Helper()
	away := &atomic.Bool{}
	return gatedFleetWith(t, ceiling, nil, func(cfg *node.Config) {
		company := cfg.Seats
		cfg.Seats = func() []placement.Seat {
			seats := company()
			if away.Load() {
				seats[0].Placement = placement.SeatPlacement{Node: "node-b"}
			}
			return seats
		}
	}, idleTurn, "ceo", "cto"), away
}

// A TURN NO DELIVERY STARTED HOLDS ITS SEAT TOO: an executor's completion resumes on the
// control topic, and it is as much at work as a mailbox's turn.
//
// Mutation: count the mailbox's turns alone, or none, and the pass gives ceo up under it.
func TestASeatIsKeptForATurnNoDeliveryStarted(t *testing.T) {
	t.Parallel()
	g, away := moving(t, 2)
	turn, release := admit(t.Context(), t, g.n, "ceo")

	away.Store(true)
	g.n.Host().Sweep(t.Context())
	if held := g.n.Attached(); !slices.Contains(held, "ceo") || turn.Err() != nil {
		t.Fatalf("attached to %v and the turn's context %v, want ceo kept and its turn going on",
			held, turn.Err())
	}
	if _, second, err := g.n.AdmitTurn(t.Context(), "ceo", "another"); !errors.Is(err, node.ErrSeatNotOwned) {
		if err == nil {
			second()
		}
		t.Errorf("a second turn on a seat being given up = %v, want ErrSeatNotOwned", err)
	}

	release()
	g.n.Host().Sweep(t.Context())
	if held := g.n.Attached(); slices.Contains(held, "ceo") {
		t.Errorf("attached to %v once the turn is over, want ceo given up", held)
	}
}

// A TURN THAT WAITED FOR A SLOT ASKS AGAIN WHOSE SEAT IT IS. It had started nothing, so
// the release of its seat did not wait for it, and by the time it has a slot a peer may
// be running the seat.
//
// Mutation: ask before the slot alone, and the turn starts on a seat this node gave up.
func TestATurnThatWaitedForASlotIsRefusedOnASeatGivenUpMeanwhile(t *testing.T) {
	t.Parallel()
	g, away := moving(t, 1)
	_, release := admit(t.Context(), t, g.n, "cto")
	waiting := admitting(t.Context(), g.n, "ceo")
	within(t, "ceo's turn to park for the slot", func() bool { return g.n.TurnsWaiting() == 1 })

	away.Store(true)
	g.n.Host().Sweep(t.Context())
	if held := g.n.Attached(); slices.Contains(held, "ceo") {
		t.Fatalf("the premise: ceo, with no turn at work, is given up; attached to %v", held)
	}

	release()
	select {
	case err := <-waiting:
		if !errors.Is(err, node.ErrSeatNotOwned) {
			t.Errorf("the turn that waited = %v, want ErrSeatNotOwned", err)
		}
	case <-time.After(gateWaitBound): //fixedwait:liveness
		t.Fatal("the turn that waited was never answered")
	}
	within(t, "the refused turn to give its slot back", func() bool { return g.n.InFlightTurns() == 0 })
	if g.n.SeatTurnRunningForTest("ceo") {
		t.Error("the refused turn still counts as at work on ceo")
	}
}
