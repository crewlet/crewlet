package assistant_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/assistant/assistanttest"
	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/assistant/evals"
	"github.com/crewlet/crewlet/internal/iam"
)

// planWords is the engine's sentence a goal left without its plan is handed
// back with.
const planWords = "This goal takes several steps: draw it as a plan with start_plan"

// goalRig runs one turn of rounds with the link and plan tools, and answers
// what each run read, the turn's audit record, and its stream.
func goalRig(t *testing.T, rounds ...evals.Round) (requests []string, audit, stream string) {
	t.Helper()
	person := evals.Person("ada", "ada", iam.GrantAdmin)
	f := assistanttest.NewRig(t, evals.RigOptions{
		Tools: []catalog.Tool{assistanttest.Tool(t, catalog.OpenOutsideTool),
			assistanttest.Tool(t, catalog.StartPlanTool)},
		Person: &person, Rounds: rounds})
	accepted, err := f.Ask("plan", "The deploy of acme/web needs EXPERIMENT_FLAG set to variant.", nil)
	if err != nil {
		t.Fatal(err)
	}
	frames, _ := json.Marshal(f.Follow(accepted.TurnID, 0))
	for _, r := range f.Model.Requests() {
		if r.Tools == nil {
			continue
		}
		var said []string
		for _, m := range r.Messages {
			said = append(said, m.Content)
		}
		requests = append(requests, strings.Join(said, "\n"))
	}
	published, ok := f.Audit.Await(1, auditWait)
	if !ok {
		t.Fatal("the turn published no audit record")
	}
	raw, _ := json.Marshal(published)
	return requests, string(raw), string(frames)
}

var home = map[string]any{"integration": "github", "root": "home"}

// A SINGLE STEP IS NEVER HANDED BACK FOR A PLAN: a link and the one thing to
// do there, even walked ("then click Settings"), is an answer as it stands.
// Mutation: flag every linked answer, or read a page walk as a second step,
// and this fails.
func TestASingleStepAnswerGetsNoPlanRound(t *testing.T) {
	t.Parallel()
	for _, answer := range []string{
		"Add EXPERIMENT_FLAG with the value variant on the page the card opens.",
		"Open the card's page, then click New repository variable and add EXPERIMENT_FLAG.",
	} {
		requests, audit, _ := goalRig(t, evals.Call("c1", catalog.OpenOutsideTool, home), evals.Say(answer))
		if len(requests) != 1 || strings.Contains(audit, "plan_missed") {
			t.Errorf("%q: %d runs, audit %s, want one run and no miss", answer, len(requests), audit)
		}
	}
}

// A GOAL LEFT WITHOUT ITS PLAN IS HANDED BACK ONCE: a linked step that tells
// the person to verify it later reads the engine's sentence, the person never
// does, and the plan it then draws clears the miss; one that stays is
// recorded. Mutation: skip the plan review, review twice, or record a miss a
// plan cleared, and this fails.
func TestAGoalLeftWithoutItsPlanGetsOneRound(t *testing.T) {
	t.Parallel()
	laterCheck := "Add EXPERIMENT_FLAG on the card's page. The next deploy will pick it up; check its log to make sure."
	plan := map[string]any{"title": "Set EXPERIMENT_FLAG", "steps": []any{
		map[string]any{"id": "review", "title": "Look at the release agent's budget", "kind": "crewlet",
			"open": map[string]any{"screen": "budgets"}}}}
	requests, audit, stream := goalRig(t,
		evals.Call("c1", catalog.OpenOutsideTool, home), evals.Say(laterCheck),
		evals.Call("c2", catalog.StartPlanTool, plan), evals.Say("The plan carries the check."))
	if len(requests) != 2 || strings.Contains(requests[0], planWords) || !strings.Contains(requests[1], planWords) {
		t.Fatalf("%d runs, want the second the first to read the plan sentence", len(requests))
	}
	if strings.Contains(stream, planWords) {
		t.Error("the person was shown the engine's correction")
	}
	if strings.Contains(audit, "plan_missed") {
		t.Errorf("a plan drawn after the correction recorded a miss: %s", audit)
	}
	_, audit, _ = goalRig(t, evals.Call("c1", catalog.OpenOutsideTool, home), evals.Say(laterCheck),
		evals.Say("It is one step: the variable is all there is to do."))
	if !strings.Contains(audit, `"plan_missed":true`) {
		t.Errorf("audit = %s, want the miss that stayed recorded", audit)
	}
}

// ONE REVIEW ROUND CARRIES BOTH MISSES: an answer that walks a vendor in words
// and leaves a later check reads the link sentence and the plan sentence
// together, in one round. Mutation: review each in its own round.
func TestOneReviewRoundCarriesTheLinkAndThePlan(t *testing.T) {
	t.Parallel()
	requests, _, _ := goalRig(t, evals.Call("c1", catalog.OpenOutsideTool, home),
		evals.Say("In GitHub open acme/web, then Settings, Secrets and variables, Actions. Then check the deploy log."),
		evals.Say("Noted."))
	if len(requests) != 2 || !strings.Contains(requests[1], planWords) {
		t.Fatalf("%d runs, want one correction round carrying the plan sentence", len(requests))
	}
}
