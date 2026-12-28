package sandbox

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
)

// hosted is what w says of its node's jobs, a line for each by its turn: whether it works on, and
// whether its end is decided.
func hosted(t *testing.T, w *Waiter) []string {
	t.Helper()
	jobs, err := w.Hosted(t.Context())
	if err != nil {
		t.Fatalf("Hosted: %v", err)
	}
	said := make([]string, 0, len(jobs))
	for _, job := range jobs {
		line := job.Run.TurnID + " is over"
		if job.AtWork {
			line = job.Run.TurnID + " works"
		}
		if job.Ending {
			line += ", its end decided"
		}
		said = append(said, line)
	}
	slices.Sort(said)
	return said
}

// A NODE HOLDS WHAT ONLY ITS BOXES HOLD: a job at work, what its harness does after its turn, and
// what a job that is over came to. Nothing else of a run needs the node: another node's job, one only
// being launched, a run parked on a person, or one whose result is kept, whose resume may wait for
// hours.
//
// Mutations: list the runs of every node; take any run with a box for one that needs it; let a kept
// answer stand for what the harness does after its turn, or hold the node for what was read with its
// job; take an announced job, or a claimed one, as at work unasked.
func TestWhatANodesBoxesHoldBeforeItMayGo(t *testing.T) {
	t.Parallel()
	claimed := func(t *testing.T, rig *hostRig, run PendingRun) {
		t.Helper()
		if _, won, err := rig.pending.ClaimForResume(t.Context(), run.TurnID, CompletionTail(run.LaunchID),
			rigLease); err != nil || !won {
			t.Fatalf("ClaimForResume = %v, %v", won, err)
		}
	}
	finishing := func(t *testing.T, rig *hostRig, run PendingRun) {
		t.Helper()
		if _, won, err := rig.pending.MarkFinishing(t.Context(), run.TurnID, run.LaunchID,
			[]HarnessPass{PassMemory}, time.Hour); err != nil || !won {
			t.Fatalf("MarkFinishing = %v, %v", won, err)
		}
	}
	kept := func(t *testing.T, rig *hostRig, run PendingRun, answer bool) {
		t.Helper()
		if ok, err := rig.pending.KeepOutcome(t.Context(), run, KeptOutcome{Launch: run.LaunchID,
			Answer: answer}); err != nil || !ok {
			t.Fatalf("KeepOutcome = %v, %v", ok, err)
		}
	}
	passed := func(t *testing.T, rig *hostRig, run PendingRun) {
		t.Helper()
		finishing(t, rig, run)
		if ok, err := rig.pending.EndPasses(t.Context(), run.TurnID, run.LaunchID, PassDone, ""); err != nil || !ok {
			t.Fatalf("EndPasses = %v, %v", ok, err)
		}
		rig.runner.Finish(Result{Success: true})
	}
	for _, tc := range []struct {
		name string
		node string
		then func(t *testing.T, rig *hostRig, w *Waiter, run PendingRun)
		want []string
	}{
		{name: "a job at work", want: []string{"t1 works"}},
		{name: "another node's job", node: "node-b"},
		{name: "a job that is over and that its waiter has announced",
			then: func(t *testing.T, rig *hostRig, w *Waiter, _ PendingRun) {
				rig.runner.Finish(Result{Success: true})
				tickOnce(t, w)
			}, want: []string{"t1 is over"}},
		{name: "a job that is over and being read",
			then: func(t *testing.T, rig *hostRig, _ *Waiter, run PendingRun) {
				claimed(t, rig, run)
				rig.runner.Finish(Result{Success: true})
			}, want: []string{"t1 is over"}},
		{name: "a job claimed while it works, its box out of reach of whoever claimed it",
			then: func(t *testing.T, rig *hostRig, _ *Waiter, run PendingRun) { claimed(t, rig, run) },
			want: []string{"t1 works"}},
		{name: "a job whose result is kept, its turn's resume owed yet",
			then: func(t *testing.T, rig *hostRig, w *Waiter, run PendingRun) {
				rig.runner.Finish(Result{Success: true})
				tickOnce(t, w)
				kept(t, rig, run, false)
			}},
		{name: "a job on its way into the box of the one before it, which its turn waits for",
			then: func(t *testing.T, rig *hostRig, _ *Waiter, run PendingRun) {
				claimed(t, rig, run)
				if _, err := rig.pending.BeginLaunch(t.Context(), PendingRun{TurnID: run.TurnID,
					AgentHandle: run.AgentHandle, AgentID: run.AgentID, Role: run.Role, Harness: run.Harness,
					LaunchNode: run.LaunchNode, Continues: true}, rigLease); err != nil {
					t.Fatalf("BeginLaunch: %v", err)
				}
			}},
		{name: "a run parked on a person",
			then: func(_ *testing.T, rig *hostRig, _ *Waiter, run PendingRun) { rig.park(run.TurnID) }},
		{name: "what a harness does after its turn",
			then: func(t *testing.T, rig *hostRig, _ *Waiter, run PendingRun) { finishing(t, rig, run) },
			want: []string{"t1 works"}},
		{name: "what a harness does after its turn, whose answer is kept",
			then: func(t *testing.T, rig *hostRig, _ *Waiter, run PendingRun) {
				finishing(t, rig, run)
				kept(t, rig, run, true)
			}, want: []string{"t1 works"}},
		{name: "what a harness did after its turn, the turn's answer alone read",
			then: func(t *testing.T, rig *hostRig, _ *Waiter, run PendingRun) {
				passed(t, rig, run)
				kept(t, rig, run, true)
			}, want: []string{"t1 is over, its end decided"}},
		{name: "what a harness did after its turn, read with its job",
			then: func(t *testing.T, rig *hostRig, _ *Waiter, run PendingRun) {
				passed(t, rig, run)
				kept(t, rig, run, false)
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newHostRig(t)
			w := rig.waiter("node-a", nil)
			node := tc.node
			if node == "" {
				node = "node-a"
			}
			run := rig.launchIn("t1", Direct, node)
			if tc.then != nil {
				tc.then(t, rig, w, run)
			}
			if got := hosted(t, w); !slices.Equal(got, tc.want) {
				t.Fatalf("the node's boxes hold %q, want %q", got, tc.want)
			}
		})
	}
}

