package setupapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/auth/authtest"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/api/setupapi"
	"github.com/crewlet/crewlet/internal/api/trips"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/module/connection"
	"github.com/crewlet/crewlet/internal/seataccess"
	"github.com/crewlet/crewlet/internal/setup"
	"github.com/crewlet/crewlet/internal/words"
)

// fakeAccess is the engine's per-seat access as a case scripts it: an answer
// built from the company the route read (each agent seat's lane as the document
// holds it), the plan a case names, and every sync asked for.
type fakeAccess struct {
	mu sync.Mutex
	// options are what each lane offers.
	options []seataccess.Options
	// shown is [setupapi.AccessQuery.Shown] of each answer asked for, in order.
	shown []bool
	// lastNamed is what the ledger has of a connection's names.
	lastNamed seataccess.Options
	// observed is what the vendor shows, by handle and lane.
	observed map[string]map[seataccess.Lane]seataccess.Observed
	// stepUp is what every plan answers.
	stepUp bool
	// waitingOn is the step a seat's lanes wait on a person for, by handle.
	waitingOn map[string]seataccess.StepVerb
	// trip is the one that a seat of waitingOn waits for, by handle. way, landed and
	// tripErr are what its program answers, and setOuts and cameBack what it is asked,
	// by whom.
	trip              map[string]seataccess.Trip
	way               trips.Way
	landed            connection.Landed
	tripErr           error
	setOuts, cameBack []string
	// syncErr is what Sync answers.
	syncErr error
	// ghost is a seat the answer lists that the document does not hold, as
	// one removed between the tab's read and its save, or with departed one
	// that left with an account the ledger still has.
	ghost    string
	departed bool
	// unreadAfterSync fails every answer once a sync was asked, as a store
	// that stops answering after a save landed; answerErr fails every one.
	unreadAfterSync bool
	answerErr       error
	// asked, where a case sets it, is run by a read before it answers.
	asked func()
	syncs []setupapi.AccessSync
	plans []seataccess.Draft
	// requests are the agents' stored grant requests, by id, and grants
	// every grant change a save recorded.
	requests map[string]seataccess.GrantRequest
	grants   []seataccess.GrantChange
}

func (f *fakeAccess) LastNamed(context.Context, *config.Company, integration.Kind) (seataccess.Options, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.asked != nil {
		f.asked()
	}
	return f.lastNamed, f.answerErr
}

func (f *fakeAccess) GrantRequest(_ context.Context, id string) (seataccess.GrantRequest, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r, ok := f.requests[id]; ok {
		return r, nil
	}
	return seataccess.GrantRequest{}, seataccess.ErrNoRequest
}

func (f *fakeAccess) GrantRequests(_ context.Context, kind integration.Kind) (
	[]seataccess.GrantRequest, error) {

	f.mu.Lock()
	defer f.mu.Unlock()
	var out []seataccess.GrantRequest
	for _, r := range f.requests {
		if r.Kind == kind {
			out = append(out, r)
		}
	}
	return out, nil
}

func (f *fakeAccess) RecordGrants(_ context.Context, _ integration.Kind, _ iam.Actor,
	changes []seataccess.GrantChange) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.grants = append(f.grants, changes...)
}

func (f *fakeAccess) Answer(_ context.Context, q setupapi.AccessQuery) (seataccess.Answer, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.shown = append(f.shown, q.Shown)
	if f.asked != nil {
		f.asked()
	}
	if f.unreadAfterSync && len(f.syncs) > 0 {
		return seataccess.Answer{}, errors.New("the ledger did not answer")
	}
	if f.answerErr != nil {
		return seataccess.Answer{}, f.answerErr
	}
	answer := seataccess.Answer{Kind: q.Kind, Name: seataccess.KindNameIn(q.Company, q.Kind), Revision: q.Revision, Options: f.options}
	if f.ghost != "" {
		answer.Seats = append(answer.Seats, seataccess.SeatAnswer{Handle: f.ghost,
			Name: f.ghost, Departed: f.departed, Lanes: map[seataccess.Lane]seataccess.LaneAnswer{}})
	}
	for r := range q.Company.EachRole() {
		if r.Seat().IsHuman() {
			continue
		}
		seat := seataccess.SeatAnswer{Handle: r.Seat().Handle(), Name: r.Name,
			Lanes: map[seataccess.Lane]seataccess.LaneAnswer{}}
		for _, lane := range seataccess.LanesOf(q.Kind) {
			la := seataccess.LaneAnswer{Desired: desiredOf(r, lane),
				Observed: f.observed[seat.Handle][lane], Plan: []seataccess.Step{}}
			if verb, ok := f.waitingOn[seat.Handle]; ok {
				la.Sync = &seataccess.SyncResult{Outcome: seataccess.OutcomeWaiting,
					Error: &seataccess.Failure{Step: verb, Said: "Delete it at the vendor.", Actor: seataccess.ByYou}}
				if trip, ok := f.trip[seat.Handle]; ok {
					la.Sync.Error.Trip = &trip
				}
			}
			seat.Lanes[lane] = la
		}
		answer.Seats = append(answer.Seats, seat)
	}
	return answer, nil
}

