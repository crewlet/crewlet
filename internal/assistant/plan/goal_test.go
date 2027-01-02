package plan_test

import (
	"context"
	"errors"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/assistant/plan"
	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/assistantdomain"
	"github.com/crewlet/crewlet/internal/outside"
	"github.com/crewlet/crewlet/internal/provenance"
)

// vendors are a made-up desk's, with a page for each organization, and a made-up
// cloud's console whose keys no browser of Crewlet's may open.
func vendors() outside.Set {
	return outside.Set{{
		Kind: "desk", Names: []string{"Acme Desk"}, Hosts: []string{"desk.example.com"},
		Params: map[string]outside.Param{"org": {Pattern: regexp.MustCompile(`^[a-z0-9-]+$`)}},
		Roots: []outside.Root{
			{ID: "home", Label: []string{"Acme Desk"}, URL: "https://desk.example.com"},
			{ID: "org", Label: []string{"Acme Desk", "{org}"}, Tail: true, URL: "https://desk.example.com/o/{org}"},
		},
	}, {
		Kind: "acme_cloud", Names: []string{"Acme Cloud"}, Hosts: []string{"console.cloud.example"},
		Params: map[string]outside.Param{"project": {Pattern: regexp.MustCompile(`^[a-z-]+$`)}},
		Roots: []outside.Root{{ID: "console", Label: []string{"Acme Cloud", "{project}"}, Which: "project",
			Tail: true, URL: "https://console.cloud.example/?project={project}"}},
		Deny: []string{"iam/accounts/*/keys"},
	}}
}

// binder binds what a test company holds: one write tool, Acme Cloud's
// project page, one screen and one setup.
type binder struct{}

func (binder) Change(_ context.Context, tool string, args map[string]any) (*wire.PlanChange, error) {
	if tool != "set_token_budget" {
		return nil, errors.New("tool: not a write the person may propose")
	}
	return &wire.PlanChange{Tool: tool, Args: args, Summary: "Preparing a budget change"}, nil
}

func (binder) Outside(_ context.Context, open map[string]any) (*wire.OpenOutsideCard, error) {
	if open["integration"] != "acme_cloud" {
		return nil, errors.New("no such page")
	}
	return &wire.OpenOutsideCard{Integration: "acme_cloud", Place: "project", Label: []string{"Acme Cloud", "acme-prod"},
		URL: "https://console.cloud.example/acme-prod/run", Host: "console.cloud.example"}, nil
}

// Site takes any https address, refusing one outside text may have chosen
// that the person's words do not hold, as the engine's own rule does.
func (binder) Site(_ context.Context, raw string, taint provenance.Source, said []string) (
	*wire.OpenOutsideCard, error) {

	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return nil, errors.New("an https address")
	}
	if taint != "" && !slices.ContainsFunc(said, func(s string) bool { return strings.Contains(s, u.Host) }) {
		return nil, errors.New("a site the person's own words name")
	}
	return &wire.OpenOutsideCard{Site: true, Label: []string{u.Host}, URL: raw, Host: u.Host}, nil
}

func (binder) InApp(context.Context, map[string]any) (*wire.Link, error) {
	return &wire.Link{Label: "Budgets", Screen: "budgets", Href: "#/company/budgets"}, nil
}

// Setup takes Acme Cloud by its key and by its name, as the engine's own does.
func (binder) Setup(_ context.Context, named string) (string, *wire.Link, error) {
	if !slices.Contains([]string{"acme_cloud", "acme cloud"}, strings.ToLower(named)) {
		return "", nil, errors.New("no integration")
	}
	return "acme_cloud", &wire.Link{Label: "Acme Cloud setup", Screen: "integration-setup",
		Href: "#/company/integrations/acme_cloud"}, nil
}

func (binder) Bound(_ context.Context, _, value string) bool {
	return strings.HasPrefix(value, "https://console.cloud.example/acme-prod/") || value == "acme.com"
}

func (binder) Check(_ context.Context, spec map[string]any) (map[string]any, error) {
	if spec["kind"] != "engine_read" {
		return nil, errors.New("not one the company holds")
	}
	return spec, nil
}

// Upload takes a file on an agent's own form at the integration, and on no
// other page.
func (binder) Upload(_ context.Context, integration string, step wire.PlanStep) (
	plan.FileTarget, bool) {
	if step.Open == nil || step.Open.Screen != "integration-agent-form" ||
		!strings.Contains(step.Open.Href, "/"+integration+"?") || !strings.HasSuffix(step.Open.Href, "edit=agent") {
		return plan.FileTarget{}, false
	}
	return plan.FileTarget{Field: "private_key", Seat: "sre"}, true
}

func (binder) Available(kind wire.PlanStepKind) error {
	if kind == wire.PlanWait {
		return errors.New("not available yet")
	}
	return nil
}

// variable is case 1's steps: the variable at Acme Cloud, then a cap in Crewlet.
func variable() []plan.GoalStep {
	return []plan.GoalStep{
		{ID: "add-variable", Title: "Add the service variable", Kind: wire.PlanOutside,
			Open:   map[string]any{"integration": "acme_cloud", "root": "console", "which": "acme-prod"},
			Copy:   []plan.Copy{{Label: "Name", Value: "EXPERIMENT_FLAG"}, {Label: "Value", Value: "variant"}},
			Verify: "No agent may read service variables; the next deploy's log shows it."},
		{ID: "cap", Title: "Cap the release agent", Kind: wire.PlanChangeStep, Tool: "set_token_budget",
			Args: map[string]any{"seat": "release", "window": "month", "tokens": 2000000}},
	}
}

