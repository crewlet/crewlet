package assistant_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/assistant"
	"github.com/crewlet/crewlet/internal/assistant/assistanttest"
	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/assistant/evals"
	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/provenance"
)

// adjust is adjust_plan's call.
func adjust(id string, args map[string]any) evals.Round {
	return evals.Call(id, catalog.AdjustPlanTool, args)
}

// held are the steps of plan that wait for the person's press.
func held(plan wire.PlanCard) []string {
	var out []string
	for _, s := range plan.Steps {
		if s.AwaitsPress {
			out = append(out, s.ID)
		}
	}
	return out
}

// A RUN THAT FINDS A LATER STEP UNNEEDED DROPS IT, AND THE PLAN FINISHES WITH
// NO PRESS (ADR-0186). A revoke step's run that finds the team already told
// adjusts the plan before it ends: the next revision drops the step and says
// why, nothing waits for the person, and once the run ends already so every
// step the plan keeps is done. Mutation: hold a step a drop-only revision
// kept, or refuse the adjustment from a run, and this fails.
func TestARunThatFindsALaterStepUnneededDropsItAndThePlanFinishesWithNoPress(t *testing.T) {
	t.Parallel()
	f, card := goalBrowserRig(t, revokePlan,
		adjust("j1", map[string]any{"drop": []any{"tell-team"},
			"reason": "finding the **team** already told\non the page"}),
		evals.Call("r1", catalog.BrowserReadTool, map[string]any{}),
		end("e1", wire.PlanRunAlready, "Nothing to revoke."), evals.Say("Done."))
	runStep(t, f, card, "revoke", "revoke-old",
		&wire.BrowserReport{URL: ascKeysURL, Title: "Integrations", Outline: "- main"}, &wire.BrowserReport{})
	if answer, _ := lastToolAnswer(f, "j1"); answer.Failed || !strings.Contains(answer.Content, "goes on by itself") {
		t.Fatalf("the drop was answered %q, want applied with nothing held", answer.Content)
	}
	plan, err := f.MovePlan(t.Context(), "read", assistant.PlanRead, "", "")
	if err != nil {
		t.Fatal(err)
	}
	switch {
	case plan.Revision != 2 || plan.Revised == nil:
		t.Fatalf("the plan is at revision %d with %+v, want the run's revision", plan.Revision, plan.Revised)
	case plan.Revised.Reason != "finding the team already told on the page":
		t.Errorf("the revision's reason reads %q, want one plain line", plan.Revised.Reason)
	case len(plan.Revised.Dropped) != 1 || plan.Revised.Dropped[0].ID != "tell-team":
		t.Errorf("the revision dropped %+v, want the tell-team step", plan.Revised.Dropped)
	case len(plan.Steps) != 1 || plan.Steps[0].State != wire.PlanDone:
		t.Errorf("the plan's steps are %+v, want only the revoke step, done", plan.Steps)
	case len(held(plan)) != 0:
		t.Errorf("a drop-only revision holds %v for a press", held(plan))
	}
	if !strings.Contains(f.Model.Prompts(), "call adjust_plan with what you found before browser_end") {
		t.Error("the run was not told it may adjust the rest of its plan")
	}
}

