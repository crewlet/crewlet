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
	"github.com/crewlet/crewlet/internal/atlassian"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/datadog"
	"github.com/crewlet/crewlet/internal/digitalocean"
	"github.com/crewlet/crewlet/internal/github"
	"github.com/crewlet/crewlet/internal/gitlab"
	"github.com/crewlet/crewlet/internal/googleplay"
	"github.com/crewlet/crewlet/internal/outside"
	"github.com/crewlet/crewlet/internal/setup"
	"github.com/crewlet/crewlet/internal/vendortext"
)

const usersURL = "https://play.google.com/console/developers/users-and-permissions"

// play is Google Play's setup as the surface answers it for a company whose
// Google Cloud is connected and whose Play switch is off.
func play() plan.Input {
	connected := true
	guide := googleplay.Guide()
	guide.Prepare[0].Connected = &connected
	reqs := googleplay.Requirements(nil)
	reader := setup.Requirement{Field: "reader", Label: "Company reader", Kind: setup.KindAddIdentity,
		Identity: &setup.IdentityStep{Email: "reader@acme-id.iam.gserviceaccount.com",
			Role:  setup.IdentityRole{ID: "VIEW", Name: "View app information"},
			Where: googleplay.Guide().Prepare[2].Text, Level: "company", State: "unknown"}}
	reqs = slices.Insert(reqs, 1, reader)
	return plan.Input{Vendors: outside.BuiltIn(),
		ID:     uuid.New(),
		Setup:  plan.Setup{Kind: "google_play", Requirements: reqs, Prepare: guide.Prepare},
		Values: outside.Values{},
		Open: wire.Link{Label: "Google Play setup", Screen: "integration-setup",
			Href: "#/company/integrations/google_play?edit=settings"},
	}
}