func (f *fakeAccess) Plan(_ context.Context, q setupapi.AccessQuery,
	d seataccess.Draft) (seataccess.PlanAnswer, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.plans = append(f.plans, d)
	plan := seataccess.PlanAnswer{Kind: q.Kind, Revision: q.Revision, StepUp: f.stepUp}
	offers := map[seataccess.Lane]seataccess.Options{}
	for _, o := range f.options {
		offers[o.Lane] = o
	}
	held := map[string]*config.Role{}
	for r := range q.Company.EachRole() {
		held[r.Seat().Handle()] = r
	}
	for handle, lanes := range d.Seats {
		for lane, after := range lanes {
			// THE ENGINE'S OWN RULE, from the vendor's own facts: what the
			// route asks a raise for is what the plan says is one.
			raise := f.stepUp || seataccess.NeedsStepUp(offers[lane],
				desiredOf(held[handle], lane), after)
			plan.StepUp = plan.StepUp || raise
			plan.Plans = append(plan.Plans, seataccess.SeatPlan{Handle: handle, Lane: lane,
				StepUp: raise, Steps: []seataccess.Step{{Op: seataccess.OpLevel,
					Verb: seataccess.VerbRerole, Text: "Move it at the vendor",
					By: seataccess.ByCrewlet}}})
		}
	}
	return plan, nil
}

func (f *fakeAccess) Sync(_ context.Context, req setupapi.AccessSync) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.syncs = append(f.syncs, req)
	return f.syncErr
}

func (f *fakeAccess) SetOut(_ context.Context, q setupapi.AccessQuery, t trips.Trip, state string) (trips.Way, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.setOuts = append(f.setOuts, fmt.Sprintf("%s@%s %s %s", t.Agent, q.Kind, t.Name, state))
	return f.way, f.tripErr
}

func (f *fakeAccess) CameBack(_ context.Context, q setupapi.AccessQuery, t trips.Trip, query url.Values, by iam.Actor,
	session string) (connection.Landed, error) {

	f.mu.Lock()
	defer f.mu.Unlock()
	f.cameBack = append(f.cameBack, fmt.Sprintf("%s@%s %s %s by %s in %s", t.Agent, q.Kind, t.Name, query.Get("code"), by.Name, session))
	return f.landed, f.tripErr
}

func (f *fakeAccess) lastSync(t *testing.T) setupapi.AccessSync {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.syncs) == 0 {
		t.Fatal("no sync was asked for")
	}
	return f.syncs[len(f.syncs)-1]
}

// agentsSyncs are the syncs of agents, without those of the company's own saves.
func (f *fakeAccess) agentsSyncs() []setupapi.AccessSync {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(f.syncs), func(s setupapi.AccessSync) bool { return s.Company })
}

// robots is a module that makes each agent an account at a level, so its Agents
// tab offers all a tab can.
const (
	robots     = seataccess.Lane("robots")
	robotsKind = integration.Kind("robots")
)

// robotsCompany is a company with the robots connected and two agents: the SRE
// lead on at Build and the CTO off, beside the person who owns it.
var robotsCompany = `{
  "name": "Acme",
  "providers": {"sandbox": {"fake": true}, "llm": {"zulu": {"model": "claude-sonnet-5"}}},
  "modules": {"robots": {"source": "ghcr.io/acme/crewlet-robots", "version": "1.0.0", "digest": "` + robotsDigest + `"}},
  "integrations": {"robots": {"settings": {"key": "${MODULE_ROBOTS__KEY}"}}},
  "roles": [
    {"name": "SRE Lead", "handle": "sre-lead", "llm": "zulu",
     "integrations": {"robots": {"enabled": true, "level": "build"}}},
    {"name": "CTO", "handle": "cto", "llm": "zulu",
     "integrations": {"robots": {"enabled": false}}},
    {"name": "Owner", "handle": "owner", "kind": "human"}
  ]
}`

// robotsOptions are the levels it offers, as its definition lists them.
var robotsOptions = []seataccess.Options{{Lane: robots, Live: true,
	Levels: []seataccess.Level{
		{ID: "view", Name: "View"},
		{ID: "build", Name: "Build"},
		{ID: "admin", Name: "Admin", Administers: true},
	}}}

