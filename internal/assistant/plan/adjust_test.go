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

// outsideStep is a goal step at Google Cloud that no check sees, named id.
func outsideStep(id, title string) plan.GoalStep {
	return plan.GoalStep{ID: id, Title: title, Kind: wire.PlanOutside, Verify: "Listed on the page.",
		Open: map[string]any{"integration": "google_cloud", "root": "console", "which": "acme-prod"}}
}

// budgetsStep is a goal step that opens the budgets screen in Crewlet.
func budgetsStep(id string) plan.GoalStep {
	return plan.GoalStep{ID: id, Title: "Look at the budgets", Kind: wire.PlanCrewlet,
		Open: map[string]any{"screen": "budgets"}}
}

// fileCard is keySteps with a spare browser step after the key's: make-key
// brings its file to hand-in, and make-spare brings none.
func fileCard(t *testing.T) (wire.PlanCard, plan.Goal) {
	t.Helper()
	g := goal(slices.Insert(keySteps(), 1, outsideStep("make-spare", "Make a spare key")))
	g.Binder = formBinder{}
	card, err := plan.Compose(t.Context(), g)
	if err != nil {
		t.Fatal(err)
	}
	if up := card.Steps[0].Browser.Upload; up != "hand-in" || card.Steps[1].Browser.Upload != "" {
		t.Fatalf("make-key uploads to %q and make-spare to %q, want only make-key to hand-in", up,
			card.Steps[1].Browser.Upload)
	}
	return card, g
}

// faultsSay fails the test where err does not name every one of want.
func faultsSay(t *testing.T, err error, want ...string) {
	t.Helper()
	list := strings.Join(faults(t, err), "\n")
	for _, w := range want {
		if !strings.Contains(list, w) {
			t.Errorf("the faults do not say %q:\n%s", w, list)
		}
	}
}

const reason = "finding the spare already made"

