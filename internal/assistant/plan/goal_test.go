package plan_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/assistant/plan"
	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/assistantdomain"
	"github.com/crewlet/crewlet/internal/provenance"
)

// binder binds what a test company holds: one write tool, GitHub's
// acme/web pages, one screen and one setup.
type binder struct{}

func (binder) Change(_ context.Context, tool string, args map[string]any) (*wire.PlanChange, error) {
	if tool != "set_token_budget" {
		return nil, errors.New("tool: not a write the person may propose")
	}
	return &wire.PlanChange{Tool: tool, Args: args, Summary: "Preparing a budget change"}, nil
}

func (binder) Outside(_ context.Context, open map[string]any) (*wire.OpenOutsideCard, error) {
	if open["integration"] != "github" {
		return nil, errors.New("no such page")
	}
	return &wire.OpenOutsideCard{Integration: "github", Place: "repo", Label: []string{"GitHub", "acme/web"},
		URL: "https://github.com/acme/web/settings/variables/actions/new", Host: "github.com"}, nil
}

func (binder) InApp(context.Context, map[string]any) (*wire.Link, error) {
	return &wire.Link{Label: "Budgets", Screen: "budgets", Href: "#/company/budgets"}, nil
}

func (binder) Setup(_ context.Context, kind string) (*wire.Link, error) {
	if kind != "github" {
		return nil, errors.New("no integration")
	}
	return &wire.Link{Label: "GitHub setup", Screen: "integration-setup", Href: "#/company/integrations/github"}, nil
}

func (binder) Bound(_ context.Context, _, value string) bool {
	return strings.HasPrefix(value, "https://github.com/acme/") || value == "acme.com"
}

func (binder) Check(_ context.Context, spec map[string]any) (map[string]any, error) {
	if spec["kind"] != "engine_read" {
		return nil, errors.New("not one the company holds")
	}
	return spec, nil
}

func (binder) Available(kind wire.PlanStepKind) error {
	if kind == wire.PlanWait {
		return errors.New("not available yet")
	}
	return nil
}

// variable is case 1's steps: the variable at GitHub, then a cap in Crewlet.
func variable() []plan.GoalStep {
	return []plan.GoalStep{
		{ID: "add-variable", Title: "Add the repository variable", Kind: wire.PlanOutside,
			Open:   map[string]any{"integration": "github", "root": "repo", "which": "acme/web"},
			Copy:   []plan.Copy{{Label: "Name", Value: "EXPERIMENT_FLAG"}, {Label: "Value", Value: "variant"}},
			Verify: "No agent may read repository variables; the next deploy's log shows it."},
		{ID: "cap", Title: "Cap the release agent", Kind: wire.PlanChangeStep, Tool: "set_token_budget",
			Args: map[string]any{"seat": "release", "window": "month", "tokens": 2000000}},
	}
}

func goal(steps []plan.GoalStep) plan.Goal {
	return plan.Goal{ID: uuid.New(), Title: "Set EXPERIMENT_FLAG for acme/web", Steps: steps,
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
		card.Steps[0].Where != "GitHub" || card.Steps[1].Change == nil || card.Steps[1].Added != 1 {
		t.Errorf("the composed card = %+v, want each step bound and added at revision 1", card)
	}
	bad := []plan.GoalStep{
		{ID: "a", Title: "Write a variable", Kind: wire.PlanChangeStep, Tool: "propose_secret"},
		{ID: "b", Title: "Open a page", Kind: wire.PlanOutside, Open: map[string]any{"integration": "github"}},
		{ID: "c", Title: "Paste the key", Kind: wire.PlanOutside, Open: map[string]any{"integration": "github"},
			Verify: "You will see it.", Copy: []plan.Copy{{Label: "Key", Value: "ghp_" + strings.Repeat("a", 36)}}},
		{ID: "d", Title: "Check the deploy", Kind: wire.PlanCheckStep,
			Check: map[string]any{"kind": "vendor_probe", "probe": "workflow_run"}},
		{ID: "e", Title: "Wait for review", Kind: wire.PlanWait, Wait: "d"},
		{ID: "f", Title: "Hand the token over", Kind: wire.PlanHandOff},
		{ID: "Bad ID", Title: "Set up Jira", Kind: wire.PlanSetup, Integration: "jira"},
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
	if got := origin(goal(steps("https://github.com/acme/web/settings/hooks"))); got != wire.CopyFromEngine {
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
		Prepared: map[string]uuid.UUID{"cap": proposal}},
		plan.Facts{Proposals: map[uuid.UUID]wire.ProposalState{proposal: wire.ProposalProposed}})
	if now.Steps[0].State != wire.PlanDone || !plan.Happened(now.Steps[1]) {
		t.Fatalf("the premise: %+v", now.Steps)
	}
	revise := func(steps []plan.GoalStep) error {
		_, err := plan.Revise(t.Context(), now, goal(steps), "the variable is per repository")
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
		plan.GoalStep{ID: "github", Title: "Set up GitHub", Kind: wire.PlanSetup, Integration: "github"})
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
		"add-variable=next cap=waiting cap-pm=waiting cap-sre=waiting github=waiting"; got != want {
		t.Errorf("fresh: %s, want %s", got, want)
	}
	applied, declined := uuid.New(), uuid.New()
	state := assistantdomain.PlanState{
		Checks:    map[string]wire.PlanCheck{"add-variable": {Outcome: wire.PlanCheckAttested}},
		Prepared:  map[string]uuid.UUID{"cap": applied, "cap-sre": declined},
		NotNeeded: []string{"cap-pm"}}
	facts := plan.Facts{Proposals: map[uuid.UUID]wire.ProposalState{applied: wire.ProposalApplied,
		declined: wire.ProposalDeclined}, Setups: map[string]bool{"github": true}}
	if got, want := states(evaluated(card, state, facts)),
		"add-variable=done cap=done cap-pm=not_needed cap-sre=next github=done"; got != want {
		t.Errorf("moved: %s, want %s", got, want)
	}
	facts.Proposals[applied] = wire.ProposalFailed
	if got, want := states(evaluated(card, state, facts)),
		"add-variable=done cap=failed cap-pm=not_needed cap-sre=waiting github=done"; got != want {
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
		{ID: "add-variable", Title: "Add the repository variable", Kind: wire.PlanOutside,
			Open: map[string]any{"integration": "github"}, Check: read},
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
