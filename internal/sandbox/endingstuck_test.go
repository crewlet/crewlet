package sandbox

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executorkeep"
)

// refusedEnding is a rig with one run, t1, which its seat's stop ended while the store takes no
// delete of its row: the ending is kept, its first try failed. It answers the store, to heal.
func refusedEnding(t *testing.T) (*coordRig, *refusingStore) {
	t.Helper()
	rig := newCoordRig(t)
	rig.launchedBy("t1", "")
	store := &refusingStore{inner: rig.pending, refuse: []string{"Finish"}}
	rig.coordinator.pending = store
	_ = rig.coordinator.StopSeat(t.Context(), "swe", RunStop{By: "founder"})
	rig.fireRetries() // THE FIRST TRY, which a stop hands to the ending's own retry.
	if run := rig.get("t1"); run.Ending == nil {
		t.Fatalf("premise: the stop decided no ending on %+v", run)
	}
	return rig, store
}

// refusedForGood is what a store refuses an ending that call stops for good, nothing for none. THE
// RUNS' CLOCK ALONE STOPS NONE: past its wait the box is let go, unless the row takes no word of that.
func refusedForGood(call string) []string {
	switch call {
	case "":
		return nil
	case "RunsNow":
		return []string{call, "MarkBoxDone"}
	}
	return []string{call}
}

// saysStuck fails the case unless the node says exactly the runs of turns can't be closed.
func (r *coordRig) saysStuck(when string, turns ...string) []EndingStuck {
	r.t.Helper()
	got := r.coordinator.EndingsStuck()
	var named []string
	for _, e := range got {
		named = append(named, e.TurnID)
	}
	if fmt.Sprint(named) != fmt.Sprint(turns) {
		r.t.Fatalf("%s the node says %+v can't be closed, want %v", when, got, turns)
	}
	return got
}

// AN ENDING THAT FAILED FOR TEN MINUTES WITHOUT A BREAK IS SAID, and not a second sooner: the run,
// its seat, since when and why its last try failed. It is said for as long as it fails, and no
// more once the run is closed.
//
// Mutations: count from the last failure; say it at the first; keep saying it once it is closed.
func TestAnEndingThatFailsForTenMinutesIsSaid(t *testing.T) {
	t.Parallel()
	rig, store := refusedEnding(t)
	holds := rig.withHold()
	rig.coordinator.reconcileHold(t.Context(), "swe")
	first := rig.now
	rig.saysStuck("after one failed try")
	rig.now = first.Add(EndingStuckAfter - time.Second)
	rig.fireRetries()
	rig.saysStuck("a second short of ten minutes")
	rig.now = first.Add(EndingStuckAfter)
	got := rig.saysStuck("ten minutes on", "t1")[0]
	if got.Seat != "swe" || !got.Since.Equal(first) || !strings.Contains(got.Error, errRefusedCall.Error()) {
		t.Errorf("the node says %+v, want swe's since %s with the store's words", got, first)
	}
	if !holds.holding("swe") {
		t.Error("premise: the seat's inbox isn't held for the run that can't be closed")
	}
	store.refuse = nil
	rig.fireRetries()
	rig.finished("t1")
	rig.saysStuck("once the run is closed")
}

// THE SEAT'S NEXT HOLDER STARTS A COUNT OF ITS OWN: a node says nothing of a seat it holds no more.
//
// Mutation: leave the lease out, and the node still says it.
func TestAnEndingOfASeatHeldNoMoreIsNotSaid(t *testing.T) {
	t.Parallel()
	rig, _ := refusedEnding(t)
	rig.now = rig.now.Add(EndingStuckAfter)
	rig.saysStuck("while it holds the seat", "t1")
	rig.coordinator.lease = func(string) (Fence, bool) { return Fence{}, false }
	rig.saysStuck("the seat gone")
}

// WHAT ONLY WAITS IS NO FAILED TRY, whatever failed before it: a wait ends the count, and the next
// failure starts a new one. An attempt that found another at work says nothing either way.
//
// Mutations: count any of the waits as a failure; let one leave the count before it standing; end the
// count at an attempt that left the ending to another.
func TestAnEndingThatOnlyWaitsIsNotStuck(t *testing.T) {
	t.Parallel()
	refused := errors.New("the store refused")
	for name, tc := range map[string]struct {
		cause error
		stuck bool
	}{
		"its turn's own frame": {cause: fmt.Errorf("ending: %w", errAwaitsFrame)},
		"its box's silent host": {cause: fmt.Errorf("reading: %w",
			hostGraceWait{fmt.Errorf("%w: node-a", ErrBoxHostSilent)})},
		"its harness's passes":       {cause: errPassesRunning},
		"its box's keep, a read on":  {cause: fmt.Errorf("ending: %w", errKeepWaits)},
		"its box's keep, unlooked":   {cause: fmt.Errorf("ending: %w", errKeepUnlooked)},
		"its box's keep on its host": {cause: fmt.Errorf("%w: node a is at it", errHostKeeps)},
		"finished":                   {},
		"another attempt":            {cause: errEndingBusy, stuck: true},
		"another's collection":       {cause: fmt.Errorf("ending: %w", errPassesBusy), stuck: true},
		"its own retry's to make":    {cause: errAskAway, stuck: true},
		"a failure of a step":        {cause: refused, stuck: true},
		"its box's keep, undecided":  {cause: fmt.Errorf("ending: %w", errHeadUnread), stuck: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig, _ := refusedEnding(t)
			rig.now = rig.now.Add(EndingStuckAfter)
			rig.coordinator.endingTried("t1", tc.cause)
			if !tc.stuck {
				rig.saysStuck("while it waits")
				rig.coordinator.endingTried("t1", refused)
				rig.saysStuck("at the first failure after the wait")
				rig.now = rig.now.Add(EndingStuckAfter)
			}
			rig.saysStuck("ten minutes of failures on", "t1")
		})
	}
}