// WHAT A JOB CAME TO NEEDS ITS BOX UNTIL IT IS KEPT, whatever its run's row says of a read: the host of
// the box writes each mark as it reads, before the node that asked has the answer. A job that was read
// is over, and its box, asleep perhaps, isn't asked again. And an earlier job's result is not this one's.
//
// Mutations: take any of the three marks for the arrival of what was read; ask the box all the same;
// or go by any result kept beside the row.
func TestWhatAJobCameToHoldsItsNodeUntilItIsKept(t *testing.T) {
	t.Parallel()
	for name, read := range map[string]func(t *testing.T, rig *hostRig, run PendingRun) (bool, error){
		"how its harness ended is on the row": func(t *testing.T, rig *hostRig, run PendingRun) (bool, error) {
			t.Helper()
			return rig.pending.MarkHarnessEnd(t.Context(), run.TurnID, run.LaunchID, EndRead{End: HarnessEndOwnRun})
		},
		"its box was put to sleep": func(t *testing.T, rig *hostRig, run PendingRun) (bool, error) {
			t.Helper()
			return true, rig.pending.MarkBoxPaused(t.Context(), run.TurnID, run.LaunchID, rig.now)
		},
		"its collection was given back": func(t *testing.T, rig *hostRig, run PendingRun) (bool, error) {
			t.Helper()
			return rig.pending.ReleaseClaim(t.Context(), run.TurnID, Release{Launch: run.LaunchID,
				To: StatusRunning, Collected: true, Fence: rigLease})
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newHostRig(t)
			w := rig.waiter("node-a", nil)
			keep := func(run PendingRun) {
				t.Helper()
				if ok, err := rig.pending.KeepOutcome(t.Context(), run, KeptOutcome{Launch: run.LaunchID}); err != nil || !ok {
					t.Fatalf("KeepOutcome = %v, %v", ok, err)
				}
			}
			keep(rig.launchIn("t1", Direct, "node-a"))
			run := rig.launchIn("t1", Direct, "node-a")
			if _, won, err := rig.pending.ClaimForResume(t.Context(), "t1", CompletionTail(run.LaunchID),
				rigLease); err != nil || !won {
				t.Fatalf("ClaimForResume = %v, %v", won, err)
			}
			if ok, err := read(t, rig, run); err != nil || !ok {
				t.Fatalf("the premise: the read recorded = %v, %v", ok, err)
			}
			if got := hosted(t, w); !slices.Equal(got, []string{"t1 is over"}) {
				t.Fatalf("read, its result with nobody yet and an earlier job's kept, the node's boxes hold %q; "+
					"want the job that is over", got)
			}
			keep(run)
			if got := hosted(t, w); len(got) != 0 {
				t.Fatalf("its result kept, the node's boxes hold %q; want nothing", got)
			}
		})
	}
}

