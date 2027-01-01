package sandbox

import (
	"context"
	"slices"
	"testing"
	"testing/synctest"
)

// sharesAlone fails the case unless turn's run has its slot of swe and its work's messages wait for
// it, and the inbox is held only where that slot is the seat's last.
func (r *coordRig) sharesAlone(when string, holds *holdSpy, turn string, held bool) {
	r.t.Helper()
	count := r.coordinator.SeatCount("swe")
	busy, err := r.coordinator.KeyBusy(r.t.Context(), "swe", RunKey(turn))
	if err != nil {
		r.t.Fatalf("KeyBusy: %v", err)
	}
	if count.Holding != 1 || !busy || holds.holding("swe") != held {
		r.t.Errorf("%s the run holds %d slots, its work waits for it: %v, and the inbox is held: %v; want one, "+
			"true and %v", when, count.Holding, busy, holds.holding("swe"), held)
	}
}

// AN END THAT WAITS FOR ITS TURN'S SESSION TO BE SAVED HOLDS ITS RUN'S SHARE OF THE SEAT ALONE: its slot and
// what is about its work, where the seat's other messages go on beside it. So it is however the run ended,
// for an ending another frame meets meanwhile, and for the seat's next holder. Once the session is saved the
// end is recorded and the run gives back what it held. Where the log then refuses the end, the seat owes the
// ending again and the whole inbox waits. What waited for the run is handed back as it goes, and nothing of
// the wait stays in the node's memory.
//
// Mutations: owe the ending through the wait, as the frame that decided it hands it on, as the retry comes to
// it, as a second attempt meets it, as a takeover leaves it, or as the seat taken back finds it; leave the
// run out of a takeover's count; owe nothing for a step that fails after the wait; or keep the turn marked
// as at a wait.
func TestAnEndThatWaitsForItsSessionHoldsItsRunsShareAlone(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		ends    string
		limit   int
		again   bool // another frame comes to the same ending meanwhile
		back    bool // this node lets the seat go meanwhile, and takes it back
		refused bool // the log takes no end
	}{
		"a stopped run":                       {ends: "stopped", limit: 2},
		"a run whose turn came back":          {ends: "came back", limit: 2},
		"a run the seat's next holder ends":   {ends: "taken over", limit: 2},
		"an ending two frames come to":        {ends: "stopped", limit: 2, again: true},
		"a seat taken back beside the wait":   {ends: "stopped", limit: 2, back: true},
		"the seat's last slot, taken back":    {ends: "stopped", limit: 1, back: true},
		"the seat's last slot":                {ends: "stopped", limit: 1},
		"the seat's last slot, taken over":    {ends: "taken over", limit: 1},
		"a log that refuses the end":          {ends: "stopped", limit: 2, refused: true},
		"a log that refuses it, taken over":   {ends: "taken over", limit: 2, refused: true},
		"a log that refuses it, it came back": {ends: "came back", limit: 2, refused: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, writes, keep := keepingRig(t)
				rig.withCap(tc.limit)
				holds, c := rig.withHold(), rig.coordinator
				if tc.refused {
					c.sessions = endsRefused{writes}
				}
				run := rig.launchKept(t, "t1")
				c.syncSeat(t.Context(), "swe") // which counts the run
				saved := func() {}
				switch tc.ends {
				case "stopped":
					keep.gate = make(chan struct{})
					saved = func() { close(keep.gate) }
					rig.runner.Finish(Result{Text: "done"})
					if err := c.StopSeat(t.Context(), "swe", RunStop{By: "founder"}); err != nil {
						t.Fatalf("StopSeat: %v", err)
					}
				case "came back":
					keep.gate = make(chan struct{})
					saved = func() { close(keep.gate) }
					owesItsEnd(t, rig, nil)
					session := rig.runner.Session
					rig.runner.Finish(Result{Success: true, SessionID: "s-1", Captured: &session.Archive})
					payload, ev := rig.completion("t1")
					if err := c.OnCompleted(t.Context(), payload, ev); err != nil {
						t.Fatalf("OnCompleted: %v", err)
					}
					rig.sharesAlone("as the turn's frame hands the ending on", holds, "t1", tc.limit == 1)
				case "taken over":
					save, final := overtakenSave(t, rig, "t1", "", 0, CaptureBegun)
					saved = func() {
						stampOut(t, rig, "t1", save, CaptureRefused)
						stampOut(t, rig, "t1", final, CaptureLanded)
					}
					owingEnd(t, rig, "t1")
					if _, ok, err := rig.pending.DecideEnding(t.Context(), "t1", Decision{Reason: "done",
						License: License{WhileIn: Active, Launch: EveryLaunch}}); err != nil || !ok {
						t.Fatalf("DecideEnding = %v, %v", ok, err)
					}
					if err := rig.recoverSeat(t.Context(), "node-b:1", rigLease.Epoch+1); err != nil {
						t.Fatalf("RecoverSeat: %v", err)
					}
				}
				tried := make(chan struct{})
				go func() { defer close(tried); rig.fireRetries() }()
				synctest.Wait()
				if now := rig.get("t1"); now.Ending == nil || !captureInFlight(now, rig.now) {
					t.Fatalf("premise: the run has ending %+v and capture %+v, want an end that waits for one",
						now.Ending, now.Capture)
				}
				rig.sharesAlone("while the session is being saved", holds, "t1", tc.limit == 1)
				if tc.again {
					if _, err := c.endRecord(t.Context(), rig.get("t1"), ending{fence: fenceOf(run),
						whileIn: Active, launch: EveryLaunch}); err != nil {
						t.Fatalf("endRecord: %v", err)
					}
					rig.sharesAlone("once another frame came to the ending", holds, "t1", false)
				}
				if tc.back {
					c.ReleaseSeat("swe")
					holds.detach("swe")
					if err := rig.recoverSeat(t.Context(), "node-a:2", rigLease.Epoch+1); err != nil {
						t.Fatalf("RecoverSeat: %v", err)
					}
					rig.fireRetries()
					rig.sharesAlone("once the seat is taken back", holds, "t1", tc.limit == 1)
				}
				holds.readmitted()
				holds.setAside("swe", RunKey("t1"), 1)

				saved()
				<-tried
				rig.awaitKeeps()
				if tc.refused {
					rig.sharesAlone("once the log refused the end", holds, "t1", true)
					return
				}
				rig.fireRetries()
				if !slices.Contains(holds.readmitted(), "swe/"+RunKey("t1")) {
					t.Error("what waited for the run was not handed back as it went")
				}
				if len(c.endWaits) != 0 {
					t.Errorf("the node still has %v at a wait", c.endWaits)
				}
				if !rig.gone("t1") || c.SeatCount("swe").Holding != 0 || holds.holding("swe") {
					t.Errorf("once the session is saved the run is gone: %v, the seat's count is %+v, the inbox held: %v; "+
						"want it gone and the seat free", rig.gone("t1"), c.SeatCount("swe"), holds.holding("swe"))
				}
			})
		})
	}
}