// A SILENT HOST'S ERROR STILL READS AS ITSELF behind the wait's mark, since the reads above judge it.
func TestAHostsWaitReadsAsItsCause(t *testing.T) {
	t.Parallel()
	err := fmt.Errorf("reading: %w", hostGraceWait{fmt.Errorf("%w: node-a", ErrBoxHostSilent)})
	if !errors.Is(err, ErrBoxHostSilent) || !strings.Contains(err.Error(), "node-a") {
		t.Errorf("the marked wait reads %q, want the silent host it holds", err)
	}
}

// A STOP WHOSE BOX'S HOST IS SILENT ISN'T SAID, all the host grace long: the wait ends by itself.
//
// Mutation: leave the wait's mark off the stop's read, and it is said after ten minutes.
func TestAStopThatWaitsForASilentHostIsNotStuck(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	asks := &boxAsks{err: fmt.Errorf("%w: node-a", ErrBoxHostSilent)}
	rig.onNode(t, "node-b", asks, nil)
	rig.launchedBy("t1", "node-a")
	_ = rig.coordinator.StopSeat(t.Context(), "swe", RunStop{By: "founder"})
	rig.fireRetries()
	rig.now = rig.now.Add(EndingStuckAfter)
	rig.fireRetries()
	if len(asks.reads()) < 2 || rig.get("t1").Ending == nil {
		t.Fatalf("premise: the silent host was asked %d times and the run is %+v", len(asks.reads()), rig.get("t1"))
	}
	rig.saysStuck("while its box's host is silent")
}

// A RUN WHOSE RECORD CAN'T BE READ is counted from the try that first owed it its ending.
//
// Mutation: count only from the series' next try.
func TestAnEndingOwedToAnUnreadRecordIsCounted(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.launchedBy("t1", "")
	first := rig.now
	rig.coordinator.pending = &refusingStore{inner: rig.pending, refuse: []string{"Get"}}
	if ours, err := rig.coordinator.FailRun(t.Context(), "swe", "t1", "", Fence{}, time.Time{},
		types.ExecutorFailureSuspensionUnrecorded, "not written"); err != nil || !ours {
		t.Fatalf("FailRun = %v, %v; want the ending owed", ours, err)
	}
	rig.now = first.Add(EndingStuckAfter)
	rig.fireRetries()
	// AND THE RETRY'S OWN FAILED READ is said, which names the step.
	if got := rig.saysStuck("ten minutes on", "t1")[0]; !got.Since.Equal(first) ||
		!strings.Contains(got.Error, "to finish its ending") {
		t.Errorf("the node says %+v, want it counted since the first try's %s and the last read named", got, first)
	}
}

// AN ENDING THAT WASN'T THE RUN'S AFTER ALL LEAVES NO COUNT: its claim was handed back, so the run
// goes on with its answer, whose failing resume still holds the seat's inbox and is no ending.
//
// Mutation: leave the count standing where the ending's retry came back with no error.
func TestAnEndingThatIsDeclinedLeavesNoCount(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	holds := rig.withHold()
	parkOnAQuestion(t, rig)
	rig.resumer.failWith(errors.New("the model provider did not answer"))
	if got, err := rig.coordinator.TryResumeFromAnswer(t.Context(), "swe", chatReply(answerOnTheDM, "use main",
		replyAt("use main", rig.get("t1").AskedAt.Add(time.Minute)))); err != nil || got != AnswerConsumed {
		t.Fatalf("premise: the answer = %q, %v", got, err)
	}
	store := &refusingStore{inner: rig.pending, refuse: []string{"DecideEnding"}}
	rig.coordinator.pending = store
	if _, err := rig.coordinator.endRecord(t.Context(), rig.get("t1"), ending{fence: rigLease,
		whileIn: []string{StatusResumed}, launch: EveryLaunch}); !errors.Is(err, errEndingOwed) {
		t.Fatalf("premise: the ending = %v, want it kept", err)
	}
	rig.now = rig.now.Add(EndingStuckAfter)
	rig.saysStuck("while its decision can't be made", "t1")
	store.refuse = nil
	rig.fireRetries()
	if run := rig.get("t1"); run.Status != StatusAnswered || run.Ending != nil || !holds.holding("swe") {
		t.Fatalf("premise: the run is %s with ending %+v, want it answered and its resume owed", run.Status, run.Ending)
	}
	rig.saysStuck("once the run goes on")
}