// A NODE THAT CAN'T LEARN WHETHER A RESULT IS KEPT CAN'T SAY WHAT ITS BOXES HOLD, and is asked again.
//
// Mutations: take the store's silence for a result that is kept, and the node goes with it; or for
// none, and a job somebody has read holds the node, or is cut.
func TestANodeThatCannotLearnWhatIsKeptCannotSayWhatItsBoxesHold(t *testing.T) {
	t.Parallel()
	rig := newHostRig(t)
	w := rig.waiter("node-a", nil)
	rig.launchIn("t1", Direct, "node-a")
	rig.runner.Finish(Result{Success: true})
	tickOnce(t, w)
	rig.pending.runs = &silentPart{fleetRuns: rig.pending.runs, part: coord.RunResult}
	if jobs, err := w.Hosted(t.Context()); err == nil {
		t.Fatalf("Hosted = %+v, want the store's silence", jobs)
	}
}

// A JOB WHOSE END IS DECIDED IS SAID TO BE ENDING, so nobody waits for work that no longer counts:
// one a person stopped, one past its turn's limits, one that was lost. It works on until it is ended.
//
// Mutation: leave out any of the ends, and a node waits hours for a job that its next collection ends.
func TestAJobWhoseEndIsDecidedIsSaidToBeEnding(t *testing.T) {
	t.Parallel()
	for name, decide := range map[string]func(t *testing.T, rig *hostRig, run PendingRun) (bool, error){
		"a person stopped it": func(t *testing.T, rig *hostRig, run PendingRun) (bool, error) {
			t.Helper()
			_, ok, err := rig.pending.DecideEnding(t.Context(), run.TurnID,
				Decision{License: License{WhileIn: Active, Launch: EveryLaunch}, Stop: &RunStop{By: "founder"}})
			return ok, err
		},
		"its turn's cap ended it": func(t *testing.T, rig *hostRig, run PendingRun) (bool, error) {
			t.Helper()
			return rig.pending.MarkEndedAtTurnCap(t.Context(), run.TurnID, run.LaunchID)
		},
		"its turn's time ended it": func(t *testing.T, rig *hostRig, run PendingRun) (bool, error) {
			t.Helper()
			return rig.pending.MarkEndedAtDeadline(t.Context(), run.TurnID, run.LaunchID)
		},
		"it was lost": func(t *testing.T, rig *hostRig, run PendingRun) (bool, error) {
			t.Helper()
			return rig.pending.MarkLost(t.Context(), run.TurnID, run.LaunchID,
				JobLoss{Cause: LossLaunchNodeGone, Node: "node-a", At: rig.now})
		},
		"its turn's time is up": func(t *testing.T, rig *hostRig, run PendingRun) (bool, error) {
			t.Helper()
			late := run
			late.Deadline = fleettime.StoredDeadline(rig.now.Add(-time.Second))
			if _, err := rig.pending.BeginLaunch(t.Context(), late, rigLease); err != nil {
				return false, err
			}
			err := rig.pending.AttachSandbox(t.Context(), run.TurnID, BoxRef{SandboxID: run.SandboxID,
				CommandID: "cmd-2", Placement: run.Placement, Harness: run.Harness}, rigLease)
			rig.suspend(run.TurnID)
			return true, err
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newHostRig(t)
			w := rig.waiter("node-a", nil)
			run := rig.launchIn("t1", Direct, "node-a")
			if ok, err := decide(t, rig, run); err != nil || !ok {
				t.Fatalf("the premise: the end recorded = %v, %v", ok, err)
			}
			if got, want := hosted(t, w), []string{"t1 works, its end decided"}; !slices.Equal(got, want) {
				t.Fatalf("the node's boxes hold %q, want %q", got, want)
			}
		})
	}
}