func newAccessSurface(t *testing.T) *surface {
	t.Helper()
	s := newSurface(t)
	s.access.options = robotsOptions
	s.seedDocument(t, robotsCompany)
	return s
}

// THE TAB READS THE ENGINE'S ANSWER AT THE FLEET'S REVISION, TAGGED WITH IT.
//
// The answer names the revision it was read at, in its body and as its entity
// tag, which is what a save sends back as If-Match. A kind that manages no
// account per agent is refused by name.
func TestTheAgentsTabReadsAtTheFleetsRevision(t *testing.T) {
	t.Parallel()
	s := newAccessSurface(t)
	res := s.do(t, http.MethodGet, "/setup/integrations/robots/access", "", nil)
	if res.Code != http.StatusOK {
		t.Fatalf("GET = %d: %s", res.Code, res.Body)
	}
	if !slices.Equal(s.access.shown, []bool{true}) {
		t.Errorf("the tab's read asked for answers shown %v, want one that waits for no app", s.access.shown)
	}
	var answer seataccess.Answer
	if err := json.Unmarshal(res.Body.Bytes(), &answer); err != nil {
		t.Fatal(err)
	}
	revision := s.active(t).ID
	if answer.Revision != revision || res.Header().Get("ETag") != `"`+revision+`"` {
		t.Errorf("revision %q, ETag %q; want the fleet's %q", answer.Revision,
			res.Header().Get("ETag"), revision)
	}
	if len(answer.Seats) != 2 {
		t.Errorf("seats = %+v, want the two agents and not the person", answer.Seats)
	}
	for path, want := range map[string]httpjson.Code{
		"/setup/integrations/nope/access": httpjson.CodeNoSeatAccess,
	} {
		res := s.do(t, http.MethodGet, path, "", nil)
		if res.Code != http.StatusNotFound || decode(t, res)["error"] != string(want) {
			t.Errorf("GET %s = %d %s, want 404 %s", path, res.Code, res.Body, want)
		}
	}
}

// A SAVE IS ONE REVISION OF THE SEATS IT CHANGES, THEN A SYNC.
//
// Turning the CTO on at the View level writes one revision held to the one
// the tab was read at, in the seat block's own keys, attributed to the caller
// with a history line naming what changed, and starts the sync on that
// revision. A save on a revision the fleet has left is refused and writes
// nothing.
func TestASaveIsOneRevisionThenASync(t *testing.T) {
	t.Parallel()
	s := newAccessSurface(t)
	base := s.active(t).ID
	body := `{"seats": {"cto": {"robots": {"enabled": true, "level": "view"}}}}`
	res := s.do(t, http.MethodPut, "/setup/integrations/robots/access", body,
		map[string]string{"If-Match": `"` + base + `"`})
	if res.Code != http.StatusOK {
		t.Fatalf("PUT = %d: %s", res.Code, res.Body)
	}
	after := s.active(t)
	if after.ID == base || after.ParentID != base {
		t.Fatalf("the save did not land one revision on %s: %+v", base, after)
	}
	if !strings.Contains(after.Summary, "turn on CTO on robots") {
		t.Errorf("history line %q does not say what changed", after.Summary)
	}
	company := s.activeCompany(t)
	for r := range company.EachRole() {
		if r.Seat().Handle() != "cto" {
			continue
		}
		got := desiredOf(r, robots)
		if !got.Enabled || got.Level != "view" {
			t.Errorf("the CTO's block = %+v, want on at view", got)
		}
	}
	// What the save is judged against waits for the app; the answer that only shows it doesn't.
	if !slices.Equal(s.access.shown, []bool{false, true}) {
		t.Errorf("a save asked for answers shown %v, want the one it judges by waited for", s.access.shown)
	}
	sync := s.access.lastSync(t)
	if sync.Kind != robotsKind || sync.Revision != after.ID || len(sync.Asks) != 0 {
		t.Errorf("sync = %+v, want the robots on the saved revision, asking nothing", sync)
	}

	// A HEADER IS A PRECONDITION: the revision its If-Match named is gone,
	// so the save is refused 412 and writes nothing.
	stale := s.do(t, http.MethodPut, "/setup/integrations/robots/access",
		`{"seats": {"cto": {"robots": {"enabled": true, "level": "build"}}}}`,
		map[string]string{"If-Match": `"` + base + `"`})
	if stale.Code != http.StatusPreconditionFailed ||
		decode(t, stale)["error"] != string(httpjson.CodeRevisionAdvanced) {
		t.Errorf("a save under a stale If-Match = %d %s, want 412", stale.Code, stale.Body)
	}
	// A BODY'S REVISION IS THE DOMAIN'S BASE: the same stale revision named
	// in the body is the domain's 409.
	body409 := s.do(t, http.MethodPut, "/setup/integrations/robots/access",
		`{"revision": "`+base+`", "seats": {"cto": {"robots": {"enabled": true, "level": "build"}}}}`, nil)
	if body409.Code != http.StatusConflict ||
		decode(t, body409)["error"] != string(httpjson.CodeRevisionAdvanced) {
		t.Errorf("a save naming a stale revision in its body = %d %s, want 409",
			body409.Code, body409.Body)
	}
	if s.active(t).ID != after.ID {
		t.Error("a stale save wrote a revision")
	}
}