// A RUN THAT CAN'T BE CLOSED IS SAID WHATEVER IT HOLDS UP, and with it whether the inbox would be free
// without it: where the seat owes it, or it takes the last slot. A store that leaves the keep undecided,
// or the row unread, has the seat owe nothing, so with a slot to spare its messages are read all the
// while. A cap the seat's other runs fill holds it anyway.
//
// Mutations: say the run only where it holds the inbox; say that the messages wait for it whatever holds
// the inbox, or whether or not anything does; or where the seat owes it alone, or at its cap whatever
// fills that.
func TestAStuckRunSaysWhetherTheInboxWaitsForIt(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		limit  int  // the seat's cap
		beside int  // its other runs, at work
		taken  bool // the seat was just taken over, the row unread from the start
		lost   bool // the run is a lost one, whose box nobody keeps
		held   bool // the inbox is held
		waits  bool // and would be free without the run
	}{
		"a slot to spare":                     {limit: 2},
		"its last slot":                       {limit: 1, held: true, waits: true},
		"its last slot, another run at work":  {limit: 2, beside: 1, held: true, waits: true},
		"a cap its other runs fill":           {limit: 1, beside: 1, held: true},
		"just taken over, a slot to spare":    {limit: 2, taken: true},
		"just taken over, its last slot":      {limit: 1, taken: true, held: true, waits: true},
		"just taken over, and the run a loss": {limit: 2, taken: true, lost: true, held: true, waits: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, run := settledEnding(t)
				calls := []string{"Get", "RunsNow"}
				if tc.lost {
					rig, _, _ = keepingRig(t)
					rig.launchedBy("t1", "")
					var err error
					if run, _, err = rig.pending.DecideEnding(t.Context(), "t1", Decision{Reason: "engine_restarted",
						License: License{WhileIn: Active, Launch: EveryLaunch}, Reclaim: true}); err != nil {
						t.Fatalf("DecideEnding: %v", err)
					}
					calls = calls[:1]
				}
				for n := range tc.beside {
					rig.launchedBy(fmt.Sprintf("beside-%d", n), "")
				}
				rig.withCap(tc.limit)
				holds := rig.withHold()
				store := &refusingStore{inner: rig.coordinator.pending}
				rig.coordinator.pending = store
				if tc.taken {
					store.refuse = []string{"Get"}
					if err := rig.recoverSeat(t.Context(), "node-b:1", rigLease.Epoch+1); err != nil {
						t.Fatalf("premise: the seat's takeover: %v", err)
					}
				} else {
					rig.coordinator.syncSeat(t.Context(), "swe") // which counts its runs
					store.refuse = refusedForGood("RunsNow")
					rig.finishes(run, false)
				}
				fails := func(call string, held, waits bool) {
					t.Helper()
					store.refuse = refusedForGood(call)
					rig.fireRetries()
					rig.now = rig.now.Add(EndingStuckAfter)
					if rig.fireRetries() == 0 || rig.gone("t1") || holds.holding("swe") != held {
						t.Fatalf("premise: with %s refused the inbox is held %v, want %v, and the run tried again",
							call, holds.holding("swe"), held)
					}
					if got := rig.saysStuck("ten minutes with "+call+" refused", "t1")[0]; got.HoldsInbox != waits {
						t.Errorf("with %s refused the inbox is said to wait for the run: %v, want %v", call,
							got.HoldsInbox, waits)
					}
				}
				for _, call := range calls {
					fails(call, tc.held, tc.waits)
				}
				// A STEP THAT HAS THE SEAT OWE THE RUN holds the inbox for it, whatever else does.
				fails("Finish", true, true)
			})
		})
	}
}

// A WAIT FOR THE SEAT'S RUNS TO BE READ ENDS ONCE THEY ARE LISTED, though one of them can't be closed, and
// hands the mail back. Beside that wait the run is said as without it: to hold the inbox only where it
// does by itself, which is all that holds it afterwards. An ending that took a delivery's copy and can't
// mark it, which leaves that delivery undecided, holds the inbox itself.
//
// Mutations: wait on while a run of the seat can't be closed; say that the messages wait for the run where
// the wait alone holds them; say nothing of the run meanwhile.
func TestAWaitForUnreadRunsEndsWithoutTheStuckRun(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		limit int    // the seat's cap
		call  string // what the store refuses the ending
		marks bool   // the ending can't mark the copies it took
		holds bool   // the run holds the inbox by itself
	}{
		"a slot to spare":         {limit: 2, call: "RunsNow"},
		"its last slot":           {limit: 1, call: "RunsNow", holds: true},
		"the seat owes it an end": {limit: 2, call: "Finish", holds: true},
		"its copies unmarked":     {limit: 2, marks: true, holds: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, run := settledEnding(t)
				rig.withCap(tc.limit)
				holds, c := rig.withHold(), rig.coordinator
				store := &refusingStore{inner: c.pending}
				c.pending = store
				c.syncSeat(t.Context(), "swe")
				store.refuses(refusedForGood(tc.call)...)
				if tc.marks {
					c.steersEnded = func(context.Context, PendingRun) error { return errRefusedCall }
				}
				rig.finishes(run, false)
				rig.fireRetries()
				rig.now = rig.now.Add(EndingStuckAfter)
				rig.fireRetries()
				says := func(when string, held bool) {
					t.Helper()
					if got := rig.saysStuck(when, "t1")[0]; got.HoldsInbox != tc.holds || holds.holding("swe") != held {
						t.Errorf("%s the inbox is held: %v, and said to wait for the run: %v, want %v and %v", when,
							holds.holding("swe"), got.HoldsInbox, held, tc.holds)
					}
				}
				says("before the wait", tc.holds)

				store.refuses(append(refusedForGood(tc.call), "ListActiveForSeat")...)
				if !c.AwaitRuns(t.Context(), "swe", errors.New("the seat's runs aren't listed")) {
					t.Fatal("the seat's mail was not taken to wait")
				}
				holds.setAside("swe", UnreadKey, 1)
				rig.fireRetries()
				if !c.AwaitsRuns(t.Context(), "swe") {
					t.Fatal("the wait was over while the runs can't be listed")
				}
				says("while the runs can't be listed", true)

				store.refuses(refusedForGood(tc.call)...)
				rig.fireRetries()
				if c.AwaitsRuns(t.Context(), "swe") || !slices.Equal(holds.readmitted(), []string{"swe/" + UnreadKey}) {
					t.Errorf("once the runs are listed the seat waits on, and was handed back %v", holds.readmitted())
				}
				says("once they are listed", tc.holds)
			})
		})
	}
}

