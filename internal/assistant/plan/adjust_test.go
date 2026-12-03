package plan_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/assistant/plan"
	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/assistantdomain"
)

// AN ADJUSTMENT CHANGES ONLY LATER WORK, AND A FILE'S DESTINATION IS PART OF A
// STEP (ADR-0186). A run's adjustment drops, changes and adds steps the plan
// has not done, keeps a kept step exactly as bound (the card it was read from
// untouched), and counts a browser step whose file now goes to another page
// as changed. It never drops or changes what happened or the running step,
// nor the page that takes their file, and names every fault at once.
// Mutation: carry a kept step's binding shared with the old card, re-point a
// running step's file, or let a drop take a done step's upload page, and
// this fails.
func TestAnAdjustmentChangesOnlyLaterWorkAndAFilesDestinationIsPartOfAStep(t *testing.T) {
	t.Parallel()
	g := goal(slices.Insert(keySteps(), 1, plan.GoalStep{ID: "make-spare", Title: "Make a spare key",
		Kind: wire.PlanOutside, Verify: "The spare is listed.",
		Open: map[string]any{"integration": "github", "root": "repo", "which": "acme/web"}}))
	g.Binder = identityBinder{}
	card, err := plan.Compose(t.Context(), g)
	if err != nil {
		t.Fatal(err)
	}
	if up := card.Steps[0].Browser.Upload; up != "hand-in" || card.Steps[1].Browser.Upload != "" {
		t.Fatalf("make-key uploads to %q and make-spare to %q, want only make-key to hand-in", up,
			card.Steps[1].Browser.Upload)
	}
	reason := "finding the spare already made"

	// THE RUNNING STEP KEEPS ITS FILE'S PAGE; a later step drops cleanly.
	got, err := plan.Adjust(t.Context(), card, g, plan.Adjustment{Drop: []string{"budgets"},
		Reason: reason, Running: "make-key"})
	if err != nil {
		t.Fatal(err)
	}
	switch {
	case got.Revision != 2 || got.Revised.Reason != reason || len(got.Revised.Added)+len(got.Revised.Edited) != 0:
		t.Errorf("a drop-only adjustment reads revision %d with %+v, want 2 dropping only", got.Revision, got.Revised)
	case len(got.Revised.Dropped) != 1 || got.Revised.Dropped[0].ID != "budgets":
		t.Errorf("the adjustment dropped %+v, want budgets", got.Revised.Dropped)
	case len(plan.ChangedSince(card, got)) != 0:
		t.Errorf("a drop-only adjustment changed %v", plan.ChangedSince(card, got))
	}

	// A STEP NOT RUNNING whose file's page moves to it is a changed step, and
	// the card it was read from keeps its own binding.
	got, err = plan.Adjust(t.Context(), card, g, plan.Adjustment{Drop: []string{"make-key"},
		Add: []plan.GoalStep{{ID: "tell", Title: "Tell the team", Kind: wire.PlanOutside,
			Verify: "The team says so.", Open: map[string]any{"integration": "github", "root": "repo",
				"which": "acme/web"}}}, After: "budgets", Reason: reason})
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, s := range got.Steps {
		ids = append(ids, s.ID)
	}
	switch {
	case !slices.Equal(ids, []string{"make-spare", "budgets", "tell", "hand-in"}):
		t.Errorf("the adjusted steps are %v, want tell added after budgets", ids)
	case got.Steps[0].Browser.Upload != "hand-in" || card.Steps[1].Browser.Upload != "":
		t.Errorf("make-spare uploads to %q (and on the old card %q), want hand-in only now",
			got.Steps[0].Browser.Upload, card.Steps[1].Browser.Upload)
	case !slices.Equal(got.Revised.Edited, []string{"make-spare"}) || !slices.Equal(got.Revised.Added, []string{"tell"}):
		t.Errorf("the revision reads %+v, want make-spare changed and tell added", got.Revised)
	case !slices.Equal(plan.ChangedSince(card, got), []string{"make-spare", "tell"}):
		t.Errorf("the steps a press waits on are %v, want make-spare and tell", plan.ChangedSince(card, got))
	}

	// A RUNNING STEP'S FILE GOES WHERE ITS RUN WAS TOLD, and its page stays.
	got, err = plan.Adjust(t.Context(), card, g, plan.Adjustment{Drop: []string{"make-key"},
		Reason: reason, Running: "make-spare"})
	if err != nil {
		t.Fatal(err)
	}
	if up := got.Steps[0].Browser.Upload; up != "" || len(plan.ChangedSince(card, got)) != 0 {
		t.Errorf("the running step's file now goes to %q, changing %v", up, plan.ChangedSince(card, got))
	}
	_, err = plan.Adjust(t.Context(), card, g, plan.Adjustment{Drop: []string{"hand-in"}, Reason: reason,
		Running: "make-key"})
	if f := faults(t, err); !slices.ContainsFunc(f, func(s string) bool {
		return strings.HasPrefix(s, "hand-in: it takes the file make-key brings")
	}) {
		t.Errorf("dropping the running step's file page answered %v", f)
	}

	// WHAT HAPPENED, AND THE RUNNING STEP, STAY.
	done := plan.Evaluate(card, assistantdomain.PlanState{Runs: map[string]wire.PlanRun{
		"make-key": {TurnID: uuid.New(), Outcome: wire.PlanRunDone, Said: "Made."}}}, plan.Facts{})
	_, err = plan.Adjust(t.Context(), done, g, plan.Adjustment{Drop: []string{"make-key", "hand-in", "nope"},
		Change: []plan.GoalStep{{ID: "make-spare", Title: "Make it", Kind: wire.PlanOutside,
			Verify: "Listed.", Open: map[string]any{"integration": "github", "root": "repo", "which": "acme/web"}}},
		Add: []plan.GoalStep{{ID: "budgets", Title: "Again", Kind: wire.PlanCrewlet,
			Open: map[string]any{"screen": "budgets"}}}, After: "make-key", Reason: "a\nb",
		Running: "make-spare"})
	list := strings.Join(faults(t, err), "\n")
	for _, want := range []string{"make-key: it happened", "hand-in: it takes the file make-key brings",
		"nope: the plan has no such step", "make-spare: this run's own step", "budgets: the plan has a step",
		"after: \"make-key\" is no step the plan keeps", "reason: one line"} {
		if !strings.Contains(list, want) {
			t.Errorf("the faults do not say %q:\n%s", want, list)
		}
	}
	if _, err := plan.Adjust(t.Context(), card, g, plan.Adjustment{Reason: reason}); err == nil ||
		!strings.Contains(err.Error(), "name a step to drop, change or add") {
		t.Errorf("an adjustment naming nothing answered %v, want refused", err)
	}
}
