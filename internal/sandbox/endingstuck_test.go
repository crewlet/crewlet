package sandbox

import (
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
// count at the busy attempt.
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
		"another attempt":     {cause: errEndingBusy, stuck: true},
		"a failure of a step": {cause: refused, stuck: true},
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

// A WAIT FOR THE RUN'S CAPTURE ENDS THE COUNT, whatever failed before it, for a stopped run and one
// whose turn came back.
//
// Mutation: leave the count standing in awaitEndCaptures, and it is said during the wait.
func TestAnEndingThatWaitsForACaptureIsNotStuck(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, _, keep := keepingRig(t)
		keep.gate = make(chan struct{})
		rig.launchKept(t, "t1")
		rig.runner.Finish(Result{Text: "done"})
		if err := rig.coordinator.StopSeat(t.Context(), "swe", RunStop{By: "founder"}); err != nil {
			t.Fatal(err)
		}
		rig.coordinator.endingTried("t1", errRefusedCall)
		rig.now = rig.now.Add(EndingStuckAfter)
		rig.saysStuck("premise: before its next try", "t1")
		done := make(chan struct{})
		go func() { defer close(done); rig.fireRetries() }()
		synctest.Wait()
		rig.saysStuck("while it waits for the capture")
		close(keep.gate)
		<-done
		rig.awaitKeeps()
	})
}