// EVERY ACCESS WRITE ENDS IN THE CHECK.
//
// A save, an action at the vendor (here a retry) and a keep each start a sync,
// and each sync carries the check route's own pass as its follow-up: read-only,
// with no sink, and recorded through the loop's fold, so the integration's
// status row holds what the pass found. That row is the integration's issues,
// notes and card; a sync records none of it, and before this a person pressed
// Check now to see what their own save had done.
//
// Mutation: drop `Then` from any of the three writes, or record nothing in
// [setupapi.Service] recheck, and a case here fails.
func TestEveryAccessWriteEndsInTheCheck(t *testing.T) {
	t.Parallel()
	s := newAccessSurface(t)
	s.access.observed = map[string]map[seataccess.Lane]seataccess.Observed{
		"sre-lead": {robots: {Exists: true, Enabled: true, Level: "view"}},
	}
	note := integration.Finding{Kind: integration.FindingRegistrationOrphaned,
		Subject: "robot accounts", Title: "Robots with no seat",
		Detail: "Crewlet made 1 robot matching no seat"}
	pass := &recordingPass{kind: robotsKind, findings: []integration.Finding{note}}
	status, runner := s.withPass(t, pass)
	var recorded atomic.Int64
	status.onSave = func(integration.State) { recorded.Add(1) }

	followed := func(what string, cause setup.Cause) {
		t.Helper()
		pass.mu.Lock()
		before := len(pass.calls)
		pass.mu.Unlock()
		saves := recorded.Load()
		sync := s.access.lastSync(t)
		if sync.Then == nil {
			t.Fatalf("%s started a sync with no follow-up", what)
		}
		// THE ENGINE RUNS IT once the sync has finished.
		sync.Then(t.Context())
		pass.mu.Lock()
		calls := slices.Clone(pass.calls)
		pass.mu.Unlock()
		if len(calls) != before+1 {
			t.Fatalf("%s: the follow-up ran %d passes, want the check's one", what, len(calls)-before)
		}
		if in := calls[len(calls)-1]; in.Sink != nil || in.WebhookBase != fixtureWebhookBase {
			t.Errorf("%s: the follow-up ran %+v, want the check's read-only pass with the address", what, in)
		}
		row, ok := status.get(robotsKind)
		if recorded.Load() != saves+1 || !ok || len(row.Findings) != 1 || !row.Findings[0].Same(note) {
			t.Errorf("%s: the status row holds %+v after %d writes, want what the check found, "+
				"written once", what, row.Findings, recorded.Load()-saves)
		}
		if run := runner.Recent(robotsKind)[0]; run.Cause != cause || run.By == "" || run.By != sync.By.Name {
			t.Errorf("%s: its pass was started by %q for %q, want %q for %q", what, run.By, run.Cause, sync.By.Name, cause)
		}
	}

	base := s.active(t).ID
	res := s.do(t, http.MethodPut, "/setup/integrations/robots/access",
		`{"seats": {"cto": {"robots": {"enabled": true, "level": "view"}}}}`,
		map[string]string{"If-Match": `"` + base + `"`})
	if res.Code != http.StatusOK {
		t.Fatalf("PUT = %d: %s", res.Code, res.Body)
	}
	followed("a save", setup.CauseSave)

	res = s.do(t, http.MethodPost, "/setup/integrations/robots/access/seats/sre-lead/robots/retry", `{}`, nil)
	if res.Code != http.StatusOK {
		t.Fatalf("retry = %d: %s", res.Code, res.Body)
	}
	followed("a retry", setup.CauseAccess)

	res = s.do(t, http.MethodPost, "/setup/integrations/robots/access/seats/sre-lead/robots/keep", `{}`,
		map[string]string{"If-Match": `"` + s.active(t).ID + `"`})
	if res.Code != http.StatusOK {
		t.Fatalf("keep = %d: %s", res.Code, res.Body)
	}
	if sync := s.access.lastSync(t); !sync.AfterSave || !slices.Equal(sync.Handles, []string{"sre-lead"}) {
		t.Errorf("the keep's sync = %+v, want the kept seat's, after its revision applies", sync)
	}
	followed("a keep", setup.CauseSave)
}