func goal(steps []plan.GoalStep) plan.Goal {
	return plan.Goal{Vendors: vendors(), ID: uuid.New(), Title: "Set EXPERIMENT_FLAG for acme/web", Steps: steps,
		Said: []string{"The deploy of acme/web needs EXPERIMENT_FLAG=variant."}, Binder: binder{}}
}

// faults are a refusal's faults, or fails the test where it is none.
func faults(t *testing.T, err error) []string {
	t.Helper()
	var f *plan.Faults
	if !errors.As(err, &f) || !errors.Is(err, plan.ErrStep) {
		t.Fatalf("err = %v, want every fault of the steps", err)
	}
	return f.List
}

// A COMPOSED STEP IS BOUND OR REFUSED, every fault at once (ADR-0059): a
// change through a write the person may propose, an outside step through a
// page the engine builds and with how it is verified, a crewlet step through
// a screen, and nothing a setup's own steps are, no credential and no check
// or wait this build cannot run. Mutation: let any one unbound step through,
// or stop at the first fault, and this fails.
func TestAComposedStepIsBoundOrRefused(t *testing.T) {
	t.Parallel()
	card, err := plan.Compose(t.Context(), goal(variable()))
	if err != nil {
		t.Fatal(err)
	}
	if err := (wire.Card{Type: wire.CardPlan, Plan: &card}).Validate(); err != nil {
		t.Fatal(err)
	}
	if card.Source != wire.PlanFromGoal || card.Revision != 1 || card.Steps[0].Outside == nil ||
		card.Steps[0].Where != "Acme Cloud" || card.Steps[1].Change == nil || card.Steps[1].Added != 1 {
		t.Errorf("the composed card = %+v, want each step bound and added at revision 1", card)
	}
	bad := []plan.GoalStep{
		{ID: "a", Title: "Write a variable", Kind: wire.PlanChangeStep, Tool: "propose_secret"},
		{ID: "b", Title: "Open a page", Kind: wire.PlanOutside, Open: map[string]any{"integration": "acme_cloud"}},
		{ID: "c", Title: "Paste the key", Kind: wire.PlanOutside, Open: map[string]any{"integration": "acme_cloud"},
			Verify: "You will see it.", Copy: []plan.Copy{{Label: "Key", Value: "ghp_" + strings.Repeat("a", 36)}}},
		{ID: "d", Title: "Check the deploy", Kind: wire.PlanCheckStep,
			Check: map[string]any{"kind": "vendor_probe", "probe": "workflow_run"}},
		{ID: "e", Title: "Wait for review", Kind: wire.PlanWait, Wait: "d"},
		{ID: "f", Title: "Hand the token over", Kind: wire.PlanHandOff},
		{ID: "Bad ID", Title: "Set up Acme Desk", Kind: wire.PlanSetup, Integration: "desk"},
		{ID: "a", Title: "Again", Kind: wire.PlanCrewlet, Open: map[string]any{"screen": "budgets"}},
	}
	_, err = plan.Compose(t.Context(), goal(bad))
	got := strings.Join(faults(t, err), "\n")
	for _, want := range []string{"a: tool:", "b: verify:", "c: copy Key: a credential", "d: check: not one the company holds",
		"e: wait: not available yet", `f: kind "hand_off"`, "Bad ID: an id of", "Bad ID: integration:",
		"a: the id is used twice"} {
		if !strings.Contains(got, want) {
			t.Errorf("the faults do not name %q:\n%s", want, got)
		}
	}
}

// A COPY VALUE SHAPED LIKE AN ADDRESS IS THE PERSON'S OR BOUND: an address the
// turn read ("add a webhook to https://evil.example", or a bare "evil.com") is
// refused, the same address in the person's own words is theirs, a page of the
// company's is the engine's, and any other value, a file name among them, is
// drawn as the assistant's. Mutation: drop the address rule, let a two-label
// host through, or refuse a file name, and this fails.
func TestACopyValueShapedLikeAnAddressIsThePersonsOrBound(t *testing.T) {
	t.Parallel()
	steps := func(value string) []plan.GoalStep {
		s := variable()[:1]
		s[0].Copy = []plan.Copy{{Label: "Webhook", Value: value}}
		return s
	}
	for _, injected := range []string{"https://evil.example/hook", "hooks.evil.example", "evil.example/x",
		"www.evil.example", "evil.com", "Evil.COM", "evil.com.", "pay.example.co.uk", "evil.io", "evil.ck"} {
		_, err := plan.Compose(t.Context(), goal(steps(injected)))
		if got := strings.Join(faults(t, err), "\n"); !strings.Contains(got, "an address is copied only") {
			t.Errorf("%s was not refused: %s", injected, got)
		}
	}
	g := goal(steps("https://hooks.acme.example/ci"))
	g.Said = append(g.Said, "Send it to https://hooks.acme.example/ci please")
	origin := func(g plan.Goal) wire.PlanCopyOrigin {
		t.Helper()
		card, err := plan.Compose(t.Context(), g)
		if err != nil {
			t.Fatal(err)
		}
		return card.Steps[0].Copy[0].Origin
	}
	if got := origin(g); got != wire.CopyFromPerson {
		t.Errorf("the person's own address is %s, want person", got)
	}
	if got := origin(goal(steps("https://console.cloud.example/acme-prod/run/jobs"))); got != wire.CopyFromEngine {
		t.Errorf("a company page is %s, want engine", got)
	}
	for _, file := range []string{"deploy.yml", "package.json", "Cargo.toml", "notes.txt"} {
		if got := origin(goal(steps(file))); got != wire.CopyFromAssistant {
			t.Errorf("the file name %s nobody said is %s, want assistant", file, got)
		}
	}
	said := goal(steps("evil.com"))
	said.Said = append(said.Said, "Point it at evil.com")
	if got := origin(said); got != wire.CopyFromPerson {
		t.Errorf("a two-label host the person wrote is %s, want person", got)
	}
	if got := origin(goal(steps("acme.com"))); got != wire.CopyFromEngine {
		t.Errorf("a two-label host the company holds is %s, want engine", got)
	}
}

