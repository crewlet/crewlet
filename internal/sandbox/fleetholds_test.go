package sandbox

import (
	"errors"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/fleettime"
)

// twentyAhead is a node whose clock runs 20 s ahead of the fleet's, its
// measure of that known within a second.
var twentyAhead = fleetNode{skew: 20 * time.Second, within: time.Second}

// aheadOf is the fleet's time on a node twenty seconds ahead whose own clock
// reads now(): what a coordinator on it judges and mints on.
func aheadOf(now func() time.Time) func() fleettime.Clock {
	return func() fleettime.Clock { return twentyAhead.at(now().Add(-twentyAhead.skew)) }
}

// A HELD ROW IS NO CLAIM'S UNTIL ITS HOLD PASSES ON THE FLEET'S TIME, judged at
// the earliest edge inside the claim's compare-and-swap: on a node 20 s ahead,
// measured within a second, a completion's claim and an engine wait's both
// find the row held while that node's own clock reads 15 s past the hold, and
// while the fleet's time is within the measure's error of it; once its
// earliest edge is past, the claim takes the row.
//
// Mutation: judge the hold on the claiming node's own clock, or at the
// fleet's latest edge, and a claim lifts it early.
func TestAHeldRowIsNoClaimsUntilItsHoldPassesOnFleetTime(t *testing.T) {
	t.Parallel()
	for name, claim := range map[string]func(t *testing.T, rig *coordRig, s *CoordStore) bool{
		"a completion's claim": func(t *testing.T, rig *coordRig, s *CoordStore) bool {
			row := rig.get("t1")
			_, won, err := s.ClaimForResume(t.Context(), "t1", CompletionTail(row.LaunchID), rigLease)
			if err != nil {
				t.Fatalf("ClaimForResume: %v", err)
			}
			return won
		},
		"an engine wait's claim": func(t *testing.T, rig *coordRig, s *CoordStore) bool {
			_, won, err := s.ClaimWaitOver(t.Context(), "t1", rig.get("t1").LaunchID, rigLease)
			if err != nil {
				t.Fatalf("ClaimWaitOver: %v", err)
			}
			return won
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newCoordRig(t)
			if name == "an engine wait's claim" {
				parkOnItsCalls(t, rig)
			} else {
				rig.launch("t1")
			}
			lifts := rig.now.Add(time.Hour)
			if _, held, err := rig.pending.mutate(t.Context(), "t1", func(run *PendingRun) bool {
				run.HeldFor, run.HeldUntil = "budget", deadlineAt(lifts)
				return true
			}); err != nil || !held {
				t.Fatalf("the premise: holding the row = %v, %v", held, err)
			}
			for _, step := range []struct {
				fleet time.Time
				won   bool
			}{
				{lifts.Add(-5 * time.Second), false},
				{lifts.Add(-500 * time.Millisecond), false},
				{lifts.Add(2 * time.Second), true},
			} {
				s := NewCoordStore(rig.pending.runs, func() fleettime.Clock { return twentyAhead.at(step.fleet) })
				if won := claim(t, rig, s); won != step.won {
					t.Fatalf("at the fleet's %v (this node's own clock %v) the claim won = %v, want %v: "+
						"the hold lifts at %v on the fleet's earliest edge", step.fleet,
						step.fleet.Add(twentyAhead.skew), won, step.won, lifts)
				}
			}
		})
	}
}

