package sandbox

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/queue"
)

// sharesAlone fails the case unless turn's run has its slot of swe and its work's messages wait for
// it, and the inbox is held only where that slot is the seat's last.
func (r *coordRig) sharesAlone(when string, holds *holdSpy, turn string, held bool) {
	r.t.Helper()
	r.holdsSlots(1, when, holds, turn, held)
}

// holdsSlots is [coordRig.sharesAlone] of a run that holds so many slots.
func (r *coordRig) holdsSlots(slots int, when string, holds *holdSpy, turn string, held bool) {
	r.t.Helper()
	count := r.coordinator.SeatCount("swe")
	busy, err := r.coordinator.KeyBusy(r.t.Context(), "swe", RunKey(turn))
	if err != nil {
		r.t.Fatalf("KeyBusy: %v", err)
	}
	if count.Holding != slots || !busy || holds.holding("swe") != held {
		r.t.Errorf("%s the run holds %d slots, its work waits for it: %v, and the inbox is held: %v; want %d, "+
			"true and %v", when, count.Holding, busy, holds.holding("swe"), slots, held)
	}
}

// AN END THAT WAITS FOR ITS TURN'S SESSION TO BE SAVED HOLDS ITS RUN'S SHARE OF THE SEAT ALONE: its slot and
// what is about its work, where the seat's other messages go on beside it. So it is however the run ended,
// for an ending another frame meets meanwhile, and for the seat's next holder. Once the session is saved the
// end is recorded and the run gives back what it held. Where the log then refuses the end, the run gives back
// its slot and the end is asked again until the log takes it. What waited under the run's own key is handed
// back once as the wait begins, to be asked about again, and as the run goes; nothing of the wait stays in
// the node's memory.
//
// Mutations: owe the ending through the wait, as the frame that decided it hands it on, as the retry comes to
// it, as a second attempt meets it, as a takeover leaves it, or as the seat taken back finds it; leave the
// run out of a takeover's count; owe the seat an end the log refused, or ask for it on the terms of its first
// decision, which don't hold for the run without its slot; keep the turn marked as at a wait; or hand nothing back as the wait begins, or at every look.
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
				if !c.OnlySaves("t1") {
					t.Error("the run's end doesn't say that it waits for nothing but the session")
				}
				time.Sleep(2 * captureWaitTick)
				synctest.Wait()
				again := 0
				for _, key := range holds.readmitted() {
					if key == "swe/"+RunKey("t1") {
						again++
					}
				}
				if again != 1 {
					t.Errorf("what waited under the run's key was handed back %d times as the wait began, want once", again)
				}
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
					time.Sleep(2 * captureWaitTick) // the attempt at the wait looks again
					synctest.Wait()
					rig.sharesAlone("once the seat is taken back", holds, "t1", tc.limit == 1)
				}
				holds.readmitted()
				holds.setAside("swe", RunKey("t1"), 1)

				saved()
				<-tried
				rig.awaitKeeps()
				if tc.refused {
					rig.holdsSlots(0, "once the log refused the end", holds, "t1", false)
					rig.fireRetries()
					rig.holdsSlots(0, "once it refused it again", holds, "t1", false)
					c.sessions = writes
					rig.fireRetries()
					if !rig.gone("t1") {
						t.Error("the run stands once the log takes its end")
					}
					return
				}
				rig.fireRetries()
				if !slices.Contains(holds.readmitted(), "swe/"+RunKey("t1")) {
					t.Error("what waited for the run was not handed back as it went")
				}
				if len(c.endWaits) != 0 || c.OnlySaves("t1") {
					t.Errorf("the node still has %v at a wait, t1 at its session's: %v", c.endWaits, c.OnlySaves("t1"))
				}
				if !rig.gone("t1") || c.SeatCount("swe").Holding != 0 || holds.holding("swe") {
					t.Errorf("once the session is saved the run is gone: %v, the seat's count is %+v, the inbox held: %v; "+
						"want it gone and the seat free", rig.gone("t1"), c.SeatCount("swe"), holds.holding("swe"))
				}
			})
		})
	}
}