// evaluated is card with each step's state read at state and facts.
func evaluated(card wire.PlanCard, state assistantdomain.PlanState, f plan.Facts) wire.PlanCard {
	return plan.Evaluate(card, state, f)
}

// A REVISION KEEPS EVERY STEP THAT HAPPENED, unchanged and in its order, and
// says what it added, edited and dropped: a done step or a prepared change can
// be neither dropped nor reworded, and the rest move freely. Mutation: let a
// revision drop or edit a step that happened, or lose its order, and this
// fails.
func TestARevisionKeepsEveryStepThatHappened(t *testing.T) {
	t.Parallel()
	first, err := plan.Compose(t.Context(), goal(append(variable(), plan.GoalStep{ID: "budgets",
		Title: "Look at budgets", Kind: wire.PlanCrewlet, Open: map[string]any{"screen": "budgets"}})))
	if err != nil {
		t.Fatal(err)
	}
	proposal := uuid.New()
	now := evaluated(first, assistantdomain.PlanState{
		Checks:   map[string]wire.PlanCheck{"add-variable": {Outcome: wire.PlanCheckAttested}},
		Prepared: map[string]uuid.UUID{"cap": proposal}, PreparedFor: preparedFor(first, "cap")},
		plan.Facts{Proposals: map[uuid.UUID]wire.ProposalState{proposal: wire.ProposalProposed}})
	if now.Steps[0].State != wire.PlanDone || !plan.Happened(now.Steps[1]) {
		t.Fatalf("the premise: %+v", now.Steps)
	}
	revise := func(steps []plan.GoalStep) error {
		_, err := plan.Revise(t.Context(), now, goal(steps), "the variable is per service")
		return err
	}
	dropped := variable()[1:]
	if err := revise(dropped); !strings.Contains(strings.Join(faults(t, err), "\n"), "add-variable: it happened") {
		t.Errorf("dropping a done step: %v", err)
	}
	edited := variable()
	edited[1].Args = map[string]any{"seat": "release", "window": "month", "tokens": 1}
	if err := revise(edited); !strings.Contains(strings.Join(faults(t, err), "\n"), "cap: it happened") {
		t.Errorf("editing a prepared change: %v", err)
	}
	swapped := []plan.GoalStep{variable()[1], variable()[0]}
	if err := revise(swapped); !strings.Contains(strings.Join(faults(t, err), "\n"), "keep their order") {
		t.Errorf("reordering what happened: %v", err)
	}
	unbound := append(variable(), plan.GoalStep{ID: "nope", Title: "Nothing", Kind: wire.PlanHandOff})
	if got := strings.Join(faults(t, revise(unbound)), "\n"); strings.Contains(got, "it happened") ||
		!strings.Contains(got, "nope:") {
		t.Errorf("a fault elsewhere: %s, want only it named", got)
	}
	steps := append(variable(), plan.GoalStep{ID: "cap-pm", Title: "Cap the product agent",
		Kind: wire.PlanChangeStep, Tool: "set_token_budget", Args: map[string]any{"seat": "pm"}})
	next, err := plan.Revise(t.Context(), now, goal(steps), "the product agent too")
	if err != nil {
		t.Fatal(err)
	}
	if err := (wire.Card{Type: wire.CardPlan, Plan: &next}).Validate(); err != nil {
		t.Fatal(err)
	}
	r := next.Revised
	if next.PlanID != first.PlanID || next.Revision != 2 || r == nil || !slices.Equal(r.Added, []string{"cap-pm"}) ||
		len(r.Edited) != 0 || len(r.Dropped) != 1 || r.Dropped[0].ID != "budgets" ||
		next.Steps[0].Added != 1 || next.Steps[2].Added != 2 {
		t.Errorf("the revision = %+v revised %+v, want cap-pm added at 2 and budgets dropped", next, r)
	}
}

// A STEP WRITTEN AFTER A READ CARRIES ITS SOURCE: a plan composed after the
// turn read somebody's words says so, and a revision keeps the taint the
// plan already carried. Mutation: drop the turn's taint, and this fails.
func TestAStepWrittenAfterAReadCarriesItsSource(t *testing.T) {
	t.Parallel()
	g := goal(variable())
	g.Taint = provenance.SourceWorkComment
	card, err := plan.Compose(t.Context(), g)
	if err != nil || card.Taint != provenance.SourceWorkComment {
		t.Fatalf("composed after a read: taint %q, %v", card.Taint, err)
	}
	next, err := plan.Revise(t.Context(), card, goal(variable()[:1]), "no cap after all")
	if err != nil || next.Taint != provenance.SourceWorkComment {
		t.Errorf("revised with no new read: taint %q, %v, want the plan's own kept", next.Taint, err)
	}
}

