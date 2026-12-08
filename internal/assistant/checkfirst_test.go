package assistant_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/assistant"
	"github.com/crewlet/crewlet/internal/assistant/assistanttest"
	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/assistant/evals"
	"github.com/crewlet/crewlet/internal/assistant/exec"
	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/check"
	"github.com/crewlet/crewlet/internal/github"
	"github.com/crewlet/crewlet/internal/iam"
)

// sreRowRoute is the Agents tab's row of the SRE agent at App Store Connect.
const sreRowRoute = "/setup/integrations/app_store_connect/access/seats/sre/app_store_connect"

// invitePlan is start_plan's call inviting the SRE agent's own account at
// Apple, checked by Crewlet's read of its row on the Agents tab.
var invitePlan = map[string]any{"title": "Give the SRE agent its own Apple account", "steps": []any{
	map[string]any{"id": "invite", "title": "Invite the SRE agent's account at Apple", "kind": "outside",
		"open": map[string]any{"integration": "app_store_connect", "place": "api_keys"},
		"check": map[string]any{"kind": "engine_read",
			"route": "GET /setup/integrations/{kind}/access/seats/{handle}/{lane}",
			"path":  map[string]any{"kind": "app_store_connect", "handle": "sre", "lane": "app_store_connect"},
			"field": "/status", "cond": map[string]any{"op": "equals", "value": "in_sync"}}},
}}

// checkedRig is a rig whose conversation holds invitePlan, drawn by its
// first turn, with the SRE agent's row reading *row; it answers the plan's card.
func checkedRig(t *testing.T, row *string, rounds ...evals.Round) (*assistanttest.Rig, uuid.UUID) {
	t.Helper()
	api := &catalog.API{}
	if err := api.Bind([]catalog.Route{{Pattern: "GET /setup/integrations/{kind}/access/seats/{handle}/{lane}"},
		{Pattern: "GET /org"}}); err != nil {
		t.Fatal(err)
	}
	status := "none"
	identities := identityRig(true, &status, nil)
	admin := evals.Person("ada", "ada", iam.GrantAdmin)
	f := assistanttest.NewRig(t, evals.RigOptions{Person: &admin, Catalogue: api,
		Handler: func(r exec.Request) exec.Response {
			if r.Method == "GET" && r.Path == sreRowRoute {
				return evals.JSON(map[string]any{"status": *row, "status_label": *row})
			}
			return identities(r)
		},
		Rounds: append([]evals.Round{evals.Call("p1", catalog.StartPlanTool, invitePlan),
			evals.Say("Planned.")}, rounds...)})
	f.Store.Seed(f.Person.ID, f.Conversation, "Give the SRE agent its own account")
	accepted, err := f.Ask("plan", "Give the SRE agent its own App Store Connect account", nil)
	if err != nil {
		t.Fatal(err)
	}
	var card uuid.UUID
	for _, fr := range f.Follow(accepted.TurnID, 0) {
		if fr.Kind == wire.EventCard && fr.Card.Card.Type == wire.CardPlan {
			card = fr.Card.CardID
		}
	}
	if card == uuid.Nil {
		answer, _ := lastToolAnswer(f, "p1")
		t.Fatalf("no plan was drawn: %s", answer.Content)
	}
	return f, card
}

