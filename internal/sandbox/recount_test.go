package sandbox

import (
	"context"
	"testing"
)

// listings is a run store that counts the listings of a seat asked of it, and
// answers none while silent.
type listings struct {
	PendingStore
	silent bool
	asked  int
}

func (s *listings) ListActiveForSeat(ctx context.Context, handle string) ([]PendingRun, error) {
	s.asked++
	if s.silent {
		return nil, errRefusedCall
	}
	return s.PendingStore.ListActiveForSeat(ctx, handle)
}

// owesARecount is a seat counted full of a run that is gone, whose recount the
// store did not answer.
func owesARecount(t *testing.T) (*coordRig, *holdSpy, *listings) {
	t.Helper()
	rig := newCoordRig(t)
	holds := rig.withHold()
	store := &listings{PendingStore: rig.pending, silent: true}
	rig.coordinator.pending = store
	rig.coordinator.countRun("swe", StatusRunning)
	rig.coordinator.syncSeat(t.Context(), "swe")
	if !holds.holding("swe") {
		t.Fatal("the premise: a seat counted at its cap has an open inbox")
	}
	return rig, holds, store
}

// A RECOUNT THE STORE DOES NOT ANSWER IS MADE AGAIN UNTIL IT IS, however long that
// takes: no run is left to bring another, so the inbox would stay held for good.
// Once answered, nothing is armed.
//
// Mutation: return from an unanswered recount owing nothing, or try it once.
func TestAnUnansweredRecountIsMadeAgainUntilItIsAnswered(t *testing.T) {
	t.Parallel()
	rig, holds, store := owesARecount(t)
	for range 3 {
		if fired := rig.fireRetries(); fired != 1 || !holds.holding("swe") {
			t.Fatalf("%d tries under a silent store, held %v; want one, and the count left alone",
				fired, holds.holding("swe"))
		}
	}
	store.silent = false
	if fired := rig.fireRetries(); fired != 1 || holds.holding("swe") {
		t.Fatalf("%d tries once the store answers, held %v; want one, and the inbox open", fired, holds.holding("swe"))
	}
	if fired := rig.fireRetries(); fired != 0 {
		t.Errorf("%d tries after an answered recount, want none", fired)
	}
}

// A RECOUNT ANSWERED FOR ANOTHER CALLER SETTLES WHAT IS OWED, and one that began
// before the silence doesn't: it may have listed the run whose end asked for the
// recount that was owed meanwhile.
//
// Mutation: settle what is owed by any answered recount, or by the owed one alone.
func TestOnlyARecountBegunSinceSettlesAnOwedOne(t *testing.T) {
	t.Parallel()
	t.Run("one begun since", func(t *testing.T) {
		t.Parallel()
		rig, holds, store := owesARecount(t)
		store.silent = false
		rig.coordinator.syncSeat(t.Context(), "swe")
		if fired := rig.fireRetries(); fired != 0 || holds.holding("swe") {
			t.Errorf("%d tries, held %v; want none, and the inbox open", fired, holds.holding("swe"))
		}
	})
	t.Run("one begun before", func(t *testing.T) {
		t.Parallel()
		rig := newCoordRig(t)
		holds := rig.withHold()
		store := &listings{PendingStore: rig.pending}
		rig.launch("t1")
		rig.coordinator.pending = &listRace{PendingStore: store, during: func() {
			endedByAPeer(t, rig, "t1")
			store.silent = true
			rig.coordinator.syncSeat(t.Context(), "swe")
			store.silent = false
		}}
		rig.coordinator.syncSeat(t.Context(), "swe")
		if !holds.holding("swe") {
			t.Fatal("the premise: the older listing holds the run that ended meanwhile")
		}
		if fired := rig.fireRetries(); fired != 1 || holds.holding("swe") {
			t.Errorf("%d tries, held %v; want the owed recount made, and the inbox open", fired, holds.holding("swe"))
		}
	})
}

// endedByAPeer ends turnID's run on the store as another node does, finishing the
// ending the row has or one of its own.
func endedByAPeer(t *testing.T, rig *coordRig, turnID string) {
	t.Helper()
	run := rig.get(turnID)
	if run.Ending == nil {
		decided, ok, err := rig.pending.DecideEnding(t.Context(), turnID, Decision{
			License: License{WhileIn: Active, Launch: EveryLaunch}})
		if err != nil || !ok {
			t.Fatalf("DecideEnding = %v, %v", ok, err)
		}
		run = decided
	}
	if _, deleted, err := rig.pending.Finish(t.Context(), turnID, run.Ending.ID); err != nil || !deleted {
		t.Fatalf("Finish = %v, %v", deleted, err)
	}
}

