package runner_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/agent/execstate"
	"github.com/crewlet/crewlet/internal/agent/ledger"
	"github.com/crewlet/crewlet/internal/agent/phase"
	"github.com/crewlet/crewlet/internal/agent/runner"
	"github.com/crewlet/crewlet/internal/agent/turn"
	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/providers/llm/llmtest"
)

// A COLLECTED ROUND CARRIES ITS BROWSER HOLDS TO ITS REVIEW. A take holds the
// run off its browser once it reaches the box, so what happened there then is
// in none of the round's calls: the holds ride the run's record (sandbox's
// BrowserHolds, via the engine's RunRecord) into the Work the reviewer is
// handed, with the count the record dropped, and the reviewer is told who had
// control and when beside the log, and of a hand-back what the person said
// they did.
//
// Mutations, each red: leave the holds off the Work finishWork builds, or its
// dropped count; leave them off the ReviewInput Review builds; leave a
// hand-back's result off what Review hands the prompt.
func TestACollectedRoundCarriesItsBrowserHoldsToItsReview(t *testing.T) {
	t.Parallel()
	from := time.Date(2026, 12, 5, 14, 5, 0, 0, time.UTC)
	holds := []turn.BrowserHold{{Seat: "jane", From: from, To: from.Add(4 * time.Minute),
		EndedBy: coord.ControlReleased}, {Seat: "ana", From: from.Add(5 * time.Minute), To: from.Add(7 * time.Minute),
		EndedBy: coord.ControlHandedBack, Result: browser.HandBackDone}, {Seat: "kim", From: from.Add(10 * time.Minute)}}
	r, _ := buildWith(t, []phase.Entry{{Key: "default", Provider: &scriptedProvider{}}}, buildOpts{
		resume: &runner.Resume{
			State:  execstate.State{Version: execstate.Version, Round: 1},
			Answer: "checked the deploy page once jane let the browser go",
			Bridged: []runner.BridgedCall{
				{Call: ledger.Call{Name: "browser_navigate", Result: "navigated"}},
				{Call: ledger.Call{Name: runner.SubmitWorkTool, Args: map[string]any{
					"outcome": "delivered", "summary": "checked the deploy page",
					"deliveries": []any{"browser_navigate"},
				}}},
			},
			Run: runner.RunRecord{Harness: "claude-code", SandboxID: "box-7", BrowserHolds: holds,
				BrowserHoldsDropped: 3},
		},
	})
	work, _, err := r.Resume(t.Context(), nil)
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if !slices.Equal(work.BrowserHolds, holds) || work.BrowserHoldsDropped != 3 {
		t.Errorf("the round's work carries %+v and %d dropped, want the holds its record names and 3",
			work.BrowserHolds, work.BrowserHoldsDropped)
	}

	reviewer, prov, _ := fixture(t, &scriptedProvider{
		review: []llmtest.Response{submitCall(t, runner.SubmitReviewTool, `{"decision":"done"}`)},
	})
	if _, err := reviewer.Review(t.Context(), 1, work, nil); err != nil {
		t.Fatalf("Review: %v", err)
	}
	system := prov.requestsFor("review")[0].Messages[0].Content
	for _, want := range []string{"## People who used the agent's browser",
		"- jane had control from 14:05 to 14:09 UTC, and let it go.",
		"- ana had control from 14:10 to 14:12 UTC, and handed it back, saying they did what they took it for.",
		"- kim had control from 14:15 UTC until the job ended.", "- (and 3 earlier holds)"} {
		if !strings.Contains(system, want) {
			t.Errorf("the reviewer is not told %q:\n%s", want, system)
		}
	}
}