// A RUN THAT FINDS A NEW STEP NEEDED ADDS IT, AND THE STEP WAITS FOR CONTINUE
// (ADR-0186). A run that read the vendor's page (so its turn is tainted) and
// found a second team holding an old key adds a step after its own: the
// added step waits for the person's press, the steps it kept do not, the plan
// is labelled with the page it read, and no run binds the added step until
// the person's Continue. The run's own step and a step that happened are
// never adjusted. Mutation: apply an added step with no hold, or let a run
// change its own step, and this fails.
func TestARunThatFindsANewStepNeededAddsItAndItWaitsForContinue(t *testing.T) {
	t.Parallel()
	second := map[string]any{"id": "revoke-second", "title": "Revoke the old key in the second team",
		"kind": "outside", "open": map[string]any{"integration": "app_store_connect", "place": "api_keys"},
		"verify": "Only the new key is active in the second team."}
	f, card := goalBrowserRig(t, revokePlan,
		evals.Call("r1", catalog.BrowserReadTool, map[string]any{}),
		adjust("j0", map[string]any{"drop": []any{"revoke-old"}, "reason": "finding nothing"}),
		adjust("j1", map[string]any{"add": []any{second}, "reason": "finding the old key in a second team"}),
		end("e1", wire.PlanRunDone, "Old key revoked in the first team."), evals.Say("Revoked."),
		adjust("j2", map[string]any{"drop": []any{"revoke-old"}, "reason": "finding it done"}),
		end("e2", wire.PlanRunNotDone, "Not yet."), evals.Say("Not yet."))
	runStep(t, f, card, "revoke", "revoke-old",
		&wire.BrowserReport{URL: ascKeysURL, Title: "Integrations", Outline: "- main"}, &wire.BrowserReport{})
	if answer, _ := lastToolAnswer(f, "j0"); !answer.Failed || !strings.Contains(answer.Content, "own step") {
		t.Errorf("an adjustment of the run's own step was answered %q, want refused", answer.Content)
	}
	plan, err := f.MovePlan(t.Context(), "read", assistant.PlanRead, "", "")
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]string, 0, len(plan.Steps))
	for _, s := range plan.Steps {
		ids = append(ids, s.ID)
	}
	switch {
	case !slices.Equal(ids, []string{"revoke-old", "revoke-second", "tell-team"}):
		t.Fatalf("the plan's steps are %v, want the added step after the run's own", ids)
	case !slices.Equal(held(plan), []string{"revoke-second"}):
		t.Errorf("the plan holds %v for a press, want only the added step", held(plan))
	case plan.Revised == nil || !slices.Equal(plan.Revised.Added, []string{"revoke-second"}):
		t.Errorf("the revision reads %+v, want the added step", plan.Revised)
	case plan.Taint != provenance.SourceBrowserPage:
		t.Errorf("an adjustment after a page read is labelled %q, want the browser page", plan.Taint)
	}
	if _, err := inBrowser(f, "early", card, "revoke-second"); !errors.Is(err, assistant.ErrBrowserStep) {
		t.Errorf("a run of the added step before the person's Continue answered %v, want refused", err)
	}

	// A STEP THAT HAPPENED STAYS: a later run cannot drop the done revoke step.
	if _, err := f.MovePlan(t.Context(), "resume", assistant.PlanResumeStep, "revoke-second", ""); err != nil {
		t.Fatal(err)
	}
	runStep(t, f, card, "second", "revoke-second", &wire.BrowserReport{})
	if answer, _ := lastToolAnswer(f, "j2"); !answer.Failed || !strings.Contains(answer.Content, "it happened") {
		t.Errorf("an adjustment dropping a done step was answered %q, want refused", answer.Content)
	}
}

// ADJUST_PLAN IS A GOAL PLAN STEP'S RUN'S ALONE (ADR-0186): a question in
// words and a run of a setup plan's step are never offered it, so only what a
// run finds on its own step's page adjusts a plan this way; and a run, in
// every segment, is never offered start_plan or revise_plan, whose whole step
// list could drop or change its own step. Mutation: offer it on every bound
// turn or in the catalogue, or leave a run its plan tools, and this fails.
func TestAdjustPlanIsOfferedOnlyToAGoalPlanStepsRun(t *testing.T) {
	t.Parallel()
	f, card := goalBrowserRig(t, revokePlan, evals.Say("The plan is waiting on you."),
		end("e1", wire.PlanRunNotDone, "Signed out."), evals.Say("Sign in."))
	asked, err := f.Ask("words", "where does the plan stand", nil)
	if err != nil {
		t.Fatal(err)
	}
	f.Follow(asked.TurnID, 0)
	if offeredAt(f, len(f.Model.Requests())-1, catalog.AdjustPlanTool) {
		t.Error("a question in words was offered adjust_plan")
	}
	if !offeredAt(f, len(f.Model.Requests())-1, catalog.StartPlanTool) {
		t.Fatal("a question in words was not offered start_plan, so the run's lack of it proves nothing")
	}
	runStep(t, f, card, "revoke", "revoke-old", &wire.BrowserReport{})
	first, resumed := len(f.Model.Requests())-2, len(f.Model.Requests())-1
	if !offeredAt(f, first, catalog.AdjustPlanTool) {
		t.Error("a goal plan step's run was not offered adjust_plan")
	}
	for _, at := range []int{first, resumed} {
		for _, name := range []string{catalog.StartPlanTool, catalog.RevisePlanTool} {
			if offeredAt(f, at, name) {
				t.Errorf("a plan step's run was offered %s in request %d", name, at)
			}
		}
	}

	setup, _, setupCard := browserRig(t, end("e1", wire.PlanRunNotDone, "Signed out."), evals.Say("Sign in."))
	browse(t, setup, setupCard, "setup")
	if offeredAt(setup, len(setup.Model.Requests())-1, catalog.AdjustPlanTool) {
		t.Error("a setup plan step's run was offered adjust_plan")
	}
	// NOR A SETUP PLAN'S START, whose agent's goal would re-point the run's plan.
	if !offeredAt(setup, 0, catalog.StartSetupPlanTool) {
		t.Fatal("a question was not offered start_setup_plan, so the run's lack of it proves nothing")
	}
	if offeredAt(setup, len(setup.Model.Requests())-1, catalog.StartSetupPlanTool) {
		t.Error("a setup plan step's run was offered start_setup_plan")
	}
	if _, ok := catalog.Lookup(catalog.AdjustPlanTool); ok {
		t.Error("adjust_plan is in the catalogue, offered beside any question")
	}
}

