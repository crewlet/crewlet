package assistant_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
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
	"github.com/crewlet/crewlet/internal/module/moduletest"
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
	// signedIn is SRE on it with a token of its own.
	connected, signedIn bool
	// crew is how many more agents each answer lists.
	crew int
	// levelled is the desk's file with two levels for an agent.
	levelled bool
	seen     []string
}

func (d *deskRig) company(t *testing.T) assistant.Company {
	t.Helper()
	c, err := config.ParseCompanyDocument([]byte(`name: Acme
providers:
  sandbox: {fake: true}
  llm:
    assistant: {harness: claude-code, model: sonnet}
assistant: {model: assistant}
roles:
  - {name: ada, handle: ada, kind: human}
  - {name: SRE, handle: sre, llm: assistant}
` + moduletest.Installed))
	if err != nil {
		t.Fatal(err)
	}
	file := moduletest.Desk
	if d.levelled {
		file = strings.NewReplacer("\nagent:\n", `
agent:
  access:
    levels:
      - {value: read, label: Reads tickets}
      - {value: answer, label: Answers customers}
`, "    account: {id: id}\n", "    account: {id: id}\n    level: role\n").Replace(file)
	}
	if err = c.AttachModules(t.Context(), moduletest.Packages{moduletest.Digest: file}); err != nil {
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
		seat := func(handle, name string, on bool) plan.Seat {
			return plan.Seat{Handle: handle, Name: name, Satisfied: on, Enrolled: on,
				Module:       &plan.SeatModule{Steps: []setup.Step{{ID: "setup-1", Text: vendortext.Plain("Create an account for " + name + ".")}}},
				Requirements: []setup.Requirement{token(on)}}
		}
		seats := []plan.Seat{seat("sre", "SRE", d.signedIn)}
		for i := range d.crew {
			seats = append(seats, seat(fmt.Sprintf("agent-%d", i), fmt.Sprintf("Agent %d", i), false))
		}
		return evals.JSON(plan.Setup{Kind: "desk", Configured: d.connected, Satisfied: d.connected,
			Module:       &plan.Module{Name: "desk", Title: "Acme Desk"},
			Requirements: []setup.Requirement{token(d.connected)}, Seats: seats})
	case "GET /setup/integrations/desk/access":
		if !d.connected {
			return exec.Response{Status: http.StatusNotFound, Header: http.Header{}, Body: []byte(`{"error": "no_seat_access"}`)}
		}
		row := func(handle, name string, on bool) seataccess.SeatAnswer {
			return seataccess.SeatAnswer{Handle: handle, Name: name, Lanes: map[seataccess.Lane]seataccess.LaneAnswer{
				"desk": {Desired: seataccess.Desired{Enabled: on}, Plan: []seataccess.Step{}}}}
		}
		rows := []seataccess.SeatAnswer{row("sre", "SRE", d.signedIn)}
		for i := range d.crew {
			rows = append(rows, row(fmt.Sprintf("agent-%d", i), fmt.Sprintf("Agent %d", i), false))
		}
		return evals.JSON(seataccess.Answer{Kind: "desk", Name: "Acme Desk", Revision: "r1",
			Options: []seataccess.Options{{Lane: "desk", Live: true}}, Seats: rows})
	case "GET /setup/integrations/desk/access/seats/sre/desk":
		return evals.JSON(seataccess.LaneView{Kind: "desk", Lane: "desk", Integration: "Acme Desk", Handle: "sre", Name: "SRE"})
	case "GET /setup/integrations/sales":
		return exec.Response{Status: http.StatusNotFound, Header: http.Header{}, Body: []byte(
			`{"error": "unknown_kind", "detail": "there is no integration called sales to set up", "hint": "one of github or desk"}`)}
	case "GET /setup/integrations/payroll":
		return exec.Response{Status: http.StatusForbidden, Header: http.Header{}, Body: []byte(`{"error": "forbidden"}`)}
	}
	return assistanttest.Routes(nil)(r)
}

// rig is a conversation of ada's, an administrator, about the desk, whose model is
// offered tools and plays rounds.
func (d *deskRig) rig(t *testing.T, tools []string, rounds ...evals.Round) *assistanttest.Rig {
	t.Helper()
	return d.over(t, evals.RigOptions{Handler: d.handle}, tools, rounds...)
}

