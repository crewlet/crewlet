package assistantapi_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/assistant/assistanttest"
	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/assistant/evals"
	"github.com/crewlet/crewlet/internal/assistant/exec"
	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/iam"
)

// THE MODE ROUTE CHOOSES ON THE REVISION ITS BODY NAMES (ADR-0186): a body
// naming none, or one the plan is not at, is refused and records nothing, and
// one naming the plan's own revision is recorded. Mutation: hand the choice
// anything but the body's revision, and this fails.
func TestTheModeRouteChoosesOnTheRevisionItsBodyNames(t *testing.T) {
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
	s := newSite(t, evals.RigOptions{Person: &admin, Handler: handler,
		Tools: []catalog.Tool{assistanttest.Tool(t, catalog.StartPlanTool)},
		Rounds: []evals.Round{
			evals.Call("c1", catalog.StartPlanTool, map[string]any{"title": "Check the row", "steps": []any{
				map[string]any{"id": "row", "title": "See it on the Agents tab", "kind": "crewlet",
					"open": map[string]any{"screen": "integration-agent", "kind": "app_store_connect",
						"handle": "Site Reliability Engineer"}}}}),
			evals.Say("Planned.")}})
	s.rig.Store.Seed(s.rig.Person.ID, s.rig.Conversation, "Check the row")
	accepted, err := s.rig.Ask("plan", "Check Site Reliability Engineer's row", nil)
	if err != nil {
		t.Fatal(err)
	}
	var card uuid.UUID
	for _, fr := range s.rig.Follow(accepted.TurnID, 0) {
		if fr.Kind == wire.EventCard && fr.Card.Card.Type == wire.CardPlan {
			card = fr.Card.CardID
		}
	}
	if card == uuid.Nil {
		t.Fatal("no plan was drawn")
	}
	choose := func(key string, revision int) (int, wire.PlanCard) {
		t.Helper()
		body := map[string]any{"protocol_version": wire.ProtocolVersion, "step": "", "mode": wire.PlanAuto}
		if revision != 0 {
			body["revision"] = revision
		}
		rec := s.do(s.rig.Person, http.MethodPost, "/assistant/cards/"+card.String()+"/plan/mode", body,
			map[string]string{"Idempotency-Key": key})
		var plan wire.PlanCard
		if rec.Code == http.StatusOK {
			if err := json.Unmarshal(rec.Body.Bytes(), &plan); err != nil {
				t.Fatal(err)
			}
		}
		return rec.Code, plan
	}
	if code, _ := choose("0192f1a4-9b2d-7c03-a4e1-5f3b9d0c7a13", 0); code != http.StatusConflict {
		t.Errorf("a choice naming no revision = %d, want 409", code)
	}
	if code, _ := choose("0192f1a4-9b2d-7c03-a4e1-5f3b9d0c7a14", 2); code != http.StatusConflict {
		t.Errorf("a choice on a revision the plan is not at = %d, want 409", code)
	}
	code, plan := choose("0192f1a4-9b2d-7c03-a4e1-5f3b9d0c7a15", 1)
	if code != http.StatusOK || plan.Mode != wire.PlanAuto || plan.Proceeded != 1 {
		t.Errorf("a choice on the plan's own revision = %d, mode %q proceeded %d; want 200, %q on 1",
			code, plan.Mode, plan.Proceeded, wire.PlanAuto)
	}
}
