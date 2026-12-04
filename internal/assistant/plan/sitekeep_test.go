package plan_test

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/assistant/plan"
	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/provenance"
)

// siteAlone is the test binder with the engine's rule for a site step on a
// plan written after outside text: the site alone, never a path.
type siteAlone struct{ binder }

func (b siteAlone) Site(ctx context.Context, raw string, taint provenance.Source, said []string) (
	*wire.OpenOutsideCard, error) {

	page, err := b.binder.Site(ctx, raw, taint, said)
	if u, parseErr := url.Parse(raw); err == nil && taint != "" &&
		(parseErr != nil || strings.Trim(u.Path, "/") != "") {
		return nil, errors.New("the site alone after outside text")
	}
	return page, err
}

// A REVISION AFTER OUTSIDE TEXT KEEPS A SITE STEP IT LEAVES AS IT WAS
// (ADR-0187): revised or adjusted on a turn that read outside text, a site
// step bound before it keeps its page, path and all, where the step keeps
// its id and its page; a step whose page changes, or a new step at the same
// page, is bound under the text's rule. Mutation: drop the kept page from
// outsidePage, Revise or Adjust, and an unchanged step is refused.
func TestARevisionAfterOutsideTextKeepsASiteStepItLeavesAsItWas(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	site := plan.GoalStep{ID: "orders", Title: "Read the open orders", Kind: wire.PlanOutside,
		Site: "https://shop.example.com/orders", Verify: "The orders are read in the browser."}
	clean := goal([]plan.GoalStep{site})
	clean.Said = append(clean.Said, "Read my open orders at shop.example.com")
	clean.Binder = siteAlone{}
	prev, err := plan.Compose(ctx, clean)
	if err != nil {
		t.Fatal(err)
	}
	after := func(steps ...plan.GoalStep) plan.Goal {
		g := clean
		g.Steps, g.Taint = steps, provenance.SourceAPIAnswer
		return g
	}
	moved, again, retitled := site, site, site
	moved.Site = "https://shop.example.com/account"
	again.ID = "again"
	retitled.Title = "Read every open order"
	for name, c := range map[string]struct {
		revise func() (wire.PlanCard, error)
		kept   bool
	}{
		"revised as it was": {revise: func() (wire.PlanCard, error) {
			return plan.Revise(ctx, prev, after(site), "Asked for the totals too.")
		}, kept: true},
		"revised to another page": {revise: func() (wire.PlanCard, error) {
			return plan.Revise(ctx, prev, after(moved), "Asked for the account.")
		}},
		"a new step at its page": {revise: func() (wire.PlanCard, error) {
			return plan.Revise(ctx, prev, after(site, again), "Read them twice.")
		}},
		"adjusted with a new title": {revise: func() (wire.PlanCard, error) {
			return plan.Adjust(ctx, prev, after(), plan.Adjustment{Change: []plan.GoalStep{retitled},
				Reason: "There are more orders."})
		}, kept: true},
		"adjusted to another page": {revise: func() (wire.PlanCard, error) {
			return plan.Adjust(ctx, prev, after(), plan.Adjustment{Change: []plan.GoalStep{moved},
				Reason: "The account holds them."})
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			card, err := c.revise()
			if kept := err == nil; kept != c.kept {
				t.Fatalf("the revision kept the page %v (%v), want %v", kept, err, c.kept)
			}
			if st, _ := plan.Step(card, "orders"); c.kept && st.Browser.URL != site.Site {
				t.Errorf("the kept step works %q, want %q", st.Browser.URL, site.Site)
			}
		})
	}
}