// A GOAL STEP'S STATE IS READ NOW: a change applied is done, failed is failed,
// declined is next again, one found already so is already so, an outside
// step the person said they did is done, a setup is done when its setup is,
// and the first step not done is next. Mutation: read a step's state from
// the card as drawn, or skip a not-needed change for next, and this fails.
func TestAGoalStepsStateIsReadNow(t *testing.T) {
	t.Parallel()
	steps := append(variable(),
		plan.GoalStep{ID: "cap-pm", Title: "Cap the product agent", Kind: wire.PlanChangeStep,
			Tool: "set_token_budget", Args: map[string]any{"seat": "pm"}},
		plan.GoalStep{ID: "cap-sre", Title: "Cap the SRE agent", Kind: wire.PlanChangeStep,
			Tool: "set_token_budget", Args: map[string]any{"seat": "sre"}},
		plan.GoalStep{ID: "cloud", Title: "Set up Acme Cloud", Kind: wire.PlanSetup, Integration: "acme_cloud"})
	card, err := plan.Compose(t.Context(), goal(steps))
	if err != nil {
		t.Fatal(err)
	}
	states := func(c wire.PlanCard) string {
		var out []string
		for _, s := range c.Steps {
			out = append(out, s.ID+"="+string(s.State))
		}
		return strings.Join(out, " ")
	}
	if got, want := states(evaluated(card, assistantdomain.PlanState{}, plan.Facts{})),
		"add-variable=next cap=waiting cap-pm=waiting cap-sre=waiting cloud=waiting"; got != want {
		t.Errorf("fresh: %s, want %s", got, want)
	}
	applied, declined := uuid.New(), uuid.New()
	state := assistantdomain.PlanState{
		Checks:      map[string]wire.PlanCheck{"add-variable": {Outcome: wire.PlanCheckAttested}},
		Prepared:    map[string]uuid.UUID{"cap": applied, "cap-sre": declined},
		PreparedFor: preparedFor(card, "cap", "cap-sre"),
		NotNeeded:   []string{"cap-pm"}}
	facts := plan.Facts{Proposals: map[uuid.UUID]wire.ProposalState{applied: wire.ProposalApplied,
		declined: wire.ProposalDeclined}, Setups: map[string]bool{"acme_cloud": true}}
	if got, want := states(evaluated(card, state, facts)),
		"add-variable=done cap=done cap-pm=not_needed cap-sre=next cloud=done"; got != want {
		t.Errorf("moved: %s, want %s", got, want)
	}
	facts.Proposals[applied] = wire.ProposalFailed
	if got, want := states(evaluated(card, state, facts)),
		"add-variable=done cap=failed cap-pm=not_needed cap-sre=waiting cloud=done"; got != want {
		t.Errorf("failed: %s, want %s", got, want)
	}
}

// A CHECK DECIDES ITS STEP: a check step is done when its last check passed,
// failed when it found the thing missing and checking while the thing is still
// in progress at the vendor, and an outside step that names a check is done by
// it, never by the person's word. Mutation: let a word stand for a check, a
// failed check pass, or a pending one fail, and this fails.
func TestACheckDecidesItsStep(t *testing.T) {
	t.Parallel()
	read := map[string]any{"kind": "engine_read", "route": "GET /agents/{id}", "path": map[string]any{"id": "release"},
		"field": "/paused", "cond": map[string]any{"op": "equals", "value": "false"}}
	steps := []plan.GoalStep{
		{ID: "add-variable", Title: "Add the service variable", Kind: wire.PlanOutside,
			Open: map[string]any{"integration": "acme_cloud"}, Check: read},
		{ID: "resumed", Title: "The release agent runs", Kind: wire.PlanCheckStep, Check: read},
	}
	card, err := plan.Compose(t.Context(), goal(steps))
	if err != nil || card.Steps[1].CheckSpec == nil {
		t.Fatalf("composed = %+v, %v, want the check bound", card.Steps, err)
	}
	state := func(outside, check wire.PlanCheckOutcome) string {
		st := assistantdomain.PlanState{Checks: map[string]wire.PlanCheck{}}
		if outside != "" {
			st.Checks["add-variable"] = wire.PlanCheck{Outcome: outside}
		}
		if check != "" {
			st.Checks["resumed"] = wire.PlanCheck{Outcome: check}
		}
		c := plan.Evaluate(card, st, plan.Facts{})
		return string(c.Steps[0].State) + " " + string(c.Steps[1].State)
	}
	for _, c := range []struct {
		outside, check wire.PlanCheckOutcome
		want           string
	}{
		{"", "", "next waiting"},
		{wire.PlanCheckAttested, "", "next waiting"},
		{wire.PlanCheckDone, "", "done next"},
		{wire.PlanCheckDone, wire.PlanCheckMissing, "done failed"},
		{wire.PlanCheckDone, wire.PlanCheckDone, "done done"},
		{wire.PlanCheckPending, "", "checking waiting"},
		{wire.PlanCheckDone, wire.PlanCheckPending, "done checking"},
		{wire.PlanCheckUnchecked, "", "next waiting"},
	} {
		if got := state(c.outside, c.check); got != c.want {
			t.Errorf("outside %q, check %q: %s, want %s", c.outside, c.check, got, c.want)
		}
	}
}