// byTurns lists a seat's run turn only while there says it is.
type byTurns struct {
	*refusingStore
	turn  string
	there bool
}

func (s *byTurns) ListActiveForSeat(ctx context.Context, handle string) ([]PendingRun, error) {
	runs, err := s.refusingStore.ListActiveForSeat(ctx, handle)
	return slices.DeleteFunc(runs, func(run PendingRun) bool { return run.TurnID == s.turn && !s.there }), err
}

// THE RUN STAYS SAID WHILE THE SEAT'S OTHER SLOT IS TAKEN AND FREED, for an hour here, since an alarm is
// raised off it: one that came and went with the seat's work would say nothing. Whether its messages wait
// follows the inbox each time.
//
// Mutation: say the run only where it holds the inbox.
func TestAStuckRunStaysSaidAsItsSeatWorks(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, run := settledEnding(t)
		rig.launchedBy("beside", "")
		rig.withCap(2)
		holds := rig.withHold()
		store := &byTurns{refusingStore: &refusingStore{inner: rig.coordinator.pending, refuse: refusedForGood("RunsNow")},
			turn: "beside"}
		rig.coordinator.pending = store
		rig.coordinator.syncSeat(t.Context(), "swe")
		rig.finishes(run, false)
		rig.now = rig.now.Add(EndingStuckAfter)
		waited := 0
		for minute := range 60 {
			store.there = minute/5%2 == 1
			rig.coordinator.syncSeat(t.Context(), "swe")
			if rig.fireRetries() == 0 {
				t.Fatal("premise: nothing tries the ending again")
			}
			got := rig.saysStuck(fmt.Sprintf("in minute %d", minute), "t1")[0]
			if got.HoldsInbox != store.there || holds.holding("swe") != store.there {
				t.Fatalf("in minute %d, the other slot taken %v, the inbox is held %v and said to wait for the run: %v",
					minute, store.there, holds.holding("swe"), got.HoldsInbox)
			}
			if got.HoldsInbox {
				waited++
			}
			rig.now = rig.now.Add(time.Minute)
		}
		if waited != 30 {
			t.Errorf("the messages waited in %d of 60 minutes, want 30", waited)
		}
	})
}

// A RUN THAT TAKES NO SLOT IS SAID WHILE MAIL WAITS FOR IT, and one that holds nothing up isn't: a
// finishing run keeps its conversations alone, so with none it keeps nothing, and one parked on another
// run or on its own calls keeps what is about its work too. Counted from a move of the run, from a
// listing of its seat's or by the seat's next holder alike.
//
// Mutations: say only a run that takes a slot, or every one whose tries fail; take a finishing run that
// has no conversation for one that holds mail up, or a parked one for none; forget that it's finishing in
// the move, in the listing, or as the run is taken over.
func TestAStuckRunWithNoSlotIsSaidWhileMailWaitsForIt(t *testing.T) {
	t.Parallel()
	wait := &RunWait{Turn: "t2", Seat: "swe", Reason: "it pushes first"}
	for name, tc := range map[string]struct {
		waits        *RunWait // the run it's parked on; else it's finishing
		conversation string
		said         bool
	}{
		"finishing":                           {conversation: "chat:C1", said: true},
		"finishing, of no conversation":       {},
		"parked on a run":                     {waits: wait, conversation: "chat:C1", said: true},
		"parked on a run, in no conversation": {waits: wait, said: true},
	} {
		moved := func(t *testing.T, rig *coordRig) {
			t.Helper()
			c, to := rig.coordinator, StatusFinishing
			if tc.waits != nil {
				to = StatusAwaiting
			}
			if err := enter(c, "t1", tc.conversation); err != nil {
				t.Fatal(err)
			}
			land(c, c.writingCount(PendingRun{TurnID: "t1", AgentHandle: "swe", ConversationKey: tc.conversation,
				WaitsFor: tc.waits}, StatusRunning, to))
		}
		listed := func(t *testing.T, rig *coordRig) {
			t.Helper()
			edit := func(run *PendingRun) { run.ConversationKey = tc.conversation }
			if tc.waits == nil {
				answeredAndFinishing(t, rig, Result{Text: "done"}, edit)
			} else {
				rig.launchWith("t1", edit)
				rig.ask("t1", Ask{Question: RunWaitQuestion(wait.Reason), Wait: tc.waits})
				rig.runner.Finish(Result{})
				if err := rig.complete("t1"); err != nil {
					t.Fatalf("the park's completion: %v", err)
				}
			}
			rig.coordinator.syncSeat(t.Context(), "swe")
		}
		taken := func(t *testing.T, rig *coordRig) {
			t.Helper()
			listed(t, rig)
			rig.coordinator = rig.withResumer(t, &resumeSpy{})
			if err := rig.recoverSeat(t.Context(), "node-b:1", rigLease.Epoch+1); err != nil {
				t.Fatalf("the seat's takeover: %v", err)
			}
		}
		for how, counted := range map[string]func(*testing.T, *coordRig){"moved": moved, "listed": listed,
			"taken over": taken} {
			t.Run(name+", "+how, func(t *testing.T) {
				t.Parallel()
				rig := newCoordRig(t)
				counted(t, rig)
				c := rig.coordinator
				c.mu.Lock()
				_, takes := c.heldRuns["t1"]
				_, keeps := c.waitingRuns["t1"]
				c.retries["t1"] = &answerRetry{handle: "swe",
					stuck: endingSeries{since: rig.now.Add(-EndingStuckAfter), last: "undecided"}}
				c.mu.Unlock()
				if takes || !keeps {
					t.Fatalf("premise: the run takes a slot %v and keeps its keys %v, want the second alone", takes, keeps)
				}
				if tc.said {
					rig.saysStuck("its keys alone its own", "t1")
				} else {
					rig.saysStuck("nothing its own")
				}
			})
		}
	}
}