// A DRAFT NAMES ONLY WHAT THE TAB OFFERS.
//
// A seat that is a person or not there, a lane the integration does not grant,
// a role the vendor does not list, and a field the surface does not take (the
// incident's shape: a body naming a variable) are each refused, and nothing is
// written.
func TestADraftNamesOnlyWhatTheTabOffers(t *testing.T) {
	t.Parallel()
	s := newAccessSurface(t)
	base := s.active(t).ID
	for body, want := range map[string]httpjson.Code{
		`{"seats": {"owner": {"robots": {"enabled": true}}}}`:                         httpjson.CodeNoSuchSeat,
		`{"seats": {"nobody": {"robots": {"enabled": true}}}}`:                        httpjson.CodeNoSuchSeat,
		`{"seats": {"cto": {"nope": {"enabled": true}}}}`:                             httpjson.CodeNoSeatAccess,
		`{"seats": {"cto": {"robots": {"enabled": true, "level": "root"}}}}`:          httpjson.CodeAccessNotOffered,
		`{"seats": {"cto": {"robots": {"enabled": true, "variable": "ROBOTS_KEY"}}}}`: httpjson.CodeInvalidBody,
		`{"seats": {"cto": {"robots": {"enabled": true}}}, "sink": "${ROBOTS_KEY}"}`:  httpjson.CodeInvalidBody,
		`{"seats": {"sre-lead": {"robots": {"enabled": true, "level": "build"}}}}`:    httpjson.CodeInvalidBody,
	} {
		res := s.do(t, http.MethodPut, "/setup/integrations/robots/access", body, nil)
		if res.Code < 400 || decode(t, res)["error"] != string(want) {
			t.Errorf("PUT %s = %d %s, want %s", body, res.Code, res.Body, want)
		}
	}
	if now := s.active(t).ID; now != base {
		t.Errorf("a refused draft moved the fleet to %s", now)
	}
}

// WHO AN AGENT WORKS AS IS SAVED WITH THE REST, by an administrator, and written only where
// somebody said it. A lane that offers no choice refuses one.
func TestWhoAnAgentWorksAsIsSavedWithTheRest(t *testing.T) {
	t.Parallel()
	s := newAccessSurface(t)
	put := func(who iam.Principal, body string) *httptest.ResponseRecorder {
		t.Helper()
		return s.doAs(t, who, http.MethodPut, "/setup/integrations/robots/access", body, nil)
	}
	fresh := fleettime.New(nil, nil).LapseIn(time.Hour)
	jane := iam.Principal{ID: uuid.New(), Login: "jane.doe", Kind: iam.KindPerson, Stage: iam.StageActive,
		Grants: iam.AllGrants, ReauthAt: fresh, Via: iam.AssistName(uuid.Must(uuid.NewV7())), AssistScope: iam.AssistScopeExec}
	token := iam.Principal{ID: uuid.New(), Login: iam.TokenLogin("ci"), Kind: iam.KindPerson, Stage: iam.StageActive,
		Grants: iam.AllGrants, ReauthAt: fresh, Via: iam.MachineTokenPrefix + "ci"}
	as := func(identity string) string {
		return `{"seats": {"sre-lead": {"robots": {"enabled": true, "level": "view", "identity": "` + identity + `"}}}}`
	}
	if res := put(jane, as("company")); res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), "is not chosen here") {
		t.Errorf("a save of one where none is chosen = %d %s", res.Code, res.Body)
	}
	s.seedDocument(t, strings.Replace(robotsCompany, robotsDigest, sharedDigest, 1))
	s.access.options = slices.Clone(robotsOptions)
	s.access.options[0].Identity, s.access.options[0].OwnUnavailable = seataccess.IdentityOwn, "Acme has no seat left"
	for identity, said := range map[string]string{"mine": "Identity is own or company", "own": "Acme has no seat left"} {
		if res := put(jane, as(identity)); res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), said) {
			t.Errorf("a save of %q = %d %s, want %q", identity, res.Code, res.Body, said)
		}
	}
	if res := put(token, as("company")); res.Code != http.StatusForbidden {
		t.Errorf("a token that moves an agent to the company's = %d %s, want 403", res.Code, res.Body)
	}
	written := func() string {
		t.Helper()
		for r := range s.activeCompany(t).EachRole() {
			if r.Seat().Handle() == "sre-lead" {
				return r.Integrations.Connections["robots"].Identity
			}
		}
		return "no such agent"
	}
	if res := put(jane, `{"seats": {"sre-lead": {"robots": {"enabled": true, "level": "view"}}}}`); res.Code != http.StatusOK || written() != "" {
		t.Errorf("a save that names none = %d %s, and writes %q", res.Code, res.Body, written())
	}
	if res := put(jane, as("company")); res.Code != http.StatusOK || written() != "company" {
		t.Errorf("a save of the company's = %d %s, and writes %q", res.Code, res.Body, written())
	}
	if said := s.active(t).Summary; !strings.Contains(said, "work on robots as the company") {
		t.Errorf("history says %q", said)
	}
	if res := put(jane, `{"seats": {"sre-lead": {"robots": {"enabled": true, "level": "build"}}}}`); res.Code != http.StatusOK || written() != "company" {
		t.Errorf("another save that names none = %d %s, and leaves %q", res.Code, res.Body, written())
	}
}

