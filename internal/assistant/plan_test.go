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

const (
	readerEmail = "reader@acme-id.iam.gserviceaccount.com"
	usersURL    = "https://play.google.com/console/developers/users-and-permissions"
)

// playSetup is Google Play's setup answer: Google Cloud connected, the switch
// off, the company reader not yet seen at Play Console.
func playSetup() exec.Response {
	users := usersURL
	return evals.JSON(map[string]any{"key": "google_play", "configured": false,
		"requirements": []any{
			map[string]any{"field": "enabled", "label": "Let agents reach Google Play", "kind": "toggle",
				"required": true, "hidden": true, "default": "true", "present": false},
			map[string]any{"field": "reader", "label": "Company reader", "kind": "add_identity",
				"identity": map[string]any{"email": readerEmail, "level": "company", "state": "unknown",
					"role":  map[string]any{"id": "VIEW", "name": "View app information"},
					"where": []any{map[string]any{"ui": []any{"Users and permissions"}, "url": users}}}},
		},
		"prepare": []any{
			map[string]any{"id": "connect-google-cloud-first", "title": "Connect Google Cloud first", "where": "Crewlet", "needs": "google_cloud",
				"connected": true, "text": []any{map[string]any{"text": "Connect Google Cloud first."}}},
			map[string]any{"id": "turn-google-play-on", "title": "Turn Google Play on", "where": "Crewlet", "asks": []any{"enabled"},
				"text": []any{map[string]any{"text": "Press Connect here."}}},
			map[string]any{"id": "invite-the-company-reader", "title": "Invite the company reader", "where": "Play Console",
				"text": []any{map[string]any{"ui": []any{"Users and permissions"}, "url": users}}},
			map[string]any{"id": "invite-each-agents-account", "title": "Invite each agent's account", "where": "Play Console", "optional": true,
				"text": []any{map[string]any{"text": "Invite each agent's account."}}},
		}})
}

// planRig is a company whose reader check answers what check holds, and the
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
	case "GET /setup/integrations/google_play":
		return playSetup()
	case "GET /setup/integrations/google_play/places":
		return evals.JSON(map[string]any{"kind": "google_play", "values": map[string]any{}, "places": []any{}})
	case "GET /setup/integrations/google_play/requirements/reader/check":
		said := map[string]string{"missing": "The reader reaches no app yet.", "done": "It reaches 2 apps."}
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
// model the email, check a step without the setup's route, or keep the moves
// anywhere but the conversation, and this fails.
func TestAPlanMovesOnlyWithTheSetupOrThePersonAndStaysWithTheConversation(t *testing.T) {
	t.Parallel()
	rig := &planRig{check: "missing"}
	admin := evals.Person("ada", "ada", iam.GrantAdmin)
	f := assistanttest.NewRig(t, evals.RigOptions{
		Tools:   []catalog.Tool{assistanttest.Tool(t, catalog.StartSetupPlanTool)},
		Handler: rig.handle, Person: &admin,
		Rounds: []evals.Round{evals.Call("c1", catalog.StartSetupPlanTool,
			map[string]any{"integration": "google_play"}), evals.Say("Next is Turn Google Play on.")}})
	accepted, err := f.Ask("plan", "Help me finish the Google Play setup", nil)
	if err != nil {
		t.Fatal(err)
	}
	var cardID uuid.UUID
	for _, fr := range f.Follow(accepted.TurnID, 0) {
		if fr.Kind == wire.EventCard && fr.Card.Card.Type == wire.CardSetupPlan {
			cardID = fr.Card.CardID
			if got := fr.Card.Card.SetupPlan.Steps[1]; got.ID != "enabled" || got.State != wire.PlanNext {
				t.Errorf("the drawn plan's second step = %+v, want the switch next", got)
			}
			if got := stepOf(*fr.Card.Card.SetupPlan, "reader").Outside; got == nil || got.URL != usersURL {
				t.Errorf("the reader step's page = %+v, want %s built from the places answer", got, usersURL)
			}
		}
	}
	if cardID == uuid.Nil {
		t.Fatal("the turn drew no plan")
	}
	answer, _ := lastToolAnswer(f, "c1")
	if !strings.Contains(answer.Content, "[reader] Invite the company reader") ||
		strings.Contains(answer.Content, readerEmail) {
		t.Errorf("the model read %q, want the steps and never the email to copy", answer.Content)
	}

	ctx, grant := t.Context(), f.Grant("plan")
	card, err := f.Svc.PlanCardOf(ctx, admin, cardID)
	if err != nil {
		t.Fatal(err)
	}
	move := func(m assistant.PlanMove, step string) (wire.SetupPlanCard, error) {
		return f.Svc.Plan(ctx, admin, card, grant, m, step, "key-"+string(m)+step+rig.check)
	}
	plan, err := move(assistant.PlanCheckStep, "reader")
	if s := stepOf(plan, "reader"); err != nil || s.State != wire.PlanFailed ||
		s.Check.Said != "The reader reaches no app yet." {
		t.Fatalf("a failed check = %+v, %v, want failed saying what is missing", s, err)
	}
	rig.mu.Lock()
	rig.check = "done"
	rig.mu.Unlock()
	if plan, err = move(assistant.PlanCheckStep, "reader"); err != nil || stepOf(plan, "reader").State != wire.PlanDone {
		t.Fatalf("a passing check = %+v, %v, want done", stepOf(plan, "reader"), err)
	}
	if _, err := move(assistant.PlanSkipStep, "enabled"); !errors.Is(err, assistant.ErrPlanStep) {
		t.Errorf("skipping a needed step: %v, want it refused", err)
	}
	if _, err := move(assistant.PlanSkipStep, "guide-invite-each-agents-account"); err != nil {
		t.Fatal(err)
	}
	if _, err := move(assistant.PlanStop, ""); err != nil {
		t.Fatal(err)
	}
	reopened, err := f.Svc.Plan(ctx, admin, card, grant, assistant.PlanRead, "", "")
	if err != nil || !reopened.Stopped || stepOf(reopened, "reader").State != wire.PlanDone ||
		stepOf(reopened, "guide-invite-each-agents-account").State != wire.PlanSkipped {
		t.Fatalf("the plan read again = %+v, %v, want stopped, the reader done and step 4 skipped", reopened, err)
	}
	rig.mu.Lock()
	defer rig.mu.Unlock()
	if strings.Count(strings.Join(rig.seen, "\n"), "GET /setup/integrations/google_play/requirements/reader/check") != 2 {
		t.Errorf("the setup surface saw %v, want each check sent through its own route", rig.seen)
	}
}

func stepOf(plan wire.SetupPlanCard, id string) wire.PlanStep {
	for _, s := range plan.Steps {
		if s.ID == id {
			return s
		}
	}
	return wire.PlanStep{}
}
