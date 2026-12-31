package setupapi_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/api/setupapi"
	"github.com/crewlet/crewlet/internal/api/trips"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/module/connection"
	"github.com/crewlet/crewlet/internal/seataccess"
)

// visitsCompany is [robotsCompany] with robots that a person makes and approves.
var visitsCompany = strings.Replace(robotsCompany, robotsDigest, visitsDigest, 1)

// signedIn is somebody at the dashboard who may do everything and has just proved who they are.
func signedIn() iam.Principal {
	return iam.Principal{ID: uuid.New(), Login: "ada.admin", Kind: iam.KindPerson, Stage: iam.StageActive,
		Grants: iam.AllGrants, ReauthAt: fleettime.New(nil, nil).LapseIn(time.Hour), Via: iam.SessionName(uuid.NewString())}
}

// waitsForVisit has s hold a company whose SRE lead waits for somebody to make its robot.
func waitsForVisit(t *testing.T, s *surface) *surface {
	t.Helper()
	s.access.options = robotsOptions
	s.access.waitingOn = map[string]seataccess.StepVerb{"sre-lead": seataccess.VerbCreate}
	s.access.trip = map[string]seataccess.Trip{"sre-lead": {Name: "create", Label: "Create the robot at Acme"}}
	s.access.way = trips.Way{URL: "https://console.robots.example.com/new"}
	s.seedDocument(t, visitsCompany)
	return s
}

const leadsTrip = "/setup/integrations/robots/access/seats/sre-lead/robots/trip"

// setsOut is the state who leaves with, having pressed the button on the SRE lead's row.
func (s *surface) setsOut(t *testing.T, who iam.Principal) string {
	t.Helper()
	res := s.doAs(t, who, http.MethodPost, leadsTrip, `{"trip": "create"}`, nil)
	var link seataccess.TripLink
	if err := json.Unmarshal(res.Body.Bytes(), &link); err != nil {
		t.Fatal(err)
	}
	state, ok := strings.CutPrefix(link.URL, fixtureExternalBase+"/trips/robots/go?state=")
	if res.Code != http.StatusOK || !ok || res.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("the button answers %d %v %s", res.Code, res.Header(), res.Body)
	}
	return state
}

// goes and lands are the trip's two pages, as who opens them in their browser.
func (s *surface) goes(t *testing.T, who iam.Principal, state string) *httptest.ResponseRecorder {
	return s.doAs(t, who, http.MethodGet, "/trips/robots/go?state="+state, "", nil)
}

func (s *surface) lands(t *testing.T, who iam.Principal, state string) *httptest.ResponseRecorder {
	return s.doAs(t, who, http.MethodGet, "/trips/robots?code=made&state="+state, "", nil)
}

// A PERSON MAKES AN AGENT'S ACCOUNT THEMSELVES, FROM ITS ROW AND BACK TO IT. The program says where
// the button leads and is handed what they come back with, as theirs. The account is then looked at
// again whatever came of it, by a sync that hears that somebody is back and whether they brought
// what the agent signs in with: nobody can come back a second time.
func TestAPersonMakesAnAgentsAccountThemselves(t *testing.T) {
	t.Parallel()
	s, who := waitsForVisit(t, newSurface(t)), signedIn()
	state := s.setsOut(t, who)
	if res := s.goes(t, who, state); res.Code != http.StatusSeeOther || res.Header().Get("Location") != s.access.way.URL ||
		!slices.Equal(s.access.setOuts, []string{"sre-lead@robots create " + state}) {
		t.Fatalf("setting out answers %d %v, and the program is asked %q", res.Code, res.Header(), s.access.setOuts)
	}
	s.access.landed = connection.Landed{Then: "approve", Brought: true}
	if res := s.lands(t, who, state); res.Code != http.StatusSeeOther ||
		!strings.HasPrefix(res.Header().Get("Location"), fixtureExternalBase+"/trips/robots/go?state=") ||
		!slices.Equal(s.access.cameBack, []string{"sre-lead@robots create made by ada.admin in " + who.Via}) {
		t.Fatalf("landing answers %d %v, and the program is asked %q", res.Code, res.Header(), s.access.cameBack)
	}
	synced := func(brought bool) {
		t.Helper()
		got := s.access.lastSync(t)
		if got.Then == nil {
			t.Error("the sync ends in no check")
		}
		got.Then = nil
		want := setupapi.AccessSync{Kind: robotsKind, Handles: []string{"sre-lead"}, By: iam.ActorFor(who), AfterSave: true,
			Asks: []setupapi.SeatAsk{{Handle: "sre-lead", Lane: robots, Ask: seataccess.Ask{Back: true, Brought: brought}}}}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("the sync after it is %+v\nwant %+v", got, want)
		}
	}
	synced(true)
	s.access.landed, s.access.tripErr = connection.Landed{}, errors.New("the vault is away")
	if res := s.lands(t, who, s.setsOut(t, who)); res.Code != http.StatusInternalServerError || !strings.Contains(res.Body.String(), "The vault is away") {
		t.Errorf("a landing that fails answers %d %s", res.Code, res.Body)
	}
	synced(false)
}

