package engine

import (
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/api/setupapi"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/seataccess"
)

// sshQuery is the access query of ssh over a company with one server and the CTO on
// none, with the integration on or off. Each has a revision of its own: the engine keeps
// what a connection offers by it, so two on one revision are answered from each other's.
func sshQuery(t *testing.T, on bool) setupapi.AccessQuery {
	t.Helper()
	cfg, err := config.ParseCompany([]byte(strings.NewReplacer("ON", strconv.FormatBool(on), "HOSTKEY", sshHostKey(t)).Replace(`
name: Acme
providers:
  sandbox: {fake: true}
  llm: {zulu: {model: claude-sonnet-5}}
integrations:
  ssh:
    enabled: ON
    provisioning: {certificate_authority: "${SSH_CERTIFICATE_AUTHORITY}"}
    hosts: [{id: web-1, address: web-1.example.com, host_keys: ["HOSTKEY"], users: {read: crewlet-read}}]
roles:
  - {name: CTO, handle: cto, llm: zulu}
`)))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	roster, err := cfg.Organization()
	if err != nil {
		t.Fatalf("organization: %v", err)
	}
	return setupapi.AccessQuery{Kind: integration.KindSSH, Company: cfg, Roster: roster, Revision: "ssh on: " + strconv.FormatBool(on)}
}

// A PLAN IS WHAT THE SYNC WOULD DO: an agent's access at a module is set up step by step,
// so turning it on is planned. Its access to servers is the document alone, so that
// promises no step.
//
// Mutation: draw no plan at a connection, or a step for SSH, and a case here fails.
func TestAPlanIsDrawnOnlyWhereTheSyncTakesSteps(t *testing.T) {
	t.Parallel()
	e := connectedEngine(t, atDesk("https://desk.example.com", "false"))
	company := e.Company()
	for lane, c := range map[seataccess.Lane]struct {
		query   setupapi.AccessQuery
		handle  string
		want    seataccess.Desired
		planned bool
	}{
		desk: {setupapi.AccessQuery{Kind: "desk", Company: company.Config, Roster: company.Org, Revision: "rev-1"},
			"ada", seataccess.Desired{Enabled: true}, true},
		seataccess.LaneSSH: {sshQuery(t, true), "cto", seataccess.Desired{Enabled: true, Scope: []string{"web-1"}}, false},
	} {
		api := e.SeatAccessAPI(nil)
		plan, err := api.Plan(t.Context(), c.query, seataccess.Draft{
			Seats: map[string]map[seataccess.Lane]seataccess.Desired{c.handle: {lane: c.want}}})
		if err != nil {
			t.Fatalf("%s: plan: %v", lane, err)
		}
		if len(plan.Plans) != 1 || (len(plan.Plans[0].Steps) > 0) != c.planned {
			t.Errorf("%s: turning %s on is planned as %+v, want steps %v", lane, c.handle, plan.Plans, c.planned)
		}
		answer, err := api.Answer(t.Context(), c.query)
		if err != nil {
			t.Fatalf("%s: answer: %v", lane, err)
		}
		for _, seat := range answer.Seats {
			la := seat.Lanes[lane]
			// THE STATUS IS THE ENGINE'S, read off the lane as answered.
			if want := seataccess.StatusOf(la, answer.Syncing, seat.Departed); la.Status != want {
				t.Errorf("%s: %s reads %q, want %q", lane, seat.Handle, la.Status, want)
			}
		}
	}
}

// AN OFFER THAT COULD NOT BE READ VOUCHES FOR NOTHING, AND IS NEVER KEPT.
//
// The certificate authority is blank, which a document's own check refuses, so the vendor
// cannot be opened: a turn-on asks a step-up and nothing is cached. One switched off needs
// no vendor, so its offer is whole and kept. Mutation: cache what failed, and the first
// case fails.
func TestAFailedOfferReadIsNeverKept(t *testing.T) {
	t.Parallel()
	e, _ := sealingEngine(t, "https://desk.example.com")
	cached := func(revision string) bool {
		e.offers.mu.Lock()
		defer e.offers.mu.Unlock()
		_, ok := e.offers.byKey[string(integration.KindSSH)+"\x00"+revision]
		return ok
	}
	q := sshQuery(t, true)
	q.Company.Integrations.SSH.Provisioning.CertificateAuthority = ""
	offers := e.seatOffers(t.Context(), q.Kind, q.Company, q.Roster, "rev-failed")
	if len(offers) != 1 || len(offers[0].Levels) != 0 || !seataccess.AsksStepUp(offers[0], seataccess.Desired{},
		seataccess.Desired{Enabled: true, Level: config.SSHLevelRead, Scope: []string{"web-1"}}) {
		t.Errorf("an unreadable vendor offers %+v, want no levels, so that a turn-on asks a step-up", offers)
	}
	if cached("rev-failed") {
		t.Error("an offer that could not be read was cached")
	}
	q = sshQuery(t, false)
	if offers = e.seatOffers(t.Context(), q.Kind, q.Company, q.Roster, "rev-off"); len(offers) != 1 || !cached("rev-off") {
		t.Errorf("one switched off offers %+v (cached %v), want it kept", offers, cached("rev-off"))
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
	unscoped := liveOffer(seataccess.Options{Lane: "desk"}, seataccess.Options{Lane: "desk", Live: true})
	if unscoped.Scoped || unscoped.ScopeLive {
		t.Errorf("an unscoped lane = %+v, want neither scoped nor read", unscoped)
	}
	// THE VENDOR'S PAGE IS THE VENDOR'S, beside what the catalog keeps.
	const page = "https://admin.example.com/apps"
	paged := liveOffer(seataccess.Options{Lane: "desk", Rotatable: true},
		seataccess.Options{Lane: "desk", ActionURL: page})
	if !paged.Rotatable || paged.ActionURL != page {
		t.Errorf("a live offer with a page = %+v, want it rotatable with its page", paged)
	}
}
