package assistant_test

import (
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/assistant"
	"github.com/crewlet/crewlet/internal/assistant/assistanttest"
	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/assistant/evals"
	"github.com/crewlet/crewlet/internal/assistant/exec"
	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/iam"
)

// shopCallback is the address a shop's app sends a person back to after a sign-in.
const shopCallback = "https://crewlet.example.com/webhooks/mcp-oauth"

// shopSetup is an installed shop's setup answer: Google Cloud connected, the
// account not named, and a sign-in nobody could read yet.
func shopSetup() exec.Response {
	return evals.JSON(map[string]any{"key": "shop", "configured": false,
		"module": map[string]any{"name": "shop", "title": "Acme Shop"},
		"requirements": []any{
			map[string]any{"field": "redirect", "label": "Redirect URI", "kind": "redirect", "connect": true,
				"redirect": map[string]any{"url": shopCallback, "key": "api.public_url"}},
			map[string]any{"field": "account", "label": "Account", "kind": "id", "required": true, "present": false},
			map[string]any{"field": "token", "label": "Sign in to Acme Shop", "kind": "consent", "required": true,
				"present": false, "resolved": nil},
		},
		"prepare": []any{
			map[string]any{"id": "base", "title": "Set up Google Cloud first", "where": "Crewlet",
				"needs": "google_cloud", "connected": true,
				"text": []any{map[string]any{"text": "Acme Shop works with what Google Cloud is set up with."}}},
		}})
}

// planRig is a company whose sign-in check answers what check holds, and the
// requests the setup surface saw.
type planRig struct {
	mu    sync.Mutex
	check string
	seen  []string
}

func (p *planRig) handle(r exec.Request) exec.Response {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.seen = append(p.seen, r.Method+" "+r.Path)
	switch r.Method + " " + r.Path {
	case "GET /setup/integrations/shop":
		return shopSetup()
	case "GET /setup/integrations/shop/places":
		return evals.JSON(map[string]any{"kind": "shop", "values": map[string]any{}, "places": []any{}})
	case "GET /setup/integrations/shop/requirements/token/check":
		said := map[string]string{"missing": "Nobody has signed in yet.", "done": "Somebody has signed in."}
		return evals.JSON(map[string]any{"outcome": p.check, "said": said[p.check]})
	}
	return assistanttest.Routes(nil)(r)
}

// A PLAN STARTED BY THE MODEL IS THE SETUP'S OWN, AND IT MOVES ONLY WITH THE
// SETUP OR THE PERSON, KEPT WITH THE CONVERSATION. The model reads each step's
// id, title and state and never a value to copy; a step's check is the setup's
// own, sent as the person; a failed check says what is missing and a passing
// one moves the step on; a needed step cannot be skipped; and a stopped plan
// reads stopped when the conversation is opened again. Mutation: hand the
// model the address, check a step without the setup's route, or keep the moves
// anywhere but the conversation, and this fails.
func TestAPlanMovesOnlyWithTheSetupOrThePersonAndStaysWithTheConversation(t *testing.T) {
	t.Parallel()
	rig := &planRig{check: "missing"}
	admin := evals.Person("ada", "ada", iam.GrantAdmin)
	f := assistanttest.NewRig(t, evals.RigOptions{
		Tools:   []catalog.Tool{assistanttest.Tool(t, catalog.StartSetupPlanTool)},
		Handler: rig.handle, Person: &admin,
		Rounds: []evals.Round{evals.Call("c1", catalog.StartSetupPlanTool,
			map[string]any{"integration": "shop"}), evals.Say("Next is the redirect address.")}})
	accepted, err := f.Ask("plan", "Help me finish the shop's setup", nil)
	if err != nil {
		t.Fatal(err)
	}
	var cardID uuid.UUID
	for _, fr := range f.Follow(accepted.TurnID, 0) {
		if fr.Kind == wire.EventCard && fr.Card.Card.Type == wire.CardPlan {
			cardID = fr.Card.CardID
			if got := fr.Card.Card.Plan.Steps[1]; got.ID != "redirect" || got.State != wire.PlanNext {
				t.Errorf("the drawn plan's second step = %+v, want the redirect address next", got)
			}
			if got := stepOf(*fr.Card.Card.Plan, "redirect").Copy; len(got) != 1 || got[0].Value != shopCallback {
				t.Errorf("the redirect step copies %+v, want %s", got, shopCallback)
			}
		}
	}
	if cardID == uuid.Nil {
		t.Fatal("the turn drew no plan")
	}
	answer, _ := lastToolAnswer(f, "c1")
	if !strings.Contains(answer.Content, "[token] Sign in to Acme Shop") ||
		strings.Contains(answer.Content, shopCallback) {
		t.Errorf("the model read %q, want the steps and never the address to copy", answer.Content)
	}

	ctx, grant := t.Context(), f.Grant("plan")
	card, err := f.Svc.PlanCardOf(ctx, admin, cardID)
	if err != nil {
		t.Fatal(err)
	}
	move := func(m assistant.PlanMove, step string) (wire.PlanCard, error) {
		return f.Svc.Plan(ctx, admin, card, grant, m, step, "", "key-"+string(m)+step+rig.check)
	}
	plan, err := move(assistant.PlanCheckStep, "token")
	if s := stepOf(plan, "token"); err != nil || s.State != wire.PlanFailed ||
		s.Check.Said != "Nobody has signed in yet." {
		t.Fatalf("a failed check = %+v, %v, want failed saying what is missing", s, err)
	}
	rig.mu.Lock()
	rig.check = "done"
	rig.mu.Unlock()
	if plan, err = move(assistant.PlanCheckStep, "token"); err != nil || stepOf(plan, "token").State != wire.PlanDone {
		t.Fatalf("a passing check = %+v, %v, want done", stepOf(plan, "token"), err)
	}
	if _, err := move(assistant.PlanSkipStep, "account"); !errors.Is(err, assistant.ErrPlanStep) {
		t.Errorf("skipping a needed step: %v, want it refused", err)
	}
	if _, err := move(assistant.PlanSkipStep, "guide-turn-agents-on"); err != nil {
		t.Fatal(err)
	}
	if _, err := move(assistant.PlanStop, ""); err != nil {
		t.Fatal(err)
	}
	reopened, err := f.Svc.Plan(ctx, admin, card, grant, assistant.PlanRead, "", "", "")
	if err != nil || !reopened.Stopped || stepOf(reopened, "token").State != wire.PlanDone ||
		stepOf(reopened, "guide-turn-agents-on").State != wire.PlanSkipped {
		t.Fatalf("the plan read again = %+v, %v, want stopped, the sign-in done and the last step skipped", reopened, err)
	}
	rig.mu.Lock()
	defer rig.mu.Unlock()
	if strings.Count(strings.Join(rig.seen, "\n"), "GET /setup/integrations/shop/requirements/token/check") != 2 {
		t.Errorf("the setup surface saw %v, want each check sent through its own route", rig.seen)
	}
}

func stepOf(plan wire.PlanCard, id string) wire.PlanStep {
	for _, s := range plan.Steps {
		if s.ID == id {
			return s
		}
	}
	return wire.PlanStep{}
}
