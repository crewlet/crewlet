package sandbox

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// polls has every poll of the rig's runner answer what state holds.
func (r *waiterRig) polls(state *JobState) {
	r.runner.PollFunc = func(context.Context, Sandbox) (JobState, error) { return *state, nil }
}

// hangs has every request to end the rig's job heard and ignored, as a script
// that waits on something that will not come ignores it.
func (r *waiterRig) hangs() {
	r.runner.EndFunc = func(context.Context, Sandbox, RunHandle) (EndAsk, error) { return EndAsked, nil }
}

// A RUN WHOSE SCRIPT OUTLIVES ITS HARNESS IS ASKED TO END AT ITS BOUND, AND
// ENDED AT ITS BOUND AFTER THAT, both timed from the first poll that found the
// harness over: never before, and recorded before its completion goes out. A
// script that ends on the request is collected as it ends, and one that cannot
// be asked is ended at the first bound. A harness at work has no bound, and
// one its script launched again starts the bound anew.
//
// Mutation: ask or end it at the first such poll, never ask it, end it at the
// first bound whatever the ask, time it from the launch, time a working
// harness, or keep the time across a relaunch, and a case goes red.
func TestARunWhoseScriptOutlivesItsHarnessIsAskedToEndThenEnded(t *testing.T) {
	t.Parallel()
	type poll struct {
		after time.Duration
		state JobState
	}
	closing := func(after ...time.Duration) []poll {
		polls := make([]poll, len(after))
		for i, d := range after {
			polls[i] = poll{d, JobClosing}
		}
		return polls
	}
	for _, tc := range []struct {
		name            string
		polls           []poll
		unheard, obeys  bool
		asks            int
		fired, recorded bool
	}{
		{name: "past its bound and its end request's", polls: closing(0, JobEndWait, JobEndWait), asks: 1,
			fired: true, recorded: true},
		{name: "past its bound, within its end request's", polls: closing(0, JobEndWait, JobEndWait-time.Second),
			asks: 1},
		{name: "within its bound", polls: closing(0, JobEndWait-time.Second)},
		{name: "ending on its end request", polls: closing(0, JobEndWait, time.Second), obeys: true, asks: 1,
			fired: true},
		{name: "that cannot be asked", polls: closing(0, JobEndWait), unheard: true, asks: 1, fired: true,
			recorded: true},
		{name: "its harness worked longer than the bound first",
			polls: []poll{{0, JobRunning}, {2 * JobEndWait, JobClosing}}},
		{name: "its harness still at work", polls: []poll{{0, JobRunning}, {3 * JobEndWait, JobRunning}}},
		{name: "its harness launched again",
			polls: []poll{{0, JobClosing}, {time.Second, JobRunning}, {JobEndWait, JobClosing}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newWaiterRig(t)
			rig.launch("t1")
			var state JobState
			rig.polls(&state)
			rig.hangs()
			ended := false
			switch {
			case tc.unheard:
				rig.runner.EndFunc, rig.runner.Unheard = nil, true
			case tc.obeys:
				rig.runner.EndFunc = func(context.Context, Sandbox, RunHandle) (EndAsk, error) {
					ended = true
					return EndAsked, nil
				}
			}
			fired := 0
			for i, p := range tc.polls {
				rig.now, state = rig.now.Add(p.after), p.state
				if ended {
					state = JobEnded
				}
				if fired = rig.tick(); fired != 0 && i < len(tc.polls)-1 {
					t.Fatalf("poll %d of %+v fired %d completions, want none before the last", i, tc.polls, fired)
				}
			}
			row := rig.get("t1")
			if (fired == 1) != tc.fired || row.Launch.EndedPastHarness != tc.recorded || rig.runner.Asks() != tc.asks {
				t.Fatalf("after %+v: fired %d, recorded %v, asked %d; want fired %v, recorded %v, asked %d",
					tc.polls, fired, row.Launch.EndedPastHarness, rig.runner.Asks(), tc.fired, tc.recorded, tc.asks)
			}
		})
	}
}