// AN ADJUSTMENT CHANGES ONLY LATER WORK, AND A FILE'S DESTINATION IS PART OF A
// STEP (ADR-0186). A run's adjustment drops, changes and adds steps the plan
// has not done, keeps a kept step exactly as bound (the card it was read from
// untouched), records why and when each step was dropped, and counts a
// browser step whose file now goes to another page as changed. It never
// drops or changes what happened or the running step, nor drops or changes
// the page that takes their file, and names every fault at once. Mutation:
// carry a kept step's binding shared with the old card, re-point a running
// step's file, or let an adjustment touch a done or running step's upload
// page, and this fails.
func TestAnAdjustmentChangesOnlyLaterWorkAndAFilesDestinationIsPartOfAStep(t *testing.T) {
	t.Parallel()
	card, g := fileCard(t)
	makeKeyIn := func(id string) plan.GoalStep { return budgetsStep(id) }

	// A DROP OF A LATER STEP, the running step's file page kept.
	got, err := plan.Adjust(t.Context(), card, g, plan.Adjustment{Drop: []string{"make-spare"},
		Reason: reason, Running: "make-key"})
	if err != nil {
		t.Fatal(err)
	}
	switch d := got.Revised.Dropped; {
	case got.Revision != 2 || got.Revised.Reason != reason || len(got.Revised.Added)+len(got.Revised.Edited) != 0:
		t.Errorf("a drop-only adjustment reads revision %d with %+v, want 2 dropping only", got.Revision, got.Revised)
	case len(d) != 1 || d[0] != (wire.PlanDropped{ID: "make-spare", Title: "Make a spare key", Reason: reason, Revision: 2}):
		t.Errorf("the adjustment dropped %+v, want make-spare with its reason and revision", d)
	case len(plan.ChangedSince(card, got)) != 0 || got.Steps[0].Browser.Upload != "hand-in":
		t.Errorf("a drop-only adjustment changed %v", plan.ChangedSince(card, got))
	}

	// A STEP NOT RUNNING whose file's page moves to it is a changed step, and
	// the card it was read from keeps its own binding.
	add := outsideStep("tell", "Tell the team")
	got, err = plan.Adjust(t.Context(), card, g, plan.Adjustment{Change: []plan.GoalStep{makeKeyIn("make-key")},
		Add: []plan.GoalStep{add}, After: "budgets", Reason: reason})
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, s := range got.Steps {
		ids = append(ids, s.ID)
	}
	switch {
	case !slices.Equal(ids, []string{"make-key", "make-spare", "budgets", "tell", "hand-in"}):
		t.Errorf("the adjusted steps are %v, want tell added after budgets", ids)
	case got.Steps[1].Browser.Upload != "hand-in" || card.Steps[1].Browser.Upload != "":
		t.Errorf("make-spare uploads to %q (and on the old card %q), want hand-in only now",
			got.Steps[1].Browser.Upload, card.Steps[1].Browser.Upload)
	case !slices.Equal(got.Revised.Edited, []string{"make-key", "make-spare"}) || !slices.Equal(got.Revised.Added, []string{"tell"}):
		t.Errorf("the revision reads %+v, want make-key and make-spare changed and tell added", got.Revised)
	case !slices.Equal(plan.ChangedSince(card, got), []string{"make-key", "make-spare", "tell"}):
		t.Errorf("the steps a press waits on are %v", plan.ChangedSince(card, got))
	}

	// A RUNNING STEP'S FILE GOES WHERE ITS RUN WAS TOLD, and its page stays.
	got, err = plan.Adjust(t.Context(), card, g, plan.Adjustment{Change: []plan.GoalStep{makeKeyIn("make-key")},
		Reason: reason, Running: "make-spare"})
	if err != nil {
		t.Fatal(err)
	}
	if up := got.Steps[1].Browser.Upload; up != "" || !slices.Equal(plan.ChangedSince(card, got), []string{"make-key"}) {
		t.Errorf("the running step's file now goes to %q, changing %v", up, plan.ChangedSince(card, got))
	}
	for _, adj := range []plan.Adjustment{
		{Drop: []string{"hand-in"}, Reason: reason, Running: "make-key"},
		{Change: []plan.GoalStep{budgetsStep("hand-in")}, Reason: reason, Running: "make-key"},
	} {
		_, err = plan.Adjust(t.Context(), card, g, adj)
		faultsSay(t, err, "hand-in: it takes the file make-key brings, so it stays")
	}

	// WHAT HAPPENED, AND THE RUNNING STEP, STAY; a done step's file page too.
	done := plan.Evaluate(card, assistantdomain.PlanState{Runs: map[string]wire.PlanRun{
		"make-key": {TurnID: uuid.New(), Outcome: wire.PlanRunDone, Said: "Made."}}}, plan.Facts{})
	_, err = plan.Adjust(t.Context(), done, g, plan.Adjustment{Drop: []string{"make-key", "nope"},
		Change: []plan.GoalStep{outsideStep("make-spare", "Make it"), budgetsStep("hand-in")},
		Add:    []plan.GoalStep{budgetsStep("budgets")}, After: "make-key",
		Reason: "glpat-" + strings.Repeat("e", 20), Running: "make-spare"})
	faultsSay(t, err, "make-key: it happened", "hand-in: it takes the file make-key brings",
		"nope: the plan has no such step", "make-spare: this run's own step", "budgets: the plan has a step",
		"after: \"make-key\" is no step the plan keeps", "reason: what you found, at most 160 characters and no credential")
	_, err = plan.Adjust(t.Context(), card, g, plan.Adjustment{Reason: strings.Repeat("é", plan.MaxReasonRunes+1),
		Drop: []string{"make-spare"}})
	faultsSay(t, err, "reason: what you found")
	if _, err := plan.Adjust(t.Context(), card, g, plan.Adjustment{Reason: strings.Repeat("é", plan.MaxReasonRunes),
		Drop: []string{"make-spare"}}); err != nil {
		t.Errorf("a reason of %d characters was refused: %v", plan.MaxReasonRunes, err)
	}
	if _, err := plan.Adjust(t.Context(), card, g, plan.Adjustment{Reason: reason}); err == nil ||
		!strings.Contains(err.Error(), "name a step to drop, change or add") {
		t.Errorf("an adjustment naming nothing answered %v, want refused", err)
	}
}

