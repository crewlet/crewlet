package assistant_test

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/assistant"
	"github.com/crewlet/crewlet/internal/assistant/assistanttest"
	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/assistant/evals"
	"github.com/crewlet/crewlet/internal/assistant/exec"
	"github.com/crewlet/crewlet/internal/assistant/plan"
	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/seataccess"
	"github.com/crewlet/crewlet/internal/setup"
	"github.com/crewlet/crewlet/internal/vendortext"
)

// deskRig is a company with SRE for an agent and a made-up support desk
// installed: what its setup and its Agents tab answer.
type deskRig struct {
	mu sync.Mutex
	// connected is the company's connection made, its own token saved with it;
	// signedIn is SRE's own.
	connected, signedIn bool
	seen                []string
}

func (d *deskRig) company(t *testing.T) assistant.Company {
	t.Helper()
	c, err := config.ParseCompany([]byte(`name: Acme
providers:
  sandbox: {fake: true}
  llm:
    assistant: {harness: claude-code, model: sonnet}
assistant: {model: assistant}
roles:
  - {name: ada, handle: ada, kind: human}
  - {name: SRE, handle: sre, llm: assistant}
`))
	if err != nil {
		t.Fatal(err)
	}
	o, err := c.Organization()
	if err != nil {
		t.Fatal(err)
	}
	return func() (*config.Company, *org.Organization) { return c, o }
}

func (d *deskRig) handle(r exec.Request) exec.Response {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.seen = append(d.seen, r.Method+" "+r.Path)
	switch r.Method + " " + r.Path {
	case "GET /setup/integrations/desk":
		// THE COMPANY AND EACH AGENT HAVE A TOKEN, two boxes of one name.
		token := func(present bool) setup.Requirement {
			return setup.Requirement{Field: "token", Label: "Token", Kind: setup.KindSecret, Required: true, Connect: true,
				Present: present}
		}
		return evals.JSON(plan.Setup{Kind: "desk", Configured: d.connected, Satisfied: d.connected,
			Module:       &plan.Module{Name: "desk", Title: "Acme Desk"},
			Requirements: []setup.Requirement{token(d.connected)},
			Seats: []plan.Seat{{Handle: "sre", Name: "SRE", Satisfied: d.signedIn, Enrolled: d.signedIn,
				Module:       &plan.SeatModule{Steps: []setup.Step{{ID: "setup-1", Text: vendortext.Plain("Create an account for SRE.")}}},
				Requirements: []setup.Requirement{token(d.signedIn)}}}})
	case "GET /setup/integrations/desk/access":
		if d.connected {
			return evals.JSON(seataccess.Answer{Kind: "desk", Name: "Acme Desk", Revision: "r1",
				Options: []seataccess.Options{{Lane: "desk", Live: true}},
				Seats: []seataccess.SeatAnswer{{Handle: "sre", Name: "SRE",
					Lanes: map[seataccess.Lane]seataccess.LaneAnswer{"desk": {Plan: []seataccess.Step{}}}}}})
		}
		return exec.Response{Status: http.StatusNotFound, Header: http.Header{}, Body: []byte(`{"error": "no_seat_access"}`)}
	case "GET /setup/integrations/sales":
		return exec.Response{Status: http.StatusNotFound, Header: http.Header{}, Body: []byte(
			`{"error": "unknown_kind", "detail": "there is no integration called sales to set up", "hint": "one of github or desk"}`)}
	}
	return assistanttest.Routes(nil)(r)
}

// asked is one question of ada's, an administrator, answered by rounds, over the
// rig: the conversation and the plan's card, if it drew one.
func (d *deskRig) asked(t *testing.T, rounds ...evals.Round) (*assistanttest.Rig, uuid.UUID) {
	t.Helper()
	admin := evals.Person("ada", "ada", iam.GrantAdmin)
	f := assistanttest.NewRig(t, evals.RigOptions{Tools: []catalog.Tool{assistanttest.Tool(t, catalog.StartSetupPlanTool)},
		Company: d.company(t), Handler: d.handle, Person: &admin, Rounds: rounds})
	f.Store.Seed(f.Person.ID, f.Conversation, "The desk for SRE")
	turn, err := f.Ask("goal", "Set up the desk for SRE", nil)
	if err != nil {
		t.Fatal(err)
	}
	var card uuid.UUID
	for _, fr := range f.Follow(turn.TurnID, 0) {
		if fr.Kind == wire.EventCard && fr.Card.Card.Type == wire.CardPlan {
			card = fr.Card.CardID
		}
	}
	return f, card
}

// A GOAL FOR ONE AGENT AT A MODULE STANDS BEFORE ANYBODY CONNECTED IT. There is no
// Agents tab to read the agent off then, so it is one of the company's, and the
// plan carries what the agent needs of its own after what the connection does.
func TestAnAgentsGoalAtAModuleNobodyConnectedYet(t *testing.T) {
	t.Parallel()
	start := func(id string, more map[string]any) evals.Round {
		args := map[string]any{"integration": "Desk"}
		for k, v := range more {
			args[k] = v
		}
		return evals.Call(id, catalog.StartSetupPlanTool, args)
	}
	f, card := (&deskRig{}).asked(t, start("nobody", map[string]any{"agent": "QA"}),
		start("level", map[string]any{"agent": "SRE", "access": "admin"}), start("ok", map[string]any{"agent": "SRE"}),
		evals.Say("The desk is set up for SRE step by step."))
	if card == uuid.Nil {
		t.Fatal("the goal drew no plan")
	}
	for id, want := range map[string]string{"nobody": `no agent "QA" at Acme Desk; the agents are "sre"`,
		"level": "Acme Desk has no levels; leave access out"} {
		if answer, _ := lastToolAnswer(f, id); !answer.Failed || !strings.Contains(answer.Content, want) {
			t.Errorf("%s: the model read %q, want it refused with %q", id, answer.Content, want)
		}
	}
	drawn := activePlan(t, f)
	if drawn.Title != "Set up Acme Desk for SRE" || drawn.Seat == nil || drawn.Seat.Lane != "desk" || drawn.Seat.LaneName != "Acme Desk" {
		t.Errorf("the plan is %q for %+v", drawn.Title, drawn.Seat)
	}
	var said []string
	for _, s := range drawn.Steps {
		said = append(said, s.Title+" = "+string(s.State))
	}
	if got, want := strings.Join(said, "\n"), `Token = next
Create an account for SRE. = waiting
Token for SRE = waiting
Turn SRE on = waiting
Check SRE's Acme Desk row is In sync = waiting`; got != want {
		t.Errorf("its steps are\n%s\nwant\n%s", got, want)
	}
}

