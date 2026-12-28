package catalog_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/assistant/plan"
	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/assistantdomain"
	"github.com/crewlet/crewlet/internal/setup"
	"github.com/crewlet/crewlet/internal/vendortext"
)

// A STEP IS PROPOSED IN THE PLAN ITS CARD DRAWS: with the guide's steps said
// done, the address is next and is proposed; a stopped plan proposes nothing.
// Mutation: build the preview's plan with no stored state, or ignore its
// stop, and this fails.
func TestAStepIsProposedInThePlanItsCardDraws(t *testing.T) {
	t.Parallel()
	read := resource("/setup/integrations/github", `"rev-9"`, plan.Setup{Kind: "github",
		Requirements: []setup.Requirement{{Field: "url", Label: "Address", Kind: setup.KindURL, Required: true,
			Connect: true, Default: "https://github.com", ConfigPath: "integrations.github.url"}},
		Prepare: []setup.Step{{ID: "find-it", Text: vendortext.Plain("Find your organization.")},
			{ID: "sign-in", Text: vendortext.Plain("Sign in there as its owner.")}}})
	tool, _ := catalog.Lookup(catalog.DoSetupStepTool)
	args := map[string]any{"integration": "github", "step": "url"}
	preview := func(state assistantdomain.PlanState) error {
		_, err := tool.Preview(plan.WithState(context.Background(), state), read, wednesday, args)
		return err
	}
	prepared := assistantdomain.PlanState{Checks: map[string]wire.PlanCheck{
		"guide-find-it": {Outcome: wire.PlanCheckAttested}, "guide-sign-in": {Outcome: wire.PlanCheckAttested}}}
	if err := preview(prepared); err != nil {
		t.Fatalf("the address after the guide was said done: %v, want it proposed", err)
	}
	if err := preview(assistantdomain.PlanState{}); !errors.Is(err, catalog.ErrInvalidArguments) {
		t.Errorf("the address before the guide: %v, want it refused as waiting", err)
	}
	prepared.Stopped = true
	if err := preview(prepared); !errors.Is(err, catalog.ErrInvalidArguments) {
		t.Errorf("a step of a stopped plan: %v, want it refused", err)
	}
}

// A MODULE'S STEP IS PROPOSED UNDER WHAT THE MODULE IS CALLED, and saved where the
// connection's form is: the one step of a module that asks nothing says which module
// the connection is of.
func TestAModulesStepIsProposedByItsName(t *testing.T) {
	t.Parallel()
	setting := setup.Requirement{Field: "connection.module", Label: "Module", Kind: setup.KindText, Hidden: true, Connect: true,
		Default: "stripe", ConfigPath: "integrations.stripe.module"}
	read := resource("/setup/integrations/stripe", `"rev-9"`, plan.Setup{Kind: "stripe",
		Module: &plan.Module{Name: "stripe", Title: "Stripe"}, Requirements: []setup.Requirement{setting}})
	p, err := mustTool(t, catalog.DoSetupStepTool).Preview(plan.WithState(t.Context(), assistantdomain.PlanState{}), read, wednesday,
		map[string]any{"integration": "Stripe", "step": "connection.module"})
	if err != nil {
		t.Fatal(err)
	}
	if p.Request.Method != http.MethodPost || p.Request.Path != "/setup/integrations/stripe/settings" ||
		!strings.Contains(string(p.Request.Body), `"connection.module":"stripe"`) {
		t.Errorf("it is saved by %s %s: %s", p.Request.Method, p.Request.Path, p.Request.Body)
	}
	if !strings.Contains(p.Target, "Stripe") {
		t.Errorf("the card is for %q", p.Target)
	}
}

// START_PLAN SAYS WHEN A GOAL IS A PLAN: more than one step, of which a step at
// a vendor and its check or a wait is one, even with one link. Mutation: narrow
// it to changes again and this fails.
func TestStartPlanSaysWhenAGoalIsAPlan(t *testing.T) {
	t.Parallel()
	tool, ok := catalog.Lookup(catalog.StartPlanTool)
	if !ok {
		t.Fatal("no start_plan")
	}
	for _, want := range []string{"more than one step", "even when only one link is needed now",
		"a step at a vendor and its check", "a wait"} {
		if !strings.Contains(tool.Description, want) {
			t.Errorf("start_plan's description does not say %q", want)
		}
	}
}

// A MODULE'S PLAN OPENS THAT CONNECTION'S OWN PAGES, each where its step is taken:
// the form, what the vendor needs of Crewlet, an agent's row, and the form of what
// the module asks of that agent.
func TestAModulesPlanOpensItsConnectionsPages(t *testing.T) {
	t.Parallel()
	const page = "#/company/integrations/stripe_eu"
	in := catalog.PlanInput(plan.Setup{Kind: "stripe_eu", Module: &plan.Module{Name: "stripe", Title: "Stripe"}})
	for _, c := range []struct {
		opens       wire.Link
		label, href string
	}{
		{in.Page, "Stripe (stripe_eu)", page},
		{in.Open, "Stripe (stripe_eu) setup", page + "?edit=settings"},
		{in.Settings, "Stripe (stripe_eu)'s settings", page + "?tab=settings"},
		{in.Agent("ada", "Ada"), "Ada on Stripe (stripe_eu)", page + "?seat=ada&tab=agents"},
		{in.AgentForm("ada", "Ada"), "Ada's Stripe (stripe_eu) setup", page + "?edit=agent&seat=ada&tab=agents"},
	} {
		if c.opens.Label != c.label || c.opens.Href != c.href {
			t.Errorf("a step opens %q at %s, want %q at %s", c.opens.Label, c.opens.Href, c.label, c.href)
		}
	}
}

// A SETUP IS ASKED FOR BY A NAME AN INTEGRATION CAN HAVE, however it is written.
// What none can be called never becomes an address, and is told what would do.
func TestASetupIsAskedForByANameAnIntegrationCanHave(t *testing.T) {
	t.Parallel()
	for named, want := range map[string]string{"Google Cloud": "google_cloud", " github ": "github", "Stripe-EU": "stripe_eu"} {
		if got, err := catalog.SetupKind(named); err != nil || got != want {
			t.Errorf("%q is %q (%v), want %s", named, got, err, want)
		}
	}
	for _, named := range []string{"store", "../secrets", "stripe/eu", ""} {
		got, err := catalog.SetupKind(named)
		if !errors.Is(err, catalog.ErrInvalidArguments) || !strings.Contains(err.Error(), ", or an installed module's name") {
			t.Errorf("%q is %q (%v), want it refused with what would do", named, got, err)
		}
	}
}