// A RUN THAT HAS FAILED FOR LESS THAN TEN MINUTES ISN'T ONE THAT CAN'T BE CLOSED: where it fills the cap,
// the inbox would wait without the stuck one too, which isn't said to hold it. Once both are stuck, both do.
//
// Mutation: count the slot of every run whose tries fail.
func TestAStuckRunDoesNotHoldTheInboxThatAFailingOneFills(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.withCap(1)
	c := rig.coordinator
	for _, turn := range []string{"t1", "t2"} {
		rig.launchedBy(turn, "")
	}
	c.syncSeat(t.Context(), "swe")
	fails := func(turn string, since time.Time) {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.runs["swe"].holding != 2 {
			t.Fatalf("premise: the seat counts %d runs, want 2", c.runs["swe"].holding)
		}
		c.retries[turn] = &answerRetry{handle: "swe", stuck: endingSeries{since: since, last: "refused"}}
	}
	fails("t1", rig.now.Add(-EndingStuckAfter))
	fails("t2", rig.now.Add(-EndingStuckAfter+time.Second))
	if got := rig.saysStuck("with the other failing for less", "t1")[0]; got.HoldsInbox {
		t.Error("the inbox is said to wait for the stuck run, and waits for the other without it")
	}
	rig.now = rig.now.Add(time.Second)
	for _, got := range rig.saysStuck("with both stuck", "t1", "t2") {
		if !got.HoldsInbox {
			t.Errorf("the inbox isn't said to wait for %s, and would be free without the two", got.TurnID)
		}
	}
}

// WHAT A TRY WAITS FOR ISN'T TIME IT FAILED, and while it waits nothing is said: here twenty minutes
// for the run's capture, or for a call, after five minutes of failures. The try then fails all the
// same, and the count goes on from the five.
//
// Mutations: count the whole of a try; say it while the try waits; or start the count over where
// either wait begins.
func TestTheTimeATryWaitsIsNoFailing(t *testing.T) {
	t.Parallel()
	for name, waits := range map[string]func(t *testing.T, rig *coordRig, keep *sessionKeep) (over func()){
		"for a capture": func(_ *testing.T, _ *coordRig, keep *sessionKeep) func() {
			keep.gate = make(chan struct{})
			return func() { close(keep.gate) }
		},
		"for a call": func(t *testing.T, rig *coordRig, _ *sessionKeep) func() {
			call := BridgeCall{Name: "post_message", Seq: 1, StartedAt: rig.now, Until: rig.now.Add(time.Hour)}
			run := beginInFlight(t, rig, "t1", call)
			return func() {
				if _, err := rig.pending.AppendBridgeCall(t.Context(), run.TurnID, BridgeAppend{Launch: run.LaunchID,
					Round: run.Round, Call: finished(call, "posted")}); err != nil {
					t.Errorf("the call's update: %v", err)
				}
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) { failsPastItsWait(t, waits) })
		})
	}
}

// failsPastItsWait is one case of the wait above: waits begins it, and answers what ends it.
//
//fixedwait:bubble
func failsPastItsWait(t *testing.T, waits func(*testing.T, *coordRig, *sessionKeep) func()) {
	t.Helper()
	rig, _, keep := keepingRig(t)
	rig.launchKept(t, "t1")
	over := waits(t, rig, keep)
	rig.runner.Finish(Result{Text: "done"})
	rig.refuses("Finish")
	rig.stops()
	const failed, waited = 5 * time.Minute, 20 * time.Minute
	first := rig.now
	rig.coordinator.endingTried("t1", errRefusedCall)
	rig.now = first.Add(failed)
	done := make(chan struct{})
	go func() { defer close(done); rig.fireRetries() }()
	synctest.Wait()
	select {
	case <-done:
		t.Fatal("premise: the try waited for nothing")
	default:
	}
	rig.now = rig.now.Add(waited)
	rig.saysStuck("while it waits")
	over()
	<-done
	rig.awaitKeeps()
	if rig.gone("t1") {
		t.Fatal("premise: the run is closed")
	}
	rig.saysStuck("once the try that waited failed")
	since := first.Add(waited - endingTryCounts)
	rig.now = since.Add(EndingStuckAfter - time.Second)
	rig.fireRetries()
	rig.saysStuck("a second short of ten minutes of failures")
	rig.now = since.Add(EndingStuckAfter)
	if got := rig.saysStuck("ten minutes of failures on", "t1")[0]; !got.Since.Equal(since) {
		t.Errorf("the node says it since %s, want %s, the wait left out", got.Since, since)
	}
}

