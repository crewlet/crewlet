package catalog_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/assistant/plan"
	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/assistantdomain"
	"github.com/crewlet/crewlet/internal/datadog"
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

// START_PLAN SAYS WHEN A GOAL IS A PLAN, with one example: an outside step and
// its check, a wait, or any two steps, even with one link. Mutation: narrow
// it to changes again, or drop the example, and this fails.
func TestStartPlanSaysWhenAGoalIsAPlan(t *testing.T) {
	t.Parallel()
	tool, ok := catalog.Lookup(catalog.StartPlanTool)
	if !ok {
		t.Fatal("no start_plan")
	}
	for _, want := range []string{"a step at a vendor and its check or how it will be verified, a wait, or any two steps",
		"even when only one link is needed now", "For example, a repository variable"} {
		if !strings.Contains(tool.Description, want) {
			t.Errorf("start_plan's description does not say %q", want)
		}
	}
}