// AN END REQUEST THAT FAILS IS MADE AGAIN, never read as an end: the script
// may be sound and only the box slow to answer. Its bound runs from the
// request that is heard.
//
// Mutation: end the run on a request that failed, and the failed poll fires.
func TestAnEndRequestThatFailsIsMadeAgain(t *testing.T) {
	t.Parallel()
	rig := newWaiterRig(t)
	rig.launch("t1")
	state := JobClosing
	rig.polls(&state)
	rig.runner.EndFunc = func(context.Context, Sandbox, RunHandle) (EndAsk, error) {
		return "", errors.New("the box did not answer")
	}
	rig.tick()
	rig.now = rig.now.Add(JobEndWait)
	if fired := rig.tick(); fired != 0 || rig.get("t1").Launch.EndedPastHarness {
		t.Fatalf("a request that failed fired %d and recorded %v, want neither", fired,
			rig.get("t1").Launch.EndedPastHarness)
	}
	rig.hangs()
	rig.now = rig.now.Add(time.Second)
	if fired := rig.tick(); fired != 0 || rig.runner.Asks() != 2 {
		t.Fatalf("the next poll fired %d after %d requests, want the request made again", fired, rig.runner.Asks())
	}
	rig.now = rig.now.Add(JobEndWait)
	if fired := rig.tick(); fired != 1 || !rig.get("t1").Launch.EndedPastHarness {
		t.Fatalf("a script past the bound of the request it heard fired %d, recorded %v; want it ended", fired,
			rig.get("t1").Launch.EndedPastHarness)
	}
}

// AN EARLIER LAUNCH'S CLOSING TIME IS NOT THE NEXT LAUNCH'S: a turn
// relaunched while this waiter still remembers its last job as closing times
// its new job from that job's own first closing poll.
//
// Mutation: time a job from whatever its turn's entry says, and the new job is
// asked and ended at its first closing poll.
func TestAnEarlierLaunchsClosingTimeIsNotTheNextLaunchs(t *testing.T) {
	t.Parallel()
	rig := newWaiterRig(t)
	rig.launch("t1")
	state := JobClosing
	rig.polls(&state)
	rig.hangs()
	rig.waiter.mu.Lock()
	rig.waiter.closings["t1"] = closingSince{launch: "an-earlier-launch", since: rig.now.Add(-3 * JobEndWait),
		asked: rig.now.Add(-2 * JobEndWait)}
	rig.waiter.mu.Unlock()
	if fired := rig.tick(); fired != 0 || rig.runner.Asks() != 0 || rig.get("t1").Launch.EndedPastHarness {
		t.Fatalf("the new job's first closing poll fired %d, asked %d, recorded %v; want it timed from now",
			fired, rig.runner.Asks(), rig.get("t1").Launch.EndedPastHarness)
	}
}

// A RUN ITS POLL ENDED PAST ITS HARNESS IS ANNOUNCED BY THE NEXT POLL TOO, as
// one its turn cap's watch ended is, whatever that poll finds: its job still
// closing, or its poll failing. Otherwise a completion no collection claimed is
// never announced again and the run is held for good.
//
// Mutation: poll a run its record says was ended past its harness as one still
// closing, or a failed poll of it as one still running, and no completion goes
// out.
func TestARunEndedPastItsHarnessIsAnnouncedByThePoll(t *testing.T) {
	t.Parallel()
	for _, polled := range []struct {
		name string
		poll func(context.Context, Sandbox) (JobState, error)
	}{
		{"still closing", func(context.Context, Sandbox) (JobState, error) { return JobClosing, nil }},
		{"its poll failing", func(context.Context, Sandbox) (JobState, error) {
			return "", errors.New("the box did not answer")
		}},
	} {
		t.Run(polled.name, func(t *testing.T) {
			t.Parallel()
			rig := newWaiterRig(t)
			run := rig.launch("t1")
			if ok, err := rig.pending.MarkEndedPastHarness(t.Context(), "t1", run.LaunchID); err != nil || !ok {
				t.Fatalf("MarkEndedPastHarness = %v, %v", ok, err)
			}
			rig.runner.PollFunc = polled.poll
			if fired := rig.tick(); fired != 1 {
				t.Fatalf("the poll fired %d completions of a run its poll ended past its harness, want its one",
					fired)
			}
		})
	}
}

