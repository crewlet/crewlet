package assistant_test

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/assistant"
	"github.com/crewlet/crewlet/internal/assistant/assistanttest"
	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/assistant/evals"
	"github.com/crewlet/crewlet/internal/assistant/exec"
	"github.com/crewlet/crewlet/internal/iam"
)

// A PLAN EVERY STEP OF WHICH IS DONE IS STILL TOLD, IN ITS RECORDED WORDS: the
// next question about it reads the plan's steps, their states and how each is
// verified, rather than an earlier answer's memory of them. Mutation: tell no
// plan once no step is current, or leave out the verify, and this fails.
func TestAPlanWithNoCurrentStepIsStillToldInItsRecordedWords(t *testing.T) {
	t.Parallel()
	handler := func(r exec.Request) exec.Response {
		switch r.Method + " " + r.Path {
		case "GET /org":
			return evals.JSON(map[string]any{"timezone": "UTC", "roles": []any{
				map[string]any{"handle": "sre", "name": "Site Reliability Engineer", "kind": "agent"}}})
		case "GET /agents/sre":
			return evals.JSON(map[string]any{"handle": "sre", "role": "Site Reliability Engineer"})
		}
		return assistanttest.Routes(nil)(r)
	}
	admin := evals.Person("ada", "ada", iam.GrantAdmin)
	f := assistanttest.NewRig(t, evals.RigOptions{
		Tools: []catalog.Tool{assistanttest.Tool(t, catalog.StartPlanTool)}, Handler: handler,
		Person: &admin,
		Rounds: []evals.Round{
			evals.Call("c1", catalog.StartPlanTool, map[string]any{
				"title": "Check Site Reliability Engineer's row", "steps": []any{
					map[string]any{"id": "row", "title": "See it on the Agents tab", "kind": "crewlet",
						"verify": "The row no longer reads Refused.",
						"open": map[string]any{"screen": "integration-agent", "kind": "app_store_connect",
							"handle": "Site Reliability Engineer"}}}}),
			evals.Say("See it on the Agents tab."),
			evals.Say("Every step is done.")}})
	f.Store.Seed(f.Person.ID, f.Conversation, "Check the row")
	accepted, err := f.Ask("plan", "Check Site Reliability Engineer's row", nil)
	if err != nil {
		t.Fatal(err)
	}
	f.Follow(accepted.TurnID, 0)
	if _, err := f.MovePlan(t.Context(), "said", assistant.PlanCheckStep, "row", ""); err != nil {
		t.Fatal(err)
	}
	before := len(f.Model.Requests())
	accepted, err = f.Ask("again", "where does the plan stand?", nil)
	if err != nil {
		t.Fatal(err)
	}
	f.Follow(accepted.TurnID, 0)
	var told strings.Builder
	for _, req := range f.Model.Requests()[before:] {
		for _, msg := range req.Messages {
			told.WriteString(msg.Content + "\n")
		}
	}
	for _, want := range []string{"The plan on the card now", "[row] See it on the Agents tab",
		"): done", "verified when: The row no longer reads Refused.", "No step is current"} {
		if !strings.Contains(told.String(), want) {
			t.Errorf("the question about a finished plan was told no %q", want)
		}
	}
}