// A REFUSED ACCESS NAMES ITS SEAT, LANE AND CONTROL, so the Agents tab draws it
// beside the control it is about.
func TestARefusedAccessNamesItsSeatLaneAndControl(t *testing.T) {
	t.Parallel()
	s := newAccessSurface(t)
	res := s.do(t, http.MethodPost, "/setup/integrations/robots/access/plan",
		`{"seats": {"cto": {"robots": {"enabled": true, "level": "root"}}}}`, nil)
	body := decode(t, res)
	if res.Code != http.StatusBadRequest || body["error"] != string(httpjson.CodeAccessNotOffered) ||
		body["seat"] != "cto" || body["lane"] != "robots" || body["field"] != "level" {
		t.Fatalf("refusal = %d %v, want access_not_offered naming cto, robots and level", res.Code, body)
	}
}

// A RAISE TO AN ADMINISTRATION ROLE NEEDS A PERSON PRESENT (D10).
//
// The plan says the draft hands out an administration grant. A machine token
// holding every permission is refused it; the same save by a person with a
// fresh proof lands.
func TestARaiseToAnAdministrationRoleNeedsAPerson(t *testing.T) {
	t.Parallel()
	s := newAccessSurface(t)
	s.access.stepUp = true
	body := `{"seats": {"cto": {"robots": {"enabled": true, "level": "admin"}}}}`
	token := iam.Principal{ID: uuid.New(), Login: iam.TokenLogin("ci"), Kind: iam.KindMachine,
		Stage: iam.StageActive, Grants: iam.AllGrants, ReauthAt: fleettime.New(nil, nil).LapseIn(time.Hour),
		Via: iam.MachineTokenPrefix + "ci"}
	res := s.doAs(t, token, http.MethodPut, "/setup/integrations/robots/access", body, nil)
	if res.Code != http.StatusForbidden {
		t.Fatalf("a machine token raising an agent to Admin = %d %s, want 403",
			res.Code, res.Body)
	}
	person := iam.Principal{ID: uuid.New(), Login: "jane.doe", Kind: iam.KindPerson,
		Stage: iam.StageActive, Grants: iam.AllGrants, ReauthAt: fleettime.New(nil, nil).LapseIn(time.Hour)}
	res = s.doAs(t, person, http.MethodPut, "/setup/integrations/robots/access", body, nil)
	if res.Code != http.StatusOK {
		t.Errorf("a person with a fresh proof = %d %s, want 200", res.Code, res.Body)
	}
}

// THE SAVE'S CHECK ANSWERS THE PLAN AND WRITES NOTHING (ADR-0055).
func TestTheSavesCheckAnswersThePlan(t *testing.T) {
	t.Parallel()
	s := newAccessSurface(t)
	s.access.stepUp = true
	base := s.active(t).ID
	res := s.do(t, http.MethodPut, "/setup/integrations/robots/access?dry_run=true",
		`{"seats": {"cto": {"robots": {"enabled": true, "level": "admin"}}}}`, nil)
	if res.Code != http.StatusOK {
		t.Fatalf("check = %d: %s", res.Code, res.Body)
	}
	body := decode(t, res)
	if body["step_up"] != true || body["plans"] == nil || body["warnings"] == nil {
		t.Errorf("the check answered %v, want the plan, its step-up and the warnings", body)
	}
	if now := s.active(t).ID; now != base {
		t.Errorf("a check moved the fleet to %s", now)
	}
	if len(s.access.syncs) != 0 {
		t.Error("a check started a sync")
	}
}