// A RUN WHOSE MESSAGES THE LEDGER WON'T MARK AS WORKED HOLDS ITS SHARE ALONE too, everything else of its
// ending done, and goes once the ledger answers. It is a failure all the same: said after ten minutes, and
// said to hold the inbox only where it has the last slot.
//
// Mutations: owe the ending while the ledger is silent; forget to try it again; or take the silence for a wait.
func TestARunWithUnmarkedMessagesHoldsItsShareAlone(t *testing.T) {
	t.Parallel()
	for name, limit := range map[string]int{"a slot to spare": 2, "the seat's last slot": 1} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, _, _ := keepingRig(t)
				rig.withCap(limit)
				rig.launchedBy("t1", "")
				holds, c := rig.withHold(), rig.coordinator
				c.syncSeat(t.Context(), "swe")
				c.parks = map[string]*owedPark{"t1": {Park: Park{Turn: "t1", Handle: "swe"}, end: ParkLanded}}
				silent := true
				c.wakesWorked = func(context.Context, PendingRun) error {
					if silent {
						return errRefusedCall
					}
					return nil
				}
				if err := c.StopSeat(t.Context(), "swe", RunStop{By: "founder"}); err != nil {
					t.Fatalf("StopSeat: %v", err)
				}
				for range 3 {
					if rig.fireRetries() == 0 {
						t.Fatal("nothing tries the ending again")
					}
					rig.sharesAlone("beside a silent ledger", holds, "t1", limit == 1)
				}
				rig.saysStuck("at first")
				rig.now = rig.now.Add(EndingStuckAfter)
				rig.fireRetries()
				if got := rig.saysStuck("after ten minutes", "t1")[0]; got.HoldsInbox != (limit == 1) {
					t.Errorf("the inbox is said to wait for the run: %v, want %v", got.HoldsInbox, limit == 1)
				}

				silent = false
				rig.fireRetries()
				if !rig.gone("t1") || c.SeatCount("swe").Holding != 0 || holds.holding("swe") {
					t.Errorf("once the ledger answers the run is gone: %v, the inbox held: %v; want it gone and the seat free",
						rig.gone("t1"), holds.holding("swe"))
				}
			})
		})
	}
}

