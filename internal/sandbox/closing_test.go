package sandbox

import (
	"context"
	"errors"
	"slices"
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

// pastHarness launches t1, its script never ending, and has the rig's poll end
// it past its harness; a script that cannot be asked is ended at its first bound.
func (r *coordRig) pastHarness(state *JobState, unheard bool) {
	r.t.Helper()
	r.launch("t1")
	r.coordinator.countRun("swe", StatusRunning)
	*state = JobClosing
	r.polls(state)
	bounds := 2
	if r.hangs(); unheard {
		r.runner.EndFunc, r.runner.Unheard = nil, true
		bounds = 1
	}
	for range bounds {
		r.tick()
		r.now = r.now.Add(JobEndWait)
	}
	if fired := r.tick(); fired != 1 || !r.get("t1").Launch.EndedPastHarness {
		r.t.Fatalf("the premise: the poll ended %d runs past their harness", fired)
	}
}

// resumedOnce claims and collects t1's completion and is the one resume it drove.
func (r *coordRig) resumedOnce() ResumeRequest {
	r.t.Helper()
	payload, ev := r.completion("t1")
	if err := r.coordinator.OnCompleted(r.t.Context(), payload, ev); err != nil {
		r.t.Fatalf("OnCompleted: %v", err)
	}
	calls := r.resumer.calls()
	if len(calls) != 1 {
		r.t.Fatalf("resumed %d times, want the turn back once with what its run did", len(calls))
	}
	return calls[0]
}

// A RUN ENDED PAST ITS HARNESS IS KILLED, NOT WAITED FOR AGAIN, AND DID NOT
// SUCCEED. The poll gave its script the request and the bound, so its collection
// closes its bridge session, kills the job and only then reads the box. It
// reports what it did and that the engine ended it past its bound, whatever it
// said itself; a script that could not be asked reads the same, so neither a
// request nor a figure is named, nor any cap. It is parked on no question, the
// question said in its note.
//
// Mutation: ask the job again, read the box before the kill or with its bridge
// session open, keep the run's own success, word it as a cap's end, or park it,
// and a check goes red.
func TestARunEndedPastItsHarnessIsKilledAndCollectedAsNotSucceeded(t *testing.T) {
	t.Parallel()
	for name, unheard := range map[string]bool{"asked by the poll": false, "that could not be asked": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newCoordRig(t)
			var state JobState
			rig.pastHarness(&state, unheard)
			rig.coordinator.endWait = 50 * time.Millisecond
			rig.ask("t1", Ask{Question: "which branch?", To: AskToRequester,
				Decision: choosing("which branch?"), Branch: "wip/t1"})
			asks := rig.runner.Asks()
			seen := &steps{}
			rig.coordinator.ended = func(string) { seen.note("session closed") }
			rig.provider.Box(rig.get("t1").SandboxID).KillJobFunc = func(context.Context, string) error {
				seen.note("killed")
				state = JobEnded
				return nil
			}
			rig.runner.Finish(Result{Success: true, Text: "opened the pull request"})
			rig.runner.CollectFunc = func(context.Context) error { seen.note("read"); return nil }

			call := rig.resumedOnce()
			want := []string{"session closed", "killed", "read"}
			if got := seen.all(); len(got) < len(want) || !slices.Equal(got[:len(want)], want) ||
				rig.runner.Asks() != asks {
				t.Fatalf("the collection went %v with %d more requests, want its session closed, its job killed "+
					"unasked, then its box read", got, rig.runner.Asks()-asks)
			}
			if call.Success || !strings.Contains(call.Answer, "still running past its bound after its harness had finished;") ||
				!strings.Contains(call.Answer, "It had asked: which branch?") || strings.Contains(call.Answer, "cap") {
				t.Errorf("the resume reads success %v and %q; want the run not succeeded, why it was ended, and "+
					"the question it had asked", call.Success, call.Answer)
			}
			if recs := rig.collected(); len(recs) != 1 || !recs[0].Failed {
				t.Errorf("the run's record is %+v, want it failed", recs)
			}
			if asked := rig.questions(); len(asked) != 0 || call.Run.Question != "" {
				t.Errorf("announced %+v and resumed carrying %q; an ended run asks nobody", asked, call.Run.Question)
			}
		})
	}
}

