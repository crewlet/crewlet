package auth_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iam/session"
)

// A SESSION THAT MAY ONLY ENROL A SECOND FACTOR REACHES THE ROUTES THAT LET ITS
// PERSON IN OR OUT, AND NOTHING ELSE.
//
// A password-only sign-in where a second factor is required opens an
// enrolment-only session; the guard answers every guarded route but three
// `403 second_factor_enrolment_required`, the /auth surface (whose other routes
// mint recovery codes and end every session) and socket included. The
// unguarded sign-out is reached too. The person stays RESOLVED where admitted.
// The CONTROL is the same session unmarked. Mutation: drop the guard's check
// and every refused row reaches its handler; widen the three to the /auth
// prefix and the recovery and sign-out-everywhere rows do; guard the sign-out
// and its row is refused.
func TestASessionThatMayOnlyEnrolReachesOnlyTheRoutesThatLetItIn(t *testing.T) {
	t.Parallel()
	routes := []struct {
		method, path string
		admitted     bool
	}{
		{http.MethodGet, auth.PathAuthSession, true},
		{http.MethodPost, auth.PathAuthTOTP, true},
		{http.MethodPost, auth.PathAuthStepUp, true},
		{http.MethodPost, auth.PathAuthLogout, true},
		{http.MethodPost, "/auth/totp/recovery", false},
		{http.MethodPost, "/auth/logout/all", false},
		{http.MethodPost, "/auth/logout/018f3a9c-0000-7000-8000-0000000000bb", false},
		{http.MethodPost, "/auth/token", false},
		{http.MethodGet, "/auth/totp", false},
		{http.MethodGet, "/iam/people", false},
		{http.MethodPost, "/worklet/items", false},
		{http.MethodGet, "/agents", false},
		{http.MethodGet, auth.SocketPath, false},
	}
	for _, restricted := range []bool{true, false} {
		s := newSignedIn(t)
		s.dir.identity.Session.EnrolmentOnly = restricted
		g := s.guard()
		for _, route := range routes {
			got := s.call(g, route.method, route.path, s.withCookie)
			refused := restricted && !route.admitted
			switch {
			case refused && (got.status != http.StatusForbidden ||
				got.body["error"] != string(httpjson.CodeSecondFactorEnrolmentRequired)):
				t.Errorf("an enrolment-only session reached %s %s: %d %v",
					route.method, route.path, got.status, got.body)
			case !refused && (got.status != http.StatusOK || got.how != iam.Resolved):
				t.Errorf("restricted=%v: %s %s answered %d (%v), want it served "+
					"to the resolved person", restricted, route.method,
					route.path, got.status, got.body)
			case !refused && got.principal.Login != "sarah.chen":
				t.Errorf("%s %s was served to %q, want the person the session "+
					"names", route.method, route.path, got.principal.Login)
			}
		}
	}
}

// AN ENROLMENT-ONLY SESSION WHOSE SEAT IS ALSO GONE IS REFUSED AS THE FIRST.
//
// Two refusals meet on one person and they leave different routes: a lost
// seat leaves the whole /auth surface, an enrolment-only session four routes of
// it. The narrower is the one that holds, so a person who must enrol first is
// never handed recovery codes because their seat happened to move — and the
// enrolment itself is still reachable. Mutation: let the seat refusal win and
// the recovery row is served.
func TestAnEnrolmentOnlySessionWithoutItsSeatIsRefusedAsTheNarrowerOfTheTwo(t *testing.T) {
	t.Parallel()
	s := newSignedIn(t)
	s.dir.identity.Session.EnrolmentOnly = true
	s.chart.seats = map[string]session.Seat{}
	g := s.guard()
	for _, route := range []struct {
		method, path string
		status       int
	}{
		{http.MethodGet, "/iam/people", http.StatusForbidden},
		{http.MethodPost, "/auth/totp/recovery", http.StatusForbidden},
		{http.MethodPost, auth.PathAuthTOTP, http.StatusOK},
	} {
		got := s.call(g, route.method, route.path, s.withCookie)
		if got.status != route.status {
			t.Errorf("%s %s answered %d (%v), want %d", route.method, route.path,
				got.status, got.body, route.status)
			continue
		}
		if route.status == http.StatusForbidden &&
			got.body["error"] != string(httpjson.CodeSecondFactorEnrolmentRequired) {
			t.Errorf("%s %s was refused as %v, want the enrolment refusal",
				route.method, route.path, got.body["error"])
		}
	}
}