// A STEP ITS CHECK READS DONE BINDS NO BROWSER RUN: Crewlet looks before the
// browser acts. The invite step's check read the row missing; the person then
// invited the account at Apple by hand, so the row reads in sync. A run asked
// for past the check's gap checks the step first as the person, records what
// it read on the plan, and binds nothing: the step is done, and no turn
// worked it. Mutation: bind on the check the plan recorded earlier, and this
// fails.
func TestAStepItsCheckReadsDoneBindsNoBrowserRun(t *testing.T) {
	t.Parallel()
	row := "needs_you"
	f, card := checkedRig(t, &row)
	if err := chooseAuto(t.Context(), f, "start", card); err != nil {
		t.Fatal(err)
	}
	if _, err := f.MovePlan(t.Context(), "first", assistant.PlanCheckStep, "invite", ""); err != nil {
		t.Fatal(err)
	}
	if s := stepOf(planNow(t, f, card, "r0"), "invite"); s.State == wire.PlanDone {
		t.Fatalf("the invite step read %s before the account was invited", s.State)
	}
	row = "in_sync"
	f.Clock.Advance(wire.PlanCheckGap)
	_, err := inBrowser(f, "run", card, "invite")
	if !errors.Is(err, assistant.ErrBrowserStep) || !strings.Contains(err.Error(), "already done") {
		t.Fatalf("a run of a step its check reads done answered %v, want refused as already done", err)
	}
	s := stepOf(planNow(t, f, card, "r1"), "invite")
	if s.State != wire.PlanDone || s.Check == nil || s.Check.Outcome != wire.PlanCheckDone {
		t.Errorf("the step reads %s with %+v after the check before the run, want done by its check",
			s.State, s.Check)
	}
	tr, err := f.Store.Transcript(t.Context(), f.Person.ID, f.Conversation)
	if err != nil {
		t.Fatal(err)
	}
	for _, turn := range tr.Turns {
		if turn.Browser != nil {
			t.Errorf("turn %s worked the step in the browser, though its check read it done", turn.ID)
		}
	}
}

// A RUN IS TOLD WHAT CREWLET'S CHECK READ BEFORE IT, as Crewlet's own record:
// the step its check reads missing binds a run that decides on the page with
// that reading in hand. Mutation: drop the check's words from the run's
// block, and this fails.
func TestARunIsToldWhatCrewletsCheckReadBeforeIt(t *testing.T) {
	t.Parallel()
	row := "needs_you"
	f, card := checkedRig(t, &row,
		evals.Call("r1", catalog.BrowserReadTool, map[string]any{}),
		end("e1", wire.PlanRunNotDone, "The invite form did not load."), evals.Say("Not yet."))
	asked := len(f.Model.Requests())
	runStep(t, f, card, "run", "invite",
		&wire.BrowserReport{URL: ascKeysURL, Title: "Users", Outline: "- main"}, &wire.BrowserReport{})
	told := requestsText(f.Model.Requests()[asked])
	if !strings.Contains(told, "Crewlet's own check of this step, made as the person before this run, "+
		"reads it not done yet") {
		t.Errorf("the run was not told what Crewlet's check read before it:\n%s", told)
	}
	if s := stepOf(planNow(t, f, card, "r1"), "invite"); s.Check == nil || s.Check.Outcome != wire.PlanCheckMissing {
		t.Errorf("the check before the run left %+v on the step, want its missing reading recorded", s.Check)
	}
}

// A STEP ITS CHECK READS ON ITS WAY BINDS NO BROWSER RUN: the deploy the step
// waits on is still running at GitHub, so the check made before the run reads
// it in progress; the run is refused, and the step reads checking, which the
// plan watches. Mutation: bind a run on a check that reads it pending, and
// this fails.
func TestAStepItsCheckReadsOnItsWayBindsNoBrowserRun(t *testing.T) {
	t.Parallel()
	reads := func(context.Context, bool) (check.Bounds, map[string]check.Prober, error) {
		return check.Bounds{Probes: github.Probes(),
			Values: map[string]map[string][]string{"github": {"repo": {"acme/web"}}},
		}, map[string]check.Prober{"github": runningProber{}}, nil
	}
	handler := func(r exec.Request) exec.Response {
		if r.Method+" "+r.Path == "GET /setup/integrations/github" {
			return evals.JSON(map[string]any{"key": "github", "requirements": []any{}})
		}
		return assistanttest.Routes(nil)(r)
	}
	admin := evals.Person("ada", "ada", iam.GrantAdmin)
	f := assistanttest.NewRig(t, evals.RigOptions{
		Catalogue: &catalog.API{}, Handler: handler, Person: &admin, Checks: reads,
		Rounds: []evals.Round{
			evals.Call("p1", catalog.StartPlanTool, map[string]any{"title": "Ship the release", "steps": []any{
				map[string]any{"id": "rerun", "title": "Upload the build once the deploy ran", "kind": "outside",
					"open": map[string]any{"integration": "app_store_connect", "place": "api_keys"},
					"check": map[string]any{"kind": "vendor_probe", "integration": "github", "probe": "workflow_run",
						"target": map[string]any{"repo": "acme/web", "workflow": "deploy.yml"},
						"cond":   map[string]any{"op": "equals", "value": "success"}}}}}),
			evals.Say("Planned.")}})
	accepted, err := f.Ask("plan", "Re-run the acme/web deploy", nil)
	if err != nil {
		t.Fatal(err)
	}
	var card uuid.UUID
	for _, fr := range f.Follow(accepted.TurnID, 0) {
		if fr.Kind == wire.EventCard && fr.Card.Card.Type == wire.CardPlan {
			card = fr.Card.CardID
		}
	}
	if card == uuid.Nil {
		answer, _ := lastToolAnswer(f, "p1")
		t.Fatalf("no plan was drawn: %s", answer.Content)
	}
	_, err = inBrowser(f, "run", card, "rerun")
	if !errors.Is(err, assistant.ErrBrowserStep) || !strings.Contains(err.Error(), "on its way at the vendor") {
		t.Fatalf("a run of a step its check reads on its way answered %v, want refused as on its way", err)
	}
	if s := stepOf(planNow(t, f, card, "r1"), "rerun"); s.State != wire.PlanChecking || s.Check == nil ||
		s.Check.Outcome != wire.PlanCheckPending {
		t.Errorf("the step reads %s with %+v after its check before the run, want checking", s.State, s.Check)
	}
}

