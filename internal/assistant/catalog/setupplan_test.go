package catalog_test

import (
	"context"
	"errors"
	"testing"

	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/assistant/setupplan"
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
	read := resource("/setup/integrations/datadog", `"rev-9"`, setupplan.Setup{Kind: "datadog",
		Requirements: datadog.Requirements(nil, nil), Prepare: datadog.Guide().Prepare})
	tool, _ := catalog.Lookup(catalog.DoSetupStepTool)
	args := map[string]any{"integration": "datadog", "step": "site"}
	preview := func(state assistantdomain.PlanState) error {
		_, err := tool.Preview(setupplan.WithState(context.Background(), state), read, wednesday, args)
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