// THE SEAT ACTIONS ARE ASKS, EXCEPT KEEP, WHICH IS A REVISION.
//
// Remove is refused while the seat is on (D1); rotate and remove reach the
// sync as the person's asks; an ask while a sync runs is refused by name; and
// keep writes the vendor's setting into the document (D2), so nothing is
// restored.
func TestTheSeatActions(t *testing.T) {
	t.Parallel()
	s := newAccessSurface(t)
	s.access.observed = map[string]map[seataccess.Lane]seataccess.Observed{
		"sre-lead": {robots: {Exists: true, Enabled: true, Level: "view"}},
		"cto":      {robots: {Exists: true, Enabled: false}},
	}
	act := func(handle, action string) map[string]any {
		res := s.do(t, http.MethodPost, "/setup/integrations/robots/access/seats/"+handle+
			"/robots/"+action, "", nil)
		body := decode(t, res)
		body["status"] = float64(res.Code)
		return body
	}
	if got := act("sre-lead", "remove"); got["error"] != string(httpjson.CodeSeatStillOn) {
		t.Errorf("remove while on = %v", got)
	}
	if got := act("sre-lead", "release"); got["status"] != float64(http.StatusNotFound) ||
		got["hint"] != "One of "+words.Or(seataccess.SeatActions())+"." {
		t.Errorf("an action nobody knows = %v", got)
	}
	if got := act("cto", "remove"); got["status"] != float64(http.StatusOK) {
		t.Fatalf("remove while off = %v", got)
	}
	if ask := s.access.lastSync(t).Asks; len(ask) != 1 || !ask[0].Ask.Remove ||
		ask[0].Handle != "cto" {
		t.Errorf("remove reached the sync as %+v", ask)
	}
	if got := act("sre-lead", "rotate"); got["status"] != float64(http.StatusOK) ||
		!s.access.lastSync(t).Asks[0].Ask.Rotate {
		t.Errorf("rotate = %v", got)
	}
	s.access.syncErr = setupapi.ErrAccessSyncInFlight
	if got := act("sre-lead", "rotate"); got["error"] != string(httpjson.CodePassInFlight) {
		t.Errorf("an ask during a sync = %v", got)
	}
	s.access.syncErr = nil
	base := s.active(t).ID
	if got := act("sre-lead", "keep"); got["status"] != float64(http.StatusOK) {
		t.Fatalf("keep = %v", got)
	}
	if s.active(t).ID == base {
		t.Fatal("keep wrote no revision")
	}
	for r := range s.activeCompany(t).EachRole() {
		if r.Seat().Handle() == "sre-lead" {
			if got := desiredOf(r, robots); got.Level != "view" {
				t.Errorf("keep left the SRE lead at %+v, want the vendor's view", got)
			}
		}
	}
	for _, path := range []string{"seats/cto/robots/explode", "seats/cto/nope/retry"} {
		res := s.do(t, http.MethodPost, "/setup/integrations/robots/access/"+path, "", nil)
		if res.Code != http.StatusNotFound {
			t.Errorf("POST %s = %d, want 404", path, res.Code)
		}
	}
}

// meanwhiles are what may have become of whoever sent a request once a vendor or another node
// has had its say, and what the request is answered with then.
var meanwhiles = map[string]struct {
	is      func(*authtest.Person)
	answers int
}{
	"signed out":      {(*authtest.Person).SignOut, http.StatusUnauthorized},
	"nobody can tell": {(*authtest.Person).LoseSight, http.StatusServiceUnavailable},
	"still signed in": {func(*authtest.Person) {}, http.StatusOK},
}

// AN AGENT'S ACCESS IS CHANGED ONLY FOR WHOEVER IS STILL SIGNED IN once the vendor has said what
// it offers. For anybody else what they save or keep is in no revision, and nothing is asked for
// the agent. The CONTROL is one who stays.
//
// Mutations: ask nothing before a save, before what is asked for an agent, or before a keep.
func TestAnAgentsAccessIsChangedOnlyForWhoeverIsStillSignedIn(t *testing.T) {
	t.Parallel()
	const at = "/setup/integrations/robots/access"
	for name, asks := range map[string]struct{ method, path, body string }{
		"a save":        {http.MethodPut, at, `{"seats": {"cto": {"robots": {"enabled": true, "level": "build"}}}}`},
		"a fresh token": {http.MethodPost, at + "/seats/sre-lead/robots/rotate", ""},
		"a keep":        {http.MethodPost, at + "/seats/sre-lead/robots/keep", ""},
	} {
		for state, now := range meanwhiles {
			s, person := newAccessSurface(t), authtest.SignIn(t)
			s.access.observed = map[string]map[seataccess.Lane]seataccess.Observed{
				"sre-lead": {robots: {Exists: true, Enabled: true, Level: "view"}},
			}
			s.access.asked = func() { now.is(person) }
			base, res := s.active(t).ID, httptest.NewRecorder()
			person.Through(s.mux).ServeHTTP(res, request(asks.method, asks.path, asks.body, nil))
			changed := s.active(t).ID != base || len(s.access.agentsSyncs()) > 0
			if res.Code != now.answers || changed != (now.answers == http.StatusOK) {
				t.Errorf("%s, %s by then: answered %d %s, want %d, and changed = %t", name, state, res.Code, res.Body, now.answers, changed)
			}
		}
	}
}