// A BOX THAT DOESN'T ANSWER HOLDS ITS NODE FOR AS LONG AS A POLL WAITS FOR IT, and no longer: the
// node can't tell whether a job works in it, and could wait for ever. One that is gone, or that this
// node can't look into, holds nothing.
//
// Mutations: take a silent box for one whose job is over, or never give it up; or wait for a box that
// is gone.
func TestABoxThatDoesNotAnswerHoldsItsNodeForAsLongAsAPollWaits(t *testing.T) {
	t.Parallel()
	rig := newHostRig(t)
	w := rig.waiter("node-a", nil)
	run := rig.launchIn("t1", Direct, "node-a")
	if ok, err := rig.pending.MarkEndedAtTurnCap(t.Context(), "t1", run.LaunchID); err != nil || !ok {
		t.Fatalf("MarkEndedAtTurnCap = %v, %v", ok, err)
	}
	rig.runner.PollErr = errors.New("the box's host doesn't answer")
	for _, at := range []struct {
		after time.Duration
		want  string
	}{
		{0, "t1 works, its end decided"},
		{ConnectGiveUp - time.Second, "t1 works, its end decided"},
		{time.Second, "t1 is over, its end decided"},
	} {
		rig.now = rig.now.Add(at.after)
		if got := hosted(t, w); !slices.Equal(got, []string{at.want}) {
			t.Fatalf("%s later the node's boxes hold %q, want %q", at.after, got, at.want)
		}
	}

	rig.runner.PollErr = nil
	if got := hosted(t, w); !slices.Equal(got, []string{"t1 works, its end decided"}) {
		t.Fatalf("a box that answers again holds %q, want its job at work", got)
	}
	rig.local.Vanish(run.SandboxID, true)
	if got := hosted(t, w); !slices.Equal(got, []string{"t1 is over, its end decided"}) {
		t.Fatalf("a box that is gone holds %q, want nothing at work", got)
	}
}

// THE CUT IS ON THE RUN'S ROW BEFORE ITS JOB IS ASKED TO END, and the job is over before the node
// goes: whoever reads the box, at whatever moment the node went, finds a job that was cut off, and
// never one that finished with half its work.
//
// Mutations: ask the job first and record it after; or return while the job still works.
func TestAStoppedNodeRecordsTheCutBeforeItEndsTheJob(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.coordinator.node = "node-a"
	run := rig.launchedBy("t1", "node-a")
	box := rig.provider.Box(run.SandboxID)
	seen := rig.watchEnd(box)
	ends := rig.runner.EndFunc
	rig.runner.EndFunc = func(ctx context.Context, box Sandbox, handle RunHandle) (EndAsk, error) {
		if lost := rig.getIn(ctx, "t1").Lost; lost != nil && lost.Cause == LossNodeStopped && lost.Node == "node-a" {
			seen.note("cut on the row")
		}
		return ends(ctx, box, handle)
	}

	if unended := rig.coordinator.EndHosted(t.Context(), []HostedJob{{Run: run, AtWork: true}}); len(unended) != 0 {
		t.Fatalf("EndHosted names %q as at work still", unended)
	}
	if got, want := seen.all(), []string{"cut on the row", "asked", "killed after 0 takes"}; !slices.Equal(got, want) {
		t.Fatalf("the job was ended in the order %q, want %q", got, want)
	}
	if state, err := rig.runner.Poll(t.Context(), box, run.Handle()); err != nil || !state.Over() {
		t.Fatalf("the job is %q (%v) once its node may go, want it over", state, err)
	}
}