// A RUN ADJUSTS ITS PLAN AT MOST THREE TIMES, across every segment it parks
// and resumes in, as one turn revises a plan at most three times. Mutation:
// count a run's adjustments per segment, and the fourth is taken.
func TestARunAdjustsItsPlanAtMostThreeTimesAcrossItsSegments(t *testing.T) {
	t.Parallel()
	nope := map[string]any{"drop": []any{"nope"}, "reason": "finding nothing"}
	read := evals.Call("r", catalog.BrowserReadTool, map[string]any{})
	f, card := goalBrowserRig(t, revokePlan,
		adjust("j1", nope), read, adjust("j2", nope), read, adjust("j3", nope), read,
		adjust("j4", nope), end("e1", wire.PlanRunNotDone, "Not yet."), evals.Say("Not yet."))
	page := &wire.BrowserReport{URL: ascKeysURL, Title: "Integrations", Outline: "- main"}
	runStep(t, f, card, "revoke", "revoke-old", page, page, page, &wire.BrowserReport{})
	if answer, _ := lastToolAnswer(f, "j3"); strings.Contains(answer.Content, "the most one run does") {
		t.Errorf("the third adjustment was refused for the cap: %q", answer.Content)
	}
	if answer, _ := lastToolAnswer(f, "j4"); !answer.Failed || !strings.Contains(answer.Content, "the most one run does") {
		t.Errorf("a fourth adjustment across segments was answered %q, want refused for the cap", answer.Content)
	}
}

// A STEP HELD FOR THE PERSON'S PRESS IS NEVER READ DONE IN PLACE (ADR-0186): a
// revision after the choice that adds a hand-in step for an agent whose
// identity already works holds the step, and it reads done only once the
// person's Continue lifts the hold, so a revision never finishes a step the
// person's choice did not cover. Mutation: count a held step done from a
// read in place, and this fails.
func TestAHeldStepIsNeverReadDoneInPlaceUntilThePersonsPress(t *testing.T) {
	t.Parallel()
	status := "ready"
	admin := evals.Person("ada", "ada", iam.GrantAdmin)
	again := map[string]any{"id": "hand-in-again", "title": "Hand its key in again", "kind": "crewlet",
		"open": map[string]any{"screen": "integration-agent-action", "kind": "app_store_connect",
			"handle": "sre", "action": "identity"}}
	revised := map[string]any{"reason": "you asked to hand it in again",
		"steps": append(slices.Clone(keyPlan["steps"].([]any)), again)}
	f := assistanttest.NewRig(t, evals.RigOptions{Person: &admin, Handler: identityRig(true, &status, nil),
		Tools: []catalog.Tool{assistanttest.Tool(t, catalog.StartPlanTool),
			assistanttest.Tool(t, catalog.RevisePlanTool)},
		Rounds: []evals.Round{evals.Call("p1", catalog.StartPlanTool, keyPlan), evals.Say("Planned."),
			evals.Call("v1", catalog.RevisePlanTool, revised), evals.Say("Revised.")}})
	f.Store.Seed(f.Person.ID, f.Conversation, "Give the SRE agent its key")
	asked, err := f.Ask("plan", "Give the SRE agent its App Store Connect key", nil)
	if err != nil {
		t.Fatal(err)
	}
	f.Follow(asked.TurnID, 0)
	if _, err := f.MovePlan(t.Context(), "choose", assistant.PlanChooseMode, "", wire.PlanAuto); err != nil {
		t.Fatal(err)
	}
	again2, err := f.Ask("revise", "hand it in again too", nil)
	if err != nil {
		t.Fatal(err)
	}
	f.Follow(again2.TurnID, 0)
	if answer, _ := lastToolAnswer(f, "v1"); answer.Failed {
		t.Fatalf("the revision was refused: %q", answer.Content)
	}
	read, err := f.MovePlan(t.Context(), "read", assistant.PlanRead, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if s := stepOf(read, "hand-in-again"); !s.AwaitsPress || s.State == wire.PlanDone {
		t.Errorf("a held hand-in step on a working identity reads %s, held %v; want held and not done",
			s.State, s.AwaitsPress)
	}
	if s := stepOf(read, "hand-in-key"); s.State != wire.PlanDone {
		t.Errorf("the kept hand-in step on a working identity reads %s, want done", s.State)
	}
	pressed, err := f.MovePlan(t.Context(), "resume", assistant.PlanResumeStep, "hand-in-again", "")
	if err != nil {
		t.Fatal(err)
	}
	if s := stepOf(pressed, "hand-in-again"); s.State != wire.PlanDone {
		t.Errorf("after Continue the hand-in step reads %s, want done", s.State)
	}
}
