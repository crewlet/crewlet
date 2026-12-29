package plan_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/assistant/plan"
	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/assistantdomain"
	"github.com/crewlet/crewlet/internal/outside"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/setup"
	"github.com/crewlet/crewlet/internal/vendortext"
)

// siteSetup is a setup at a made-up desk that holds one of each kind of step:
// the connection it rests on, a switch, a sign-in the engine could not read, the
// agents, a step at the vendor and a second sign-in it works without.
func siteSetup(on bool) plan.Input {
	connected := true
	return plan.Input{Vendors: vendors(), ID: uuid.New(), Values: outside.Values{"org": {"acme"}},
		Setup: plan.Setup{Kind: "desk", Requirements: []setup.Requirement{
			{Field: "enabled", Label: "Let agents reach the desk", Kind: setup.KindToggle, Required: true,
				Connect: true, Present: on},
			{Field: "sign_in", Label: "Sign in for the company", Kind: setup.KindConsent, Required: true},
			{Field: "admin_sign_in", Label: "An admin's sign-in", Kind: setup.KindConsent},
		}, Prepare: []setup.Step{
			{ID: "connect-acme-cloud-first", Title: "Connect Acme Cloud first", Where: setup.Here,
				Needs: "acme_cloud", Connected: &connected, Text: vendortext.Plain("Connect Acme Cloud first.")},
			{ID: "turn-it-on", Title: "Turn the desk on", Where: setup.Here, Asks: []string{"enabled"}},
			{ID: "sign-in", Asks: []string{"sign_in"}},
			{ID: plan.AgentsOnStep, Title: "Turn agents on", Where: setup.Here,
				Text: vendortext.Plain("On the Agents tab, turn on each agent.")},
			{ID: "invite-each-agents-account", Title: "Invite each agent's account", Where: "Acme Desk", Optional: true,
				Text: vendortext.Of(vendortext.W("Invite it on "), vendortext.UI("Users").At(usersURL))},
		}},
		Open: wire.Link{Label: "Acme Desk setup", Screen: "integration-setup",
			Href: "#/company/integrations/desk?edit=settings"},
	}
}

// usersURL is the desk's page of who is in the company's organization.
const usersURL = "https://desk.example.com/o/acme/people"

// states is each step's id and state.
func states(card wire.PlanCard) string {
	var seat plan.SeatSteps
	if card.Seat != nil {
		seat = plan.SeatStepsOf(*card.Seat)
	}
	// A SEAT GOAL'S KEYED IDS by what each step is, so a case reads alike
	// whatever the agent and level key them by.
	named := map[string]string{seat.On: "seat-on", seat.Ready: "seat-ready"}
	var out []string
	for _, s := range card.Steps {
		id := s.ID
		if n, ok := named[id]; ok && card.Seat != nil {
			id = n
		}
		out = append(out, id+"="+string(s.State))
	}
	return strings.Join(out, " ")
}

// A PLAN IS THE INTEGRATION'S OWN SETUP, in its guide's order: the connection
// first, the switch as a form step proposing on, the sign-in as Crewlet's own
// step, agents next, and what the setup works without optional, a step at the
// vendor with its page. Mutation: build a step from anything but the setup's own
// answer, or lose the guide's order, and this fails.
func TestAPlanIsTheIntegrationsOwnSetupInOrder(t *testing.T) {
	t.Parallel()
	card := plan.Build(siteSetup(false))
	if err := (wire.Card{Type: wire.CardPlan, Plan: &card}).Validate(); err != nil {
		t.Fatal(err)
	}
	if got, want := states(card), "guide-connect-acme-cloud-first=done enabled=next sign_in=waiting guide-turn-agents-on=waiting "+
		"guide-invite-each-agents-account=optional admin_sign_in=optional"; got != want {
		t.Fatalf("steps = %s, want %s", got, want)
	}
	on, _ := plan.Step(card, "enabled")
	if on.Kind != wire.PlanChangeStep || on.Value != "true" || on.ValueSaid != "On" || on.Title != "Turn the desk on" {
		t.Errorf("the switch step = %+v, want a form step proposing On", on)
	}
	if in, _ := plan.Step(card, "sign_in"); in.Kind != wire.PlanCrewlet || in.Outside != nil {
		t.Errorf("the sign-in step = %+v, want it Crewlet's own", in)
	}
	invite, _ := plan.Step(card, "guide-invite-each-agents-account")
	if invite.Kind != wire.PlanOutside || invite.Outside == nil || invite.Outside.URL != usersURL || invite.Browser == nil {
		t.Errorf("the invite step = %+v, want the vendor's own page, worked in the browser", invite)
	}
}