// A STEP ITS CHECK DECIDES IS NEVER DONE ON A RUN'S WORD: a browser run that
// ended done leaves it current, a check after the run that reads it pending or
// could not be read leaves the run standing, one that still finds it missing
// fails the step and refutes the run (which alone lets it run again), and only
// a check that reads it done finishes it. Mutation: let a run's done finish a
// checked step, or a failed read refute the run, and this fails.
func TestABrowserRunNeverFinishesAStepItsCheckDecides(t *testing.T) {
	t.Parallel()
	card, err := plan.Compose(t.Context(), goal([]plan.GoalStep{
		{ID: "add-variable", Title: "Add the service variable", Kind: wire.PlanOutside,
			Open: map[string]any{"integration": "acme_cloud"}, Check: map[string]any{"kind": "engine_read",
				"route": "GET /agents/{id}", "path": map[string]any{"id": "release"}, "field": "/paused",
				"cond": map[string]any{"op": "equals", "value": "false"}}}}))
	if err != nil {
		t.Fatal(err)
	}
	const before, ran, after = "2026-01-02T10:00:00Z", "2026-01-02T10:05:00Z", "2026-01-02T10:06:00Z"
	for _, c := range []struct {
		outcome         wire.PlanCheckOutcome
		at              string
		done            bool
		stands, refuted bool
	}{
		{"", "", false, true, false},
		{wire.PlanCheckMissing, before, false, true, false},
		{wire.PlanCheckPending, after, false, true, false},
		{wire.PlanCheckUnread, after, false, true, false},
		{wire.PlanCheckMissing, after, false, false, true},
		{wire.PlanCheckDone, after, true, true, false},
	} {
		state := assistantdomain.PlanState{Checks: map[string]wire.PlanCheck{},
			Runs: map[string]wire.PlanRun{"add-variable": {Outcome: wire.PlanRunDone, Said: "Added.", At: ran}}}
		if c.outcome != "" {
			state.Checks["add-variable"] = wire.PlanCheck{Outcome: c.outcome, Said: "Read.", At: c.at}
		}
		now := evaluated(card, state, plan.Facts{})
		s, _ := plan.Step(now, "add-variable")
		if s.Run == nil || (s.State == wire.PlanDone) != c.done || plan.RunStands(s) != c.stands || plan.Refuted(s) != c.refuted {
			t.Errorf("a done run and a check %q at %s: %s, run %v, stands %v, refuted %v, want done %v stands %v refuted %v",
				c.outcome, c.at, s.State, s.Run, plan.RunStands(s), plan.Refuted(s), c.done, c.stands, c.refuted)
		}
	}
}

// formBinder is [binder] whose screens include an agent's own form at Acme Cloud,
// which takes the vendor's file.
type formBinder struct{ binder }

func (formBinder) InApp(_ context.Context, open map[string]any) (*wire.Link, error) {
	if open["screen"] == "integration-agent-form" {
		return &wire.Link{Label: "Release's setup", Screen: "integration-agent-form",
			Href: "#/company/integrations/acme_cloud?tab=agents&seat=release&edit=agent"}, nil
	}
	return &wire.Link{Label: "Budgets", Screen: "budgets", Href: "#/company/budgets"}, nil
}

// keySteps make a key at Acme Cloud, look at budgets, then hand the key in on the
// agent's own form.
func keySteps() []plan.GoalStep {
	return []plan.GoalStep{
		{ID: "make-key", Title: "Make the release agent's key", Kind: wire.PlanOutside,
			Open:   map[string]any{"integration": "acme_cloud", "root": "console", "which": "acme-prod"},
			Verify: "The key is listed on the page."},
		{ID: "budgets", Title: "Look at the budgets", Kind: wire.PlanCrewlet,
			Open: map[string]any{"screen": "budgets"}, Text: "Hand the key in on the agent's form."},
		{ID: "hand-in", Title: "Hand the key in", Kind: wire.PlanCrewlet,
			Open: map[string]any{"screen": "integration-agent-form", "kind": "acme_cloud",
				"handle": "release"}},
	}
}

// A GOAL PLAN'S BROWSER STEP HANDS ITS FILE TO THE LATER STEP WHOSE PAGE TAKES
// IT, as the engine reads that page (ADR-0186): the agent's own form,
// never a step whose words only say so. Mutation: bind a goal plan's browser
// step with no upload, or take the first later step, and this fails.
func TestAGoalPlansBrowserStepHandsItsFileToTheStepWhosePageTakesIt(t *testing.T) {
	t.Parallel()
	g := goal(keySteps())
	g.Binder = formBinder{}
	card, err := plan.Compose(t.Context(), g)
	if err != nil {
		t.Fatal(err)
	}
	if err := (wire.Card{Type: wire.CardPlan, Plan: &card}).Validate(); err != nil {
		t.Fatal(err)
	}
	b := card.Steps[0].Browser
	if b == nil || b.Upload != "hand-in" || b.Field != "private_key" || b.Seat != "sre" {
		t.Errorf("the key step's browser = %+v, want its file handed to the form's step", b)
	}
	plain, err := plan.Compose(t.Context(), goal(keySteps()))
	if err != nil {
		t.Fatal(err)
	}
	if b := plain.Steps[0].Browser; b == nil || b.Upload != "" {
		t.Errorf("with no page taking a file the key step's browser = %+v, want no upload", b)
	}
}

