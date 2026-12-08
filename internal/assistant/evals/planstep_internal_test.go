package evals

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/assistant"
	"github.com/crewlet/crewlet/internal/assistant/wire"
)

// A CASE ASKS ABOUT A PLAN STEP AS THE DASHBOARD DOES, or is refused before
// it runs: on a plan an earlier turn started, with an act that asks, with no
// question of the person's beside it, and the runner's own acts only on a
// plan started with Let Ask Crewlet do it. A claim or a release is the
// dashboard runner's, which no case plays.
//
// Mutation: drop any one of these checks, and its row passes.
func TestAPlanStepCaseAsksOnlyWhatTheDashboardAsks(t *testing.T) {
	t.Parallel()
	earlier := []CaseEarlier{{Question: "Cap the release agent.", Script: []CaseRound{{Say: "Planned."}}}}
	auto := []CaseMove{{Move: assistant.PlanChooseMode, Mode: wire.PlanAuto}}
	ask := func(act wire.PlanAct) *CasePlanStep { return &CasePlanStep{Step: "cap", Act: act} }
	for _, tc := range []struct {
		name string
		c    Case
		want string
	}{
		{"the person's Prepare, walked through", Case{Earlier: earlier, PlanStep: ask(wire.PlanActPrepare)}, ""},
		{"the runner's question, on a plan it runs",
			Case{Earlier: earlier, Moves: auto, PlanStep: ask(wire.PlanActAsk)}, ""},
		{"no plan to ask about", Case{PlanStep: ask(wire.PlanActPrepare)}, "plan_step: a step is asked about"},
		{"no step", Case{Earlier: earlier, PlanStep: &CasePlanStep{Act: wire.PlanActPrepare}},
			"plan_step.step"},
		{"an act that asks nothing",
			Case{Earlier: earlier, Moves: auto, PlanStep: ask(wire.PlanActBrowser)}, "plan_step.act"},
		{"the runner's question on a plan walked through",
			Case{Earlier: earlier, PlanStep: ask(wire.PlanActAsk)}, "plan_step.act"},
		{"a question of the person's beside it",
			Case{Earlier: earlier, Question: "Prepare it.", PlanStep: ask(wire.PlanActPrepare)}, "question:"},
		{"a browser step beside it",
			Case{Earlier: earlier, Moves: auto, BrowserStep: "cap", PlanStep: ask(wire.PlanActPrepare)},
			"never both"},
		{"a claim played as a move", Case{Earlier: earlier, Question: "Go on.",
			Moves: []CaseMove{{Move: assistant.PlanClaimStep, Step: "cap"}}}, "no case plays"},
		{"a release played as a move", Case{Earlier: earlier, Question: "Go on.",
			Moves: []CaseMove{{Move: assistant.PlanReleaseStep, Step: "cap"}}}, "no case plays"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.c.Expect = Expect{State: "completed"}
			err := tc.c.Validate()
			switch {
			case tc.want == "" && err != nil:
				t.Fatalf("refused: %v", err)
			case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
				t.Fatalf("got %v, want a refusal naming %q", err, tc.want)
			}
		})
	}
}