// A STEP MOVES ONLY WITH THE SETUP OR THE PERSON: a saved switch is done, a
// failed check is failed with what is missing, a passing one is done, a
// skipped optional step is skipped and a required one never is, and a stopped
// plan says so. Mutation: let a skip reach a required step, or keep a failed
// check failed after the setup moved, and this fails.
func TestAStepMovesOnlyWithTheSetupOrThePerson(t *testing.T) {
	t.Parallel()
	in := siteSetup(true)
	in.State = assistantdomain.PlanState{Skipped: []string{"guide-invite-each-agents-account", "enabled"},
		Checks: map[string]wire.PlanCheck{"sign_in": {Outcome: wire.PlanCheckMissing,
			Said: "Nobody has signed in yet."}}}
	card := plan.Build(in)
	if got, want := states(card), "guide-connect-acme-cloud-first=done enabled=done sign_in=failed guide-turn-agents-on=waiting "+
		"guide-invite-each-agents-account=skipped admin_sign_in=optional"; got != want {
		t.Fatalf("steps = %s, want %s", got, want)
	}
	in.State.Checks["sign_in"] = wire.PlanCheck{Outcome: wire.PlanCheckDone, Said: "Somebody has signed in."}
	in.State.Checks["guide-turn-agents-on"] = wire.PlanCheck{Outcome: wire.PlanCheckAttested}
	in.State.Stopped = true
	card = plan.Build(in)
	if got, want := states(card), "guide-connect-acme-cloud-first=done enabled=done sign_in=done guide-turn-agents-on=done "+
		"guide-invite-each-agents-account=skipped admin_sign_in=optional"; got != want || !card.Stopped {
		t.Fatalf("steps = %s stopped %v, want %s and stopped", got, card.Stopped, want)
	}
}

// apiKey is a form that asks for one key, which holds stored.
func apiKey(stored string) []setup.Requirement {
	return []setup.Requirement{{Field: "api_key", Label: "API key", Kind: setup.KindSecret, Required: true, Connect: true,
		Present: stored != "", Stored: stored}}
}

// keyGuide is where that key is made and where it goes.
func keyGuide() []setup.Step {
	return []setup.Step{
		{ID: "create-an-api-key", Title: "Create an API key", Where: "Acme Desk", Yields: "api_key",
			Text: vendortext.Of(vendortext.W("Create one on "), vendortext.UI("API keys").At("https://desk.example.com/o/{org}/api-keys"))},
		{ID: "paste-the-key", Title: "Paste the key", Where: setup.Here, Asks: []string{"api_key"}, Text: vendortext.Plain("Paste it below.")},
	}
}

// A CREDENTIAL IS A HAND-OFF AND NEVER CARRIES A VALUE, even one the company
// already holds; a setting the engine knows the value of is proposed.
// Mutation: make a secret a form step, or copy a stored value onto a step, and
// this fails.
func TestACredentialIsAHandOffAndCarriesNoValue(t *testing.T) {
	t.Parallel()
	const secret = "api-key-not-real"
	card := plan.Build(plan.Input{Vendors: vendors(), Setup: plan.Setup{Kind: "desk", Requirements: apiKey(secret),
		Prepare: keyGuide()}})
	s, ok := plan.Step(card, "api_key")
	if !ok || s.Kind != wire.PlanHandOff || s.Value != "" || len(s.Copy) != 0 || s.State != wire.PlanDone {
		t.Errorf("a saved key = %+v, want a hand-off that is done, with no value", s)
	}
	missing := plan.Build(plan.Input{Vendors: vendors(), Setup: plan.Setup{Kind: "shop",
		Requirements: []setup.Requirement{{Field: "url", Label: "Address", Kind: setup.KindURL, Required: true,
			Connect: true, Default: "https://shop.example.com"}}}})
	if url, _ := plan.Step(missing, "url"); url.Kind != wire.PlanChangeStep || url.Value != "https://shop.example.com" {
		t.Errorf("the address = %+v, want a form step proposing the default", url)
	}
	if strings.Contains(plan.Said(card, provenance.NewBoundary()), secret) {
		t.Error("the model's words carry the credential")
	}
}

