package sandbox

import (
	"encoding/json"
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
		Job: uuid.NewString(), Steps: []KeptStep{{Step: failedStep("before")}}, Dropped: 3}}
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

// A LATER BUILD'S KEYS IN A ROUND'S STEPS RIDE THIS BUILD'S WRITES, of the row as
// it stands and of one another job's steps join: in a mixed fleet a node of this
// build writes the row whole, so a key it does not know survives only where its
// decode kept it, and is weighed in the list's bound.
//
// Mutations, each red: drop either codec; start the round's section over for
// another job; weigh a step without what a later build says of it.
func TestARoundsStepsKeepALaterBuildsKeysThroughThisBuildsWrites(t *testing.T) {
	t.Parallel()
	run := PendingRun{TurnID: "t1", LaunchID: "job-2", Round: "r-1"}
	raw := `{"round":"r-1","job":"job-1","steps":[{"tool":"Bash","call":"make","made":2,"failed":1,"worked":true,` +
		`"at":3,"of":9,"first":"exit 1","later":"9.9"}],"dropped":1,"read":"whole"}`
	if err := json.Unmarshal([]byte(raw), &run.RoundSteps); err != nil {
		t.Fatal(err)
	}
	want := runstep.Step{Tool: "Bash", Call: "make", Made: 2, Failed: 1, Worked: true, At: 3, Of: 9, First: "exit 1"}
	if steps, dropped := run.StepsOfRound(); !slices.Equal(steps, []runstep.Step{want}) || dropped != 1 {
		t.Fatalf("the round decodes as %+v and %d dropped, want %+v and 1", steps, dropped, want)
	}
	carried := func(held *RoundSteps) (read, later string) {
		t.Helper()
		written, err := json.Marshal(held)
		if err != nil {
			t.Fatal(err)
		}
		var back struct {
			Read  string `json:"read"`
			Steps []struct {
				Later string `json:"later"`
			} `json:"steps"`
		}
		if err := json.Unmarshal(written, &back); err != nil {
			t.Fatal(err)
		}
		return back.Read, back.Steps[0].Later
	}
	if read, later := carried(run.RoundSteps); read != "whole" || later != "9.9" {
		t.Errorf("this build writes the section's key as %q and its step's as %q, want both as they were", read, later)
	}
	joined := run.withSteps(Result{Steps: []runstep.Step{failedStep("a")}})
	if read, later := carried(joined); read != "whole" || later != "9.9" || len(joined.Steps) != 2 {
		t.Errorf("another job's step makes %+v, want it beside the step and the keys that were there", joined)
	}
	run.RoundSteps.Steps[0].Extra["later"], _ = json.Marshal(strings.Repeat("9", runstep.MaxListBytes))
	if joined = run.withSteps(Result{Steps: []runstep.Step{failedStep("a")}}); len(joined.Steps) != 1 || joined.Dropped != 2 {
		t.Errorf("a step past the list's bound with its keys leaves %d steps and %d dropped, want the newer alone and 2",
			len(joined.Steps), joined.Dropped)
	}
}

// A STEP SAYS WHAT RAN IT, each job's its own: a round carried on may run as
// another harness, in another kind of box, and a tool's name and its failure's
// words mean what that harness makes of them.
//
// Mutations, each red: leave out what ran a step; say the round's first job's of
// every job; say the newest job's of them all.
func TestAStepSaysWhatRanItEachJobItsOwn(t *testing.T) {
	t.Parallel()
	run := PendingRun{TurnID: "t1", LaunchID: "job-1", Round: "job-1", Harness: "claude-code", Placement: "container"}
	run.RoundSteps = run.withSteps(Result{Steps: []runstep.Step{failedStep("a")}, HarnessVersion: "2.1.310"})
	run.LaunchID, run.Harness, run.Placement = "job-2", "codex", "direct"
	own := Result{Steps: []runstep.Step{failedStep("b")}}
	run.RoundSteps = run.withSteps(own)
	first, second := failedStep("a"), failedStep("b")
	first.Harness, first.Release, first.RunIn = "claude-code", "2.1.310", "container"
	second.Harness, second.RunIn = "codex", "direct"
	if got, _ := run.StepsOfRound(); !slices.Equal(got, []runstep.Step{first, second}) {
		t.Errorf("the round's steps are %+v\nwant %+v", got, []runstep.Step{first, second})
	}
	if own.Steps[0] != failedStep("b") {
		t.Errorf("the job's own result reads %+v after the record took its step in", own.Steps[0])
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
