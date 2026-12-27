package setupapi_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/seataccess"
)

// ONE AGENT'S LANE IS READ IN WORDS, by the engine's view of the same answer
// the tab reads: the grant by the vendor's level name and the status word. An
// agent the integration does not list is refused naming the ones it does, and
// a lane the kind does not grant is refused by name. Mutation: answer the raw
// lane, or answer a seat the answer does not list, and this fails.
func TestOneAgentsLaneIsReadInWords(t *testing.T) {
	t.Parallel()
	s := newAccessSurface(t)
	res := s.do(t, http.MethodGet, "/setup/integrations/robots/access/seats/sre-lead/robots", "", nil)
	if res.Code != http.StatusOK {
		t.Fatalf("GET = %d: %s", res.Code, res.Body)
	}
	var view seataccess.LaneView
	if err := json.Unmarshal(res.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if view.Handle != "sre-lead" || view.Name != "SRE Lead" || view.Integration != "Acme Robots" ||
		view.Grant != "Build" || view.Status != seataccess.StatusInSync ||
		view.StatusLabel != "In sync" || view.Holds != "No account yet" {
		t.Fatalf("view = %+v", view)
	}

	for path, want := range map[string]httpjson.Code{
		"/setup/integrations/robots/access/seats/nobody/robots": httpjson.CodeNoSuchSeat,
		"/setup/integrations/robots/access/seats/owner/robots":  httpjson.CodeNoSuchSeat,
		"/setup/integrations/robots/access/seats/sre-lead/jira": httpjson.CodeNoSeatAccess,
	} {
		res := s.do(t, http.MethodGet, path, "", nil)
		if res.Code != http.StatusNotFound || decode(t, res)["error"] != string(want) {
			t.Errorf("GET %s = %d %s, want 404 %s", path, res.Code, res.Body, want)
		}
		if want == httpjson.CodeNoSuchSeat && !strings.Contains(res.Body.String(), "sre-lead") {
			t.Errorf("GET %s names none of the agents listed: %s", path, res.Body)
		}
	}
}

// EVERY ACCESS SEAT ROUTE READS ITS PATH ONE WAY: each wildcard trimmed, so a
// seat and lane the read finds are found by the seat's actions too. Mutation:
// read the lane or the kind untrimmed, or the action's handle, and this fails.
func TestEveryAccessSeatRouteReadsItsPathTrimmed(t *testing.T) {
	t.Parallel()
	s := newAccessSurface(t)
	for _, path := range []string{
		"/setup/integrations/robots/access/seats/sre-lead/robots%20",
		"/setup/integrations/%20robots/access/seats/sre-lead/robots",
		"/setup/integrations/robots/access/seats/sre-lead%0A/%09robots",
	} {
		res := s.do(t, http.MethodGet, path, "", nil)
		if res.Code != http.StatusOK {
			t.Errorf("GET %s = %d %s, want the SRE Lead's lane", path, res.Code, res.Body)
		}
	}
	res := s.do(t, http.MethodPost, "/setup/integrations/robots%20/access/seats/%20sre-lead/robots%20/retry%20",
		`{}`, nil)
	if res.Code != http.StatusOK {
		t.Errorf("retry = %d %s, want the seat the read finds", res.Code, res.Body)
	}
}

// ONE AGENT'S LANE CARRIES ITS OWN OPEN REQUESTS AND A LOOKUP, and an over-long
// lookup is refused. Mutation: drop the requests or the lookup and this fails.
func TestOneAgentsLaneCarriesItsRequestsAndALookup(t *testing.T) {
	t.Parallel()
	s := newScalewaySurface(t)
	s.access.requests = map[string]seataccess.GrantRequest{
		"abcde12345": {ID: "abcde12345", Kind: integration.KindScaleway, Lane: seataccess.LaneScaleway,
			Handle: "sre", Permission: "SecretManagerFullAccess", Scope: []string{"22222222-2222-4222-8222-222222222222"}, Hours: 4,
			Reason: "add the secret", Item: "ENG-58", Ask: "owner"},
		"fghij67890": {ID: "fghij67890", Kind: integration.KindScaleway, Lane: seataccess.LaneScaleway,
			Handle: "cto", Permission: "SecretManagerReadOnly", Hours: 4, Reason: "read", Item: "ENG-59", Ask: "owner"},
	}
	res := s.do(t, http.MethodGet, "/setup/integrations/scaleway/access/seats/sre/scaleway?permission=dns", "", nil)
	if res.Code != http.StatusOK {
		t.Fatalf("GET = %d: %s", res.Code, res.Body)
	}
	var view seataccess.LaneView
	if err := json.Unmarshal(res.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(view.Requests, "request abcde12345 asks for SecretManagerFullAccess on 22222222-2222-4222-8222-222222222222") ||
		!strings.Contains(view.Requests, "grant-rabcde12345-t") || strings.Contains(view.Requests, "fghij67890") {
		t.Errorf("requests = %q, want the SRE's own request and its options", view.Requests)
	}
	if !strings.Contains(view.Permissions, "SecretManagerFullAccess (Projects, changes things, in no level)") {
		t.Errorf("permissions = %q, want the requested permission worded", view.Permissions)
	}
	if len(view.Lookup) != 1 || view.Lookup[0].Name != "DomainsDNSFullAccess" ||
		view.Lookup[0].Grantable != "The provisioner token does not hold DomainsDNSFullAccess" ||
		view.Lookup[0].Missing != "DomainsDNSFullAccess" {
		t.Errorf("lookup = %+v, want DomainsDNSFullAccess and what the connection lacks", view.Lookup)
	}

	long := strings.Repeat("x", seataccess.MaxLookupChars+1)
	res = s.do(t, http.MethodGet, "/setup/integrations/scaleway/access/seats/sre/scaleway?permission="+long, "", nil)
	if res.Code != http.StatusBadRequest || decode(t, res)["error"] != string(httpjson.CodeInvalidQuery) {
		t.Errorf("a lookup past %d characters = %d %s, want 400 invalid_query", seataccess.MaxLookupChars,
			res.Code, res.Body)
	}
}