// THE LIVE SETUP OUTRANKS A STORED CHECK, and a connection is never inferred:
// a key checked done and removed since reads next, a sign-in checked done
// that the engine now reads as missing waits, and Acme Cloud not
// connected stays undone however far the steps after it went. Mutation: let a
// stored Done set a live step done, or let the later-rule reach a connect
// first step, and this fails.
func TestTheLiveSetupOutranksAStoredCheck(t *testing.T) {
	t.Parallel()
	in := siteSetup(true)
	in.Setup.Prepare[0].Connected = new(bool)
	in.Setup.Requirements[1].Resolved = new(bool)
	in.State = assistantdomain.PlanState{Checks: map[string]wire.PlanCheck{
		"sign_in": {Outcome: wire.PlanCheckDone}, "guide-turn-agents-on": {Outcome: wire.PlanCheckAttested}}}
	card := plan.Build(in)
	if got, want := states(card), "guide-connect-acme-cloud-first=next enabled=done sign_in=waiting "+
		"guide-turn-agents-on=done guide-invite-each-agents-account=optional admin_sign_in=optional"; got != want {
		t.Fatalf("steps = %s, want %s", got, want)
	}

	removed := plan.Build(plan.Input{Vendors: vendors(), Setup: plan.Setup{Kind: "desk", Requirements: apiKey(""),
		Prepare: keyGuide()}, State: assistantdomain.PlanState{Checks: map[string]wire.PlanCheck{
		"api_key": {Outcome: wire.PlanCheckDone}}}})
	if s, _ := plan.Step(removed, "api_key"); s.State == wire.PlanDone {
		t.Error("a key checked done and since removed reads done")
	}
}

// A GUIDE STEP KEEPS ITS ID WHEN THE GUIDE MOVES AROUND IT, and a step with no
// place and no vendor page is taken on Crewlet's form. Mutation: number the
// steps by position, or class a placeless step as outside, and this fails.
func TestAGuideStepKeepsItsIDAndAPlacelessStepIsCrewlets(t *testing.T) {
	t.Parallel()
	in := siteSetup(false)
	in.State = assistantdomain.PlanState{Skipped: []string{"guide-invite-each-agents-account"}}
	in.Setup.Prepare = slices.Insert(in.Setup.Prepare, 0, setup.Step{ID: "read-this-first", Title: "Read this first", Where: setup.Here,
		Text: vendortext.Plain("Read this first.")}, setup.Step{ID: "paste-the-client", Text: vendortext.Plain("Paste the client's ID and secret below, press Connect.")})
	card := plan.Build(in)
	if s, _ := plan.Step(card, "guide-invite-each-agents-account"); s.State != wire.PlanSkipped {
		t.Errorf("a skipped step reads %s once a step was added before it", s.State)
	}
	if s := card.Steps[1]; s.Kind != wire.PlanCrewlet || s.Outside != nil {
		t.Errorf("a step with no place and no vendor page = %+v, want a Crewlet step", s)
	}
}

// A STEP THAT MAKES A VALUE AT THE VENDOR IS THE VENDOR'S, link or none: an
// API token is created there, so the step is outside with the vendor's home.
// Mutation: class a placeless step by its links alone, and this fails.
func TestAStepThatMakesAValueAtTheVendorIsOutside(t *testing.T) {
	t.Parallel()
	in := siteSetup(false)
	in.Setup.Prepare = append(in.Setup.Prepare, setup.Step{ID: "create-a-user-api-token",
		Text: vendortext.Plain("Create a user API token for the account the sites are reached as."), Yields: "token"})
	s, _ := plan.Step(plan.Build(in), "guide-create-a-user-api-token")
	if s.Kind != wire.PlanOutside || s.Outside == nil || s.Outside.Root != "home" {
		t.Errorf("a token made at the vendor = %+v, want outside with the vendor's home", s)
	}
}

// answered is s as every plan is handed it: what the setup route wrote, read back.
// A setup handed over in Go holds what the wire doesn't carry.
func answered(t *testing.T, s plan.Setup) plan.Setup {
	t.Helper()
	raw, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	var read plan.Setup
	if err := json.Unmarshal(raw, &read); err != nil {
		t.Fatal(err)
	}
	return read
}