// A PAGE THE GUARD SPARES IS TOLD WHAT THE GUARD HAD AGAINST ITS CALLER, whom it is
// handed as resolved: a trip's landing would otherwise act for somebody who has left
// their seat, or who proved a password and no more. Mutation: drop the refusal in the
// guard, as every other unguarded route wants it, and all of these pass for a whole one.
func TestAPageThatIsSparedTheGuardHearsWhatItRefuses(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		change func(s *signedIn)
		code   httpjson.Code
	}{
		"a whole session":               {func(*signedIn) {}, ""},
		"a session that may only enrol": {func(s *signedIn) { s.dir.identity.Session.EnrolmentOnly = true }, httpjson.CodeSecondFactorEnrolmentRequired},
		"a seat that is gone":           {func(s *signedIn) { s.chart.seats = map[string]session.Seat{} }, httpjson.CodeSeatUnavailable},
	} {
		s := newSignedIn(t)
		c.change(s)
		var refused *auth.Refusal
		var who iam.Principal
		var how iam.Resolution
		page := s.guard().Middleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			refused = auth.RefusalOf(r)
			who, how = iam.From(r.Context())
		}))
		req := httptest.NewRequest(http.MethodGet, auth.TripLanding("desk"), nil)
		s.withCookie(req)
		rec := httptest.NewRecorder()
		page.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || how != iam.Resolved || who.Login != "sarah.chen" {
			t.Errorf("%s: the page is answered %d for %q (%v)", name, rec.Code, who.Login, how)
		}
		if (refused == nil) != (c.code == "") || refused != nil && (refused.Code != c.code || refused.Detail == "") {
			t.Errorf("%s: the page hears %+v, want %q", name, refused, c.code)
		}
	}
}

// AN ENROLMENT-ONLY SESSION IS RESTRICTED ON A NODE THAT HAS NOT APPLIED IT.
//
// A node below the bearer's start position has no session row: it serves reads
// on the signature and epoch alone ([session.RowBehind]) beside the zero row.
// Every sign-in answers before any node applies its session, so a restriction
// read off the row alone let a password read everything its grants reach
// during the apply latency, on every node. The signed bearer carries the
// restriction, and the guard reads it there too.
//
// The CONTROL is a whole bearer on the same lagging node, which is served, so
// the refusals are the bearer's mark and not the lag's. Mutation: read the
// mark off the row alone and every refused row reaches its handler.
func TestAnEnrolmentOnlySessionIsRestrictedOnANodeThatHasNotAppliedIt(t *testing.T) {
	t.Parallel()
	for _, restricted := range []bool{true, false} {
		s := newSignedIn(t)
		cookie, err := s.signer.Mint(session.Mint{
			Lineage: s.lineage, Person: sessionPerson, Epoch: 3, Generation: 1,
			StartPosition: sessionStart, SignedInAt: fleettime.StoredStarted(s.at), AbsoluteExpiresAt: fleettime.StoredDeadline(s.at.Add(8 * time.Hour)),
			EnrolmentOnly: restricted,
		})
		if err != nil {
			t.Fatalf("mint: %v", err)
		}
		// THE NODE HAS NOT APPLIED THE SESSION'S START: no row, its
		// position below the bearer's.
		s.dir.identity.Session = session.LineageRow{}
		s.dir.identity.Applied = sessionStart - 1
		present := func(r *http.Request) {
			r.AddCookie(&http.Cookie{Name: session.CookieBaseName, Value: cookie})
		}
		g := s.guard()
		for _, route := range []struct {
			method, path string
			admitted     bool
		}{
			{http.MethodGet, "/iam/people", false},
			{http.MethodGet, "/agents", false},
			{http.MethodGet, "/config", false},
			// THE SOCKET'S HANDSHAKE IS A GET, which a lagging node
			// serves — and its snapshot goes out the moment it upgrades.
			{http.MethodGet, auth.SocketPath, false},
			{http.MethodGet, auth.PathAuthSession, true},
		} {
			got := s.call(g, route.method, route.path, present)
			refused := restricted && !route.admitted
			switch {
			case refused && (got.status != http.StatusForbidden ||
				got.body["error"] != string(httpjson.CodeSecondFactorEnrolmentRequired)):
				t.Errorf("an enrolment-only session reached %s %s on a node "+
					"that has not applied it: %d %v", route.method, route.path,
					got.status, got.body)
			case !refused && (got.status != http.StatusOK || got.how != iam.Resolved):
				t.Errorf("restricted=%v: %s %s answered %d (%v), want it served",
					restricted, route.method, route.path, got.status, got.body)
			}
		}
	}
}