// activeCompany is the fleet's company, decoded.
func (s *surface) activeCompany(t *testing.T) *config.Company {
	t.Helper()
	company, _, err := s.config.ActiveCompany(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return company
}

// desiredOf is a seat's lane as the document holds it.
func desiredOf(r *config.Role, lane seataccess.Lane) seataccess.Desired {
	d, _ := seataccess.DesiredOf(nil, r, lane)
	return d
}

// A RAISE IS ASKED OF A PERSON, A LOWERING OF NOBODY (D10).
//
// The same administrator's machine token, admitted for the save's own verb,
// lowers the SRE lead from Build to View and is never asked
// for the raise's verb; raising the CTO to Admin it is refused, and
// the person's assistant carrying the one request they approved raises it.
// Mutation: ask the raise on every save, or drop the raise's person-present
// rule, and a case here fails.
func TestARaiseIsAskedOfAPersonAndALoweringOfNobody(t *testing.T) {
	t.Parallel()
	s := newAccessSurface(t)
	fresh := fleettime.New(nil, nil).LapseIn(time.Hour)
	token := iam.Principal{ID: uuid.New(), Login: iam.TokenLogin("ci"), Kind: iam.KindPerson,
		Stage: iam.StageActive, Grants: iam.AllGrants, ReauthAt: fresh,
		Via: iam.MachineTokenPrefix + "ci"}
	lower := `{"seats": {"sre-lead": {"robots": {"enabled": true, "level": "view"}}}}`
	if res := s.doAs(t, token, http.MethodPut, "/setup/integrations/robots/access", lower,
		nil); res.Code != http.StatusOK {
		t.Fatalf("a token lowering an agent = %d %s, want 200", res.Code, res.Body)
	}
	raise := `{"seats": {"cto": {"robots": {"enabled": true, "level": "admin"}}}}`
	res := s.doAs(t, token, http.MethodPut, "/setup/integrations/robots/access", raise, nil)
	if res.Code != http.StatusForbidden || decode(t, res)["reason"] == nil {
		t.Fatalf("a token raising an agent to Admin = %d %s, want a 403 naming the reason",
			res.Code, res.Body)
	}
	approved := iam.Principal{ID: uuid.New(), Login: "jane.doe", Kind: iam.KindPerson,
		Stage: iam.StageActive, Grants: iam.AllGrants, ReauthAt: fresh,
		Via: iam.AssistName(uuid.Must(uuid.NewV7())), AssistScope: iam.AssistScopeExec}
	if res := s.doAs(t, approved, http.MethodPut, "/setup/integrations/robots/access", raise,
		nil); res.Code != http.StatusOK {
		t.Errorf("an approved assistant request raising an agent = %d %s, want 200",
			res.Code, res.Body)
	}
}

// THE OPERATOR'S DOCUMENT IS READ-ONLY HERE.
//
// Where the operator writes the company document (Enforce mode), the tab says
// so, a save and a keep, which write a revision, are refused with where the
// change is made instead, and a rotation, which writes none, still runs.
func TestTheOperatorsDocumentIsReadOnlyHere(t *testing.T) {
	t.Parallel()
	s := newManagedSurface(t, "operator")
	s.access.options = robotsOptions
	s.access.observed = map[string]map[seataccess.Lane]seataccess.Observed{
		"sre-lead": {robots: {Exists: true, Enabled: true, Level: "view"}},
	}
	s.seedDocument(t, robotsCompany)
	res := s.do(t, http.MethodGet, "/setup/integrations/robots/access", "", nil)
	if res.Code != http.StatusOK || decode(t, res)["managed_by"] != seataccess.ManagedByOperator {
		t.Errorf("the tab = %d %s, want it marked as the operator's", res.Code, res.Body)
	}
	for _, write := range []struct{ method, path, body string }{
		{http.MethodPut, "/setup/integrations/robots/access",
			`{"seats": {"cto": {"robots": {"enabled": true, "level": "view"}}}}`},
		{http.MethodPost, "/setup/integrations/robots/access/seats/sre-lead/robots/keep", ""},
	} {
		res := s.do(t, write.method, write.path, write.body, nil)
		body := decode(t, res)
		if res.Code != http.StatusForbidden || body["error"] != string(httpjson.CodeConfigManaged) ||
			!strings.Contains(body["detail"].(string), "change the Seat object") {
			t.Errorf("%s %s on the operator's document = %d %v", write.method, write.path,
				res.Code, body)
		}
	}
	res = s.do(t, http.MethodPost, "/setup/integrations/robots/access/seats/sre-lead/robots/rotate",
		"", nil)
	if res.Code != http.StatusOK {
		t.Errorf("a rotation on the operator's document = %d %s, want it run", res.Code, res.Body)
	}
}