// AN AGENT'S OWN BOX IS CHECKED ON ITS OWN FORM. The company's form may hold a box
// of the same name, which the setup's own check reads: the company's token saved
// says nothing of the agent's.
func TestAnAgentsOwnBoxIsNotCheckedOnTheCompanysForm(t *testing.T) {
	t.Parallel()
	rig := &deskRig{connected: true}
	f, _ := rig.asked(t, evals.Call("ok", catalog.StartSetupPlanTool, map[string]any{"integration": "desk", "agent": "sre"}),
		evals.Say("SRE's token is next."))
	var own wire.PlanStep
	for _, s := range activePlan(t, f).Steps {
		if s.Title == "Token for SRE" {
			own = s
		}
	}
	if own.Kind != wire.PlanHandOff {
		t.Fatalf("the agent's own box is %+v", own)
	}
	check := func(key string) wire.PlanStep {
		t.Helper()
		card, err := f.MovePlan(context.Background(), key, assistant.PlanCheckStep, own.ID, "")
		if err != nil {
			t.Fatal(err)
		}
		return stepOf(card, own.ID)
	}
	if s := check("before"); s.State != wire.PlanFailed || s.Check == nil || s.Check.Said != "Nothing is saved for Token for SRE yet." {
		t.Errorf("before it is saved, its check is %+v", s)
	}
	rig.mu.Lock()
	rig.signedIn = true
	rig.mu.Unlock()
	if s := check("after"); s.State != wire.PlanDone || s.Check == nil || s.Check.Said != "Token for SRE is saved." {
		t.Errorf("once it is saved, its check is %+v", s)
	}
	rig.mu.Lock()
	defer rig.mu.Unlock()
	if seen := strings.Join(rig.seen, "\n"); strings.Contains(seen, "/requirements/") {
		t.Errorf("the company's own box was asked about:\n%s", seen)
	}
}

// A SETUP OF NOTHING THAT IS HERE IS SAID IN THE ROUTE'S WORDS, which name what
// there is: the model asked for a name, and only the company knows its modules.
func TestAPlanForAnIntegrationThatIsNotHereSaysWhatIs(t *testing.T) {
	t.Parallel()
	f, card := (&deskRig{}).asked(t, evals.Call("p", catalog.StartSetupPlanTool, map[string]any{"integration": "Sales"}),
		evals.Say("There is no such integration."))
	if card != uuid.Nil {
		t.Error("it drew a plan")
	}
	answer, _ := lastToolAnswer(f, "p")
	for _, want := range []string{"there is no integration called sales to set up", "one of github or desk"} {
		if !answer.Failed || !strings.Contains(answer.Content, want) {
			t.Errorf("the model read %q, want it refused with %q", answer.Content, want)
		}
	}
}

// A GOAL'S STEP THAT IS AN INTEGRATION'S SETUP names it as a question does, and
// holds the key it is set up by: the card reads the setup by it from then on. One
// that is not here refuses the plan in the route's words, at the step.
func TestAGoalsSetupStepKeepsTheConnectionsKey(t *testing.T) {
	t.Parallel()
	goal := func(id, integration string) evals.Round {
		return evals.Call(id, catalog.StartPlanTool, map[string]any{"title": "Open the support desk", "steps": []any{
			map[string]any{"id": "desk", "title": "Connect the desk", "kind": "setup", "integration": integration}}})
	}
	rig := &deskRig{}
	admin := evals.Person("ada", "ada", iam.GrantAdmin)
	f := assistanttest.NewRig(t, evals.RigOptions{Tools: []catalog.Tool{assistanttest.Tool(t, catalog.StartPlanTool)},
		Company: rig.company(t), Handler: rig.handle, Person: &admin,
		Rounds: []evals.Round{goal("gone", "Sales"), goal("ok", "Desk"), evals.Say("The desk comes first.")}})
	f.Store.Seed(f.Person.ID, f.Conversation, "Open the support desk")
	turn, err := f.Ask("goal", "Open the support desk", nil)
	if err != nil {
		t.Fatal(err)
	}
	f.Follow(turn.TurnID, 0)
	if answer, _ := lastToolAnswer(f, "gone"); !answer.Failed ||
		!strings.Contains(answer.Content, "there is no integration called sales to set up") {
		t.Errorf("a setup that is not here: the model read %q", answer.Content)
	}
	step := stepOf(activePlan(t, f), "desk")
	if step.Integration != "desk" || step.Open == nil || step.Open.Label != "Acme Desk setup" ||
		step.Open.Href != "#/company/integrations/desk?edit=settings" {
		t.Errorf("the step is of %q and opens %+v", step.Integration, step.Open)
	}
}