// A KEPT COMPLETION IS ASKED AGAIN NO SOONER THAN ITS HOLD PASSES ON THE
// FLEET'S TIME: on a node 20 s ahead, measured within a second, the re-fire of
// a completion held on its row, the re-check of an answer its budget held and
// the re-fire of a completion this node holds for a model's limit are each
// armed for the hold's instant at the fleet's earliest edge, 21 s past what
// that node's own clock says. The re-check of a completion held here waits
// for the same edge before its claim.
//
// Mutation: arm any of them on the node's own clock.
func TestAKeptCompletionIsAskedAgainNoSoonerThanItsHoldPassesOnFleetTime(t *testing.T) {
	t.Parallel()
	const early = 21 * time.Second
	ahead := func(o *CoordinatorOptions) { o.Fleet = aheadOf(o.Now) }

	t.Run("held on its row", func(t *testing.T) {
		t.Parallel()
		rig := newCoordRigWith(t, ahead)
		budgetHeldOnRow(t, rig, rig.now.Add(time.Hour))
		if delays := rig.retries.delays(); len(delays) != 1 || delays[0] != time.Hour+early {
			t.Fatalf("re-fires armed = %v; want one an hour and %v on", delays, early)
		}
	})
	t.Run("an answer its budget held", func(t *testing.T) {
		t.Parallel()
		rig := newCoordRigWith(t, ahead)
		answeredAndOwed(t, rig)
		rig.resumer.failWith(budgetHeld(rig.now.Add(time.Minute)))
		rig.resumer.failsInTurn = true
		rig.fireRetries()
		if delays := rig.retries.delays(); len(delays) == 0 || delays[len(delays)-1] != time.Minute+early {
			t.Fatalf("re-checks armed = %v; want the last a minute and %v on", delays, early)
		}
	})
	t.Run("held here for a model's limit", func(t *testing.T) {
		t.Parallel()
		rig := newCoordRigWith(t, ahead)
		until := rig.now.Add(time.Minute)
		payload, ev := limitedAfterClaim(t, rig, until)
		if delays := rig.retries.delays(); len(delays) != 1 || delays[0] != time.Minute+early {
			t.Fatalf("re-fires armed = %v; want one a minute and %v on", delays, early)
		}
		// ITS OWN CLOCK 15 S PAST THE LIMIT, the fleet's 5 s short of it.
		rig.now = until.Add(15 * time.Second)
		var refused *TurnRefused
		if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); !errors.As(err, &refused) {
			t.Fatalf("an announcement at the fleet's %v = %v; want it refused here until %v",
				rig.now.Add(-twentyAhead.skew), err, until)
		}
		// AND ITS OWN RE-FIRE, fired then, asks again rather than resume.
		rig.fireRetries()
		rig.coordinator.inflight.Wait()
		if begun := rig.resumer.turnsBegun(); begun != 1 {
			t.Fatalf("%d resumed turns began; want only the one that met the limit", begun)
		}
	})
}

// A HOLD ONLY AN EVENT LIFTS IS WRITTEN FOR THE BACKSTOP ON THE FLEET'S TIME,
// no later than the turn's cap: minted at the latest edge where the claim is
// handed back, so a node 20 s ahead writes the same instant as one on the
// fleet's time, five minutes and its second of error on, and never one past
// the cap that ends the run.
//
// Mutation: mint the backstop on the node's own clock; keep the later of it
// and the cap.
func TestAnEventOnlyHoldEndsAtTheBackstopOnFleetTimeOrTheTurnsCap(t *testing.T) {
	t.Parallel()
	eventOnly := &HeldError{Refusal: Refusal{Condition: "budget", Reason: "budget: day window full"},
		Err: errors.New("an executor run needs at least 65000 tokens")}
	for name, tc := range map[string]struct {
		capIn time.Duration
		want  func(rig *coordRig) fleettime.Deadline
	}{
		"no cap": {want: func(rig *coordRig) fleettime.Deadline {
			return deadlineAt(rig.now.Add(-twentyAhead.skew + twentyAhead.within + answerWaitBackstop))
		}},
		"a cap sooner": {capIn: time.Minute, want: func(rig *coordRig) fleettime.Deadline {
			return rig.get("t1").Deadline
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newCoordRigWith(t, func(o *CoordinatorOptions) { o.Fleet = aheadOf(o.Now) })
			if tc.capIn > 0 {
				rig.launchUntil("t1", rig.now.Add(tc.capIn))
			} else {
				rig.launch("t1")
			}
			rig.coordinator.countRun("swe", StatusRunning)
			rig.resumer.failWith(eventOnly)
			rig.runner.Finish(Result{Success: true, Text: "first pass"})
			payload, ev := rig.completion("t1")
			if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
				t.Fatalf("the premise: the held resume = %v; want its completion spent", err)
			}
			if got, want := rig.get("t1").HeldUntil, tc.want(rig); got.IsZero() || !got.Equal(want) {
				t.Fatalf("the row is held until %v; want %v", got.Shown(), want.Shown())
			}
		})
	}
}
