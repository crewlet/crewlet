package sandbox

import (
	"context"
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/runstep"
)

// A ROUND'S REVIEW IS TOLD THE STEPS OF EVERY JOB OF IT, however the round was
// carried on: a job that asks a person parks with its steps on the run's record,
// and the turn a later job resumes, finished or lost with its host, is handed
// both jobs', which the record holds while the turn runs, for the job after. A
// new round starts with none.
//
// Mutations, each red: leave the steps off the park, or off the resuming turn's
// record; leave them off a lost job's; keep them for a new round.
func TestARoundsReviewIsToldTheStepsOfEveryJobOfIt(t *testing.T) {
	t.Parallel()
	for name, end := range map[string]func(*coordRig, Result){
		"its last job finished": func(r *coordRig, res Result) { r.runner.Finish(res) },
		"its last job lost":     func(r *coordRig, res Result) { r.runner.Lose(res) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newCoordRig(t)
			ctx := t.Context()
			first := rig.launch("t1")
			// WHAT RAN IT beside each, off the run ([PendingRun.withSteps]).
			step := func(call string) runstep.Step {
				s := failedStep(call)
				s.Harness, s.RunIn = first.Harness, first.Placement
				return s
			}
			held := func(ctx context.Context) []runstep.Step {
				steps, _ := rig.getIn(ctx, "t1").StepsOfRound()
				return steps
			}
			rig.ask("t1", Ask{Question: "which branch?", To: AskToRequester, Decision: choosing("which branch?")})
			rig.runner.Finish(Result{Steps: []runstep.Step{failedStep("before the question")}})
			payload, ev := rig.completion("t1")
			if err := rig.coordinator.OnCompleted(ctx, payload, ev); err != nil {
				t.Fatalf("OnCompleted: %v", err)
			}
			if got := held(ctx); !slices.Equal(got, []runstep.Step{step("before the question")}) {
				t.Fatalf("the parked run holds %+v, want its job's step", got)
			}

			relaunch := first
			relaunch.Continues = true
			if _, err := rig.pending.BeginLaunch(ctx, relaunch, rigLease); err != nil {
				t.Fatalf("BeginLaunch: %v", err)
			}
			if err := rig.pending.AttachSandbox(ctx, "t1", BoxRef{SandboxID: first.SandboxID, CommandID: "cmd-2",
				Harness: "claude-code", PauseTTLSec: DefaultPauseTTL.Seconds()}, rigLease); err != nil {
				t.Fatalf("AttachSandbox: %v", err)
			}
			rig.suspend("t1")
			var during []runstep.Step
			rig.resumer.mu.Lock()
			rig.resumer.during = func(ctx context.Context, _ PendingRun) { during = held(ctx) }
			rig.resumer.mu.Unlock()
			end(rig, Result{Steps: []runstep.Step{failedStep("after the answer")}})
			if fired := rig.tick(); fired != 1 {
				t.Fatalf("announced %d completions for the second job, want 1", fired)
			}
			payload, ev = rig.completion("t1")
			if err := rig.coordinator.OnCompleted(ctx, payload, ev); err != nil {
				t.Fatalf("OnCompleted: %v", err)
			}
			want := []runstep.Step{step("before the question"), step("after the answer")}
			calls := rig.resumer.calls()
			if len(calls) != 1 {
				t.Fatalf("resumed %d times, want once", len(calls))
			}
			if got, _ := calls[0].Run.StepsOfRound(); !slices.Equal(got, want) {
				t.Errorf("the resuming turn is handed %+v, want both jobs' steps %+v", got, want)
			}
			if !slices.Equal(during, want) {
				t.Errorf("while the turn ran its run held %+v, want both jobs' steps %+v", during, want)
			}

			next := first
			next.Continues = false
			if _, err := rig.pending.BeginLaunch(ctx, next, rigLease); err != nil {
				t.Fatalf("BeginLaunch: %v", err)
			}
			if got := rig.get("t1").RoundSteps; got != nil {
				t.Errorf("a new round starts with %+v of the round before", got)
			}
		})
	}
}