// over is [deskRig.rig] with what o changes of it.
func (d *deskRig) over(t *testing.T, o evals.RigOptions, tools []string, rounds ...evals.Round) *assistanttest.Rig {
	t.Helper()
	admin := evals.Person("ada", "ada", iam.GrantAdmin)
	o.Company, o.Person, o.Rounds = d.company(t), &admin, rounds
	for _, name := range tools {
		o.Tools = append(o.Tools, assistanttest.Tool(t, name))
	}
	f := assistanttest.NewRig(t, o)
	f.Store.Seed(f.Person.ID, f.Conversation, "The desk for SRE")
	return f
}

// answered is a question of ada's in f, followed to its end: the card of the plan it
// drew, if it drew one, and the last step it took.
func answered(t *testing.T, f *assistanttest.Rig, question string) (card uuid.UUID, last wire.StepEvent) {
	t.Helper()
	turn, err := f.Ask(question, question, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, fr := range f.Follow(turn.TurnID, 0) {
		if fr.Kind == wire.EventCard && fr.Card.Card.Type == wire.CardPlan {
			card = fr.Card.CardID
		}
		if fr.Kind == wire.EventStep {
			last = *fr.Step
		}
	}
	return card, last
}

// asked is ada's question for the desk's setup, answered by rounds, over the rig: the
// conversation and the plan's card, if it drew one.
func (d *deskRig) asked(t *testing.T, rounds ...evals.Round) (*assistanttest.Rig, uuid.UUID) {
	t.Helper()
	f := d.rig(t, []string{catalog.StartSetupPlanTool}, rounds...)
	card, _ := answered(t, f, "Set up the desk for SRE")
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

// A LEVEL IS SETTLED BEFORE ANYBODY CONNECTED THE MODULE, as at any integration. The
// levels are in its file, so a goal names one of them and one that names none is asked.
func TestALevelAtAModuleNobodyConnectedYet(t *testing.T) {
	t.Parallel()
	start := func(id, access string) evals.Round {
		return evals.Call(id, catalog.StartSetupPlanTool, map[string]any{"integration": "Desk", "agent": "SRE", "access": access})
	}
	for access, want := range map[string]string{"": "Choose SRE's level on Acme Desk", "Answers customers": "Turn SRE on at Answers customers"} {
		f, card := (&deskRig{levelled: true}).asked(t, start("other", "admin"), start("ok", access),
			evals.Say("The desk is set up for SRE step by step."))
		if answer, _ := lastToolAnswer(f, "other"); !answer.Failed || !strings.Contains(answer.Content, `its levels are "Reads tickets" or "Answers customers"`) {
			t.Errorf("a level the desk does not have is answered %q", answer.Content)
		}
		if card == uuid.Nil {
			t.Fatalf("a goal at the level %q drew no plan", access)
		}
		var steps []string
		for _, s := range activePlan(t, f).Steps {
			steps = append(steps, s.Title)
		}
		// As it is drawn first, and as it is read again.
		drawn, _ := lastToolAnswer(f, "ok")
		if !strings.Contains(drawn.Content, want) || !slices.Contains(steps, want) {
			t.Errorf("a goal at the level %q is told as %q and has the steps %q, and not %q", access, drawn.Content, steps, want)
		}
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

// A SETUP THAT IS NOT ANSWERED IS REFUSED FOR ITS OWN REASON. One of nothing that is
// here is told in the route's words, which name what there is: the model asked for a
// name, and only the company knows its modules. The person reads that Ask Crewlet
// asked for it, and that they lack the access only where they do.
func TestASetupThatIsNotAnsweredIsRefusedForItsOwnReason(t *testing.T) {
	t.Parallel()
	for integration, want := range map[string]struct{ person, model string }{
		"Sales": {"Ask Crewlet asked for an integration that is not set up here.",
			"there is no integration called sales to set up (unknown_kind). one of github or desk"},
		"Payroll": {"You do not have the access this needs.", "the person may not read payroll's setup"},
	} {
		f := (&deskRig{}).rig(t, []string{catalog.StartSetupPlanTool},
			evals.Call("p", catalog.StartSetupPlanTool, map[string]any{"integration": integration}), evals.Say("No plan."))
		card, step := answered(t, f, "Set up "+integration)
		if card != uuid.Nil {
			t.Errorf("%s drew a plan", integration)
		}
		if step.State != wire.StepRefused || step.Refusal == nil || step.Refusal.Message != want.person {
			t.Errorf("%s: the person reads %s, %+v, want %q", integration, step.State, step.Refusal, want.person)
		}
		if answer, _ := lastToolAnswer(f, "p"); !answer.Failed || !strings.Contains(answer.Content, want.model) {
			t.Errorf("%s: the model read %q, want it refused with %q", integration, answer.Content, want.model)
		}
	}
}

// silent is an engine that does not answer a read of path.
type silent struct {
	*evals.Dispatcher
	path string
}

func (s silent) Do(ctx context.Context, g exec.Grant, r exec.Request) (exec.Response, error) {
	if r.Path == s.path {
		return exec.Response{}, errors.New("the engine did not answer")
	}
	return s.Dispatcher.Do(ctx, g, r)
}

// A SETUP NOBODY ANSWERED FOR DRAWS NO PLAN, and is said to have failed, never to be
// one the person may not see.
func TestASetupNobodyAnsweredForDrawsNoPlan(t *testing.T) {
	t.Parallel()
	rig := &deskRig{}
	f := rig.over(t, evals.RigOptions{Dispatcher: silent{&evals.Dispatcher{Handler: rig.handle}, "/setup/integrations/desk"}},
		[]string{catalog.StartSetupPlanTool}, evals.Call("p", catalog.StartSetupPlanTool, map[string]any{"integration": "desk"}),
		evals.Say("The desk's setup could not be read."))
	card, step := answered(t, f, "Set up the desk")
	if card != uuid.Nil {
		t.Error("it drew a plan")
	}
	if step.State != wire.StepFailed || step.Refusal != nil {
		t.Errorf("the step ended %s with %+v, want it failed", step.State, step.Refusal)
	}
	if answer, _ := lastToolAnswer(f, "p"); !answer.Failed || !strings.Contains(answer.Content, "The request could not be sent") {
		t.Errorf("the model read %q", answer.Content)
	}
}

// A COMPANY OF MANY AGENTS HAS A PLAN LIKE ANY OTHER. Each agent has a form of its own
// in a module's setup and a row on its Agents tab, so both answers are longer than what
// a step of the model's reads.
func TestAPlanIsMadeForACompanyOfManyAgents(t *testing.T) {
	t.Parallel()
	rig := &deskRig{connected: true, crew: 1000}
	for _, path := range []string{"/setup/integrations/desk", "/setup/integrations/desk/access"} {
		if got := len(rig.handle(exec.Request{Method: http.MethodGet, Path: path}).Body); got <= exec.MaxResponseBytes ||
			got > exec.PreviewMaxResponseBytes {
			t.Fatalf("%s is answered with %d bytes, so this certifies nothing", path, got)
		}
	}
	f, card := rig.asked(t, evals.Call("p", catalog.StartSetupPlanTool, map[string]any{"integration": "desk", "agent": "SRE"}),
		evals.Say("SRE's account is next."))
	if card == uuid.Nil {
		answer, _ := lastToolAnswer(f, "p")
		t.Fatalf("no plan was drawn: %s", answer.Content)
	}
	if drawn := activePlan(t, f); drawn.Seat == nil || drawn.Seat.Name != "SRE" || len(drawn.Steps) == 0 {
		t.Errorf("the plan is %d steps for %+v", len(drawn.Steps), drawn.Seat)
	}
}

// A PLAN THE PERSON STOPPED IS STOPPED HOWEVER ITS INTEGRATION IS NAMED: the model
// writes the name as it was said to it, and the plan is the connection's.
func TestAStoppedPlanIsStoppedHoweverItsIntegrationIsNamed(t *testing.T) {
	t.Parallel()
	f := (&deskRig{}).rig(t, []string{catalog.StartSetupPlanTool, catalog.DoSetupStepTool},
		evals.Call("p", catalog.StartSetupPlanTool, map[string]any{"integration": "desk"}), evals.Say("The token is next."),
		evals.Call("again", catalog.DoSetupStepTool, map[string]any{"integration": "Desk", "step": "token"}),
		evals.Say("You stopped it."))
	if card, _ := answered(t, f, "Set up the desk"); card == uuid.Nil {
		t.Fatal("no plan was drawn")
	}
	if _, err := f.MovePlan(t.Context(), "stop", assistant.PlanStop, "", ""); err != nil {
		t.Fatal(err)
	}
	answered(t, f, "What about its token?")
	if answer, _ := lastToolAnswer(f, "again"); !answer.Failed || !strings.Contains(answer.Content, "the person stopped the Acme Desk plan") {
		t.Errorf("the model read %q", answer.Content)
	}
}

// A CHANGE'S STEP SHOWS ON WHAT IT CHANGES, BY NAME: an agent turned on at a module on
// its row there, which the card calls what the company calls both.
func TestAGoalsChangeOpensTheAgentsRowByName(t *testing.T) {
	t.Parallel()
	f := (&deskRig{connected: true}).rig(t, []string{catalog.StartPlanTool, "set_seat_access"},
		evals.Call("p", catalog.StartPlanTool, map[string]any{"title": "Open the desk to SRE", "steps": []any{
			map[string]any{"id": "on", "title": "Turn SRE on", "kind": "change", "tool": "set_seat_access",
				"args": map[string]any{"handle": "sre", "integration": "desk", "enabled": true}}}}),
		evals.Say("SRE's row is next."))
	if card, _ := answered(t, f, "Open the desk to SRE"); card == uuid.Nil {
		answer, _ := lastToolAnswer(f, "p")
		t.Fatalf("no plan was drawn: %s", answer.Content)
	}
	want := wire.Link{Label: "SRE on Acme Desk", Screen: "integration-agent", Href: "#/company/integrations/desk?seat=sre&tab=agents"}
	if change := stepOf(activePlan(t, f), "on").Change; change == nil || change.Screen == nil || *change.Screen != want {
		t.Errorf("the change is %+v, want it to show on %+v", change, want)
	}
}

// A RUN IN THE BROWSER IS TOLD HOW THE AGENT STANDS AT THE MODULE its step's check
// reads, by what the module is called, as it is at every integration.
func TestARunIsToldHowAnAgentStandsAtAModule(t *testing.T) {
	t.Parallel()
	const row = "GET /setup/integrations/{kind}/access/seats/{handle}/{lane}"
	api := &catalog.API{}
	if err := api.Bind([]catalog.Route{{Pattern: row}, {Pattern: "GET /org"}}); err != nil {
		t.Fatal(err)
	}
	rig := &deskRig{connected: true, signedIn: true}
	f := rig.over(t, evals.RigOptions{Handler: rig.handle, Catalogue: api}, nil,
		evals.Call("p", catalog.StartPlanTool, map[string]any{"title": "Give SRE an account", "steps": []any{
			map[string]any{"id": "invite", "title": "Invite SRE", "kind": "outside",
				"open": map[string]any{"integration": "app_store_connect", "place": "api_keys"},
				"check": map[string]any{"kind": "engine_read", "route": row, "path": map[string]any{"kind": "desk", "handle": "sre", "lane": "desk"},
					"field": "/status", "cond": map[string]any{"op": "equals", "value": "in_sync"}}}}}),
		evals.Say("The invitation is next."), evals.Call("r1", catalog.BrowserReadTool, map[string]any{}),
		end("e1", wire.PlanRunNotDone, "The page did not load."), evals.Say("Not yet."))
	card, _ := answered(t, f, "Give SRE an account")
	if card == uuid.Nil {
		answer, _ := lastToolAnswer(f, "p")
		t.Fatalf("no plan was drawn: %s", answer.Content)
	}
	asked := len(f.Model.Requests())
	runStep(t, f, card, "run", "invite", &wire.BrowserReport{URL: ascKeysURL, Title: "Users", Outline: "- main"}, &wire.BrowserReport{})
	if told := requestsText(f.Model.Requests()[asked]); !strings.Contains(told, "What Crewlet reads of SRE's Acme Desk row now: ") {
		t.Errorf("the run was told\n%s", told)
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
	f := (&deskRig{}).rig(t, []string{catalog.StartPlanTool}, goal("gone", "Sales"), goal("ok", "Desk"), evals.Say("The desk comes first."))
	answered(t, f, "Open the support desk")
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
