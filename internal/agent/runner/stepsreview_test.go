package runner_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/agent/execstate"
	"github.com/crewlet/crewlet/internal/agent/ledger"
	"github.com/crewlet/crewlet/internal/agent/phase"
	"github.com/crewlet/crewlet/internal/agent/runner"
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