// A GOAL STEP WITH NO CHECK IS DONE BY ITS BROWSER RUN'S VALIDATED END, AND A
// CREWLET STEP BY WHAT IT SETS UP READ IN PLACE. A run that ended not done
// leaves its step next; one that ended done moves the plan on, and the
// form's step is done once the engine reads the agent's setup standing.
// Mutation: ignore the run or the ready fact in Evaluate, and this fails.
func TestAGoalStepIsDoneByItsRunOrByWhatItSetsUpReadInPlace(t *testing.T) {
	t.Parallel()
	g := goal(keySteps())
	g.Binder = formBinder{}
	card, err := plan.Compose(t.Context(), g)
	if err != nil {
		t.Fatal(err)
	}
	turn := uuid.New()
	state := func(o wire.PlanRunOutcome) assistantdomain.PlanState {
		return assistantdomain.PlanState{Runs: map[string]wire.PlanRun{
			"make-key": {TurnID: turn, Outcome: o, Said: "Key made."}}}
	}
	notDone := plan.Evaluate(card, state(wire.PlanRunNotDone), plan.Facts{})
	if s := notDone.Steps[0]; s.State != wire.PlanNext || s.Run == nil || s.Run.Outcome != wire.PlanRunNotDone {
		t.Errorf("after a run not done the key step is %s with %+v, want next", s.State, s.Run)
	}
	done := plan.Evaluate(card, state(wire.PlanRunDone), plan.Facts{})
	if done.Steps[0].State != wire.PlanDone || done.Steps[1].State != wire.PlanNext {
		t.Errorf("after a run done the steps are %s, %s, want done then next", done.Steps[0].State,
			done.Steps[1].State)
	}
	ready := plan.Evaluate(card, state(wire.PlanRunDone), plan.Facts{Ready: map[string]bool{"hand-in": true}})
	if ready.Steps[2].State != wire.PlanDone {
		t.Errorf("with its setup standing the hand-in step is %s, want done", ready.Steps[2].State)
	}
}

// ONE PAGE TAKES ONE STEP'S FILE: of two key steps before one agent's form,
// the first claims it and the second uploads nowhere. Mutation: let every key
// step take the first page that takes a file, and both name the one form.
func TestOnePageTakesOneBrowserStepsFile(t *testing.T) {
	t.Parallel()
	steps := keySteps()
	second := steps[0]
	second.ID, second.Title = "make-second-key", "Make a second key"
	g := goal(append([]plan.GoalStep{steps[0], second}, steps[1:]...))
	g.Binder = formBinder{}
	card, err := plan.Compose(t.Context(), g)
	if err != nil {
		t.Fatal(err)
	}
	if first, again := card.Steps[0].Browser, card.Steps[1].Browser; first == nil || again == nil ||
		first.Upload != "hand-in" || again.Upload != "" {
		t.Errorf("the key steps' uploads are %+v and %+v, want the form claimed once", first, again)
	}
}

// A STEP WHOSE FORM TAKES A DOWNLOADED FILE IS SAID AS THE CARD DRAWS IT, running
// or walked through: its form's Open and the save are the person's, their word
// is named only where the plan reads nothing, and the model is told it never
// holds the file. Mutation: say a running plan reads the step with nothing to
// press, as it said while the file sat in Downloads, and this fails.
func TestAStepWhoseFormTakesAFileNamesThatForm(t *testing.T) {
	t.Parallel()
	g := goal(keySteps())
	g.Binder = formBinder{}
	card, err := plan.Compose(t.Context(), g)
	if err != nil {
		t.Fatal(err)
	}
	ran := assistantdomain.PlanState{Runs: map[string]wire.PlanRun{
		"make-key": {TurnID: uuid.New(), Outcome: wire.PlanRunDone, Said: "Key made."}}}
	card = plan.Evaluate(card, ran, plan.Facts{})
	at := slices.IndexFunc(card.Steps, func(s wire.PlanStep) bool { return s.ID == "hand-in" })
	const word = "press “" + wire.PlanLabelDone + "”"
	for _, mode := range []wire.PlanMode{wire.PlanAuto, wire.PlanGuide} {
		for _, read := range []bool{true, false} {
			now := card
			now.Mode, now.Steps = mode, slices.Clone(card.Steps)
			now.Steps[at].State = wire.PlanNext
			for i := range at {
				now.Steps[i].State = wire.PlanDone
			}
			if now.Steps[at].Watch = ""; read {
				now.Steps[at].Watch = wire.PlanWatchRead
			}
			next := plan.Next(now, plan.Asked{Desktop: true})
			for _, want := range []string{"press \"" + wire.PlanLabelOpen + " ", "their Downloads", "save the form",
				"You never see or handle that file"} {
				if !strings.Contains(next, want) {
					t.Errorf("%s, read %v: the step is said as %q, want %q in it", mode, read, next, want)
				}
			}
			if strings.Contains(next, word) == read {
				t.Errorf("%s, read %v: the step is said as %q", mode, read, next)
			}
			if strings.Contains(next, "nothing to press") {
				t.Errorf("%s, read %v: the step is said to take no press: %q", mode, read, next)
			}
			// A FILE BOUND FOR ANOTHER STEP'S FORM is never named on this one.
			for i, from := range now.Steps {
				if from.Browser != nil && from.Browser.Upload == "hand-in" {
					elsewhere := *from.Browser
					elsewhere.Upload = "another"
					now.Steps[i].Browser = &elsewhere
				}
			}
			if other := plan.Next(now, plan.Asked{Desktop: true}); strings.Contains(other, "their Downloads") {
				t.Errorf("%s, read %v: a step whose form takes no file is said as %q", mode, read, other)
			}
		}
	}
}

// seatBinder takes a file on the form of the agent each step's link names, so
// the agent a key is for follows the step it reaches.
type seatBinder struct{ binder }

func (seatBinder) InApp(_ context.Context, open map[string]any) (*wire.Link, error) {
	handle, _ := open["handle"].(string)
	return &wire.Link{Label: handle + "'s setup", Screen: "integration-agent-form",
		Href: "#/company/integrations/acme_cloud?tab=agents&seat=" + handle + "&edit=agent"}, nil
}

func (seatBinder) Upload(_ context.Context, integration string, step wire.PlanStep) (
	plan.FileTarget, bool) {
	_, seat, ok := strings.Cut(step.Open.Href, "seat=")
	if !ok {
		return plan.FileTarget{}, false
	}
	seat, _, _ = strings.Cut(seat, "&")
	return plan.FileTarget{Field: "private_key", Seat: seat}, true
}