// A RUN DROPS WITH NO PRESS ONLY WHAT ITS OWN OUTCOME COULD HAVE FINISHED
// (ADR-0186): an outside step with no check that neither brings nor takes a
// file. A check step, an outside step with a check, a change, a step in
// Crewlet, and a step that brings or takes a file are Crewlet's to decide, so
// a run's drop of one is refused, saying what decides it. Mutation: let a run
// drop any step it has not done, and this fails.
func TestARunDropsOnlyAStepItsOwnOutcomeCouldHaveFinished(t *testing.T) {
	t.Parallel()
	check := map[string]any{"kind": "engine_read", "route": "GET /budgets"}
	watched := outsideStep("watched", "Set the variable")
	watched.Verify, watched.Check = "", check
	g := goal([]plan.GoalStep{
		outsideStep("plain", "Tell the team"), watched,
		{ID: "checked", Title: "The budget is set", Kind: wire.PlanCheckStep, Check: check},
		{ID: "cap", Title: "Cap the agent", Kind: wire.PlanChangeStep, Tool: "set_token_budget",
			Args: map[string]any{"seat": "release", "tokens": 1000}},
		budgetsStep("budgets"),
	})
	card, err := plan.Compose(t.Context(), g)
	if err != nil {
		t.Fatal(err)
	}
	_, err = plan.Adjust(t.Context(), card, g, plan.Adjustment{Reason: reason,
		Drop: []string{"watched", "checked", "cap", "budgets"}})
	faultsSay(t, err, "watched: Crewlet decides this step by its own check",
		"checked: Crewlet decides this step by its own check", "cap: Crewlet decides this step by its change",
		"budgets: Crewlet decides this step by what it sets up in Crewlet")
	if _, err := plan.Adjust(t.Context(), card, g, plan.Adjustment{Reason: reason, Drop: []string{"plain"}}); err != nil {
		t.Errorf("dropping an outside step no check sees was refused: %v", err)
	}
	files, fg := fileCard(t)
	_, err = plan.Adjust(t.Context(), files, fg, plan.Adjustment{Reason: reason,
		Drop: []string{"make-key", "hand-in"}, Running: "make-spare"})
	faultsSay(t, err, "make-key: Crewlet decides this step by the file it brings",
		"hand-in: Crewlet decides this step by what it sets up in Crewlet")
}

// THE STEPS DROPPED SINCE THE PERSON'S CHOICE STAY LISTED, each with its own
// reason, across later revisions; a drop before the choice was on the card the
// person chose on. Mutation: list only the latest revision's drops, or keep
// one from before the choice, and this fails.
func TestTheStepsDroppedSinceTheChoiceStayListedWithTheirReasons(t *testing.T) {
	t.Parallel()
	g := goal([]plan.GoalStep{outsideStep("one", "One"), outsideStep("two", "Two"),
		outsideStep("three", "Three"), outsideStep("four", "Four")})
	card, err := plan.Compose(t.Context(), g)
	if err != nil {
		t.Fatal(err)
	}
	step := func(prev wire.PlanCard, drop, why string, proceeded int) wire.PlanCard {
		t.Helper()
		next, err := plan.Adjust(t.Context(), prev, g, plan.Adjustment{Drop: []string{drop}, Reason: why})
		if err != nil {
			t.Fatal(err)
		}
		return plan.DroppedSince(prev, next, proceeded)
	}
	r2 := step(card, "two", "before the choice", 0)
	// THE PERSON CHOSE ON REVISION 2.
	r3 := step(r2, "three", "finding three done", 2)
	r4 := step(r3, "four", "finding four done", 2)
	want := []wire.PlanDropped{
		{ID: "three", Title: "Three", Reason: "finding three done", Revision: 3},
		{ID: "four", Title: "Four", Reason: "finding four done", Revision: 4},
	}
	if !slices.Equal(r4.Revised.Dropped, want) {
		t.Errorf("revision 4 lists %+v dropped, want %+v", r4.Revised.Dropped, want)
	}
	if r4.Revised.Reason != "finding four done" {
		t.Errorf("revision 4 is updated after %q, want its own reason", r4.Revised.Reason)
	}
}
