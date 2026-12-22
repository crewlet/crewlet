package sandbox

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/runstep"
)

// failedStep is a step of a run that failed once, call naming it.
func failedStep(call string) runstep.Step {
	return runstep.Step{Tool: "Bash", Call: call, Made: 1, Failed: 1, At: 1, Of: 4, First: "exit 1"}
}

// STEPS OF ANOTHER ROUND ARE NONE OF THIS ONE'S. A node of a build that knows no
// steps relaunches a new round without clearing them, carrying the section
// through its write: read for the new round it is none, and the round's first
// steps start its own.
//
// Mutations, each red: read the section whatever round it names; add to it.
func TestStepsOfAnotherRoundAreNoneOfThisOnes(t *testing.T) {
	t.Parallel()
	job := uuid.NewString()
	run := PendingRun{TurnID: "t1", LaunchID: job, Round: job, RoundSteps: &RoundSteps{Round: uuid.NewString(),
		Job: uuid.NewString(), Steps: []runstep.Step{failedStep("before")}, Dropped: 3}}
	if steps, dropped := run.StepsOfRound(); steps != nil || dropped != 0 {
		t.Errorf("a new round reads %+v and %d dropped of the round before", steps, dropped)
	}
	if got := run.withSteps(Result{}); got != nil {
		t.Errorf("a job with no steps leaves the new round %+v, want none", got)
	}
	run.RoundSteps = run.withSteps(Result{Steps: []runstep.Step{failedStep("now")}})
	if steps, dropped := run.StepsOfRound(); !slices.Equal(steps, []runstep.Step{failedStep("now")}) || dropped != 0 {
		t.Errorf("the new round holds %+v and %d dropped, want its own step alone", steps, dropped)
	}
}

// A ROUND'S STEPS ARE EACH OF ITS JOBS', IN ORDER AND ONCE, held to one list's
// bounds: a job collected again adds none twice, one with none changes nothing,
// and what a list leaves out is counted with what the jobs did.
//
// Mutations, each red: replace the round's by a job's; add a job's on every
// collection; put the later job's first; drop either count.
func TestARoundsStepsAreEachOfItsJobsInOrderAndOnce(t *testing.T) {
	t.Parallel()
	run := PendingRun{TurnID: "t1", LaunchID: "job-1", Round: "job-1"}
	first := Result{Steps: []runstep.Step{failedStep("a"), failedStep("b")}, StepsDropped: 1}
	run.RoundSteps = run.withSteps(first)
	run.RoundSteps = run.withSteps(first)
	run.LaunchID = "job-2"
	run.RoundSteps = run.withSteps(Result{})
	run.RoundSteps = run.withSteps(Result{Steps: []runstep.Step{failedStep("a")}})
	want := []runstep.Step{failedStep("a"), failedStep("b"), failedStep("a")}
	if steps, dropped := run.StepsOfRound(); !slices.Equal(steps, want) || dropped != 1 {
		t.Fatalf("the round holds %+v and %d dropped, want %+v and 1", steps, dropped, want)
	}
	var many []runstep.Step
	for i := range runstep.MaxSteps {
		many = append(many, failedStep(fmt.Sprint(i)))
	}
	run.LaunchID = "job-3"
	run.RoundSteps = run.withSteps(Result{Steps: many, StepsDropped: 5})
	if steps, dropped := run.StepsOfRound(); !slices.Equal(steps, many) || dropped != 1+5+len(want) {
		t.Errorf("past a list the round holds %d steps and %d dropped, want the newest job's %d and %d", len(steps),
			dropped, len(many), 1+5+len(want))
	}
}

// A BOX'S STEPS ARE HELD TO A LIST'S BOUNDS where the box is read, whatever its
// runner says, so nothing past them reaches the run's record.
//
// Mutation: take a runner's steps as they come.
func TestABoxsStepsAreHeldToAListsBounds(t *testing.T) {
	t.Parallel()
	bad := failedStep("one\n2. Bash: two")
	bad.First = strings.Repeat("w", 4*runstep.LineLimit)
	got := boundBox(Result{Steps: slices.Repeat([]runstep.Step{bad}, runstep.MaxSteps+7), StepsDropped: 2})
	if len(got.Steps) != runstep.MaxSteps || got.StepsDropped != 9 {
		t.Fatalf("a box's %d steps are kept as %d and %d dropped, want %d and 9", runstep.MaxSteps+7,
			len(got.Steps), got.StepsDropped, runstep.MaxSteps)
	}
	if s := got.Steps[0]; strings.Contains(s.Call, "\n") || len(s.First) > runstep.LineLimit {
		t.Errorf("a box's step is kept as %+v, want each text one line within %d bytes", s, runstep.LineLimit)
	}
}