// A JOB ITS NODE'S STOP CUT IS CARRIED ON, as one its engine's restart killed is: its box is read
// back, what it did is charged once, and the round goes on told what was lost and that its box is
// still there.
//
// Mutation: read it as a job that ended, or as one whose box is gone.
func TestAJobItsNodesStopCutIsCarriedOn(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	run := rig.launch("t1")
	rig.coordinator.countRun("swe", StatusRunning)
	rig.watchEnd(rig.provider.Box(run.SandboxID))
	rig.runner.EndsAs(Result{Text: "half way through", InputTokens: 900, OutputTokens: 100, JobEnd: JobEndAsked})
	if unended := rig.coordinator.EndHosted(t.Context(), []HostedJob{{Run: run, AtWork: true}}); len(unended) != 0 {
		t.Fatalf("EndHosted names %q as at work still", unended)
	}
	if err := rig.complete("t1"); err != nil {
		t.Fatalf("OnCompleted: %v", err)
	}
	requests := rig.resumer.calls()
	if len(requests) != 1 {
		t.Fatalf("the turn was resumed %d times, want once", len(requests))
	}
	if lost := requests[0].Lost; lost == nil || lost.Cause != LossNodeStopped || !lost.BoxKept || lost.Losses != 1 {
		t.Fatalf("resumed with %+v; want the node's stop, its box kept, the round's first loss", lost)
	}
	if req := requests[0]; req.Success || !strings.Contains(req.Answer, "half way through") {
		t.Errorf("resumed as success=%v, %q; want what the job did up to then, never a success", req.Success, req.Answer)
	}
	if charged := rig.accountant.total(); charged != 1000 {
		t.Errorf("charged %d tokens for the job, want its 1000", charged)
	}
}

// WHO ENDED A JOB THAT ITS NODE'S STOP CUT IS ON ITS ROW. Its script's record of being asked to end
// says neither that a cap ended it nor that the poll asked one past its harness, and the closing
// record that its kill cost is named for the kill, where one that went with its engine wrote none.
//
// Mutations: read the script's record as a cap's or the poll's; judge the gap as of a job nobody
// ended, or as of a killed one whatever lost it.
func TestAJobItsNodesStopCutWasEndedByNothingElse(t *testing.T) {
	t.Parallel()
	unsaid := Result{SpendGap: types.SpendCut, SpendGapWhy: types.SpendWhyNoResult}
	for name, tc := range map[string]struct {
		cause LossCause
		left  Result
		why   types.SpendGapWhy
	}{
		"its script went on to its end": {LossNodeStopped, Result{ScriptFinished: true, JobEnd: JobEndAsked}, ""},
		"its script was killed with it": {LossNodeStopped, unsaid, types.SpendWhyJobKilled},
		"it went with its engine":       {LossEngineRestarted, unsaid, types.SpendWhyNoResult},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newCoordRig(t)
			run := rig.launch("t1")
			if ok, err := rig.pending.MarkLost(t.Context(), "t1", run.LaunchID,
				JobLoss{Cause: tc.cause, At: rig.now}); err != nil || !ok {
				t.Fatalf("MarkLost = %v, %v", ok, err)
			}
			rig.runner.EndsAs(tc.left)
			result, ended, err := rig.coordinator.readBox(t.Context(), rig.get("t1"), BoxReadCollect)
			if err != nil {
				t.Fatalf("readBox: %v", err)
			}
			if ended || result.AskedPastHarness || result.SpendGapWhy != tc.why {
				t.Errorf("read as ended by a cap or the poll: %t, as asked past its harness: %t, its spend short for %q; "+
					"want neither, and %q", ended, result.AskedPastHarness, result.SpendGapWhy, tc.why)
			}
		})
	}
}

// A JOB ITS NODE WENT WITHOUT ENDING IS ENDED BY WHOEVER READS IT. The cut is on the row and the
// node was killed before the job was asked: its next engine's waiter announces the run again, though
// its job works, and the collection ends the job before it reads its box. It is a job cut off by its
// node still, never one the engine's poll had asked to end.
//
// Mutations: poll such a job as a running one, and nobody ever reads it; or read its box while the
// job works on in it.
func TestAJobItsNodeWentWithoutEndingIsEndedByWhoeverReadsIt(t *testing.T) {
	t.Parallel()
	for name, unanswered := range map[string]bool{"its box answers": false, "its job can't be asked after": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newCoordRig(t)
			run := rig.launch("t1")
			rig.coordinator.countRun("swe", StatusRunning)
			if ok, err := rig.pending.MarkLost(t.Context(), "t1", run.LaunchID,
				JobLoss{Cause: LossNodeStopped, At: rig.now}); err != nil || !ok {
				t.Fatalf("MarkLost = %v, %v", ok, err)
			}
			if unanswered {
				rig.runner.PollErr = errors.New("the box doesn't say")
			}
			if fired := rig.tick(); fired != 1 {
				t.Fatalf("announced %d completions for the job left at work, want 1", fired)
			}
			if rig.get("t1").Launch.EndedPastHarness {
				t.Error("the job is recorded as one that outlived its harness, want its node's stop alone")
			}
			rig.runner.PollErr = nil
			seen := rig.watchEnd(rig.provider.Box(run.SandboxID))
			rig.runner.EndsAs(Result{Text: "half way through", JobEnd: JobEndAsked})
			rig.runner.CollectFunc = func(context.Context) error {
				seen.note("read")
				return nil
			}
			if err := rig.complete("t1"); err != nil {
				t.Fatalf("OnCompleted: %v", err)
			}
			asked, read := seen.first("asked"), seen.first("read")
			if asked < 0 || read < 0 || asked > read {
				t.Fatalf("the collection went %q, want the job ended before its box is read", seen.all())
			}
			requests := rig.resumer.calls()
			if len(requests) != 1 || requests[0].Lost == nil || requests[0].Lost.Cause != LossNodeStopped {
				t.Fatalf("resumed with %+v; want the node's stop", requests)
			}
		})
	}
}

