package runner_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/agent/execstate"
	"github.com/crewlet/crewlet/internal/agent/ledger"
	"github.com/crewlet/crewlet/internal/agent/phase"
	"github.com/crewlet/crewlet/internal/agent/runner"
	"github.com/crewlet/crewlet/internal/agent/turn"
	"github.com/crewlet/crewlet/internal/providers/llm/llmtest"
	"github.com/crewlet/crewlet/internal/runstep"
)

// A COLLECTED ROUND CARRIES THE STEPS THAT WENT WRONG IN ITS RUN TO ITS REVIEW.
// What a run did in its own shell is in none of the round's calls, so its failed
// and repeated steps ride the run's record (sandbox's RoundSteps, via the
// engine's RunRecord) into the Work the reviewer is handed, with how many the
// record left out, and the reviewer is told them beside the log.
//
// Mutations, each red: leave the steps off the Work finishWork builds, or the
// count of the ones left out; leave them off the ReviewInput Review builds.
func TestACollectedRoundCarriesItsFailedStepsToItsReview(t *testing.T) {
	t.Parallel()
	steps := []runstep.Step{{Tool: "Bash", Call: "go test ./...", Made: 2, Failed: 2, At: 9, Of: 12,
		First: "exit code 1: --- FAIL: TestA", Last: "FAIL a 0.1s"}}
	r, _ := buildWith(t, []phase.Entry{{Key: "default", Provider: &scriptedProvider{}}}, buildOpts{
		resume: &runner.Resume{
			State:  execstate.State{Version: execstate.Version, Round: 1},
			Answer: "fixed the flake; the suite is green",
			Bridged: []runner.BridgedCall{
				{Call: ledger.Call{Name: runner.SubmitWorkTool, Args: map[string]any{
					"outcome": "delivered", "summary": "fixed the flake",
				}}},
			},
			Run: runner.RunRecord{Harness: "claude-code", SandboxID: "box-7", Steps: steps, StepsDropped: 3},
		},
	})
	work, _, err := r.Resume(t.Context(), nil)
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if !slices.Equal(work.Steps, steps) || work.StepsDropped != 3 {
		t.Errorf("the round's work carries %+v and %d dropped, want the steps its record names and 3", work.Steps,
			work.StepsDropped)
	}

	reviewer, prov, _ := fixture(t, &scriptedProvider{
		review: []llmtest.Response{submitCall(t, runner.SubmitReviewTool, `{"decision":"done"}`)},
	})
	if _, err := reviewer.Review(t.Context(), 1, work, nil); err != nil {
		t.Fatalf("Review: %v", err)
	}
	system := prov.requestsFor("review")[0].Messages[0].Content
	for _, want := range []string{"## Steps that failed or repeated", "1. Bash: go test ./...",
		"failed all 2 times it was made, last failed at call 9 of its run's 12",
		"first line: exit code 1: --- FAIL: TestA", "last line: FAIL a 0.1s", "(and 3 earlier steps)"} {
		if !strings.Contains(system, want) {
			t.Errorf("the reviewer is not told %q:\n%s", want, system)
		}
	}
}

// A REVIEW'S MARKS ARE KEPT WITH IT, AND NEVER COST IT ITS DECISION (ADR-2982).
// Each is kept on the review's record with the step it is of; one in any other
// form is left out, and the decision beside it stands in the reviewer's first
// request. Sent back for a mark, a review spends its few requests on what is
// only evidence, and then the turn a whole round.
//
// Mutations, each red: hold the marks to their declared type, as every other
// argument is ([structured.Tool.Dropping]); give the submission a typed list of
// them; decode them with the decision; keep them on no record.
func TestAReviewsMarksNeverCostItItsDecision(t *testing.T) {
	t.Parallel()
	steps := []runstep.Step{
		{Tool: "Bash", Call: "gh pr create", Made: 3, Failed: 3, At: 4, Of: 9, First: "exit code 127: gh: command not found"},
		{Tool: "Bash", Call: "make test", Made: 2, Failed: 1, Worked: true, At: 6, Of: 9, First: "exit code 2"},
	}
	const read = `{"step":1,"cause":"setup","why":"gh is not in the box"}`
	kept := []runstep.Mark{runstep.NewMark(steps[0], runstep.CauseSetup, "gh is not in the box")}
	for name, c := range map[string]struct {
		marks string
		want  []runstep.Mark
	}{
		"as asked for":              {`[` + read + `]`, kept},
		"none":                      {`[]`, nil},
		"words":                     {`"step 1 is the setup's"`, nil},
		"one, in no list":           {read, nil},
		"one of them words":         {`["step 2 is fine",` + read + `]`, kept},
		"a step in words":           {`[{"step":"the second","cause":"agent","why":"x"},` + read + `]`, kept},
		"a number past any other":   {`[{"step":1e400,"cause":"agent","why":"x"},` + read + `]`, kept},
		"a step it was not shown":   {`[{"step":3,"cause":"setup","why":"x"},{"step":0,"cause":"setup","why":"x"}]`, nil},
		"a cause of its own":        {`[{"step":2,"cause":"network","why":"x"},` + read + `]`, kept},
		"a reason that is no words": {`[{"step":1,"cause":"setup","why":["gh"]}]`, []runstep.Mark{runstep.NewMark(steps[0], runstep.CauseSetup, "")}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			prov, pub := &scriptedProvider{review: []llmtest.Response{submitCall(t, runner.SubmitReviewTool,
				`{"decision":"done","marks":`+c.marks+`}`)}}, newCapture()
			r, _ := buildWith(t, []phase.Entry{{Key: "default", Provider: prov}}, buildOpts{pub: pub})
			review, err := r.Review(t.Context(), 1, turn.Work{Steps: steps}, nil)
			if err != nil {
				t.Fatalf("Review: %v", err)
			}
			record := completedPhase(t, pub, "review")
			if review.Decision != phase.Done || record.RescueFired || len(prov.requestsFor("review")) != 1 {
				t.Errorf("the review decided %q (rescued %t) in %d requests, want its own done in one", review.Decision,
					record.RescueFired, len(prov.requestsFor("review")))
			}
			if !slices.Equal(record.StepMarks, c.want) {
				t.Errorf("the record holds the marks %+v\nwant %+v", record.StepMarks, c.want)
			}
		})
	}
}