// A RUN ALREADY SAID STAYS SAID WHILE ITS NEXT TRY IS AT WORK, for as long as a silent store holds
// one, and not past that: the try has got on, to work or to a wait.
//
// One not said yet isn't said by its try's own time either. AND THE INBOX IS SAID TO WAIT FOR IT all the
// while, though a try that comes to the keep lifts what the seat owes the run until it fails.
//
// Mutations: say nothing during any try, and the state flickers at each; say it through all of one;
// count a try's time before it is over; or ask what the seat owes while a try is at work.
func TestAStuckEndingStaysSaidThroughItsNextTry(t *testing.T) {
	t.Parallel()
	rig, _ := refusedEnding(t)
	rig.withCap(2) // so that the run's slot isn't the seat's last
	first, c := rig.now, rig.coordinator
	at := func(begin func(string)) { c.mu.Lock(); defer c.mu.Unlock(); begin("t1") }
	const took = time.Second // the try before
	rig.now = first.Add(EndingStuckAfter - took)
	at(c.endingTryBeginsLocked)
	rig.now = first.Add(EndingStuckAfter)
	rig.saysStuck("while the try begun before then is at work")
	at(c.endingTryEndsLocked)
	at(c.endingTryBeginsLocked)
	at(func(turn string) { c.unoweLocked("swe", turn) })
	rig.now = rig.now.Add(took + endingTryCounts)
	if got := rig.saysStuck("as long as a silent store holds the try", "t1")[0]; !got.HoldsInbox {
		t.Error("the inbox is said to be free while the try is at work")
	}
	rig.now = rig.now.Add(time.Second)
	rig.saysStuck("once the try has got on")
	at(c.endingTryEndsLocked)
	rig.saysStuck("once it is over, before it is judged", "t1")
}

// hangingStore takes no delete, and says so only once during is over.
type hangingStore struct {
	*refusingStore
	during func()
}

func (s hangingStore) Finish(ctx context.Context, turnID, ending string) (PendingRun, bool, error) {
	s.during()
	return s.refusingStore.Finish(ctx, turnID, ending)
}

// FAILED TRIES OF WHATEVER LENGTHS ARE SAID ONCE, and stay said for the four hours they go on: no state
// that changes with each try, and no alarm raised at each. Only a try that outlasts all before it by more
// than a minute has got on, and is said again once it failed too.
//
// Mutations: hold every try to the one minute, whatever those before it took; or to the last one's time.
func TestFailedTriesOfAnyLengthAreSaidOnce(t *testing.T) {
	t.Parallel()
	turns := func(lengths ...time.Duration) func(int) time.Duration {
		return func(n int) time.Duration { return lengths[n%len(lengths)] }
	}
	for name, tc := range map[string]struct {
		lengths func(try int) time.Duration
		changes int
	}{
		"none takes any":             {turns(0), 1},
		"each ninety seconds":        {turns(90 * time.Second), 1},
		"each other ninety seconds":  {turns(0, 90*time.Second), 1},
		"each other five minutes":    {turns(0, 5*time.Minute), 1},
		"half a minute, then two":    {turns(30*time.Second, 2*time.Minute), 1},
		"five minutes, then twenty":  {turns(5*time.Minute, 20*time.Minute), 1},
		"one in ten of five minutes": {turns(0, 0, 5*time.Minute, 0, 0, 0, 0, 0, 0, 0), 1},
		"the hundredth gets on": {func(n int) time.Duration {
			if n == 100 {
				return 5 * time.Minute
			}
			return 0
		}, 3},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig, store := refusedEnding(t)
			said, changes, tries, gone := false, 0, 0, time.Duration(0)
			passes := func(d time.Duration) {
				for range int(d / time.Second) {
					rig.now, gone = rig.now.Add(time.Second), gone+time.Second
					if now := len(rig.coordinator.EndingsStuck()) > 0; now != said {
						said = now
						changes++
						t.Logf("said %v after %s", said, gone)
					}
				}
			}
			rig.coordinator.pending = hangingStore{store, func() { passes(tc.lengths(tries)); tries++ }}
			for gone < 4*time.Hour {
				passes(answerRetryCeiling)
				if rig.fireRetries() == 0 {
					t.Fatal("premise: nothing tries the ending again")
				}
			}
			if !said || changes != tc.changes {
				t.Errorf("after four hours it is said: %v, after %d changes; want it said, after %d", said, changes, tc.changes)
			}
		})
	}
}

// endsRefused is a log that answers no turn's end.
type endsRefused struct{ *sessionWrites }

func (endsRefused) End(context.Context, EndRecord) (LogAnswer, error) {
	return LogUnsettled, errRefusedCall
}

// settledEnding is a run of a keeping node whose turn came back, its ending decided and its turn's
// end owed: the ending still has its box to keep. It answers the run and the rig.
//
//fixedwait:bubble
func settledEnding(t *testing.T) (*coordRig, PendingRun) {
	t.Helper()
	rig, logbook, _, _, _, m := keepingNode(t, 32<<30)
	launchBase(t, rig, m, logbook, "t1", logbook.endedTurn(t, "b1", "s-base", "b1's"), nil)
	owesEnd(t, rig, "t1")
	return rig, decideSettled(t, rig, "t1", CaptureLanded)
}

// endingBegins is how a case of an ending comes to it: from a rig of its own, on a [keepingRig], or from
// a [settledEnding].
type endingBegins struct {
	from    func(t *testing.T) *coordRig
	keeping func(rig *coordRig)
	settled func(rig *coordRig, run PendingRun)
	// ends is a wait that ends by itself within the case, and apart an ending that holds its conversation
	// alone.
	ends, apart bool
}

//fixedwait:bubble
func (b endingBegins) bubbledEnding(t *testing.T) *coordRig {
	t.Helper()
	switch {
	case b.settled != nil:
		rig, run := settledEnding(t)
		rig.coordinator.syncSeat(t.Context(), "swe") // which counts the run
		b.settled(rig, run)
		return rig
	case b.keeping != nil:
		rig, _, _ := keepingRig(t)
		b.keeping(rig)
		return rig
	}
	return b.from(t)
}

// finishes makes the first try at the settled run's ending, as its seat's holder does.
func (r *coordRig) finishes(run PendingRun, retires bool) {
	r.t.Helper()
	_, _ = r.coordinator.endRecord(r.t.Context(), run,
		ending{fence: rigLease, whileIn: Active, launch: EveryLaunch, retires: retires})
}

