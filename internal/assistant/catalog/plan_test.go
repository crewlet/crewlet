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
	"github.com/crewlet/crewlet/internal/datadog"
	"github.com/crewlet/crewlet/internal/setup"
)

// A STEP IS PROPOSED IN THE PLAN ITS CARD DRAWS: with Datadog's sign-in said
// done, the region is next and is proposed; a stopped plan proposes nothing.
// Mutation: build the preview's plan with no stored state, or ignore its
// stop, and this fails.
func TestAStepIsProposedInThePlanItsCardDraws(t *testing.T) {
	t.Parallel()
	read := resource("/setup/integrations/datadog", `"rev-9"`, plan.Setup{Kind: "datadog",
		Requirements: datadog.Requirements(nil, nil), Prepare: datadog.Guide().Prepare})
	tool, _ := catalog.Lookup(catalog.DoSetupStepTool)
	args := map[string]any{"integration": "datadog", "step": "site"}
	preview := func(state assistantdomain.PlanState) error {
		_, err := tool.Preview(plan.WithState(context.Background(), state), read, wednesday, args)
		return err
	}
	signedIn := assistantdomain.PlanState{Checks: map[string]wire.PlanCheck{
		"guide-sign-in-to-datadog":  {Outcome: wire.PlanCheckAttested},
		"guide-create-the-two-keys": {Outcome: wire.PlanCheckAttested}}}
	if err := preview(signedIn); err != nil {
		t.Fatalf("the region after the sign-in was said done: %v, want it proposed", err)
	}
	if err := preview(assistantdomain.PlanState{}); !errors.Is(err, catalog.ErrInvalidArguments) {
		t.Errorf("the region before the sign-in: %v, want it refused as waiting", err)
	}
	signedIn.Stopped = true
	if err := preview(signedIn); !errors.Is(err, catalog.ErrInvalidArguments) {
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