// endsOnceOpen is a log that answers no end until open is closed.
type endsOnceOpen struct {
	*sessionWrites
	open chan struct{}
}

func (w endsOnceOpen) End(ctx context.Context, e EndRecord) (LogAnswer, error) {
	select {
	case <-w.open:
		return w.sessionWrites.End(ctx, e)
	case <-ctx.Done():
		return LogUnsettled, errors.New("the log is silent")
	}
}

// readsThen is a store that runs then once, after the first read of a run that follows the decision of its
// end, and reads no run while silent.
type readsThen struct {
	PendingStore
	then    func()
	decided bool
	silent  atomic.Bool
}

func (s *readsThen) DecideEnding(ctx context.Context, turn string, d Decision) (PendingRun, bool, error) {
	s.decided = true
	return s.PendingStore.DecideEnding(ctx, turn, d)
}

func (s *readsThen) Get(ctx context.Context, turn string) (PendingRun, bool, error) {
	if s.silent.Load() {
		return PendingRun{}, false, errRefusedCall
	}
	run, found, err := s.PendingStore.Get(ctx, turn)
	if then := s.then; then != nil && s.decided && found && run.Ending != nil {
		s.then = nil
		then()
	}
	return run, found, err
}

// A SEAT'S NEXT HOLDER COUNTS AN ENDED RUN FOR AS LONG AS ITS RECORD STANDS, however it comes to the
// ending: counted nowhere, with an ending the seat doesn't owe, the run would leave its conversation's next
// message to a turn beside it. So it is where the holder ends the run itself beside a save, where the
// capture began after it listed the runs, where nobody had begun to finish the end, and where the seat comes
// back to this node beside an attempt at the log or not yet at its wait. Once the record goes, nothing is
// counted for it, whichever of the delete and the takeover's read came first.
//
// Mutations: count the run nowhere; leave out the recount after the takeovers; look only as the wait begins
// whether the run is counted; or owe the end of a run the takeover has yet to count.
func TestASeatsNextHolderCountsAnEndedRunWhileItsRecordStands(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"ended by the holder beside a save", "its capture begun after the listing",
		"a stop nobody had begun to finish", "taken back before the wait", "taken back beside a slow log",
		"its record gone before the takeover reads it", "its record gone after the takeover read it",
		"its record gone and no longer read"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, writes, keep := keepingRig(t)
				rig.withCap(2)
				holds, c := rig.withHold(), rig.coordinator
				run := rig.launchKept(t, "t1")
				c.syncSeat(t.Context(), "swe")
				tried := make(chan struct{})
				retry := func() {
					go func() { defer close(tried); rig.fireRetries() }()
					synctest.Wait()
				}
				recovers := func() {
					t.Helper()
					c.ReleaseSeat("swe")
					holds.detach("swe")
					if err := rig.recoverSeat(t.Context(), "node-b:1", rigLease.Epoch+1); err != nil {
						t.Fatalf("RecoverSeat: %v", err)
					}
				}
				stops := func() {
					t.Helper()
					keep.gate = make(chan struct{})
					rig.runner.Finish(Result{Text: "done"})
					if err := c.StopSeat(t.Context(), "swe", RunStop{By: "founder"}); err != nil {
						t.Fatalf("StopSeat: %v", err)
					}
				}
				counted := func() {
					t.Helper()
					busy, err := c.KeyBusy(t.Context(), "swe", RunKey("t1"))
					if count := c.SeatCount("swe"); err != nil || !busy || count.Holding != 1 || rig.gone("t1") {
						t.Errorf("after the takeover the seat counts %+v, the run's work waits for it: %v (%v), its "+
							"record is gone: %v; want it counted beside its record", count, busy, err, rig.gone("t1"))
					}
				}

				// open says that the takeover held no mail for an end that waits for its session already.
				open := func() {
					t.Helper()
					if holds.holding("swe") {
						t.Error("the takeover left the seat's inbox held for an end that only waits")
					}
				}

				saved := func() { close(keep.gate) }
				switch name {
				case "ended by the holder beside a save":
					save, _ := overtakenSave(t, rig, "t1", "", 0, CaptureRefused)
					saved = func() { stampOut(t, rig, "t1", save, CaptureLanded) }
					if _, won, err := rig.pending.ClaimForResume(t.Context(), "t1", CompletionTail(run.LaunchID),
						rigLease); err != nil || !won {
						t.Fatalf("ClaimForResume = %v, %v", won, err)
					}
					recovers()
					counted()
					open()
					retry()
				case "its capture begun after the listing":
					owingEnd(t, rig, "t1")
					if _, ok, err := rig.pending.DecideEnding(t.Context(), "t1", Decision{Reason: "done",
						License: License{WhileIn: Active, Launch: EveryLaunch}}); err != nil || !ok {
						t.Fatalf("DecideEnding = %v, %v", ok, err)
					}
					store := &listsThen{PendingStore: c.pending}
					c.pending = store
					store.arm(func() {
						listed := rig.get("t1")
						begun := SessionCapture{LaunchSeq: listed.LaunchSeq, CaptureSeq: nextCaptureSeq(listed),
							Launch: listed.LaunchID, State: CaptureBegun, Final: true, Through: new(0), At: rig.now,
							Harness: "claude-code", HarnessVersion: "2.1.310", SessionID: "s-1",
							ArchiveFormat: FakeArchiveFormat}
						if took, err := rig.pending.StampCapture(t.Context(), "t1", begun); err != nil || !took {
							t.Fatalf("StampCapture = %v, %v", took, err)
						}
						saved = func() { stampOut(t, rig, "t1", begun, CaptureLanded) }
					})
					recovers()
					counted()
					open()
					retry()
				case "a stop nobody had begun to finish":
					stops()
					recovers()
					counted()
					retry()
				case "taken back before the wait":
					closing := make(chan struct{})
					c.closeStopped = func(_ context.Context, run PendingRun, _ RunCalls) (executorkeep.Ending, error) {
						<-closing
						return executorkeep.Ending{Outcome: executorkeep.OutcomeStopped, StoppedBy: run.Stop.By}, nil
					}
					stops()
					retry()
					c.ReleaseSeat("swe")
					holds.detach("swe")
					close(closing)
					synctest.Wait()
					recovers()
					counted()
					rig.fireRetries()
				default: // an attempt past its wait, at a log that doesn't answer
					c.recordBudget = sessionRecordBudget
					answers := make(chan struct{})
					c.sessions = endsOnceOpen{writes, answers}
					stops()
					retry()
					close(keep.gate)
					rig.awaitKeeps()
					time.Sleep(2 * captureWaitTick)
					synctest.Wait()
					goes := func() { close(answers); <-tried }
					saved = func() {}
					switch name {
					case "its record gone before the takeover reads it":
						store := &listsThen{PendingStore: c.pending}
						c.pending = store
						store.arm(goes)
						recovers()
					case "its record gone and no longer read":
						reads := &readsThen{PendingStore: c.pending}
						store := &listsThen{PendingStore: reads}
						c.pending = store
						store.arm(func() { goes(); reads.silent.Store(true) })
						recovers()
						reads.silent.Store(false)
					case "its record gone after the takeover read it":
						c.pending = &readsThen{PendingStore: c.pending, then: goes}
						recovers()
					default:
						recovers()
						counted()
						goes()
					}
				}
				if count := c.SeatCount("swe"); rig.gone("t1") && name != "taken back beside a slow log" &&
					count != (SeatCount{Cap: 2}) {
					t.Errorf("with its record gone the takeover left the seat counting %+v, want nothing", count)
				}
				if !rig.gone("t1") {
					time.Sleep(2 * captureWaitTick)
					synctest.Wait()
					if now := rig.get("t1"); !captureInFlight(now, rig.now) {
						t.Fatalf("premise: the run's capture is %+v, want one still being saved", now.Capture)
					}
					rig.sharesAlone("while the session is being saved", holds, "t1", false)
					saved()
					<-tried
				}
				rig.awaitKeeps()
				rig.fireRetries()
				if !rig.gone("t1") || c.SeatCount("swe") != (SeatCount{Cap: 2}) || holds.holding("swe") {
					t.Errorf("at the end the record is gone: %v, the seat counts %+v, its inbox is held: %v; want it "+
						"gone and nothing left of it", rig.gone("t1"), c.SeatCount("swe"), holds.holding("swe"))
				}
			})
		})
	}
}