// A RUN WHOSE SCRIPT FINISHED BEFORE ITS END COULD BE MADE IS ITS OWN: the only
// charge against it was that its script did not finish. What says it did is its
// wrapper's record of its exit, not a job found over, since a job an earlier
// read killed before it was cut short is over too; and a job this read saw
// still working was killed by it, whatever its wrapper wrote as it went.
//
// Mutation: fail every run so recorded, or keep the result of every job found
// over or of every one with an exit recorded, and a case goes red.
func TestARunThatFinishedBeforeItsEndPastItsHarnessIsItsOwn(t *testing.T) {
	t.Parallel()
	silent := errors.New("the box did not answer")
	for _, tc := range []struct {
		name   string
		state  JobState
		err    error
		result Result
		own    bool
	}{
		{name: "its script finished", state: JobEnded, result: Result{ScriptFinished: true}, own: true},
		{name: "its script finished, its poll silent", err: silent, result: Result{ScriptFinished: true}, own: true},
		{name: "killed by a read cut short", state: JobEnded},
		{name: "killed by this read", state: JobClosing, result: Result{ScriptFinished: true}},
		{name: "ended by the poll's request", state: JobEnded,
			result: Result{ScriptFinished: true, JobEnd: JobEndBefore}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newCoordRig(t)
			var state JobState
			rig.pastHarness(&state, false)
			state = tc.state
			rig.runner.PollFunc = func(context.Context, Sandbox) (JobState, error) { return state, tc.err }
			rig.provider.Box(rig.get("t1").SandboxID).KillJobFunc = func(context.Context, string) error {
				state = JobEnded
				return nil
			}
			tc.result.Success, tc.result.Text = tc.result.JobEnd == "", "opened the pull request"
			rig.runner.Finish(tc.result)

			call := rig.resumedOnce()
			if named := strings.Contains(call.Answer, "past its bound"); call.Success != tc.own || named == tc.own {
				t.Errorf("the resume reads success %v and %q; want the run's own result %v", call.Success,
					call.Answer, tc.own)
			}
		})
	}
}

// A RUN ITS POLL'S REQUEST CUT SHORT NAMES THE BOUND. A script may launch its
// harness again after one is over, and a request that lands in between starts no
// other: its box then says only that a request ended it. No cap asked, so the
// poll did, and the resume says so though the turn has a cap still ahead.
//
// Mutation: leave the request unnamed, or read it as the cap's, and a case goes
// red.
func TestARunThePollsRequestCutShortNamesTheBound(t *testing.T) {
	t.Parallel()
	for name, capped := range map[string]bool{"a turn with no cap": false, "a turn with its cap ahead": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newCoordRig(t)
			if capped {
				rig.launchUntil("t1", rig.now.Add(time.Hour))
			} else {
				rig.launch("t1")
			}
			rig.coordinator.countRun("swe", StatusRunning)
			rig.ask("t1", Ask{Question: "which branch?", To: AskToRequester,
				Decision: choosing("which branch?"), Branch: "wip/t1"})
			state := JobClosing
			rig.polls(&state)
			rig.runner.EndFunc = func(context.Context, Sandbox, RunHandle) (EndAsk, error) {
				state = JobEnded
				return EndAsked, nil
			}
			rig.tick()
			rig.now = rig.now.Add(JobEndWait)
			rig.tick()
			if fired := rig.tick(); fired != 1 || rig.runner.Asks() != 1 || rig.get("t1").Launch.EndedPastHarness {
				t.Fatalf("the premise: fired %d after %d requests, recorded %v", fired, rig.runner.Asks(),
					rig.get("t1").Launch.EndedPastHarness)
			}
			rig.runner.Finish(Result{ScriptFinished: true, JobEnd: JobEndBefore,
				Error: "the run was ended on request before it finished: before its harness started"})

			call := rig.resumedOnce()
			if call.Success || !strings.Contains(call.Answer, "still running past its bound") ||
				strings.Contains(call.Answer, "cap") || call.Run.Question != "" {
				t.Errorf("the resume reads success %v and %q, carrying the question %q; want the run ended past "+
					"its script's bound, asking nobody", call.Success, call.Answer, call.Run.Question)
			}
		})
	}
}

// endedElsewhere is a box's host that says it ended every run it reads.
type endedElsewhere struct{ result Result }

func (h endedElsewhere) ReadBox(context.Context, PendingRun, BoxRead) (Result, bool, error) {
	return h.result, true, nil
}

// AN END THIS BUILD DOES NOT KNOW NAMES NO CAP: a newer host may end a run for
// a reason this build has no word for, and a turn with no deadline has no
// deadline to name.
//
// Mutation: word every other end as the wall-clock cap's, and the resume names
// a cap of the year 1.
func TestAnEndThisBuildDoesNotKnowNamesNoCap(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.onNode(t, "node-a", endedElsewhere{Result{Success: true, Text: "opened the pull request"}}, nil)
	rig.launchedBy("t1", "node-b")
	rig.coordinator.countRun("swe", StatusRunning)
	call := rig.resumedOnce()
	if call.Success || !strings.Contains(call.Answer, "the engine ended the run before it finished") ||
		strings.Contains(call.Answer, "cap") || strings.Contains(call.Answer, "0001") {
		t.Errorf("the resume reads success %v and %q; want the engine's end, with no cap named", call.Success,
			call.Answer)
	}
}

// A CLOSING JOB IS OFFERED FOR NO SAVE: its script is packing the session
// itself, and a save would pack it beside that.
//
// Mutation: offer every job that is not over, and the closing one is offered.
func TestAClosingJobIsOfferedForNoSave(t *testing.T) {
	t.Parallel()
	rig := newWaiterRig(t)
	rig.launch("t1")
	state := JobRunning
	rig.polls(&state)
	var offers offerLog
	rig.waiter = savingWaiter(t, rig, offers.save)
	rig.tick()
	if turns, _ := offers.offered(); len(turns) != 1 {
		t.Fatalf("the premise: a working job was offered %d times, want once", len(turns))
	}
	state = JobClosing
	rig.tick()
	if turns, _ := offers.offered(); len(turns) != 1 {
		t.Errorf("a closing job was offered for a save, %d offers in all", len(turns))
	}
}