// A SEAT THIS NODE NO LONGER HAS IS NOT RECOUNTED: its next holder counts it afresh.
// Let go, nothing of it stays armed; its lease lost first, the try that comes due asks
// the store nothing and arms no other.
//
// Mutation: keep the owed recount at a release, or make it without asking for the lease.
func TestAnOwedRecountGoesWithItsSeat(t *testing.T) {
	t.Parallel()
	t.Run("let go", func(t *testing.T) {
		t.Parallel()
		rig, _, store := owesARecount(t)
		asked := store.asked
		rig.coordinator.ReleaseSeat("swe")
		if fired := rig.fireRetries(); fired != 0 || store.asked != asked {
			t.Errorf("%d tries and %d listings for a seat that was let go, want none", fired, store.asked-asked)
		}
	})
	t.Run("its lease lost", func(t *testing.T) {
		t.Parallel()
		rig, _, store := owesARecount(t)
		asked := store.asked
		rig.coordinator.lease = func(string) (Fence, bool) { return Fence{}, false }
		if fired := rig.fireRetries(); fired != 1 || store.asked != asked {
			t.Errorf("%d tries and %d listings, want the one armed to ask nothing", fired, store.asked-asked)
		}
		if fired := rig.fireRetries(); fired != 0 {
			t.Errorf("%d more tries for a seat this node no longer has", fired)
		}
	})
}

// A STOP WAITS FOR NO OWED RECOUNT, and one that isn't answered after it owes none.
//
// Mutation: leave the owed recount armed as the coordinator stops, or arm one after.
func TestAStopDropsAnOwedRecount(t *testing.T) {
	t.Parallel()
	rig, _, _ := owesARecount(t)
	rig.coordinator.Stop()
	rig.coordinator.syncSeat(t.Context(), "swe")
	if fired := rig.fireRetries(); fired != 0 {
		t.Errorf("%d tries after the coordinator stopped, want none", fired)
	}
}

// A SEAT IS FREED ONCE ITS ENDED RUN IS GONE, whoever's delete took the record and
// whatever this node heard of it. Its own delete landed with the answer lost, and the
// recount after it was not answered either; or another node finished the ending that
// this one kept, which frees the seat as the retry finds the record gone.
//
// Mutation: owe no recount, and a seat that meets a second silence stays held; settle the
// ending of a run that is gone without one, and a seat whose run a peer ended does.
func TestASeatIsFreedOnceItsEndedRunIsGone(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		landed    bool     // this node's delete lands and its answer is lost
		refuse    []string // what the store refuses as the run ends
		elsewhere bool     // another node finishes the ending
		silent    bool     // the store is silent again as the kept ending is settled
	}{
		"its delete unanswered, and the recount": {landed: true, refuse: []string{"ListActiveForSeat"}},
		"the same, silent again":                 {landed: true, refuse: []string{"ListActiveForSeat"}, silent: true},
		"ended by another node":                  {refuse: []string{"Finish"}, elsewhere: true},
		"the same, the recount unanswered":       {refuse: []string{"Finish"}, elsewhere: true, silent: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newCoordRig(t)
			holds := rig.withHold()
			rig.launch("t1")
			rig.coordinator.syncSeat(t.Context(), "swe")
			inner := PendingStore(rig.pending)
			if tc.landed {
				inner = deleteLandsThenFails{rig.pending}
			}
			store := &refusingStore{inner: inner, refuse: tc.refuse}
			rig.coordinator.pending = store
			rig.runner.Finish(Result{Success: true})
			payload, ev := rig.completion("t1")
			if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
				t.Fatalf("OnCompleted: %v", err)
			}
			if tc.elsewhere {
				endedByAPeer(t, rig, "t1")
			}
			if !rig.gone("t1") || !holds.holding("swe") {
				t.Fatalf("the premise: the record gone %v and the inbox held %v, want both", rig.gone("t1"), holds.holding("swe"))
			}
			store.refuses()
			if tc.silent {
				store.refuses("ListActiveForSeat")
				if rig.fireRetries(); !holds.holding("swe") {
					t.Fatal("the premise: an unanswered recount opened the inbox")
				}
				store.refuses()
			}
			rig.fireRetries()
			if holds.holding("swe") {
				t.Error("the inbox is still held, and no run is left")
			}
			if fired := rig.fireRetries(); fired != 0 {
				t.Errorf("%d tries once the seat is free, want none", fired)
			}
		})
	}
}