// shopForm is the form of a made-up shop whose agents each need an app of their own:
// its organization, which of its events to send, and the token one answer to that needs.
func shopForm(org, events string) []setup.Requirement {
	return []setup.Requirement{
		{Field: "org", Label: "Organization", Kind: setup.KindID, Required: true, Connect: true,
			Present: org != "", Resolved: new(org != ""), Stored: org},
		{Field: "events", Label: "Which events reach your agents", Kind: setup.KindChoice, Default: "each",
			Present: events != "", Resolved: new(events != ""), Stored: events,
			Choices: []setup.Choice{{Value: "each", Label: "Each app's own"}, {Value: "all", Label: "Everything"}}},
		{Field: "token", Label: "Organization token", Kind: setup.KindSecret, Required: true,
			AskedWhen: &setup.Gate{Field: "events", In: []string{"all"}}},
	}
}

// shopGuide is what that form says around its fields.
func shopGuide() []setup.Step {
	return []setup.Step{
		{ID: "name-the-organization", Text: vendortext.Plain("Name the organization you sell as."),
			Yields: "org", Asks: []string{"org"}},
		{ID: "only-for-every-event", Text: vendortext.Plain("Only for every event, create a token with events:all."),
			Yields: "token"},
		{ID: "create-each-agents-app", Text: vendortext.Plain("Connect, then create each agent's app from the Agents tab."),
			PerAgent: true},
	}
}

// agentsPlan is the shop's plan for a company with its organization set or not, and its
// agents' own setups.
func agentsPlan(t *testing.T, org string, seats []plan.Seat, waiting ...string) wire.PlanCard {
	t.Helper()
	return agentsPlanOf(t, shopForm(org, ""), seats, waiting...)
}

// agentsPlanOf is the shop's plan for a company that answered its form as reqs hold.
func agentsPlanOf(t *testing.T, reqs []setup.Requirement, seats []plan.Seat, waiting ...string) wire.PlanCard {
	t.Helper()
	return plan.Build(plan.Input{Vendors: vendors(),
		ID: uuid.New(),
		Setup: answered(t, plan.Setup{Kind: "shop", Configured: true, Requirements: reqs,
			Prepare: shopGuide(), Satisfied: len(setup.Outstanding(reqs)) == 0,
			AgentsWaiting: append([]string{}, waiting...), Seats: seats}),
		Open: wire.Link{Label: "Acme Shop setup", Href: "#/company/integrations/shop?edit=settings"},
		Page: wire.Link{Label: "Acme Shop", Href: "#/company/integrations/shop"},
		Agent: func(handle, name string) wire.Link {
			return wire.Link{Label: name + " on Acme Shop", Screen: "integration-agent",
				Href: "#/company/integrations/shop?seat=" + handle + "&tab=agents"}
		},
	})
}

var (
	reviewer = plan.Seat{Handle: "reviewer", Name: "Reviewer", Satisfied: true, Detail: "acme-reviewer"}
	coder    = plan.Seat{Handle: "coder", Name: "Coder",
		Detail: "no app of its own yet, so this agent acts as nobody on Acme Shop"}
)

// A CONNECTED INTEGRATION'S PLAN OFFERS NO CONNECT STEP: its connection is
// done, and what is left is each waiting agent's own step, named, on its own
// row of the Agents tab. Mutation: read a waiting agent as the connection
// unfinished, keep the token only one answer needs as required, or open the
// integration's page in place of the agent's row, and this fails.
func TestAConnectedPlanNamesTheAgentWaitingAndNoConnectStep(t *testing.T) {
	t.Parallel()
	card := agentsPlan(t, "acme", []plan.Seat{reviewer, coder}, "coder")
	if err := (wire.Card{Type: wire.CardPlan, Plan: &card}).Validate(); err != nil {
		t.Fatal(err)
	}
	if got, want := states(card), "org=done guide-only-for-every-event=optional seat-coder=next"; got != want {
		t.Fatalf("steps = %s, want %s", got, want)
	}
	s, _ := plan.Step(card, "seat-coder")
	if s.Title != "Finish Coder's setup on shop" || s.Kind != wire.PlanCrewlet || s.Open == nil ||
		s.Open.Href != "#/company/integrations/shop?seat=coder&tab=agents" ||
		s.Open.Label != "Coder on Acme Shop" {
		t.Errorf("the agent's step = %+v, want its app created from its row of the Agents tab", s)
	}
}