// AN ENDING OF A RUN THIS NODE COUNTS NOWHERE IS OWED THROUGH THE SAME WAITS: nothing else would keep the
// run's own work from a turn beside an end still to be recorded. Once a recount finds it, it holds its own
// share as any.
//
// Mutations: hand the ending on, or come to its wait, as for a counted run; or so for the unmarked messages.
func TestAnEndingOfAnUncountedRunIsOwedThroughItsWaits(t *testing.T) {
	t.Parallel()
	for name, unmarked := range map[string]bool{"its session being saved": false, "its messages unmarked": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, _, _ := keepingRig(t)
				if unmarked { // A COMPANY THAT KEEPS NO SESSION, whose frame comes as far as the marks itself.
					rig = newCoordRig(t)
				}
				rig.withCap(2)
				holds, c := rig.withHold(), rig.coordinator
				run := rig.launchedBy("t1", "")
				release := func() {}
				if unmarked {
					c.parks = map[string]*owedPark{"t1": {Park: Park{Turn: "t1", Handle: "swe"}, end: ParkLanded}}
					c.wakesWorked = func(context.Context, PendingRun) error { return errRefusedCall }
				} else {
					save, final := overtakenSave(t, rig, "t1", "", 0, CaptureBegun)
					release = func() {
						stampOut(t, rig, "t1", save, CaptureRefused)
						stampOut(t, rig, "t1", final, CaptureLanded)
					}
					owingEnd(t, rig, "t1")
				}
				owed := func(when string) {
					t.Helper()
					if c.holdsItsOwn("t1") || !holds.holding("swe") {
						t.Errorf("%s the run is counted: %v, and the inbox held: %v; want it held for a run that holds "+
							"nothing by itself", when, c.holdsItsOwn("t1"), holds.holding("swe"))
					}
				}
				_, _ = c.endRecord(t.Context(), run, ending{fence: fenceOf(run), whileIn: Active, launch: EveryLaunch})
				owed("as the frame hands the ending on")
				tried := make(chan struct{})
				go func() { defer close(tried); rig.fireRetries() }()
				synctest.Wait()
				if !unmarked {
					owed("as its retry comes to the wait")
					release()
					<-tried
					return
				}
				// ITS RETRY HAD THE SEAT COUNTED AGAIN, so the next try finds a run that holds its own share.
				if !c.holdsItsOwn("t1") || !holds.holding("swe") {
					t.Errorf("after the first retry the run is counted: %v, and the inbox held: %v; want both",
						c.holdsItsOwn("t1"), holds.holding("swe"))
				}
				rig.fireRetries()
				rig.sharesAlone("once the run is counted", holds, "t1", false)
			})
		})
	}
}