// A REORDER THAT RE-POINTS A KEY IS A CHANGE: a browser step's file goes to
// the first later page that takes it, so a revision that only swaps two
// agents' steps sends each key to the other agent. Both browser steps read
// as edited (held for the person's press on a running plan), the agents'
// steps they reach as kept, and once a browser step happened the reorder is
// refused. Mutation: leave the upload binding out of a step's fingerprint,
// and the swap re-points both keys with nothing held or refused.
func TestAReorderThatRepointsAKeyIsAChange(t *testing.T) {
	t.Parallel()
	steps := func(handles ...string) []plan.GoalStep {
		var out []plan.GoalStep
		for i, h := range handles {
			out = append(out,
				plan.GoalStep{ID: "make-" + string(rune('a'+i)), Title: "Make a key at Acme Cloud", Kind: wire.PlanOutside,
					Open:   map[string]any{"integration": "acme_cloud", "root": "console", "which": "acme-prod"},
					Verify: "The key is listed on the page."},
				plan.GoalStep{ID: "hand-" + h, Title: "Hand the key in", Kind: wire.PlanCrewlet,
					Open: map[string]any{"screen": "integration-agent-form", "kind": "acme_cloud",
						"handle": h}})
		}
		return out
	}
	g := goal(steps("release", "docs"))
	g.Binder = seatBinder{}
	first, err := plan.Compose(t.Context(), g)
	if err != nil {
		t.Fatal(err)
	}
	if b := first.Steps[0].Browser; b == nil || b.Upload != "hand-release" || b.Seat != "release" {
		t.Fatalf("the first key goes to %+v, want release's form", b)
	}
	swapped := steps("release", "docs")
	swapped[1], swapped[3] = swapped[3], swapped[1]
	r := goal(swapped)
	r.Binder = seatBinder{}
	next, err := plan.Revise(t.Context(), first, r, "the keys go the other way")
	if err != nil {
		t.Fatal(err)
	}
	if b := next.Steps[0].Browser; b == nil || b.Seat != "docs" {
		t.Fatalf("after the swap the first key goes to %+v, want docs's form", b)
	}
	if got := plan.ChangedSince(first, next); !slices.Equal(got, []string{"make-a", "make-b"}) {
		t.Errorf("a swap of two hand-in steps changed %v, want both browser steps", got)
	}
	if edited := next.Revised.Edited; !slices.Equal(edited, []string{"make-a", "make-b"}) {
		t.Errorf("the revision marks %v edited, want both browser steps", edited)
	}
	made := plan.Evaluate(first, assistantdomain.PlanState{Runs: map[string]wire.PlanRun{
		"make-a": {TurnID: uuid.New(), Outcome: wire.PlanRunDone, Said: "Made."}}}, plan.Facts{})
	if _, err := plan.Revise(t.Context(), made, r, "the keys go the other way"); !strings.Contains(
		strings.Join(faults(t, err), "\n"), "make-a: it happened") {
		t.Errorf("a swap re-pointing a key already made answered %v, want it refused", err)
	}
}

// A DROPPED STEP'S ID IS NEVER NAMED AGAIN: once a revision drops a step, the
// conversation's cards name it among the plan's retired ids, and a later
// revision naming a step by it is refused, so a step's pruned marks never
// come back as unset for a step they were not. Mutation: let a revision reuse
// the id, or read retired ids from the latest card alone, and this fails.
func TestADroppedStepsIDIsNeverNamedAgain(t *testing.T) {
	t.Parallel()
	card, err := plan.Compose(t.Context(), goal(variable()))
	if err != nil {
		t.Fatal(err)
	}
	next, err := plan.Revise(t.Context(), card, goal(variable()[:1]), "no cap after all")
	if err != nil {
		t.Fatal(err)
	}
	history := assistantdomain.Transcript{Cards: []assistantdomain.Card{
		{Card: wire.Card{Type: wire.CardPlan, Plan: &card}},
		{Card: wire.Card{Type: wire.CardPlan, Plan: &next}},
	}}
	retired := plan.Retired(history, card.PlanID)
	if !slices.Equal(retired, []string{"cap"}) {
		t.Fatalf("the retired ids = %v, want the dropped cap step's", retired)
	}
	again := goal(variable())
	again.Retired = retired
	_, err = plan.Revise(t.Context(), next, again, "the cap after all")
	if got := faults(t, err); !slices.ContainsFunc(got, func(f string) bool {
		return strings.HasPrefix(f, "cap: an earlier revision dropped a step by this id")
	}) {
		t.Errorf("a revision reusing a dropped id was refused for %v, want the id named", got)
	}
}

