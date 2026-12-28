package engine

import (
	"testing"

	"github.com/crewlet/crewlet/internal/api/setupapi"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/seataccess"
)

// accessCompany is kind's access query over a company with the SRE on it
// (Google Cloud at Operator, or Jira) and the CTO on nothing, under a case's integrations.
func accessCompany(t *testing.T, kind integration.Kind, integrations string) setupapi.AccessQuery {
	t.Helper()
	block := `"google_cloud": {"enabled": true, "level": "operator", "projects": ["acme-web"]}`
	if kind == integration.KindAtlassian {
		block = `"jira": {"enabled": true, "project_role": "10101"}`
	}
	cfg, err := config.ParseCompany([]byte(`{
  "name": "Acme",
  "providers": {"sandbox": {"fake": true}, "llm": {"zulu": {"model": "claude-sonnet-5"}}},
  "integrations": ` + integrations + `,
  "roles": [
    {"name": "SRE", "handle": "sre", "llm": "zulu",
     "integrations": {` + block + `}},
    {"name": "CTO", "handle": "cto", "llm": "zulu"}
  ]
}`))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	roster, err := cfg.Organization()
	if err != nil {
		t.Fatalf("organization: %v", err)
	}
	return setupapi.AccessQuery{Kind: kind, Company: cfg, Roster: roster, Revision: "rev-1"}
}

// handedInJira is Jira connected with nothing for the engine to provision by, so
// its accounts are managed outside Crewlet.
const handedInJira = `{"jira": {"url": "https://jira.example.com", "token": "${JIRA_TOKEN}", "webhook_secret": "${JIRA_HOOK}"}}`

// provisionedCloud is Google Cloud connected and provisioned by the engine, its
// federation key named but unset, so its vendor cannot be read.
const provisionedCloud = `{"google_cloud": {"enabled": true, "provisioning": {
  "identity_project": "acme-crewlet-id", "provider": "` + gcpProvider + `",
  "federation_key": "${GOOGLE_CLOUD_FEDERATION_KEY}"}}}`

// A PLAN IS DRAWN ONLY WHERE THE SYNC TAKES STEPS (H3).
//
// Google Cloud provisioned: the CTO's turn-on is planned. Managed outside:
// no plan and no step-up. Mutation: plan regardless of the mode, and a case here
// fails.
func TestAPlanIsDrawnOnlyWhereTheSyncTakesSteps(t *testing.T) {
	t.Parallel()
	e, _ := sealingEngine(t, "https://jira.example.com")
	api := e.SeatAccessAPI(nil)
	turnOn := func(lane seataccess.Lane, level string) seataccess.Draft {
		on := seataccess.Desired{Enabled: true, Level: level}
		if lane == seataccess.LaneGoogleCloud {
			on.Scope = []string{"acme-web"}
		}
		return seataccess.Draft{Seats: map[string]map[seataccess.Lane]seataccess.Desired{"cto": {lane: on}}}
	}
	steps := func(p seataccess.PlanAnswer) int {
		n := 0
		for _, sp := range p.Plans {
			n += len(sp.Steps)
		}
		return n
	}
	for name, tc := range map[string]struct {
		lane            seataccess.Lane
		level           string
		integrations    string
		planned, stepUp bool
	}{
		"provisioned":             {seataccess.LaneGoogleCloud, "operator", provisionedCloud, true, true},
		"managed outside Crewlet": {seataccess.LaneJira, "10101", handedInJira, false, false},
	} {
		q := accessCompany(t, tc.lane.Kind(), tc.integrations)
		plan, err := api.Plan(t.Context(), q, turnOn(tc.lane, tc.level))
		if err != nil {
			t.Fatalf("%s: plan: %v", name, err)
		}
		if got := steps(plan) > 0; got != tc.planned {
			t.Errorf("%s: the draft's plan lists steps = %v, want %v (%+v)", name, got,
				tc.planned, plan.Plans)
		}
		if plan.StepUp != tc.stepUp {
			t.Errorf("%s: step_up = %v, want %v", name, plan.StepUp, tc.stepUp)
		}
		answer, err := api.Answer(t.Context(), q)
		if err != nil {
			t.Fatalf("%s: answer: %v", name, err)
		}
		for _, seat := range answer.Seats {
			la := seat.Lanes[tc.lane]
			if got := len(la.Plan) > 0; got && !tc.planned {
				t.Errorf("%s: the tab plans %s: %+v", name, seat.Handle, la.Plan)
			}
			// THE STATUS IS THE ENGINE'S, read off the lane as answered.
			if want := seataccess.StatusOf(la, answer.Syncing, seat.Departed); la.Status != want {
				t.Errorf("%s: %s reads %q, want %q", name, seat.Handle, la.Status, want)
			}
		}
	}
}