// slowDecide is a store that does before, once where it is set, and then decides an end.
type slowDecide struct {
	PendingStore
	before func()
}

func (s *slowDecide) DecideEnding(ctx context.Context, turn string, d Decision) (PendingRun, bool, error) {
	if before := s.before; before != nil {
		s.before = nil
		before()
	}
	return s.PendingStore.DecideEnding(ctx, turn, d)
}

// THE ENDING OF A RUN PARKED ON A PERSON IS OWED THROUGH ITS WAIT, a takeover's too: such a run holds no
// slot and no conversation, so the seat's whole inbox waits, or the conversation's next message would start
// a turn beside an end still to be recorded. It is so whoever decided the end, and where the seat comes back
// to the attempt at the wait, a look of which falls inside the takeover.
//
// Mutation: take the write a takeover has out for every run for one that holds the run's conversation.
func TestAParkedRunsEndingIsOwedThroughItsWait(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"decided by the last holder", "decided by the next one", "taken back at the wait"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, _, _ := keepingRig(t)
				rig.withCap(2)
				holds, c := rig.withHold(), rig.coordinator
				store := &slowDecide{PendingStore: c.pending}
				c.pending = store
				rig.launchWith("t1", func(run *PendingRun) { run.ConversationKey = "conv-1" })
				save, _ := overtakenSave(t, rig, "t1", "", 0, CaptureRefused)
				if err := rig.pending.SetStatus(t.Context(), "t1", StatusAwaiting, rigLease); err != nil {
					t.Fatalf("SetStatus: %v", err)
				}
				tried := make(chan struct{})
				retry := func() {
					go func() { defer close(tried); rig.fireRetries() }()
					synctest.Wait()
				}
				owed := func(when string) {
					t.Helper()
					busy, err := c.ConversationBusy(t.Context(), "swe", "conv-1")
					if now := rig.get("t1"); err != nil || now.Ending == nil || busy || !holds.holding("swe") {
						t.Errorf("%s the run has ending %+v, its conversation is busy: %v (%v), the inbox held: %v; want "+
							"the inbox held for an end that holds nothing by itself", when, now.Ending, busy, err, holds.holding("swe"))
					}
				}
				switch name {
				case "decided by the next one":
					c.unresumable = func(context.Context, PendingRun) (*Unresumable, error) {
						return &Unresumable{Reason: "gone", Detail: "no build resumes it"}, nil
					}
				case "taken back at the wait":
					owingEnd(t, rig, "t1")
					c.syncSeat(t.Context(), "swe")
					run := rig.get("t1")
					if _, err := c.endRecord(t.Context(), run, ending{fence: fenceOf(run), whileIn: Active,
						launch: EveryLaunch}); err != nil {
						t.Fatalf("endRecord: %v", err)
					}
					retry()
					owed("at its wait")
					store.before = func() { time.Sleep(2 * captureWaitTick) } // two looks of the wait inside the takeover
				default:
					owingEnd(t, rig, "t1")
					if _, ok, err := rig.pending.DecideEnding(t.Context(), "t1", Decision{Reason: "done",
						License: License{WhileIn: Active, Launch: EveryLaunch}}); err != nil || !ok {
						t.Fatalf("DecideEnding = %v, %v", ok, err)
					}
				}
				c.ReleaseSeat("swe")
				holds.detach("swe")
				if err := rig.recoverSeat(t.Context(), "node-b:1", rigLease.Epoch+1); err != nil {
					t.Fatalf("RecoverSeat: %v", err)
				}
				owed("after the takeover")
				if name == "taken back at the wait" {
					rig.fireRetries()
				} else {
					retry()
				}
				time.Sleep(2 * captureWaitTick)
				synctest.Wait()
				owed("while the session is being saved")
				stampOut(t, rig, "t1", save, CaptureLanded)
				<-tried
				rig.awaitKeeps()
				rig.fireRetries()
				if !rig.gone("t1") || holds.holding("swe") {
					t.Errorf("once saved the record is gone: %v, and the inbox held: %v; want it gone and the inbox open",
						rig.gone("t1"), holds.holding("swe"))
				}
			})
		})
	}
}

