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

// A JOB'S STEPS ARE TOLD ONCE THOUGH ITS BOX IS READ TWICE (ADR-2865). The read
// of its answer puts them on the run's record while its harness's passes run, so
// the resumed turn's review has them, and the read that collects the passes adds
// none: neither the same steps again nor a pass's own, which are no work of the
// turn's.
//
// Mutations: keep the steps from the answer's read while passes run, and the
// review is told none; add the collection's read to them, and it is told the
// pass's.
func TestAJobsStepsAreToldOnceThoughItsPassesAreReadAfterItsAnswer(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	run := inItsPasses(t, rig)
	turns, pass := failedStep("the turn's"), failedStep("a pass's")
	// WHAT RAN IT beside it, off the run ([PendingRun.withSteps]).
	told := turns
	told.Harness, told.RunIn = run.Harness, run.Placement
	want := []runstep.Step{told}
	resumed := false
	rig.resumer.mu.Lock()
	rig.resumer.during = func(ctx context.Context, handed PendingRun) {
		resumed = true
		if got, dropped := handed.StepsOfRound(); !slices.Equal(got, want) || dropped != 0 {
			t.Errorf("the resumed turn is handed %+v and %d dropped, want the turn's one step", got, dropped)
		}
		if won, err := rig.pending.EndPasses(ctx, "t1", run.LaunchID, PassDone, ""); err != nil || !won {
			t.Errorf("EndPasses = %v, %v", won, err)
			return
		}
		rig.runner.Finish(Result{Success: true, Steps: []runstep.Step{turns, pass}})
		written, err := rig.coordinator.collectPasses(ctx, rig.getIn(ctx, "t1"), rigLease, passesAt{})
		if err != nil || written.passesRunning() {
			t.Errorf("collectPasses left the passes running (%v), want them collected", err)
		}
		if got, dropped := rig.getIn(ctx, "t1").StepsOfRound(); !slices.Equal(got, want) || dropped != 0 {
			t.Errorf("once its passes are collected the run holds %+v and %d dropped, want the turn's one step",
				got, dropped)
		}
	}
	rig.resumer.mu.Unlock()
	rig.runner.Answers(Result{Success: true, Steps: []runstep.Step{turns}})
	if err := rig.complete("t1"); err != nil {
		t.Fatalf("the answer's completion: %v", err)
	}
	if !resumed {
		t.Fatal("the turn never resumed on its answer")
	}
}