// WHAT ONLY ONE ANSWER ASKS FOR IS A STEP WHILE THAT ANSWER STANDS, and none
// otherwise: the token of every event here, which the cases beside
// this one leave out. Mutation: read a field as required without its gate, or
// leave every gated field out, and this fails.
func TestAPlanAsksForWhatAnAnswerNeedsWhileItStands(t *testing.T) {
	t.Parallel()
	want := "org=done guide-only-for-every-event=next guide-create-each-agents-app=waiting token=waiting"
	if got := states(agentsPlanOf(t, shopForm("acme", "all"), []plan.Seat{reviewer})); got != want {
		t.Errorf("every event: steps = %s, want %s", got, want)
	}

	gated := func(site string) string {
		return states(plan.Build(plan.Input{Vendors: vendors(), ID: uuid.New(), Setup: answered(t, plan.Setup{Kind: "shop", Requirements: []setup.Requirement{
			{Field: "site", Label: "Site", Kind: setup.KindChoice, Required: true, Present: true, Stored: site},
			{Field: "address", Label: "Address", Kind: setup.KindURL, Required: true, Connect: true,
				AskedWhen: &setup.Gate{Field: "site", In: []string{"own"}}},
		}, Prepare: []setup.Step{{ID: "say-where", Text: vendortext.Plain("Say where it is."), Asks: []string{"site", "address"}}}})}))
	}
	if got, want := gated("own"), "site=done address=next"; got != want {
		t.Errorf("a guide's step under its answer: steps = %s, want %s", got, want)
	}
	if got, want := gated("cloud"), "site=done"; got != want {
		t.Errorf("a guide's step under another answer: steps = %s, want %s", got, want)
	}
}

// AND AN UNFINISHED CONNECTION IS STILL THE PLAN'S FIRST STEP, with no agent's.
func TestAnUnfinishedPlanLeadsWithTheConnection(t *testing.T) {
	t.Parallel()
	card := agentsPlan(t, "", []plan.Seat{coder}, "coder")
	if got, want := states(card), "org=next guide-only-for-every-event=optional "+
		"guide-create-each-agents-app=waiting"; got != want {
		t.Fatalf("steps = %s, want %s", got, want)
	}
}

// A CONNECTION NO AGENT ACTS ON YET leads with the agents' step; one where an
// agent acts and none waits is done.
func TestAConnectedPlanWithNoAgentWaitingReadsTheAgents(t *testing.T) {
	t.Parallel()
	if got, want := states(agentsPlan(t, "acme", []plan.Seat{{Handle: "coder", Name: "Coder"}})),
		"org=done guide-only-for-every-event=optional guide-create-each-agents-app=next"; got != want {
		t.Errorf("nobody acting: steps = %s, want %s", got, want)
	}
	if got, want := states(agentsPlan(t, "acme", []plan.Seat{reviewer, {Handle: "writer"}})),
		"org=done guide-only-for-every-event=optional guide-create-each-agents-app=done"; got != want {
		t.Errorf("one acting: steps = %s, want %s", got, want)
	}
}

// EVERY VENDOR STEP OF A PLAN OPENS THE COMPANY'S OWN PAGE, built in the engine
// from the values the places route answers (it never sends an address): the
// page the step links where the company holds it, else the vendor's home, and
// none where the values were not read. Mutation: read a page's address from
// the places answer, or match a step's link by exact string, and this fails.
func TestEveryVendorStepOfAPlanOpensTheCompanysOwnPage(t *testing.T) {
	t.Parallel()
	in := plan.Input{Vendors: vendors(), Setup: plan.Setup{Kind: "desk", Prepare: keyGuide()},
		Values: outside.Values{"org": {"acme-42"}}}
	const want = "https://desk.example.com/o/acme-42/api-keys"
	at := 0
	for _, s := range plan.Build(in).Steps {
		if s.Kind != wire.PlanOutside {
			continue
		}
		if at++; s.Outside == nil || s.Outside.URL != want {
			t.Errorf("step %s opens %+v, want %s", s.ID, s.Outside, want)
		}
	}
	if at == 0 {
		t.Error("the guide has no step at the vendor, so the case asserts nothing")
	}
	in.Values = nil
	for _, s := range plan.Build(in).Steps {
		if s.Outside != nil {
			t.Errorf("step %s opens %s with no values read", s.ID, s.Outside.URL)
		}
	}
}