// THE BUTTON IS FOR ONE TRIP, WHILE THE AGENT WAITS FOR IT, and for a person at their own browser
// who may write a credential. Any other press is refused by name and hands nothing out.
func TestATripBeginsWhereAnAgentWaitsForIt(t *testing.T) {
	t.Parallel()
	nothing := func(*surface, *iam.Principal) {}
	for name, c := range map[string]struct {
		change     func(s *surface, who *iam.Principal)
		path, body string
		status     int
		code       httpjson.Code
	}{
		"a token": {func(_ *surface, who *iam.Principal) { who.Via = iam.MachineTokenName(uuid.NewString()) },
			leadsTrip, `{"trip": "create"}`, http.StatusForbidden, httpjson.CodeForbidden},
		"somebody who may not write a credential": {func(_ *surface, who *iam.Principal) { who.Grants = nil },
			leadsTrip, `{"trip": "create"}`, http.StatusForbidden, httpjson.CodeUnauthorized},
		"a proof that is old": {func(_ *surface, who *iam.Principal) { who.ReauthAt = fleettime.Lapse{} },
			leadsTrip, `{"trip": "create"}`, http.StatusForbidden, httpjson.CodeStepUpRequired},
		"another trip":        {nothing, leadsTrip, `{"trip": "approve"}`, http.StatusConflict, httpjson.CodeInvalidInput},
		"no trip":             {nothing, leadsTrip, `{}`, http.StatusConflict, httpjson.CodeInvalidInput},
		"more than a trip":    {nothing, leadsTrip, `{"trip": "create", "to": "https://example.com"}`, http.StatusBadRequest, httpjson.CodeInvalidBody},
		"nothing":             {nothing, leadsTrip, ``, http.StatusBadRequest, httpjson.CodeInvalidBody},
		"an agent nobody has": {nothing, strings.Replace(leadsTrip, "sre-lead", "nobody", 1), `{"trip": "create"}`, http.StatusNotFound, httpjson.CodeNoSuchSeat},
		"an agent that has left": {func(s *surface, _ *iam.Principal) { s.access.ghost, s.access.departed = "dev", true },
			strings.Replace(leadsTrip, "sre-lead", "dev", 1), `{"trip": "create"}`, http.StatusNotFound, httpjson.CodeNoSuchSeat},
		"an agent that waits for nobody": {func(s *surface, _ *iam.Principal) { s.access.waitingOn = nil },
			leadsTrip, `{"trip": "create"}`, http.StatusConflict, httpjson.CodeInvalidInput},
		"an agent that waits for something else": {func(s *surface, _ *iam.Principal) { s.access.trip = nil },
			leadsTrip, `{"trip": "create"}`, http.StatusConflict, httpjson.CodeInvalidInput},
		"an agent that is off": {func(s *surface, _ *iam.Principal) {
			s.access.waitingOn["cto"], s.access.trip["cto"] = seataccess.VerbCreate, s.access.trip["sre-lead"]
		}, strings.Replace(leadsTrip, "sre-lead", "cto", 1), `{"trip": "create"}`, http.StatusConflict, httpjson.CodeInvalidInput},
		"a registry that is away": {func(s *surface, _ *iam.Principal) { s.claims.down.Store(true) },
			leadsTrip, `{"trip": "create"}`, http.StatusServiceUnavailable, httpjson.CodeUnavailable},
	} {
		s, who := waitsForVisit(t, newSurface(t)), signedIn()
		c.change(s, &who)
		res := s.doAs(t, who, http.MethodPost, c.path, c.body, nil)
		if got := decode(t, res)["error"]; res.Code != c.status || got != string(c.code) || strings.Contains(res.Body.String(), "/trips/") {
			t.Errorf("%s: %d %s, want %d %s", name, res.Code, res.Body, c.status, c.code)
		}
		if (res.Header().Get("Retry-After") != "") != (c.status == http.StatusServiceUnavailable) {
			t.Errorf("%s: Retry-After is %q", name, res.Header().Get("Retry-After"))
		}
	}
	// NOWHERE TO COME BACK TO, which is a setting of the deployment's that the refusal names.
	s := waitsForVisit(t, newSurfaceWithNoExternalURL(t))
	res := s.doAs(t, signedIn(), http.MethodPost, leadsTrip, `{"trip": "create"}`, nil)
	if got := decode(t, res); res.Code != http.StatusConflict || got["error"] != string(httpjson.CodeNoExternalURL) || got["config_path"] != "api.external_url" {
		t.Errorf("with no address of its own the button answers %d %s", res.Code, res.Body)
	}
}

