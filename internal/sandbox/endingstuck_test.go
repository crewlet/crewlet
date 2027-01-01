package sandbox

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/events/types"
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
		"its box's keep, undecided":  {cause: fmt.Errorf("ending: %w", errHeadUnread)},
		"its box's keep on its host": {cause: fmt.Errorf("%w: node a is at it", errHostKeeps)},
		"finished":                   {},
		"another attempt":            {cause: errEndingBusy, stuck: true},
		"another's collection":       {cause: fmt.Errorf("ending: %w", errPassesBusy), stuck: true},
		"its own retry's to make":    {cause: errAskAway, stuck: true},
		"a failure of a step":        {cause: refused, stuck: true},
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
	if ours, err := rig.coordinator.FailRun(t.Context(), "swe", "t1", "", Fence{},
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
// One not said yet isn't said by its try's own time either.
//
// Mutations: say nothing during any try, and the state flickers at each; say it through all of one; or
// count a try's time before it is over.
func TestAStuckEndingStaysSaidThroughItsNextTry(t *testing.T) {
	t.Parallel()
	rig, _ := refusedEnding(t)
	first, c := rig.now, rig.coordinator
	at := func(begin func(string)) { c.mu.Lock(); defer c.mu.Unlock(); begin("t1") }
	const took = time.Second // the try before
	rig.now = first.Add(EndingStuckAfter - took)
	at(c.endingTryBeginsLocked)
	rig.now = first.Add(EndingStuckAfter)
	rig.saysStuck("while the try begun before then is at work")
	at(c.endingTryEndsLocked)
	at(c.endingTryBeginsLocked)
	rig.now = rig.now.Add(took + endingTryCounts)
	rig.saysStuck("as long as a silent store holds the try", "t1")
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

// A STEP THAT HANGS FOR LONGER THAN A MINUTE AND THEN FAILS, AT EVERY TRY, IS SAID ONCE, and stays said
// for the hour it goes on: no state that changes with each try, and no alarm raised at each.
//
// Mutation: hold every try to the one minute, whatever the one before it took.
func TestAnEndingThatHangsAtEveryTryIsSaidOnce(t *testing.T) {
	t.Parallel()
	rig, store := refusedEnding(t)
	said, changes, gone := false, 0, time.Duration(0)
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
	rig.coordinator.pending = hangingStore{store, func() { passes(90 * time.Second) }}
	for gone < time.Hour {
		passes(answerRetryCeiling)
		if rig.fireRetries() == 0 {
			t.Fatal("premise: nothing tries the ending again")
		}
	}
	if !said || changes != 1 {
		t.Errorf("after an hour it is said: %v, after %d changes; want it said, and once", said, changes)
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

// endingBegins is how a case of an ending comes to it: from a rig of its own, or from a [settledEnding].
type endingBegins struct {
	from    func(t *testing.T) *coordRig
	settled func(rig *coordRig, run PendingRun)
	// ends is a wait that ends by itself within the case.
	ends bool
}

//fixedwait:bubble
func (b endingBegins) bubbledEnding(t *testing.T) *coordRig {
	t.Helper()
	if b.settled == nil {
		return b.from(t)
	}
	rig, run := settledEnding(t)
	b.settled(rig, run)
	return rig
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

// EVERY STEP OF AN ENDING, REFUSED FOR GOOD, IS SAID AFTER EXACTLY TEN MINUTES, whatever its tries go
// through before they come to it: a keep begun, a box read, a session closed.
//
// Mutations: set the count back anywhere inside a try, as the keep begins above all; or take a step's
// refusal for a wait.
func TestEveryStepOfAnEndingRefusedForGoodIsSaid(t *testing.T) {
	t.Parallel()
	for name, begins := range map[string]endingBegins{
		"the decision": {from: func(t *testing.T) *coordRig {
			rig, _, _ := keepingRig(t)
			rig.launchedBy("t1", "")
			rig.refuses("DecideEnding")
			rig.stops()
			return rig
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
		"the box read, with no answer of this node's store": {from: func(t *testing.T) *coordRig {
			rig, _, _ := keepingRig(t)
			rig.onNode(t, "node-b", &boxAsks{err: fmt.Errorf("%w: node-a", ErrBoxHostSilent)}, nil)
			rig.launchedBy("t1", "node-a")
			rig.refuses("Outcome")
			rig.stops()
			return rig
		}},
		"what the read found recorded": {from: func(t *testing.T) *coordRig {
			rig, _, _ := keepingRig(t)
			rig.launchedBy("t1", "")
			rig.refuses("CollectStop")
			rig.stops()
			return rig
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
		"the announcement": {from: func(t *testing.T) *coordRig {
			rig, _, _ := keepingRig(t)
			rig.launchedBy("t1", "")
			rig.failPublishes(errRefusedCall)
			rig.stops()
			return rig
		}},
		"the calls in flight": {from: func(t *testing.T) *coordRig {
			rig, _, _ := keepingRig(t)
			rig.launchedBy("t1", "")
			rig.refuses("WatchLog")
			rig.stops()
			return rig
		}},
		"the turn's end owed": {from: func(t *testing.T) *coordRig {
			rig, _, _ := keepingRig(t)
			rig.launchedBy("t1", "")
			rig.refuses("OweEnd")
			rig.stops()
			return rig
		}},
		"the turn's end on the log": {from: func(t *testing.T) *coordRig {
			rig, writes, _ := keepingRig(t)
			rig.launchedBy("t1", "")
			rig.coordinator.sessions = endsRefused{writes}
			rig.stops()
			return rig
		}},
		"the turn's messages marked worked": {from: func(t *testing.T) *coordRig {
			rig, _, _ := keepingRig(t)
			rig.launchedBy("t1", "")
			rig.coordinator.parks = map[string]*owedPark{"t1": {Park: Park{Turn: "t1", Handle: "swe"}, end: ParkLanded}}
			rig.coordinator.wakesWorked = func(context.Context, PendingRun) error { return errRefusedCall }
			rig.stops()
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
				if !got.Since.Equal(first) || got.Error == "" || !holds.holding("swe") {
					t.Errorf("the node says %+v, its inbox held %v; want it since the first try's %s, and held",
						got, holds.holding("swe"), first)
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
		"its turn's own frame": {from: func(t *testing.T) *coordRig {
			rig, _, _ := keepingRig(t)
			rig.launchedBy("t1", "")
			rig.coordinator.frameBegins("t1")
			rig.stops()
			return rig
		}},
		"a stop's read of a silent host's box": {ends: true, from: func(t *testing.T) *coordRig {
			rig, _, _ := keepingRig(t)
			rig.onNode(t, "node-b", &boxAsks{err: silent}, nil)
			rig.launchedBy("t1", "node-a")
			rig.stops()
			return rig
		}},
		"and of its harness's passes": {ends: true, from: func(t *testing.T) *coordRig {
			rig := newCoordRig(t)
			inItsPasses(t, rig, func(run *PendingRun) { run.LaunchNode = "node-a" })
			rig.onNode(t, "node-b", &boxAsks{err: silent}, nil)
			rig.stops()
			return rig
		}},
		"the keep, its conversation's head unread": {settled: func(rig *coordRig, run PendingRun) {
			rig.coordinator.kept.heads = headsSpy{err: errStoreUnanswered}
			rig.finishes(run, false)
		}},
		"the keep, the runs' clock unread": {settled: func(rig *coordRig, run PendingRun) {
			rig.refuses("RunsNow")
			rig.finishes(run, false)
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