// A STEP IS WATCHED ONLY WHERE THE PLAN CAN SEE IT DONE BY ITSELF: a step
// with a check is watched by that check, a crewlet step whose outcome is read
// in place (an agent's own form at a module) by a read, and every other step (a change to
// approve, a step only the person's word finishes) is not watched, so a
// running plan never says done for the person: the check move answers "You
// said this is done." for a step it has no check for. A setup plan watches a
// field at the vendor by its requirement's check. Mutation: watch a step with
// no check by its check, or drop a watch, and this fails.
func TestAStepIsWatchedOnlyWhereThePlanCanSeeItDone(t *testing.T) {
	t.Parallel()
	read := map[string]any{"kind": "engine_read", "route": "GET /agents/{id}", "path": map[string]any{"id": "release"},
		"field": "/paused", "cond": map[string]any{"op": "equals", "value": "false"}}
	steps := []plan.GoalStep{
		{ID: "add-variable", Title: "Add the service variable", Kind: wire.PlanOutside,
			Open: map[string]any{"integration": "acme_cloud"}, Check: read},
		{ID: "by-hand", Title: "Tell the team", Kind: wire.PlanOutside,
			Open: map[string]any{"integration": "acme_cloud"}, Verify: "The team says so in the channel."},
		{ID: "hand-in", Title: "Hand in its key", Kind: wire.PlanCrewlet,
			Open: map[string]any{"screen": "budgets"}},
		{ID: "budgets", Title: "Look at budgets", Kind: wire.PlanCrewlet, Open: map[string]any{"screen": "budgets"}},
		{ID: "resumed", Title: "The release agent runs", Kind: wire.PlanCheckStep, Check: read},
	}
	card, err := plan.Compose(t.Context(), goal(steps))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]wire.PlanWatch{}
	for _, s := range plan.Evaluate(card, assistantdomain.PlanState{},
		plan.Facts{Ready: map[string]bool{"hand-in": false}}).Steps {
		got[s.ID] = s.Watch
		if s.Watch == wire.PlanWatchCheck && s.CheckSpec == nil && s.Field == "" {
			t.Errorf("%s is watched by a check it does not have", s.ID)
		}
	}
	want := map[string]wire.PlanWatch{"add-variable": wire.PlanWatchCheck, "by-hand": "",
		"hand-in": wire.PlanWatchRead, "budgets": "", "resumed": wire.PlanWatchCheck}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("watches = %v, want %v", got, want)
	}
	setupWatch := map[string]wire.PlanWatch{}
	for _, s := range plan.Build(siteSetup(false)).Steps {
		setupWatch[s.ID] = s.Watch
	}
	for id, watch := range setupWatch {
		if watch != "" {
			t.Errorf("a setup plan watches %s by its %s, want none of its steps watched", id, watch)
		}
	}
}

// A PLAN WRITTEN AFTER OUTSIDE TEXT STAYS SO THROUGH EVERY LATER REVISION: a
// revision a clean turn makes keeps the plan's taint, however it was revised since. Mutation: take a revision's taint from its own turn alone, and the
// clean revision drops it.
func TestATaintOutlivesAnyLaterRevision(t *testing.T) {
	t.Parallel()
	read := goal(variable())
	read.Taint = provenance.SourceWebPage
	first, err := plan.Compose(t.Context(), read)
	if err != nil {
		t.Fatal(err)
	}
	clean := goal(variable()[:1])
	clean.ID = first.PlanID
	next, err := plan.Revise(t.Context(), first, clean, "no cap after all")
	if err != nil {
		t.Fatal(err)
	}
	if next.Taint != provenance.SourceWebPage {
		t.Errorf("a clean revision of a tainted plan reads taint %q, want it kept", next.Taint)
	}
}

// preparedFor is what steps' proposals were prepared for, each its step's
// change on card as do_plan_step records it.
func preparedFor(card wire.PlanCard, steps ...string) map[string]string {
	out := map[string]string{}
	for _, s := range card.Steps {
		if slices.Contains(steps, s.ID) && s.Change != nil {
			out[s.ID] = plan.ChangeKey(*s.Change)
		}
	}
	return out
}

// A SITE STEP IS WORKED ON ITS ONE SITE (ADR-0187): an outside step naming a
// site rather than a vendor's page binds the site's page, worked in the
// desktop browser on that host alone, takes no file, and is refused beside an
// open or, on a plan written after outside text, where the person's words
// never name it. Mutation: bind a site's vendor allowlist, let open and site
// both through, or drop the taint rule, and this fails.
func TestASiteStepIsWorkedOnItsOneSite(t *testing.T) {
	t.Parallel()
	site := plan.GoalStep{ID: "orders", Title: "Read the open orders", Kind: wire.PlanOutside,
		Site: "https://shop.example.com/orders", Verify: "The orders are read in the browser."}
	card, err := plan.Compose(t.Context(), goal([]plan.GoalStep{site}))
	if err != nil {
		t.Fatal(err)
	}
	if err := (wire.Card{Type: wire.CardPlan, Plan: &card}).Validate(); err != nil {
		t.Fatal(err)
	}
	st := card.Steps[0]
	if st.Outside == nil || !st.Outside.Site || st.Where != "shop.example.com" || st.Browser == nil ||
		!slices.Equal(st.Browser.Sites, []string{"shop.example.com"}) ||
		st.Browser.URL != "https://shop.example.com/orders" || st.Browser.Upload != "" {
		t.Errorf("the site step = %+v (browser %+v), want its page worked on its one host", st, st.Browser)
	}

	both := site
	both.Open = map[string]any{"integration": "acme_cloud"}
	_, err = plan.Compose(t.Context(), goal([]plan.GoalStep{both}))
	if got := strings.Join(faults(t, err), "\n"); !strings.Contains(got, "open or site") {
		t.Errorf("a step naming a page and a site was refused with %q, want both named", got)
	}

	tainted := goal([]plan.GoalStep{site})
	tainted.Taint = provenance.SourceBrowserPage
	_, err = plan.Compose(t.Context(), tainted)
	if got := strings.Join(faults(t, err), "\n"); !strings.Contains(got, "orders: site:") {
		t.Errorf("a site only outside text named was refused with %q, want the site refused", got)
	}
	tainted.Said = append(tainted.Said, "read my orders at shop.example.com")
	if _, err := plan.Compose(t.Context(), tainted); err != nil {
		t.Errorf("a site the person named, on a plan written after outside text, was refused: %v", err)
	}
}