// AN END THAT IS NOT RECORDED IS NOT ANNOUNCED: its collection would wait for
// the script again. The next poll records it.
//
// Mutation: announce the end whatever its record's write answered, and the
// refused poll fires.
func TestAnEndPastItsHarnessIsRecordedBeforeItIsAnnounced(t *testing.T) {
	t.Parallel()
	rig := newWaiterRig(t)
	rig.launch("t1")
	state := JobClosing
	rig.polls(&state)
	rig.hangs()
	for range 2 {
		rig.tick()
		rig.now = rig.now.Add(JobEndWait)
	}

	pending, refused := rig.waiter.pending, errors.New("the store refused the write")
	rig.waiter.pending = refusesPastHarness{PendingStore: pending, err: refused}
	if fired := rig.tick(); fired != 0 {
		t.Fatalf("fired %d completions of a run whose end is not recorded", fired)
	}
	rig.waiter.pending = pending
	if fired := rig.tick(); fired != 1 || !rig.get("t1").Launch.EndedPastHarness {
		t.Fatalf("the next poll fired %d completions, recorded %v; want the end recorded and announced", fired,
			rig.get("t1").Launch.EndedPastHarness)
	}
}

// refusesPastHarness is a store whose [PendingStore.MarkEndedPastHarness] fails.
type refusesPastHarness struct {
	PendingStore
	err error
}

func (s refusesPastHarness) MarkEndedPastHarness(context.Context, string, string) (bool, error) {
	return false, s.err
}

// A RUN ENDED PAST ITS HARNESS IS COLLECTED AS ONE THAT DID NOT SUCCEED: its job
// is asked to end before its box is read, it reports what it did and why it was
// ended whatever it said itself, names no cap, and is parked on no question,
// the question said in its note.
//
// Mutation: read the box before ending the job, keep the run's own success,
// word it as a cap's end, or park it, and a check goes red.
func TestARunEndedPastItsHarnessIsCollectedAsNotSucceeded(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.launch("t1")
	rig.coordinator.countRun("swe", StatusRunning)
	rig.ask("t1", Ask{Question: "which branch?", To: AskToRequester,
		Decision: choosing("which branch?"), Branch: "wip/t1"})
	state := JobClosing
	rig.polls(&state)
	rig.hangs()
	for range 2 {
		rig.tick()
		rig.now = rig.now.Add(JobEndWait)
	}
	if fired := rig.tick(); fired != 1 {
		t.Fatalf("the premise: the poll ended %d runs past their harness", fired)
	}
	rig.runner.PollFunc, rig.runner.EndFunc = nil, nil
	rig.runner.EndsAs(Result{Success: true, Text: "opened the pull request", JobEnd: JobEndAsked})
	askedFirst := false
	rig.runner.CollectFunc = func(context.Context) error {
		askedFirst = rig.runner.Asks() == 2
		return nil
	}

	payload, ev := rig.completion("t1")
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("OnCompleted: %v", err)
	}
	if !askedFirst {
		t.Fatalf("the box was read with %d requests to end its job made, want the collection's after the "+
			"poll's", rig.runner.Asks())
	}
	calls := rig.resumer.calls()
	if len(calls) != 1 {
		t.Fatalf("resumed %d times, want the turn back with what its run did", len(calls))
	}
	answer := calls[0].Answer
	if calls[0].Success || !strings.Contains(answer, "still running "+(2*JobEndWait).String()+" after its harness") ||
		!strings.Contains(answer, "It had asked: which branch?") || strings.Contains(answer, "cap") {
		t.Errorf("the resume reads success %v and %q; want the run not succeeded, why it was ended, and the "+
			"question it had asked", calls[0].Success, answer)
	}
	if recs := rig.collected(); len(recs) != 1 || !recs[0].Failed {
		t.Errorf("the run's record is %+v, want it failed", recs)
	}
	if asked := rig.questions(); len(asked) != 0 || calls[0].Run.Question != "" {
		t.Errorf("announced %+v and resumed carrying %q; an ended run asks nobody", asked, calls[0].Run.Question)
	}
}