// A JOB WHOSE CUT CAN'T BE RECORDED WORKS ON: ended without it, its half-done work would be read as
// its round's result. The caller asks again.
//
// Mutation: end the job whatever the record answered.
func TestAJobWhoseCutIsNotRecordedWorksOn(t *testing.T) {
	t.Parallel()
	for name, prepare := range map[string]func(t *testing.T, rig *coordRig, run PendingRun){
		"the store is silent": func(t *testing.T, rig *coordRig, _ PendingRun) {
			t.Helper()
			rig.coordinator.pending = &refusingStore{inner: rig.pending, refuse: refusals("MarkLost")}
		},
		"somebody is reading it": func(t *testing.T, rig *coordRig, run PendingRun) {
			t.Helper()
			if _, won, err := rig.pending.ClaimForResume(t.Context(), "t1", CompletionTail(run.LaunchID),
				rigLease); err != nil || !won {
				t.Fatalf("ClaimForResume = %v, %v", won, err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newCoordRig(t)
			run := rig.launch("t1")
			prepare(t, rig, run)
			seen := rig.watchEnd(rig.provider.Box(run.SandboxID))
			rig.coordinator.EndHosted(t.Context(), []HostedJob{{Run: run, AtWork: true}})
			if got := seen.all(); len(got) != 0 {
				t.Fatalf("the job was ended (%q) with nothing on its row to say so", got)
			}
			if lost := rig.get("t1").Lost; lost != nil {
				t.Fatalf("the row records %+v", *lost)
			}
		})
	}
}

// A JOB READ AS ITS NODE MADE READY TO GO IS LEFT ALONE: its result is kept, so nothing is cut, and
// nothing is said of it.
//
// Mutations: record the cut whatever is kept; end the job all the same; or warn of it as of a store
// that didn't answer.
func TestAJobReadAsItsNodeMadeReadyToGoIsNotCut(t *testing.T) {
	logs := captureLogs(t)
	rig := newCoordRig(t)
	run := rig.launch("t1")
	rig.runner.Finish(Result{Success: true, Text: "fixed the flake"})
	until := heldBack(t, rig)
	seen := rig.watchEnd(rig.provider.Box(run.SandboxID))
	if unended := rig.coordinator.EndHosted(t.Context(), []HostedJob{{Run: run, AtWork: true}}); len(unended) != 0 {
		t.Fatalf("EndHosted names %q as at work still", unended)
	}
	if ends, lost := seen.all(), rig.get("t1").Lost; len(ends) != 0 || lost != nil {
		t.Fatalf("the job was ended (%q) and lost as %+v; want it left alone", ends, lost)
	}
	if said := logs.String(); strings.Contains(said, "sandbox_hosted_job_uncut") {
		t.Errorf("the log warns of the job:\n%s", said)
	}
	if got := resumedAfter(t, rig, until); got.Lost != nil || got.Ended.Text != "fixed the flake" {
		t.Errorf("resumed with %+v, its job lost as %+v; want what the job came to", got.Ended, got.Lost)
	}
}

// WHAT A HARNESS DOES AFTER ITS TURN IS CUT AS ITS OWN LIMIT WOULD CUT IT: the turn's answer is out
// already and stands, so nothing is lost and no round is done again.
//
// Mutation: record the job as lost.
func TestAPassAfterTheTurnIsCutWithItsNodesStop(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	launched := rig.launch("t1")
	if _, won, err := rig.pending.MarkFinishing(t.Context(), "t1", launched.LaunchID, []HarnessPass{PassMemory},
		time.Hour); err != nil || !won {
		t.Fatalf("MarkFinishing = %v, %v", won, err)
	}
	seen := rig.watchEnd(rig.provider.Box(launched.SandboxID))
	if unended := rig.coordinator.EndHosted(t.Context(), []HostedJob{{Run: rig.get("t1"), AtWork: true}}); len(unended) != 0 {
		t.Fatalf("EndHosted names %q as at work still", unended)
	}
	row := rig.get("t1")
	if p := row.JobPasses(); p == nil || p.Over != PassCut || p.Why != passesForStop || row.Lost != nil {
		t.Fatalf("the row records the passes %+v and the loss %+v; want them cut by the node's stop, and nothing lost",
			row.JobPasses(), row.Lost)
	}
	if seen.first("asked") < 0 {
		t.Fatalf("the job was left at work: %q", seen.all())
	}
}

// ONLY WHAT WORKS IS ENDED, and one whose end is decided is ended with nothing more to record: its
// row says already why.
//
// Mutations: end a job that is over, or record a node's stop over a person's.
func TestAJobThatIsEndingIsEndedAsItsRowSays(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	over, ending := rig.launch("t1"), rig.launch("t2")
	if ok, err := rig.pending.MarkEndedAtTurnCap(t.Context(), "t2", ending.LaunchID); err != nil || !ok {
		t.Fatalf("MarkEndedAtTurnCap = %v, %v", ok, err)
	}
	var asked []string
	rig.runner.EndFunc = func(_ context.Context, box Sandbox, _ RunHandle) (EndAsk, error) {
		asked = append(asked, box.ID())
		rig.runner.EndJobIn(box)
		return EndAsked, nil
	}
	rig.coordinator.EndHosted(t.Context(), []HostedJob{{Run: over}, {Run: rig.get("t2"), AtWork: true, Ending: true}})
	if !slices.Equal(asked, []string{ending.SandboxID}) {
		t.Fatalf("asked %q to end, want the job at work alone", asked)
	}
	if lost := rig.get("t2").Lost; lost != nil {
		t.Fatalf("a job its turn's cap ended is recorded as lost: %+v", *lost)
	}
}

// A JOB THAT SURVIVES ITS KILL IS NAMED, for its caller to go without it rather than ask for ever.
//
// Mutation: take every job for ended.
func TestAJobThatCannotBeEndedIsNamed(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig := newCoordRig(t)
		run := rig.launch("t1")
		rig.runner.EndFunc = func(context.Context, Sandbox, RunHandle) (EndAsk, error) { return EndAsked, nil }
		got := rig.coordinator.EndHosted(t.Context(), []HostedJob{{Run: run, AtWork: true}})
		if !slices.Equal(got, []string{run.LaunchID}) {
			t.Fatalf("EndHosted names %q, want the job that works on, %q", got, run.LaunchID)
		}
	})
}

// A JOB ITS NODE HAS JUST ENDED IS ANNOUNCED WITHIN SECONDS, not at the waiter's next pass: the node
// that takes its seat reads the box while this one is still there to be asked.
//
// Mutation: follow only the nudges of a run that submitted its work.
func TestAJobItsNodeHasEndedIsAnnouncedAtOnce(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig := newHostRig(t)
		run := rig.launchIn("t1", Direct, "node-a")
		w := rig.startedWaiter("node-a")
		synctest.Wait()
		w.Nudge(Nudge{TurnID: "t1", LaunchID: run.LaunchID, Why: NudgeEnded})
		synctest.Wait()
		if got := rig.announced(); len(got) != 0 {
			t.Fatalf("announced %q while its job works", got)
		}
		rig.runner.Finish(Result{})
		time.Sleep(nudgeFirstGap)
		synctest.Wait()
		if got := rig.announced(); !slices.Equal(got, []string{"t1"}) {
			t.Fatalf("announced %q a second after its job ended, want t1", got)
		}
	})
}