// opensSpy is a [holdSpy] that says in which order the inbox is opened and keys are handed back.
type opensSpy struct {
	*holdSpy
	did []string
}

func (h *opensSpy) Release(ctx context.Context, handle string, at queue.Attachment) error {
	h.did = append(h.did, "opened")
	return h.holdSpy.Release(ctx, handle, at)
}

func (h *opensSpy) Readmit(ctx context.Context, handle, key, turn string, except ...uuid.UUID) (int, error) {
	h.did = append(h.did, key)
	return h.holdSpy.Readmit(ctx, handle, key, turn, except...)
}

// WHAT WAITED FOR A RUN IS HANDED BACK BEFORE ITS SEAT'S INBOX OPENS as its end comes to the wait for its
// session, so a later message held back with the inbox doesn't go first.
//
// Mutation: open the inbox first.
func TestWhatWaitedForARunIsHandedBackBeforeTheInboxOpens(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, _, keep := keepingRig(t)
		rig.withCap(2)
		c, holds := rig.coordinator, &opensSpy{holdSpy: &holdSpy{}}
		c.hold = holds
		rig.launchKept(t, "t1")
		c.syncSeat(t.Context(), "swe")
		holds.setAside("swe", RunKey("t1"), 1)
		keep.gate = make(chan struct{})
		rig.runner.Finish(Result{Text: "done"})
		if err := c.StopSeat(t.Context(), "swe", RunStop{By: "founder"}); err != nil {
			t.Fatalf("StopSeat: %v", err)
		}
		if !holds.holding("swe") {
			t.Fatal("premise: the inbox is open before the end comes to its wait")
		}
		holds.did = nil
		tried := make(chan struct{})
		go func() { defer close(tried); rig.fireRetries() }()
		synctest.Wait()
		back, opened := slices.Index(holds.did, RunKey("t1")), slices.Index(holds.did, "opened")
		if back < 0 || opened < back || holds.holding("swe") {
			t.Errorf("as the wait began the seat did %v and its inbox is held: %v; want what waited handed back, "+
				"then the inbox open", holds.did, holds.holding("swe"))
		}
		close(keep.gate)
		<-tried
		rig.awaitKeeps()
	})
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
// Mutations: hand the ending on, or come to its wait, as for a counted run, or so for the unmarked messages;
// or look only as the wait begins whether the run is counted.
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
					if c.holdsItsOwn(rig.get("t1")) || !holds.holding("swe") {
						t.Errorf("%s the run is counted: %v, and the inbox held: %v; want it held for a run that holds "+
							"nothing by itself", when, c.holdsItsOwn(rig.get("t1")), holds.holding("swe"))
					}
				}
				_, _ = c.endRecord(t.Context(), run, ending{fence: fenceOf(run), whileIn: Active, launch: EveryLaunch})
				owed("as the frame hands the ending on")
				tried := make(chan struct{})
				go func() { defer close(tried); rig.fireRetries() }()
				synctest.Wait()
				if !unmarked {
					owed("as its retry comes to the wait")
					c.syncSeat(t.Context(), "swe")
					time.Sleep(2 * captureWaitTick)
					synctest.Wait()
					rig.sharesAlone("once the run is counted beside the wait", holds, "t1", false)
					release()
					<-tried
					return
				}
				// ITS RETRY HAD THE SEAT COUNTED AGAIN, so the next try finds a run that holds its own share.
				if !c.holdsItsOwn(rig.get("t1")) || !holds.holding("swe") {
					t.Errorf("after the first retry the run is counted: %v, and the inbox held: %v; want both",
						c.holdsItsOwn(rig.get("t1")), holds.holding("swe"))
				}
				rig.fireRetries()
				rig.sharesAlone("once the run is counted", holds, "t1", false)
			})
		})
	}
}