// stops has the seat's stop end its run, whose ending its own retry makes.
func (r *coordRig) stops() {
	r.t.Helper()
	_ = r.coordinator.StopSeat(r.t.Context(), "swe", RunStop{By: "founder"})
}

// refuses puts a store before the rig's that refuses the named calls.
func (r *coordRig) refuses(calls ...string) {
	r.coordinator.pending = &refusingStore{inner: r.coordinator.pending, refuse: calls}
}

// answeredRun is t1 answered by a person, its resume refused: the run holds a reply no turn took, which
// its ending hands back.
func answeredRun(t *testing.T) (*coordRig, PendingRun) {
	t.Helper()
	rig := newCoordRig(t)
	parkOnAQuestion(t, rig)
	rig.resumer.failWith(errors.New("the model provider did not answer"))
	if got, err := rig.coordinator.TryResumeFromAnswer(t.Context(), "swe", chatReply(answerOnTheDM, "use main",
		replyAt("use main", rig.get("t1").AskedAt.Add(time.Minute)))); err != nil || got != AnswerConsumed {
		t.Fatalf("premise: the answer = %q, %v", got, err)
	}
	return rig, rig.get("t1")
}

// stopsInItsPasses is a run stopped while its harness runs its passes after the turn, whose store refuses
// call.
func stopsInItsPasses(t *testing.T, call string) *coordRig {
	t.Helper()
	rig := newCoordRig(t)
	inItsPasses(t, rig)
	rig.runner.Finish(Result{Text: "done"})
	rig.refuses(call)
	rig.stops()
	return rig
}

// EVERY STEP OF AN ENDING, REFUSED FOR GOOD, IS SAID AFTER EXACTLY TEN MINUTES, whatever its tries go
// through before they come to it: a keep begun, a box read, a session closed.
//
// Mutations: set the count back anywhere inside a try, as the keep begins above all; or take a step's
// refusal for a wait, as a store's silence over the keep was.
func TestEveryStepOfAnEndingRefusedForGoodIsSaid(t *testing.T) {
	t.Parallel()
	for name, begins := range map[string]endingBegins{
		"the decision": {keeping: func(rig *coordRig) {
			rig.launchedBy("t1", "")
			rig.refuses("DecideEnding")
			rig.stops()
		}},
		"the row's read": {settled: func(rig *coordRig, run PendingRun) {
			rig.refuses("Get")
			rig.finishes(run, false)
		}},
		"a retired seat's box let go": {settled: func(rig *coordRig, run PendingRun) {
			rig.refuses("MarkBoxDone")
			rig.finishes(run, true)
		}},
		"the box kept": {settled: func(rig *coordRig, run PendingRun) {
			rig.refuses("MarkBoxDone")
			rig.finishes(run, false)
		}},
		"the box not kept": {settled: func(rig *coordRig, run PendingRun) {
			rig.coordinator.kept.heads = headsSpy{later: true}
			rig.refuses("MarkBoxDone")
			rig.finishes(run, false)
		}},
		"the box read, with no answer of this node's store": {keeping: func(rig *coordRig) {
			rig.onNode(rig.t, "node-b", &boxAsks{err: fmt.Errorf("%w: node-a", ErrBoxHostSilent)}, nil)
			rig.launchedBy("t1", "node-a")
			rig.refuses("Outcome")
			rig.stops()
		}},
		"what the read found recorded": {keeping: func(rig *coordRig) {
			rig.launchedBy("t1", "")
			rig.refuses("CollectStop")
			rig.stops()
		}},
		"the reply let go": {from: func(t *testing.T) *coordRig {
			rig, run := answeredRun(t)
			rig.refuses("OweHandBack")
			rig.finishes(run, false)
			return rig
		}},
		"the reply handed back": {from: func(t *testing.T) *coordRig {
			rig, run := answeredRun(t)
			rig.failPublishes(errRefusedCall)
			rig.finishes(run, false)
			return rig
		}},
		"the handed reply cleared": {from: func(t *testing.T) *coordRig {
			rig, run := answeredRun(t)
			rig.refuses("ClearHandBack")
			rig.finishes(run, false)
			return rig
		}},
		"the announcement": {keeping: func(rig *coordRig) {
			rig.launchedBy("t1", "")
			rig.failPublishes(errRefusedCall)
			rig.stops()
		}},
		"the calls in flight": {keeping: func(rig *coordRig) {
			rig.launchedBy("t1", "")
			rig.refuses("WatchLog")
			rig.stops()
		}},
		"the turn's end owed": {keeping: func(rig *coordRig) {
			rig.launchedBy("t1", "")
			rig.refuses("OweEnd")
			rig.stops()
		}},
		"the turn's end on the log": {apart: true, settled: func(rig *coordRig, run PendingRun) {
			rig.coordinator.sessions = failingEnds{rig.coordinator.sessions}
			rig.finishes(run, false)
		}},
		"the turn's messages marked worked": {keeping: func(rig *coordRig) {
			rig.launchedBy("t1", "")
			rig.coordinator.parks = map[string]*owedPark{"t1": {Park: Park{Turn: "t1", Handle: "swe"}, end: ParkLanded}}
			rig.coordinator.wakesWorked = func(context.Context, PendingRun) error { return errRefusedCall }
			rig.stops()
		}},
		"the keep, the runs' clock unread and no word of its box taken": {settled: func(rig *coordRig, run PendingRun) {
			rig.refuses("RunsNow", "MarkBoxDone")
			rig.finishes(run, false)
		}},
		"the keep, its box's values not recorded nor any word of it": {settled: func(rig *coordRig, run PendingRun) {
			rig.refuses("JoinHanded", "MarkBoxDone")
			rig.finishes(run, false)
		}},
		"its harness's passes ended": {from: func(t *testing.T) *coordRig { return stopsInItsPasses(t, "EndPasses") }},
		"their collection claimed":   {from: func(t *testing.T) *coordRig { return stopsInItsPasses(t, "ClaimPasses") }},
		"what they spent recorded":   {from: func(t *testing.T) *coordRig { return stopsInItsPasses(t, "CollectPasses") }},
		"its notes' ends": {keeping: func(rig *coordRig) {
			rig.launchedBy("t1", "")
			rig.coordinator.steersEnded = func(context.Context, PendingRun) error { return errRefusedCall }
			rig.stops()
		}},
		"its stopped turn closed": {keeping: func(rig *coordRig) {
			rig.launchedBy("t1", "")
			rig.coordinator.closeStopped = func(context.Context, PendingRun, RunCalls) (executorkeep.Ending, error) {
				return executorkeep.Ending{}, errRefusedCall
			}
			rig.stops()
		}},
		"a launch that never parked": {from: func(t *testing.T) *coordRig {
			rig := newCoordRig(t)
			run := rig.launching("t1")
			rig.refuses("DecideEnding")
			if ours, err := rig.coordinator.FailRun(t.Context(), "swe", "t1", run.LaunchID, Fence{}, time.Time{},
				types.ExecutorFailureSuspensionUnrecorded, "not written"); err != nil || !ours {
				t.Fatalf("FailRun = %v, %v; want the ending owed", ours, err)
			}
			return rig
		}},
		"the run's words kept": {settled: func(rig *coordRig, run PendingRun) {
			rig.refuses("KeepOver")
			rig.finishes(run, false)
		}},
		"the delete": {settled: func(rig *coordRig, run PendingRun) {
			rig.refuses("Finish")
			rig.finishes(run, false)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig := begins.bubbledEnding(t)
				holds := rig.withHold()
				rig.coordinator.reconcileHold(t.Context(), "swe")
				first := rig.now
				for rig.now.Before(first.Add(EndingStuckAfter)) {
					if rig.fireRetries() == 0 {
						t.Fatalf("premise: no try %s on", rig.now.Sub(first))
					}
					rig.saysStuck(fmt.Sprintf("%s on", rig.now.Sub(first)))
					rig.now = rig.now.Add(answerRetryCeiling)
				}
				got := rig.saysStuck("ten minutes on", "t1")[0]
				rig.fireRetries()
				rig.saysStuck("after the try then", "t1")
				if !got.Since.Equal(first) || got.Error == "" || holds.holding("swe") == begins.apart ||
					got.HoldsInbox == begins.apart {
					t.Errorf("the node says %+v, its inbox held %v; want it since the first try's %s, and held: %v",
						got, holds.holding("swe"), first, !begins.apart)
				}
			})
		})
	}
}