// A REQUIREMENT CHECK THE ROUTE COULD NOT READ IS UNREAD, in the route's own
// words: the step's check names a requirement, and the requirement route
// answers that it could not reach the vendor this time, so the plan records
// a read that did not happen rather than one Crewlet cannot make. Mutation:
// map the route's unread to unchecked in [check.requirement] or in
// [Service.runCheck], and this fails.
func TestARequirementCheckTheRouteCouldNotReadIsUnread(t *testing.T) {
	t.Parallel()
	const said = "Crewlet could not read the listing just now; it checks again shortly."
	api := &catalog.API{}
	if err := api.Bind([]catalog.Route{{Pattern: check.RequirementRoute}}); err != nil {
		t.Fatal(err)
	}
	handler := assistanttest.Routes(map[string]exec.Response{
		"GET /setup/integrations/google_play": evals.JSON(map[string]any{"key": "google_play",
			"requirements": []any{map[string]any{"field": "developer_accounts", "label": "Developer account",
				"kind": "id", "required": true, "present": false}}}),
		"GET /setup/integrations/google_play/requirements/developer_accounts/check": evals.JSON(
			map[string]any{"kind": "google_play", "field": "developer_accounts", "outcome": "unread",
				"said": said, "at": "2026-12-04T10:00:00Z"}),
	})
	admin := evals.Person("ada", "ada", iam.GrantAdmin)
	f := assistanttest.NewRig(t, evals.RigOptions{
		Catalogue: api, Handler: handler, Person: &admin,
		Rounds: []evals.Round{
			evals.Call("p1", catalog.StartPlanTool, map[string]any{"title": "List the app", "steps": []any{
				map[string]any{"id": "account", "title": "Register the developer account", "kind": "outside",
					"open": map[string]any{"integration": "app_store_connect", "place": "api_keys"},
					"check": map[string]any{"kind": "requirement", "integration": "google_play",
						"requirement": "developer_accounts"}}}}),
			evals.Say("Planned.")}})
	accepted, err := f.Ask("plan", "List the app on Google Play", nil)
	if err != nil {
		t.Fatal(err)
	}
	var card uuid.UUID
	for _, fr := range f.Follow(accepted.TurnID, 0) {
		if fr.Kind == wire.EventCard && fr.Card.Card.Type == wire.CardPlan {
			card = fr.Card.CardID
		}
	}
	if card == uuid.Nil {
		answer, _ := lastToolAnswer(f, "p1")
		t.Fatalf("no plan was drawn: %s", answer.Content)
	}
	if _, err := f.MovePlan(t.Context(), "check", assistant.PlanCheckStep, "account", ""); err != nil {
		t.Fatal(err)
	}
	if s := stepOf(planNow(t, f, card, "r1"), "account"); s.Check == nil ||
		s.Check.Outcome != wire.PlanCheckUnread || s.Check.Said != said {
		t.Errorf("the step's check reads %+v, want unread in the route's words", s.Check)
	}
}