// SOMEBODY ON A TRIP GOES ON ONLY WHILE THE COMPANY STILL HAS WHAT IT IS FOR, and is told what is
// gone. Nothing is used up by that: they can put it back and reload the page. What they bring is
// not taken where something but the agent would read it.
func TestATripIsOfTheCompanyAsItIsNow(t *testing.T) {
	t.Parallel()
	who := signedIn()
	s := waitsForVisit(t, newSurface(t))
	vendor, ok := seataccess.VendorOf(s.activeCompany(t), robotsKind)
	if !ok {
		t.Fatal("the robots have no agents")
	}
	token := seataccess.SinkNames(vendor.Catalog(), "sre-lead")[vendor.Catalog().Credentials[0]]
	unconnected := strings.NewReplacer(`"integrations": {"robots": {"settings": {"key": "${MODULE_ROBOTS__KEY}"}}},`, "",
		`,
     "integrations": {"robots": {"enabled": true, "level": "build"}}`, "",
		`,
     "integrations": {"robots": {"enabled": false}}`, "").Replace(visitsCompany)
	for name, c := range map[string]struct{ company, says string }{
		"no connection": {unconnected, "The company is not connected to it any more."},
		"no module":     {strings.Replace(unconnected, `"robots": {"source"`, `"others": {"source"`, 1), "The company is not connected to it any more."},
		"no such trip":  {robotsCompany, "Acme Robots sends nobody there any more."},
		"no agent":      {strings.Replace(visitsCompany, `"handle": "sre-lead"`, `"handle": "lead"`, 1), "The company has no agent sre-lead any more."},
		"a name that something else reads": {strings.Replace(visitsCompany, "MODULE_ROBOTS__KEY", token, 1),
			token + " is named elsewhere in the company document"},
	} {
		state := s.setsOut(t, who)
		s.seedDocument(t, c.company)
		for _, res := range []*httptest.ResponseRecorder{s.goes(t, who, state), s.lands(t, who, state)} {
			if res.Code != http.StatusConflict || !strings.Contains(res.Body.String(), c.says) {
				t.Errorf("%s: %d, want 409 and %q\n%s", name, res.Code, c.says, res.Body)
			}
		}
		if len(s.access.setOuts)+len(s.access.cameBack) != 0 {
			t.Errorf("%s: the program is asked %q %q", name, s.access.setOuts, s.access.cameBack)
		}
		s.seedDocument(t, visitsCompany)
		if res := s.lands(t, who, state); res.Code != http.StatusSeeOther {
			t.Errorf("%s: put back, they land on %d", name, res.Code)
		}
		s.access.cameBack = nil
	}
	state := s.setsOut(t, who)
	s.gate.down.Store(true)
	if res := s.lands(t, who, state); res.Code != http.StatusServiceUnavailable || len(s.access.cameBack) != 0 {
		t.Errorf("with the company unread they land on %d, and the program is asked %q", res.Code, s.access.cameBack)
	}
	s.gate.down.Store(false)
	if res := s.lands(t, who, state); res.Code != http.StatusSeeOther {
		t.Errorf("with the company back they land on %d", res.Code)
	}
}

// A TRIP IS OF THE SESSION IT WAS BEGUN IN: signed out of it they begin again, though they are
// signed in as somebody who may. Mutation: take every session for one that stands.
func TestATripIsOfTheSessionItWasBegunIn(t *testing.T) {
	t.Parallel()
	s, who := waitsForVisit(t, newSurface(t)), signedIn()
	state := s.setsOut(t, who)
	s.signedOut, who.Via = who.Via, iam.SessionName(uuid.NewString())
	for _, res := range []*httptest.ResponseRecorder{s.goes(t, who, state), s.lands(t, who, state)} {
		if res.Code != http.StatusBadRequest || len(s.access.setOuts)+len(s.access.cameBack) != 0 {
			t.Errorf("signed out meanwhile they get %d, and the program is asked %q %q; want 400 and nothing asked", res.Code,
				s.access.setOuts, s.access.cameBack)
		}
	}
}

// NOBODY SETS OUT FOR AN AGENT THAT WAS TURNED OFF MEANWHILE, but whoever is there already is let
// back: what they made is the agent's, and the sync after them takes it away.
func TestAnAgentTurnedOffMeanwhileStillGetsWhatWasMade(t *testing.T) {
	t.Parallel()
	s, who := waitsForVisit(t, newSurface(t)), signedIn()
	state := s.setsOut(t, who)
	s.seedDocument(t, strings.Replace(visitsCompany, `{"enabled": true, "level": "build"}`, `{"enabled": false}`, 1))
	if res := s.goes(t, who, state); res.Code != http.StatusConflict || !strings.Contains(res.Body.String(), "is not on there any more") || len(s.access.setOuts) != 0 {
		t.Errorf("setting out for it answers %d %s", res.Code, res.Body)
	}
	if res := s.lands(t, who, state); res.Code != http.StatusSeeOther || len(s.access.cameBack) != 1 {
		t.Errorf("coming back for it answers %d, and the program is asked %q", res.Code, s.access.cameBack)
	}
	if sync := s.access.lastSync(t); !slices.Equal(sync.Handles, []string{"sre-lead"}) || !sync.Asks[0].Ask.Back {
		t.Errorf("the sync after it is %+v", sync)
	}
}