// AND WHAT ONLY WAITS IS NEVER SAID, two hours of tries on, each wait as the ending itself meets it.
//
// Mutations: take any of these waits for a failure, as a silent host's read of the passes was.
func TestNoWaitOfAnEndingIsEverSaid(t *testing.T) {
	t.Parallel()
	silent := fmt.Errorf("%w: node-a", ErrBoxHostSilent)
	for name, tc := range map[string]endingBegins{
		"its turn's own frame": {keeping: func(rig *coordRig) {
			rig.launchedBy("t1", "")
			rig.coordinator.frameBegins("t1")
			rig.stops()
		}},
		"a stop's read of a silent host's box": {ends: true, keeping: func(rig *coordRig) {
			rig.onNode(rig.t, "node-b", &boxAsks{err: silent}, nil)
			rig.launchedBy("t1", "node-a")
			rig.stops()
		}},
		"a lost run's last read of it": {ends: true, keeping: func(rig *coordRig) {
			rig.onNode(rig.t, "node-b", &boxAsks{err: silent}, nil)
			run := rig.launchedBy("t1", "node-a")
			rig.handOver(rig.t, "t1", HandedSecrets{Values: []string{handedToken}})
			rig.coordinator.finish(rig.t.Context(), rig.get("t1"), ending{fence: fenceOf(run),
				note: &failureNote{reason: "engine_restarted", detail: "the engine that ran the job restarted"}})
		}},
		"and of its harness's passes": {ends: true, from: func(t *testing.T) *coordRig {
			rig := newCoordRig(t)
			inItsPasses(t, rig, func(run *PendingRun) { run.LaunchNode = "node-a" })
			rig.onNode(t, "node-b", &boxAsks{err: silent}, nil)
			rig.stops()
			return rig
		}},
		"the keep, a read of the job at work": {settled: func(rig *coordRig, run PendingRun) {
			rig.coordinator.readUnlessRead(run)
			rig.finishes(run, false)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig := tc.bubbledEnding(t)
				first := rig.now
				for rig.now.Before(first.Add(2 * time.Hour)) {
					if rig.fireRetries() == 0 && !tc.ends {
						t.Fatalf("premise: no try %s on", rig.now.Sub(first))
					}
					rig.saysStuck(fmt.Sprintf("%s on", rig.now.Sub(first)))
					rig.now = rig.now.Add(answerRetryCeiling)
				}
				if rig.gone("t1") != tc.ends {
					t.Errorf("premise: the run is closed: %v, want %v", rig.gone("t1"), tc.ends)
				}
			})
		})
	}
}