// AN OFFER THAT COULD NOT BE READ VOUCHES FOR NOTHING, AND IS NEVER KEPT.
//
// Google Cloud's federation key is unset, so its vendor cannot be opened: the lane offers no
// levels (a turn-on asks a step-up) and nothing is cached. One managed
// outside Crewlet needs no vendor, so its offer is whole and kept. Mutation:
// cache what failed, and the first case fails.
func TestAFailedOfferReadIsNeverKept(t *testing.T) {
	t.Parallel()
	e, _ := sealingEngine(t, "https://jira.example.com")
	cached := func(kind integration.Kind, revision string) bool {
		e.offers.mu.Lock()
		defer e.offers.mu.Unlock()
		_, ok := e.offers.byKey[string(kind)+"\x00"+revision]
		return ok
	}
	q := accessCompany(t, integration.KindGoogleCloud, provisionedCloud)
	offers := e.seatOffers(t.Context(), q.Kind, q.Company, q.Roster, "rev-failed")
	if len(offers) != 1 || len(offers[0].Levels) != 0 || !seataccess.AsksStepUp(offers[0],
		seataccess.Desired{}, seataccess.Desired{Enabled: true, Level: "operator", Scope: []string{"acme-web"}}) {
		t.Errorf("an unreadable Google Cloud offers %+v, want no levels, so a turn-on asks a "+
			"step-up", offers)
	}
	if cached(integration.KindGoogleCloud, "rev-failed") {
		t.Error("an offer that could not be read was cached")
	}
	q = accessCompany(t, integration.KindAtlassian, handedInJira)
	offers = e.seatOffers(t.Context(), q.Kind, q.Company, q.Roster, "rev-external")
	if len(offers) != 2 || offers[0].Managed != seataccess.ManagedExternal ||
		!cached(integration.KindAtlassian, "rev-external") {
		t.Errorf("an external Atlassian offers %+v (cached %v), want it external and kept",
			offers, cached(integration.KindAtlassian, "rev-external"))
	}
}

// A VENDOR'S ANSWER KEEPS THE CATALOG'S FACTS and marks a scoped lane's scope
// read, so an empty list means none, not unread. Mutation: take the vendor's
// answer whole, and a scoped lane reads as unscoped and unread.
func TestALiveOfferKeepsTheCatalogsFactsAndMarksItsScopeRead(t *testing.T) {
	t.Parallel()
	base := seataccess.Options{Lane: seataccess.LaneSSH, Rotatable: true, Scoped: true, ScopeRequired: true}
	live := liveOffer(base, seataccess.Options{Lane: seataccess.LaneSSH, Live: true,
		Scope: []string{"web-1"}, ScopeNames: map[string]string{"web-1": "Web 1"}})
	if !live.Rotatable || !live.Scoped || !live.ScopeRequired || !live.ScopeLive || !live.Live ||
		len(live.Scope) != 1 || live.ScopeNames["web-1"] != "Web 1" {
		t.Fatalf("live offer = %+v", live)
	}
	unscoped := liveOffer(seataccess.Options{Lane: seataccess.LaneConfluence}, seataccess.Options{Lane: seataccess.LaneConfluence, Live: true})
	if unscoped.Scoped || unscoped.ScopeLive {
		t.Errorf("an unscoped lane = %+v, want neither scoped nor read", unscoped)
	}
	// THE VENDOR'S PAGE IS THE VENDOR'S, beside what the catalog keeps.
	const page = "https://admin.example.com/apps"
	paged := liveOffer(seataccess.Options{Lane: seataccess.LaneConfluence, Rotatable: true},
		seataccess.Options{Lane: seataccess.LaneConfluence, ActionURL: page})
	if !paged.Rotatable || paged.ActionURL != page {
		t.Errorf("a live offer with a page = %+v, want it rotatable with its page", paged)
	}
}