// states is each step's id and state.
func states(card wire.PlanCard) string {
	var seat plan.SeatSteps
	if card.Seat != nil {
		seat = plan.SeatStepsOf(*card.Seat)
	}
	// A SEAT GOAL'S KEYED IDS by what each step is, so a case reads alike
	// whatever the agent and level key them by.
	named := map[string]string{seat.On: "seat-on", seat.Invite: "seat-invite", seat.Ready: "seat-ready"}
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
// first, the switch as a form step proposing on, the reader as an outside step
// with its page and the values to copy, agents next, and what the setup works
// without optional. Mutation: build a step from anything but the setup's own
// answer, or lose the guide's order, and this fails.
func TestAPlanIsTheIntegrationsOwnSetupInOrder(t *testing.T) {
	t.Parallel()
	card := plan.Build(play())
	if err := (wire.Card{Type: wire.CardPlan, Plan: &card}).Validate(); err != nil {
		t.Fatal(err)
	}
	if got, want := states(card), "guide-connect-google-cloud-first=done enabled=next reader=waiting guide-turn-agents-on=waiting "+
		"guide-invite-each-agents-account=optional google_sign_in=optional"; got != want {
		t.Fatalf("steps = %s, want %s", got, want)
	}
	on, _ := plan.Step(card, "enabled")
	if on.Kind != wire.PlanChangeStep || on.Value != "true" || on.ValueSaid != "On" || on.Title != "Turn Google Play on" {
		t.Errorf("the switch step = %+v, want a form step proposing On", on)
	}
	reader, _ := plan.Step(card, "reader")
	if reader.Kind != wire.PlanOutside || reader.Outside == nil || reader.Outside.URL != usersURL ||
		len(reader.Copy) != 2 || reader.Copy[0].Value != "reader@acme-id.iam.gserviceaccount.com" {
		t.Errorf("the reader step = %+v, want Users and permissions and the email and role to copy", reader)
	}
}

// A STEP MOVES ONLY WITH THE SETUP OR THE PERSON: a saved switch is done, a
// failed check is failed with what is missing, a passing one is done, a
// skipped optional step is skipped and a required one never is, and a stopped
// plan says so. Mutation: let a skip reach a required step, or keep a failed
// check failed after the setup moved, and this fails.
func TestAStepMovesOnlyWithTheSetupOrThePerson(t *testing.T) {
	t.Parallel()
	in := play()
	in.Setup.Requirements = googleplay.Requirements(&config.Company{Integrations: config.Integrations{
		GooglePlay: &config.GooglePlay{Enabled: true}}})
	in.Setup.Requirements = slices.Insert(in.Setup.Requirements, 1, play().Setup.Requirements[1])
	in.State = assistantdomain.PlanState{Skipped: []string{"guide-invite-each-agents-account", "enabled"},
		Checks: map[string]wire.PlanCheck{"reader": {Outcome: wire.PlanCheckMissing,
			Said: "The reader reaches no app yet."}}}
	card := plan.Build(in)
	if got, want := states(card), "guide-connect-google-cloud-first=done enabled=done reader=failed guide-turn-agents-on=waiting "+
		"guide-invite-each-agents-account=skipped google_sign_in=optional"; got != want {
		t.Fatalf("steps = %s, want %s", got, want)
	}
	in.State.Checks["reader"] = wire.PlanCheck{Outcome: wire.PlanCheckDone, Said: "It reaches 2 apps."}
	in.State.Checks["guide-turn-agents-on"] = wire.PlanCheck{Outcome: wire.PlanCheckAttested}
	in.State.Stopped = true
	card = plan.Build(in)
	if got, want := states(card), "guide-connect-google-cloud-first=done enabled=done reader=done guide-turn-agents-on=done "+
		"guide-invite-each-agents-account=skipped google_sign_in=optional"; got != want || !card.Stopped {
		t.Fatalf("steps = %s stopped %v, want %s and stopped", got, card.Stopped, want)
	}
}

// A CREDENTIAL IS A HAND-OFF AND NEVER CARRIES A VALUE, even one the company
// already holds; a setting the engine knows the value of is proposed.
// Mutation: make a secret a form step, or copy a stored value onto a step, and
// this fails.
func TestACredentialIsAHandOffAndCarriesNoValue(t *testing.T) {
	t.Parallel()
	reqs := datadog.Requirements(nil, nil)
	for i := range reqs {
		if reqs[i].Field == "api_key" {
			reqs[i].Present, reqs[i].Stored = true, "dd-secret-value"
		}
	}
	card := plan.Build(plan.Input{Vendors: outside.BuiltIn(), Setup: plan.Setup{Kind: "datadog", Requirements: reqs,
		Prepare: datadog.Guide().Prepare}})
	for _, id := range []string{"api_key", "app_key"} {
		s, ok := plan.Step(card, id)
		if !ok || s.Kind != wire.PlanHandOff || s.Value != "" || len(s.Copy) != 0 {
			t.Errorf("%s = %+v, want a hand-off with no value", id, s)
		}
	}
	if s, _ := plan.Step(card, "api_key"); s.State != wire.PlanDone {
		t.Errorf("a saved key is %s, want done", s.State)
	}
	if site, _ := plan.Step(card, "site"); site.Kind != wire.PlanChangeStep || site.Value != datadog.DefaultSite {
		t.Errorf("the site = %+v, want a form step proposing the default", site)
	}
	if strings.Contains(plan.Said(card), "dd-secret-value") {
		t.Error("the model's words carry the credential")
	}
}

// THE LIVE SETUP OUTRANKS A STORED CHECK, and a connection is never inferred:
// a key checked done and removed since reads next, an identity checked done
// that the engine now sees missing reads waiting, and Google Cloud not
// connected stays undone however far the steps after it went. Mutation: let a
// stored Done set a live step done, or let the later-rule reach a connect
// first step, and this fails.
func TestTheLiveSetupOutranksAStoredCheck(t *testing.T) {
	t.Parallel()
	in := play()
	in.Setup.Prepare[0].Connected = new(bool)
	in.Setup.Requirements[1].Identity.State = "missing"
	in.Setup.Requirements = googleplay.Requirements(&config.Company{Integrations: config.Integrations{
		GooglePlay: &config.GooglePlay{Enabled: true}}})
	in.Setup.Requirements = slices.Insert(in.Setup.Requirements, 1, play().Setup.Requirements[1])
	in.Setup.Requirements[1].Identity.State = "missing"
	in.State = assistantdomain.PlanState{Checks: map[string]wire.PlanCheck{
		"reader": {Outcome: wire.PlanCheckDone}, "guide-turn-agents-on": {Outcome: wire.PlanCheckAttested}}}
	card := plan.Build(in)
	if got, want := states(card), "guide-connect-google-cloud-first=next enabled=done reader=waiting "+
		"guide-turn-agents-on=done guide-invite-each-agents-account=optional google_sign_in=optional"; got != want {
		t.Fatalf("steps = %s, want %s", got, want)
	}

	dd := datadog.Requirements(nil, nil)
	ddPlan := plan.Build(plan.Input{Vendors: outside.BuiltIn(), Setup: plan.Setup{Kind: "datadog", Requirements: dd,
		Prepare: datadog.Guide().Prepare}, State: assistantdomain.PlanState{Checks: map[string]wire.PlanCheck{
		"api_key": {Outcome: wire.PlanCheckDone}}}})
	if s, _ := plan.Step(ddPlan, "api_key"); s.State == wire.PlanDone {
		t.Error("a key checked done and since removed reads done")
	}
}

// A GUIDE STEP KEEPS ITS ID WHEN THE GUIDE MOVES AROUND IT, and a step with no
// place and no vendor page is taken on Crewlet's form. Mutation: number the
// steps by position, or class a placeless step as outside, and this fails.
func TestAGuideStepKeepsItsIDAndAPlacelessStepIsCrewlets(t *testing.T) {
	t.Parallel()
	in := play()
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
	in := play()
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

// githubPlan is GitHub's plan for a company with the organization and webhook
// secret set or not, and its agents' own setups.
func githubPlan(t *testing.T, org string, seats []plan.Seat, waiting ...string) wire.PlanCard {
	t.Helper()
	block := &config.GitHub{Enabled: true, WebhookSecret: "${GH_SIGN}"}
	if org != "" {
		block.Provisioning = &config.GitHubProvisioning{Org: org}
	}
	return githubPlanOf(t, block, seats, waiting...)
}

// githubPlanOf is GitHub's plan for a company whose document has block.
func githubPlanOf(t *testing.T, block *config.GitHub, seats []plan.Seat, waiting ...string) wire.PlanCard {
	t.Helper()
	reqs := github.Requirements(block, func(string) (string, bool) { return "s", true })
	return plan.Build(plan.Input{Vendors: outside.BuiltIn(),
		ID: uuid.New(),
		Setup: answered(t, plan.Setup{Kind: "github", Configured: true, Requirements: reqs,
			Prepare: github.Guide().Prepare, Satisfied: len(setup.Outstanding(reqs)) == 0,
			AgentsWaiting: append([]string{}, waiting...), Seats: seats}),
		Open: wire.Link{Label: "GitHub setup", Href: "#/company/integrations/github?edit=settings"},
		Page: wire.Link{Label: "GitHub", Href: "#/company/integrations/github"},
		Agent: func(handle, name string) wire.Link {
			return wire.Link{Label: name + " on GitHub", Screen: "integration-agent",
				Href: "#/company/integrations/github?seat=" + handle + "&tab=agents"}
		},
	})
}

var (
	reviewer = plan.Seat{Handle: "reviewer", Name: "Reviewer", Satisfied: true, Detail: "acme-reviewer"}
	coder    = plan.Seat{Handle: "coder", Name: "Coder", Step: "create_app",
		Detail: "no app of its own yet, so this agent acts as nobody on GitHub"}
)

// A CONNECTED INTEGRATION'S PLAN OFFERS NO CONNECT STEP: its connection is
// done, and what is left is each waiting agent's own step, named, on its own
// row of the Agents tab. Mutation: read a waiting agent as the connection
// unfinished, keep the token only one answer needs as required, or open the
// integration's page in place of the agent's row, and this fails.
func TestAConnectedPlanNamesTheAgentWaitingAndNoConnectStep(t *testing.T) {
	t.Parallel()
	card := githubPlan(t, "acme", []plan.Seat{reviewer, coder}, "coder")
	if err := (wire.Card{Type: wire.CardPlan, Plan: &card}).Validate(); err != nil {
		t.Fatal(err)
	}
	if got, want := states(card), "provisioning.org=done guide-only-for-organization-wide-events=optional "+
		"seat-coder=next"; got != want {
		t.Fatalf("steps = %s, want %s", got, want)
	}
	s, _ := plan.Step(card, "seat-coder")
	if s.Title != "Create Coder's app on GitHub" || s.Kind != wire.PlanCrewlet || s.Open == nil ||
		s.Open.Href != "#/company/integrations/github?seat=coder&tab=agents" ||
		s.Open.Label != "Coder on GitHub" {
		t.Errorf("the agent's step = %+v, want its app created from its row of the Agents tab", s)
	}
}

// WHAT ONLY ONE ANSWER ASKS FOR IS A STEP WHILE THAT ANSWER STANDS, and none
// otherwise: the token of organization-wide events here, which the cases beside
// this one leave out. Mutation: read a field as required without its gate, or
// leave every gated field out, and this fails.
func TestAPlanAsksForWhatAnAnswerNeedsWhileItStands(t *testing.T) {
	t.Parallel()
	block := &config.GitHub{Enabled: true, WebhookSecret: "${GH_SIGN}",
		Provisioning: &config.GitHubProvisioning{Org: "acme", OrgWebhook: config.ContainerWebhookRequire}}
	want := "provisioning.org=done guide-only-for-organization-wide-events=next " +
		"guide-connect-then-create-each-agents=waiting token=waiting"
	if got := states(githubPlanOf(t, block, []plan.Seat{reviewer})); got != want {
		t.Errorf("organization-wide: steps = %s, want %s", got, want)
	}

	gated := func(site string) string {
		return states(plan.Build(plan.Input{Vendors: outside.BuiltIn(), ID: uuid.New(), Setup: answered(t, plan.Setup{Kind: "gitlab", Requirements: []setup.Requirement{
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
	card := githubPlan(t, "", []plan.Seat{coder}, "coder")
	if got, want := states(card), "provisioning.org=next guide-only-for-organization-wide-events=optional "+
		"guide-connect-then-create-each-agents=waiting"; got != want {
		t.Fatalf("steps = %s, want %s", got, want)
	}
}

// A CONNECTION NO AGENT ACTS ON YET leads with the agents' step; one where an
// agent acts and none waits is done.
func TestAConnectedPlanWithNoAgentWaitingReadsTheAgents(t *testing.T) {
	t.Parallel()
	if got, want := states(githubPlan(t, "acme", []plan.Seat{{Handle: "coder", Name: "Coder", Step: "create_app"}})),
		"provisioning.org=done guide-only-for-organization-wide-events=optional "+
			"guide-connect-then-create-each-agents=next"; got != want {
		t.Errorf("nobody acting: steps = %s, want %s", got, want)
	}
	if got, want := states(githubPlan(t, "acme", []plan.Seat{reviewer, {Handle: "writer", Step: "create_app"}})),
		"provisioning.org=done guide-only-for-organization-wide-events=optional "+
			"guide-connect-then-create-each-agents=done"; got != want {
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
	cases := []struct {
		kind   string
		guide  []setup.Step
		values outside.Values
		want   string
	}{
		{"datadog", datadog.Guide().Prepare, outside.Values{"site": {"us5.datadoghq.com"}},
			"https://us5.datadoghq.com/organization-settings/api-keys"},
		{"gitlab", gitlab.Guide().Prepare, outside.Values{}, outside.GitLabLegacyToken},
		{"digitalocean", digitalocean.Guide().Prepare, outside.Values{},
			"https://cloud.digitalocean.com/account/api/tokens/new"},
		{"atlassian", atlassian.Guide(nil).Prepare, outside.Values{"org_id": {"abc-123"}},
			"https://admin.atlassian.com/o/abc-123/api-keys"},
	}
	for _, c := range cases {
		in := plan.Input{Vendors: outside.BuiltIn(), Setup: plan.Setup{Kind: c.kind, Prepare: c.guide}, Values: c.values}
		var pages []string
		for _, s := range plan.Build(in).Steps {
			if s.Kind != wire.PlanOutside {
				continue
			}
			if s.Outside == nil {
				t.Errorf("%s step %s opens no page", c.kind, s.ID)
				continue
			}
			pages = append(pages, s.Outside.URL)
		}
		if !slices.Contains(pages, c.want) {
			t.Errorf("%s's vendor steps open %v, want %s among them", c.kind, pages, c.want)
		}
		in.Values = nil
		for _, s := range plan.Build(in).Steps {
			if s.Outside != nil {
				t.Errorf("%s step %s opens %s with no values read", c.kind, s.ID, s.Outside.URL)
			}
		}
	}
}

// A STEP ITS REQUIREMENT'S CHECK DECIDES IS NEVER DONE ON A RUN'S WORD: a
// browser run that ended done leaves the company reader's step current and
// checking, a check older than the run changes nothing, a check after it that
// still finds the reader missing fails the step and refutes the run (which
// alone lets it run again), one whose read did not happen keeps it checking,
// and only a check that reads it done finishes it, or one Crewlet cannot
// make, which leaves the run's word. A step with no check is still done by
// its run. Mutation: let a run's done finish a checked step, as it did, a
// pending check refute it, or a failed read take the run's word, and this
// fails.
func TestABrowserRunNeverFinishesAStepItsCheckDecides(t *testing.T) {
	t.Parallel()
	in := play()
	in.Setup.Requirements = googleplay.Requirements(&config.Company{Integrations: config.Integrations{
		GooglePlay: &config.GooglePlay{Enabled: true}}})
	in.Setup.Requirements = slices.Insert(in.Setup.Requirements, 1, play().Setup.Requirements[1])
	const before, ran, after = "2026-01-02T10:00:00Z", "2026-01-02T10:05:00Z", "2026-01-02T10:06:00Z"
	in.State = assistantdomain.PlanState{
		Runs:   map[string]wire.PlanRun{"reader": {Outcome: wire.PlanRunDone, Said: "Invited.", At: ran}},
		Checks: map[string]wire.PlanCheck{"reader": {Outcome: wire.PlanCheckMissing, Said: "Nothing yet.", At: before}},
	}
	card := plan.Build(in)
	reader, _ := plan.Step(card, "reader")
	if reader.State != wire.PlanChecking || reader.Run == nil || reader.Watch != wire.PlanWatchCheck {
		t.Fatalf("after a run done, the reader = %s run %v watch %q, want checking by its check",
			reader.State, reader.Run, reader.Watch)
	}
	if current, _ := plan.Current(card); current.ID != "reader" {
		t.Fatalf("the current step is %q, want the reader's until its check reads it", current.ID)
	}
	// THE RUN STANDS until a check after it refutes it: never run again before.
	if !plan.RunStands(reader) || plan.Refuted(reader) {
		t.Errorf("a run no check since refutes: stands %v refuted %v, want it standing",
			plan.RunStands(reader), plan.Refuted(reader))
	}
	in.State.Checks["reader"] = wire.PlanCheck{Outcome: wire.PlanCheckPending, Said: "Still applying.", At: after}
	if reader, _ = plan.Step(plan.Build(in), "reader"); !plan.RunStands(reader) {
		t.Errorf("a check after the run that reads it pending leaves the run refuted, want it standing")
	}
	in.State.Checks["reader"] = wire.PlanCheck{Outcome: wire.PlanCheckMissing, Said: "Nothing yet.", At: after}
	if reader, _ = plan.Step(plan.Build(in), "reader"); reader.State != wire.PlanFailed ||
		!plan.Refuted(reader) || plan.RunStands(reader) {
		t.Fatalf("a check after the run that finds it missing reads %s (refuted %v), want failed and refuted",
			reader.State, plan.Refuted(reader))
	}
	in.State.Checks["reader"] = wire.PlanCheck{Outcome: wire.PlanCheckDone, Said: "It reaches 2 apps.", At: after}
	if reader, _ = plan.Step(plan.Build(in), "reader"); reader.State != wire.PlanDone {
		t.Fatalf("a check that reads it done leaves it %s, want done", reader.State)
	}
	// A CHECK THAT CANNOT ANSWER never strands it: the run's word is all there is.
	in.State.Checks["reader"] = wire.PlanCheck{Outcome: wire.PlanCheckUnchecked, Said: "Next pass.", At: after}
	if reader, _ = plan.Step(plan.Build(in), "reader"); reader.State != wire.PlanDone {
		t.Fatalf("a check that cannot answer after the run leaves it %s, want done on the run", reader.State)
	}
	// A READ THAT DID NOT HAPPEN says nothing either way: the step keeps
	// checking, never done on the run's word nor refuted.
	in.State.Checks["reader"] = wire.PlanCheck{Outcome: wire.PlanCheckUnread, Said: "Could not read.", At: after}
	if reader, _ = plan.Step(plan.Build(in), "reader"); reader.State != wire.PlanChecking ||
		plan.Refuted(reader) || !plan.RunStands(reader) {
		t.Fatalf("a check whose read failed after the run leaves it %s (refuted %v), want checking",
			reader.State, plan.Refuted(reader))
	}
}
