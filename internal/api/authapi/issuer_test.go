package authapi_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/api/authapi"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iam/credential"
	"github.com/crewlet/crewlet/internal/iam/session"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/oidc"
	"github.com/crewlet/crewlet/internal/oidc/oidctest"
	"github.com/crewlet/crewlet/internal/statelog"
)

// THE SIGN-IN THROUGH AN ISSUER (ADR-0185), driven end to end over HTTP: the
// surface behind a real request guard, the relying party against an issuer the
// test serves itself (internal/oidc/oidctest), and the estate in miniature.

// issuerClient is the company's client at the test issuer.
const issuerClient = "acme-crewlet"

// flightCookie is the cookie a sign-in through the issuer rides in.
const flightCookie = "__Host-crewlet_oidc_flight"

// dana is somebody who signs in at the issuer.
var dana = oidctest.Person{Key: "dana", Email: "dana@example.com"}

// SignInByIssuer answers the estate's person where a link names them, and where
// their counters stand, noting which rows it was asked to be no older than.
func (e *estate) SignInByIssuer(_ context.Context, blind string, from iamdomain.Through) (iamdomain.IssuerSignIn, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.issuerFrom = append(e.issuerFrom, from)
	if id := e.links[blind]; id != "" && id == e.person.ID {
		return iamdomain.IssuerSignIn{Person: e.person, Admin: slices.Contains(e.person.Grants, iam.GrantAdmin),
			Counters: iamdomain.Counters{Epoch: e.counters.Epoch, Generation: e.counters.Generation}}, nil
	}
	return iamdomain.IssuerSignIn{}, nil
}

// IssuerHolder answers who a link names, vouched unless the case says this node is
// behind.
func (e *estate) IssuerHolder(_ context.Context, blind string, end uint64) (string, bool, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.holderEnds = append(e.holderEnds, end)
	if e.linksUnseen {
		return "", !e.behind, nil
	}
	return e.links[blind], !e.behind, nil
}

// SetIssuerLink records a link, refusing a subject somebody else holds as the
// domain does.
func (e *estate) SetIssuerLink(_ context.Context, in iamdomain.IssuerLinkEdit) (
	statelog.Result, error) {

	e.mu.Lock()
	defer e.mu.Unlock()
	e.linkEdits = append(e.linkEdits, in)
	if holder := e.links[in.Issuer]; holder != "" && holder != in.PersonID {
		return statelog.Result{}, &iamdomain.ErrTaken{Field: iamdomain.UniqueIssuer,
			Value: in.Issuer, Person: holder}
	}
	if e.links == nil {
		e.links = map[string]string{}
	}
	e.links[in.Issuer] = in.PersonID
	return e.outcome("SetIssuerLink", in.OpID, 13), nil
}

// Redeem records a redemption, refusing a second under one operation as the
// domain refuses one the ledger answers with another attempt's person.
func (e *estate) Redeem(_ context.Context, in iamdomain.Redemption) (iamdomain.Redeemed, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	used := slices.ContainsFunc(e.redemptions,
		func(earlier iamdomain.Redemption) bool { return earlier.OpID == in.OpID })
	e.redemptions = append(e.redemptions, in)
	if err := e.refuse["Redeem"]; err != nil {
		return iamdomain.Redeemed{}, err
	}
	if used {
		return iamdomain.Redeemed{}, fmt.Errorf("invitation %s: %w", in.Invitation, iamdomain.ErrRefused)
	}
	return iamdomain.Redeemed{Result: e.outcome("Redeem", in.OpID, 12),
		At: iamdomain.Counters{Epoch: e.counters.Epoch, Generation: e.counters.Generation}}, nil
}

// invitedEstate is the estate holding one live invitation for dana's address.
type invitedEstate struct{ *estate }

func (invitedEstate) InvitationByID(context.Context, string) (iamdomain.InvitationRow, error) {
	return iamdomain.InvitationRow{
		ID: invitationID, Blind: "email:dana@example.com", InvitedBy: "founder",
		Seat: "eng-lead", ExpiresAt: fleettime.StoredDeadline(clock.Add(time.Hour)), Sealed: "sealed-address",
		Grants:   []iam.Grant{iam.GrantWorklet},
		Verifier: iamdomain.InvitationVerifier(invitationSecret), Vouched: true,
	}, nil
}

// issuerRig is a node with an issuer: the sign-in rig, the test issuer, the
// guarded handler, and one clock they all read.
type issuerRig struct {
	*signInRig
	issuer  *oidctest.Issuer
	handler http.Handler

	// filed is every sign-in's refresh token the surface kept.
	filed *filedChecks

	mu  sync.Mutex
	now time.Time
}

func newIssuerRig(t *testing.T, replace func(*authapi.Options)) *issuerRig {
	t.Helper()
	return newIssuerRigFor(t, nil, issuerClient, replace)
}

// newIssuerRigFor is a rig for client at issuer, a fresh issuer where nil.
func newIssuerRigFor(t *testing.T, issuer *oidctest.Issuer, client string,
	replace func(*authapi.Options)) *issuerRig {

	t.Helper()
	r := &issuerRig{now: clock, filed: &filedChecks{}}
	if issuer == nil {
		issuer = oidctest.New(t, oidctest.WithClock(r.clock))
	}
	r.issuer = issuer
	rp, err := oidc.New(oidc.Settings{
		Issuer: issuer.URL, ClientID: client,
		RedirectURL: "https://crewlet.example.com" + config.OIDCCallbackPath,
		Client:      issuer.Client(), Now: r.clock,
		// MEASURED, so a token out of its time is refused and not asked for again.
		Fleet: fleettime.New(r.clock, func() (time.Duration, time.Duration, bool) { return 0, 0, true }),
	})
	if err != nil {
		t.Fatalf("oidc.New: %v", err)
	}
	r.signInRig = newSignInRigWith(t, func(o *authapi.Options) {
		o.Bootstrap.API.Auth.OIDC = config.APIOIDC{Issuer: issuer.URL, ClientID: client}
		// THE CLAIMS' STORE ON THE RIG'S CLOCK, which a notice's claim lapses on.
		claims := memory.NewFleet()
		claims.Clock = r.clock
		o.Issuer, o.Now, o.Claims, o.Marks = rp, r.clock, claims, claims
		o.Checks = r.filed
		// THE FLEET'S TIME ON THE RIG'S CLOCK too, which a flight is aged on.
		o.Signer = signerOn(t, r.clock)
		o.Sessions = o.Directory.(*estate)
		if replace != nil {
			replace(o)
		}
	})
	r.handler = guarded(t, r.signInRig)
	return r
}

func (r *issuerRig) clock() time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.now
}

func (r *issuerRig) advance(d time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.now = r.now.Add(d)
}

// blindOf is the blind the estate holds a person's link at this rig's client by.
func (r *issuerRig) blindOf(t *testing.T, client string, p oidctest.Person) string {
	t.Helper()
	blind, err := fixtureBlinder(t).IssuerSubject(r.issuer.URL, r.issuer.Subject(client, p.Key))
	if err != nil {
		t.Fatalf("blind: %v", err)
	}
	return blind
}

// link links p to the estate's person, as a link record would have.
func (r *issuerRig) link(t *testing.T, p oidctest.Person) {
	t.Helper()
	r.estate.mu.Lock()
	defer r.estate.mu.Unlock()
	r.estate.person.IssuerLink = r.blindOf(t, issuerClient, p)
	r.estate.links = map[string]string{r.estate.person.IssuerLink: r.estate.person.ID}
}

// cookieOf is the value of the cookie named name a response set, or empty.
func cookieOf(rec *httptest.ResponseRecorder, name string) *http.Cookie {
	for _, c := range rec.Result().Cookies() {
		if c.Name == name {
			return c
		}
	}
	return nil
}

// post sends a POST through the guard presenting the session cookie, if any.
func (r *issuerRig) post(t *testing.T, path, body, cookie string) *httptest.ResponseRecorder {
	t.Helper()
	rec, _ := send(t, r.handler, http.MethodPost, path, body, cookie)
	return rec
}

// start begins a flight and answers where the issuer is and the flight cookie.
func (r *issuerRig) start(t *testing.T, path, body, cookie string) (string, string) {
	t.Helper()
	rec := r.post(t, path, body, cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("%s answered %d (%s)", path, rec.Code, rec.Body)
	}
	var started struct {
		AuthorizationURL string `json:"authorization_url"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &started); err != nil || started.AuthorizationURL == "" {
		t.Fatalf("%s answered no address: %s", path, rec.Body)
	}
	flight := cookieOf(rec, flightCookie)
	if flight == nil || flight.Value == "" {
		t.Fatalf("%s set no flight cookie", path)
	}
	if !flight.Secure || !flight.HttpOnly || flight.Path != "/" || flight.Domain != "" ||
		flight.SameSite != http.SameSiteLaxMode {
		t.Errorf("the flight cookie is %+v, want __Host- attributes and SameSite=Lax", flight)
	}
	asked, err := url.Parse(started.AuthorizationURL)
	if err != nil {
		t.Fatalf("the address does not parse: %v", err)
	}
	query := asked.Query()
	if query.Has("code_verifier") || query.Get("code_challenge_method") != oidc.MethodS256 ||
		query.Get("state") == "" || strings.Contains(flight.Value, query.Get("state")) {
		t.Errorf("the request carried %v beside a flight cookie that holds its state in "+
			"the clear, or the verifier, or no S256 challenge", query)
	}
	return started.AuthorizationURL, flight.Value
}

// returned is the browser coming back from the issuer to the callback.
func (r *issuerRig) returned(t *testing.T, query url.Values, flight, cookie string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, config.OIDCCallbackPath+"?"+query.Encode(), nil)
	req.RemoteAddr = "203.0.113.9:4711"
	if flight != "" {
		req.AddCookie(&http.Cookie{Name: flightCookie, Value: flight})
	}
	if cookie != "" {
		req.AddCookie(&http.Cookie{Name: session.HostCookieName, Value: cookie})
	}
	rec := httptest.NewRecorder()
	r.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("the callback answered %d (%s), want a redirect", rec.Code, rec.Body)
	}
	if rec.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Error("the callback's answer lets the browser send its address, code and all, as a Referer")
	}
	return rec
}

// signIn runs a whole sign-in for p and answers the callback's response.
func (r *issuerRig) signIn(t *testing.T, p oidctest.Person) *httptest.ResponseRecorder {
	t.Helper()
	where, flight := r.start(t, auth.PathAuthOIDCStart, "", "")
	back, err := r.issuer.Authorize(where, p)
	if err != nil {
		t.Fatalf("authorize: %v", err)
	}
	return r.returned(t, url.Values{"code": {back.Code}, "state": {back.State}}, flight, "")
}

// spent reports whether a callback's answer deleted the flight cookie.
func spent(rec *httptest.ResponseRecorder) bool {
	got := cookieOf(rec, flightCookie)
	return got != nil && got.MaxAge < 0
}

// landedOn is where a callback sent the browser, under the external address,
// and the outcome it named.
func landedOn(t *testing.T, rec *httptest.ResponseRecorder) (string, string) {
	t.Helper()
	const base = "https://crewlet.example.com"
	where, under := strings.CutPrefix(rec.Header().Get("Location"), base)
	if !under {
		t.Errorf("landed on %q, outside the external address %s", rec.Header().Get("Location"), base)
	}
	screen, query, _ := strings.Cut(where, "?")
	values, _ := url.ParseQuery(query)
	return screen, values.Get("issuer_error")
}

// bearerOf validates the session cookie a response set.
func bearerOf(t *testing.T, r *issuerRig, rec *httptest.ResponseRecorder) session.Bearer {
	t.Helper()
	c := cookieOf(rec, session.HostCookieName)
	if c == nil || c.Value == "" {
		t.Fatal("no session cookie was set")
	}
	if !c.Secure || !c.HttpOnly || c.Path != "/" || c.Domain != "" {
		t.Errorf("the session cookie is %+v, want __Host- and host-only", c)
	}
	v := fixtureSigner(t).Validate(t.Context(), r.estate, c.Value)
	if v.Row == session.RowMalformed {
		t.Fatalf("the session cookie does not verify: %s", v.Detail)
	}
	return v.Bearer
}

// A SIGN-IN THROUGH THE ISSUER OPENS THE SESSION A PASSWORD OPENS, for the
// person the subject is linked to: the same `__Host-` host-only cookie, the
// same start record, a fresh proof, announced as an issuer's sign-in, its
// bearer marked so a step-up asks the engine's own factor. The issuer's `amr`,
// `acr` and `auth_time` ride every token the test issuer mints and change
// nothing.
//
// Mutation: drop the issuer mark from the sign-in and the bearer reads as a
// password's; resolve the person by address and an unlinked subject signs in.
func TestASignInThroughTheIssuerOpensThePasswordsSession(t *testing.T) {
	t.Parallel()
	r := newIssuerRig(t, nil)
	r.link(t, dana)
	rec := r.signIn(t, dana)
	if screen, outcome := landedOn(t, rec); screen != "/dashboard#/" || outcome != "" {
		t.Fatalf("landed on %q (%q), want the dashboard", screen, outcome)
	}
	bearer := bearerOf(t, r, rec)
	if !bearer.Issuer || bearer.EnrolmentOnly || bearer.Person != r.estate.person.ID {
		t.Errorf("the bearer is %+v, want the person's whole session marked as the issuer's", bearer)
	}
	r.estate.mu.Lock()
	starts := slices.Clone(r.estate.starts)
	r.estate.mu.Unlock()
	if len(starts) != 1 || starts[0].Person != r.estate.person.ID || !starts[0].ProvedAt.IsZero() {
		t.Errorf("opened %+v, want one session for the person with no datable proof: "+
			"the issuer saying who is at the keyboard is no step-up", starts)
	}
	if !spent(rec) {
		t.Error("the return left its flight in place: a flight is spent once its state matches")
	}
	emitted, _ := r.audit.snapshot()
	if !slices.ContainsFunc(emitted, func(p events.Payload) bool {
		started, ok := p.(types.IAMSessionStarted)
		return ok && started.Method == types.SignInIssuer
	}) {
		t.Errorf("announced %v, want a session started through the issuer", emitted)
	}
	form, _ := r.issuer.LastTokenRequest()
	if form.Get("code_verifier") == "" || form.Get("client_id") != issuerClient {
		t.Errorf("the token request was %v, want the verifier and this client", form)
	}
}

// A SUBJECT NO PERSON HOLDS SIGNS NOBODY IN AND CREATES NOBODY: told it is not
// a member, with no session opened, nobody enrolled and no link made, and the
// attempt counted (ADR-0185). An issuer account is never joined to a person by
// its address, so the person whose address it carries stays out too.
//
// Mutation: fall back to the address, or enrol the subject, and a row here
// writes something.
func TestASubjectNoPersonHoldsSignsNobodyIn(t *testing.T) {
	t.Parallel()
	r := newIssuerRig(t, nil)
	rec := r.signIn(t, oidctest.Person{Key: "stranger", Email: "jane.doe@example.com"})
	if screen, outcome := landedOn(t, rec); screen != "/dashboard#/login" ||
		outcome != "issuer_not_member" {
		t.Fatalf("landed on %q (%q), want the sign-in naming a non-member", screen, outcome)
	}
	if c := cookieOf(rec, session.HostCookieName); c != nil && c.Value != "" {
		t.Error("a session cookie was set for a subject nobody holds")
	}
	r.estate.mu.Lock()
	defer r.estate.mu.Unlock()
	if len(r.estate.starts) != 0 || len(r.estate.redemptions) != 0 || len(r.estate.linkEdits) != 0 {
		t.Errorf("wrote sessions %v, redemptions %v, links %v; want nothing",
			r.estate.starts, r.estate.redemptions, r.estate.linkEdits)
	}
	_, failures := r.audit.snapshot()
	if len(failures) != 1 || failures[0].Method != types.FailIssuer {
		t.Errorf("counted %+v, want one failed sign-in through the issuer", failures)
	}
}

// A SUSPENDED PERSON'S LINK SIGNS NOBODY IN either: a stage that may not act is
// the sign-in's ordinary refusal.
func TestASuspendedPersonsLinkSignsNobodyIn(t *testing.T) {
	t.Parallel()
	r := newIssuerRig(t, nil)
	r.link(t, dana)
	r.estate.mu.Lock()
	r.estate.person.Stage = iam.StageSuspended
	r.estate.mu.Unlock()
	if _, outcome := landedOn(t, r.signIn(t, dana)); outcome != "sign_in_refused" {
		t.Errorf("landed naming %q, want sign_in_refused", outcome)
	}
}

// EVERY RETURN THAT IS NOT THE FLIGHT'S, AND EVERY ID TOKEN THE RELYING PARTY
// REFUSES, SIGNS NOBODY IN: no flight, a forged or expired one, another state,
// another issuer's answer, the issuer's own error, a replayed code, and the
// token refusals ADR-0185 lists (each proved in depth by internal/oidc). Each
// lands on the sign-in naming why, opens no session, and spends the flight.
//
// Mutation: skip the state comparison, or answer a refused token with a
// session, and its row signs the person in.
func TestEveryReturnThatIsNotTheFlightsSignsNobodyIn(t *testing.T) {
	t.Parallel()
	type returned struct {
		query  url.Values
		flight string
	}
	for _, tc := range []struct {
		name, outcome string
		reshape       func(*oidctest.Token)
		edit          func(t *testing.T, r *issuerRig, ret *returned)
	}{
		{name: "no flight cookie", outcome: "issuer_flight_lost",
			edit: func(_ *testing.T, _ *issuerRig, ret *returned) { ret.flight = "" }},
		{name: "a forged flight", outcome: "issuer_flight_lost",
			edit: func(_ *testing.T, _ *issuerRig, ret *returned) {
				ret.flight = ret.flight[:len(ret.flight)-4] + "AAAA"
			}},
		{name: "a flight past its ten minutes", outcome: "issuer_flight_lost",
			edit: func(_ *testing.T, r *issuerRig, _ *returned) { r.advance(11 * time.Minute) }},
		{name: "another state", outcome: "issuer_flight_lost",
			edit: func(_ *testing.T, _ *issuerRig, ret *returned) { ret.query.Set("state", "not-the-flights") }},
		{name: "no state", outcome: "issuer_flight_lost",
			edit: func(_ *testing.T, _ *issuerRig, ret *returned) { ret.query.Del("state") }},
		{name: "another issuer's answer", outcome: "issuer_refused",
			edit: func(_ *testing.T, _ *issuerRig, ret *returned) {
				ret.query.Set("iss", "https://other.example.com")
			}},
		{name: "the issuer's own error", outcome: "issuer_cancelled",
			edit: func(_ *testing.T, _ *issuerRig, ret *returned) {
				ret.query = url.Values{"error": {"access_denied"}, "state": ret.query["state"]}
			}},
		{name: "no code", outcome: "issuer_refused",
			edit: func(_ *testing.T, _ *issuerRig, ret *returned) { ret.query.Del("code") }},
		{name: "alg none", outcome: "issuer_refused",
			reshape: func(tok *oidctest.Token) { tok.Use(oidctest.KeyNone) }},
		{name: "an HMAC keyed with the issuer's public key", outcome: "issuer_refused",
			reshape: func(tok *oidctest.Token) { tok.Use(oidctest.KeyHMAC) }},
		{name: "another issuer", outcome: "issuer_refused",
			reshape: func(tok *oidctest.Token) { tok.Claims["iss"] = "https://other.example.com" }},
		{name: "another audience", outcome: "issuer_refused",
			reshape: func(tok *oidctest.Token) { tok.Claims["aud"] = "another-client" }},
		{name: "an azp that is not this client", outcome: "issuer_refused",
			reshape: func(tok *oidctest.Token) { tok.Claims["azp"] = "another-client" }},
		{name: "another nonce", outcome: "issuer_refused",
			reshape: func(tok *oidctest.Token) { tok.Claims["nonce"] = "not-the-flights" }},
		{name: "no nonce", outcome: "issuer_refused",
			reshape: func(tok *oidctest.Token) { delete(tok.Claims, "nonce") }},
		{name: "an expired token", outcome: "issuer_refused",
			reshape: func(tok *oidctest.Token) {
				tok.Claims["exp"] = clock.Add(-2 * oidc.Skew).Unix()
			}},
		{name: "an unverified address", outcome: "issuer_refused",
			reshape: func(tok *oidctest.Token) { tok.Claims["email_verified"] = false }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newIssuerRig(t, nil)
			r.link(t, dana)
			r.issuer.Reshape(tc.reshape)
			where, flight := r.start(t, auth.PathAuthOIDCStart, "", "")
			back, err := r.issuer.Authorize(where, dana)
			if err != nil {
				t.Fatalf("authorize: %v", err)
			}
			ret := &returned{query: url.Values{"code": {back.Code}, "state": {back.State}},
				flight: flight}
			if tc.edit != nil {
				tc.edit(t, r, ret)
			}
			rec := r.returned(t, ret.query, ret.flight, "")
			if screen, outcome := landedOn(t, rec); screen != "/dashboard#/login" ||
				outcome != tc.outcome {
				t.Errorf("landed on %q naming %q, want the sign-in naming %q",
					screen, outcome, tc.outcome)
			}
			// A RETURN THAT IS NOT THE FLIGHT'S LEAVES IT IN PLACE AND COUNTS
			// FOR NOTHING, so a stray or forged one cannot end a sign-in in
			// progress or slow anybody; any other spends it.
			if keep := tc.outcome == "issuer_flight_lost"; spent(rec) == keep {
				t.Errorf("spent the flight %v, want %v", spent(rec), !keep)
			}
			if _, failures := r.audit.snapshot(); tc.outcome == "issuer_flight_lost" && len(failures) != 0 {
				t.Errorf("counted %+v for a return that matched no flight", failures)
			}
			r.estate.mu.Lock()
			defer r.estate.mu.Unlock()
			if len(r.estate.starts) != 0 {
				t.Errorf("opened %d sessions", len(r.estate.starts))
			}
		})
	}
}

// A CODE IS REDEEMED ONCE: the same return replayed, flight and all, opens no
// second session, because the issuer spent the code.
func TestAReplayedReturnOpensNoSecondSession(t *testing.T) {
	t.Parallel()
	r := newIssuerRig(t, nil)
	r.link(t, dana)
	where, flight := r.start(t, auth.PathAuthOIDCStart, "", "")
	back, err := r.issuer.Authorize(where, dana)
	if err != nil {
		t.Fatalf("authorize: %v", err)
	}
	query := url.Values{"code": {back.Code}, "state": {back.State}}
	if _, outcome := landedOn(t, r.returned(t, query, flight, "")); outcome != "" {
		t.Fatalf("the first return named %q", outcome)
	}
	if _, outcome := landedOn(t, r.returned(t, query, flight, "")); outcome != "issuer_refused" {
		t.Errorf("the replay named %q, want issuer_refused", outcome)
	}
	r.estate.mu.Lock()
	defer r.estate.mu.Unlock()
	if len(r.estate.starts) != 1 {
		t.Errorf("opened %d sessions, want the one", len(r.estate.starts))
	}
}

// AN INVITATION REDEEMED THROUGH THE ISSUER LINKS ITS SUBJECT, ONCE, AND ONLY
// FOR ITS OWN ADDRESS: the person is created with the link and no password, on
// the invitation's seat and grants, and opens the session that may only enrol
// the engine's own factor. An issuer address that is not the invitation's
// creates nobody, so a forwarded link is no way in.
//
// Mutation: drop the address comparison and the forwarded row enrols; carry a
// password or open a whole session and the first row says so.
func TestAnInvitationRedeemedThroughTheIssuerLinksItsSubjectForItsOwnAddress(t *testing.T) {
	t.Parallel()
	const form = `{"invitation":{"id":"` + invitationID + `","secret":"` +
		invitationSecret + `","login":"dana.lee","name":"Dana Lee"}}`
	rig := func(t *testing.T) *issuerRig {
		return newIssuerRig(t, func(o *authapi.Options) {
			o.Directory = invitedEstate{o.Directory.(*estate)}
			o.Sealer = stubSealer{address: "Dana@Example.com"}
		})
	}
	t.Run("its own address", func(t *testing.T) {
		t.Parallel()
		r := rig(t)
		where, flight := r.start(t, auth.PathAuthOIDCStart, form, "")
		back, err := r.issuer.Authorize(where, dana)
		if err != nil {
			t.Fatalf("authorize: %v", err)
		}
		rec := r.returned(t, url.Values{"code": {back.Code}, "state": {back.State}}, flight, "")
		if screen, outcome := landedOn(t, rec); screen != "/dashboard#/" || outcome != "" {
			t.Fatalf("landed on %q (%q)", screen, outcome)
		}
		r.estate.mu.Lock()
		redemptions := slices.Clone(r.estate.redemptions)
		r.estate.mu.Unlock()
		if len(redemptions) != 1 {
			t.Fatalf("redeemed %d times", len(redemptions))
		}
		got := redemptions[0]
		if got.Issuer != r.blindOf(t, issuerClient, dana) || got.Password.Verifier != "" ||
			got.Login != "dana.lee" || got.Name != "Dana Lee" || got.Seat != "eng-lead" ||
			got.Invitation != invitationID || got.InvitationSecret != invitationSecret {
			t.Errorf("redeemed %+v, want the subject's link, no password, the form's "+
				"login and name, the invitation's seat", got)
		}
		bearer := bearerOf(t, r, rec)
		if !bearer.EnrolmentOnly || !bearer.Issuer {
			t.Errorf("the session is %+v, want one that may only enrol, marked as the issuer's", bearer)
		}
	})
	t.Run("another address", func(t *testing.T) {
		t.Parallel()
		r := rig(t)
		where, flight := r.start(t, auth.PathAuthOIDCStart, form, "")
		back, err := r.issuer.Authorize(where, oidctest.Person{Key: "eve", Email: "eve@example.com"})
		if err != nil {
			t.Fatalf("authorize: %v", err)
		}
		rec := r.returned(t, url.Values{"code": {back.Code}, "state": {back.State}}, flight, "")
		if _, outcome := landedOn(t, rec); outcome != "issuer_address_mismatch" {
			t.Errorf("named %q, want issuer_address_mismatch", outcome)
		}
		r.estate.mu.Lock()
		defer r.estate.mu.Unlock()
		if len(r.estate.redemptions) != 0 || len(r.estate.starts) != 0 {
			t.Error("a forwarded link enrolled somebody")
		}
	})
	for _, tc := range []struct{ name, invited, signedIn string }{
		{"the issuer's address with a tag the invitation lacks", "Dana@Example.com", "dana+crewlet@example.com"},
		{"the invitation's address with a tag the issuer's lacks", "dana+crewlet@example.com", "dana@example.com"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newIssuerRig(t, func(o *authapi.Options) {
				o.Directory = invitedEstate{o.Directory.(*estate)}
				o.Sealer = stubSealer{address: tc.invited}
			})
			where, flight := r.start(t, auth.PathAuthOIDCStart, form, "")
			back, err := r.issuer.Authorize(where, oidctest.Person{Key: "dana", Email: tc.signedIn})
			if err != nil {
				t.Fatalf("authorize: %v", err)
			}
			rec := r.returned(t, url.Values{"code": {back.Code}, "state": {back.State}}, flight, "")
			if _, outcome := landedOn(t, rec); outcome != "issuer_address_mismatch" {
				t.Errorf("named %q, want issuer_address_mismatch: an address is equal or it is not", outcome)
			}
		})
	}
	t.Run("a subject somebody holds", func(t *testing.T) {
		t.Parallel()
		r := rig(t)
		r.link(t, dana)
		where, flight := r.start(t, auth.PathAuthOIDCStart, form, "")
		back, err := r.issuer.Authorize(where, dana)
		if err != nil {
			t.Fatalf("authorize: %v", err)
		}
		rec := r.returned(t, url.Values{"code": {back.Code}, "state": {back.State}}, flight, "")
		if _, outcome := landedOn(t, rec); outcome != "issuer_taken" {
			t.Errorf("named %q, want issuer_taken", outcome)
		}
		r.estate.mu.Lock()
		defer r.estate.mu.Unlock()
		if len(r.estate.redemptions) != 0 {
			t.Error("a subject somebody holds enrolled a second person")
		}
	})
	t.Run("a link spent before the return", func(t *testing.T) {
		// THE GESTURE'S OWN REFUSAL reaches the screen by its code: the
		// redemption's record refused the link, answered as a password's
		// redemption answers it.
		t.Parallel()
		r := rig(t)
		r.estate.mu.Lock()
		r.estate.refuse = map[string]error{"Redeem": fmt.Errorf("%w: spent", iamdomain.ErrRefused)}
		r.estate.mu.Unlock()
		where, flight := r.start(t, auth.PathAuthOIDCStart, form, "")
		back, err := r.issuer.Authorize(where, dana)
		if err != nil {
			t.Fatalf("authorize: %v", err)
		}
		rec := r.returned(t, url.Values{"code": {back.Code}, "state": {back.State}}, flight, "")
		if _, outcome := landedOn(t, rec); outcome != "invite_spent" {
			t.Errorf("named %q, want invite_spent", outcome)
		}
	})
	t.Run("a link that does not open", func(t *testing.T) {
		t.Parallel()
		r := rig(t)
		rec := r.post(t, auth.PathAuthOIDCStart, strings.Replace(form, invitationSecret,
			strings.Repeat("A", 43), 1), "")
		if rec.Code != http.StatusGone || cookieOf(rec, flightCookie) != nil {
			t.Errorf("answered %d (%s), want the link's 410 and no flight", rec.Code, rec.Body)
		}
	})
}

// TWO COMPANIES UNDER ONE ISSUER SEE TWO SUBJECTS FOR ONE PERSON, AND NEITHER
// RESOLVES THE OTHER'S: a person linked in one company is nobody in the other,
// because the issuer gives each client its own subject and each link is the
// blind of the subject this company was given.
//
// Mutation: key a link on the address, or give both clients one subject, and
// the second company signs the person in.
func TestTwoCompaniesUnderOneIssuerNeverResolveEachOthersSubject(t *testing.T) {
	t.Parallel()
	first := newIssuerRig(t, nil)
	first.link(t, dana)
	second := newIssuerRigFor(t, first.issuer, "globex-crewlet", nil)
	second.estate.mu.Lock()
	second.estate.links = map[string]string{first.blindOf(t, issuerClient, dana): second.estate.person.ID}
	second.estate.mu.Unlock()

	if first.blindOf(t, issuerClient, dana) == first.blindOf(t, "globex-crewlet", dana) {
		t.Fatal("one person is one subject to both clients; the issuer is not pairwise")
	}
	if _, outcome := landedOn(t, first.signIn(t, dana)); outcome != "" {
		t.Errorf("the first company refused its own member: %q", outcome)
	}
	if _, outcome := landedOn(t, second.signIn(t, dana)); outcome != "issuer_not_member" {
		t.Errorf("the second company named %q for the first's subject, want issuer_not_member", outcome)
	}
}

// issuerSession opens a session for the rig's person as a sign-in through the
// issuer would have, restricted where asked, and answers its cookie.
func (r *issuerRig) issuerSession(t *testing.T, issuer, restricted bool, proved time.Time) string {
	t.Helper()
	return r.sessionDated(t, issuer, restricted, false, proved)
}

// sessionDated is [issuerRig.issuerSession], its sign-in one no measure dated where
// undated.
func (r *issuerRig) sessionDated(t *testing.T, issuer, restricted, undated bool, proved time.Time) string {
	t.Helper()
	lineage := uuid.Must(uuid.NewV7())
	var under string
	var check session.IssuerCheck
	if issuer {
		under = "issuer-session-" + lineage.String()
		check = session.IssuerCheck{ID: uuid.NewString(), Since: fleettime.New(func() time.Time { return clock }, nil).Proved()}
	}
	r.estate.mu.Lock()
	r.estate.starts = append(r.estate.starts, iamdomain.SessionStart{Lineage: lineage.String(),
		Person: r.estate.person.ID, ProvedAt: fleettime.New(func() time.Time { return proved }, nil).Proved(), EnrolmentOnly: restricted,
		IssuerSession: under, IssuerCheck: check})
	r.estate.mu.Unlock()
	cookie, err := fixtureSigner(t).Mint(session.Mint{
		Lineage: lineage, Person: r.estate.person.ID, StartPosition: 1,
		SignedInAt: fleettime.StoredStarted(clock), AbsoluteExpiresAt: fleettime.StoredDeadline(clock.Add(72 * time.Hour)),
		EnrolmentOnly: restricted, Undated: undated, Issuer: issuer,
	})
	if err != nil {
		t.Fatalf("mint: %v", err)
	}
	return cookie
}

// A PASSWORD CHANGED FROM AN ISSUER'S SESSION KEEPS ITS REPLACEMENT UNDER THE
// ISSUER'S SESSION, so a logout naming it still ends this browser's session; and
// under the replaced one's deadline, on this node before it is answered, though the
// change ended the replaced one itself.
//
// Mutations: open the replacement without the replaced one's issuer session; date it
// anew; open it without waiting.
func TestAPasswordChangedFromAnIssuersSessionKeepsWhatHangsOnIt(t *testing.T) {
	t.Parallel()
	r := newIssuerRig(t, nil)
	cookie := r.issuerSession(t, true, false, clock.Add(-2*time.Hour))
	rec := r.post(t, "/auth/password", codedChange(password, newPassword, appCode(t, clock)), cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("the change answered %d (%s)", rec.Code, rec.Body)
	}
	r.estate.mu.Lock()
	replaced, replacement := r.estate.starts[0], r.estate.starts[len(r.estate.starts)-1]
	r.estate.mu.Unlock()
	if replacement.IssuerCheck.ID == "" || replacement.IssuerCheck != replaced.IssuerCheck {
		t.Errorf("the issuer is asked about the replacement by %+v, want the replaced one's %+v",
			replacement.IssuerCheck, replaced.IssuerCheck)
	}
	if replacement.IssuerSession == "" || replacement.IssuerSession != replaced.IssuerSession {
		t.Errorf("the replacement is under the issuer's session %q, want the replaced one's %q",
			replacement.IssuerSession, replaced.IssuerSession)
	}
	if deadline := fleettime.StoredDeadline(clock.Add(72 * time.Hour)); !replacement.AbsoluteExpiresAt.Equal(deadline) ||
		replacement.NoWait {
		t.Errorf("the replacement ends at %v (without waiting: %t), want the replaced one's %v and a wait",
			replacement.AbsoluteExpiresAt.Shown(), replacement.NoWait, deadline.Shown())
	}
}

// A STEP-UP AFTER AN ISSUER'S SIGN-IN ASKS THE ENGINE'S OWN FACTOR ALONE: a
// code confirms it, without the password a person who joined through the
// issuer never had, and its replacement stays the issuer's; no code is the
// factor's prompt; a person holding no factor has nothing to confirm with.
//
// Mutation: ask the password of an issuer's session and the first row is
// refused; take the issuer's word (its `amr`) for the factor and the second is
// served.
func TestAStepUpAfterAnIssuersSignInAsksTheEnginesOwnFactor(t *testing.T) {
	t.Parallel()
	r := newIssuerRig(t, nil)
	cookie := r.issuerSession(t, true, false, clock.Add(-2*time.Hour))
	rec := r.post(t, "/auth/step-up", `{"code":"`+appCode(t, clock)+`"}`, cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("a code alone answered %d (%s)", rec.Code, rec.Body)
	}
	if !bearerOf(t, r, rec).Issuer {
		t.Error("the step-up's replacement lost the issuer's mark")
	}
	r.estate.mu.Lock()
	replaced, replacement := r.estate.starts[0], r.estate.starts[len(r.estate.starts)-1]
	r.estate.mu.Unlock()
	if replacement.IssuerCheck.ID == "" || replacement.IssuerCheck != replaced.IssuerCheck {
		t.Errorf("the issuer is asked about the replacement by %+v, want the replaced one's %+v",
			replacement.IssuerCheck, replaced.IssuerCheck)
	}
	if replacement.IssuerSession == "" || replacement.IssuerSession != replaced.IssuerSession {
		t.Errorf("the replacement is under the issuer's session %q, want the replaced one's %q: "+
			"a logout naming it would leave the replacement running",
			replacement.IssuerSession, replaced.IssuerSession)
	}
	again := r.issuerSession(t, true, false, clock.Add(-2*time.Hour))
	if rec := r.post(t, "/auth/step-up", `{"password":"`+password+`"}`, again); rec.Code != http.StatusUnauthorized ||
		!strings.Contains(rec.Body.String(), "second_factor_required") {
		t.Errorf("a password and no code answered %d (%s), want the factor's prompt", rec.Code, rec.Body)
	}
	passwordOnly(r.estate)
	other := r.issuerSession(t, true, false, clock.Add(-2*time.Hour))
	if rec := r.post(t, "/auth/step-up", `{"password":"`+password+`"}`, other); rec.Code != http.StatusForbidden {
		t.Errorf("a person with no factor answered %d (%s), want 403", rec.Code, rec.Body)
	}
}

// AN ISSUER'S SESSION CANNOT ENROL OR REPLACE A SECOND FACTOR, or a compromised
// issuer could mint the proof meant to stop it; nor can it link an account.
// The session a redemption through the issuer opens, which may only enrol, is
// the exception: the invitation proved it.
//
// Mutation: drop the refusal from mayChangeProof and the whole session's rows
// are served.
func TestAnIssuersSessionCannotEnrolOrReplaceASecondFactor(t *testing.T) {
	t.Parallel()
	r := newIssuerRig(t, nil)
	whole := r.issuerSession(t, true, false, clock)
	for _, path := range []string{"/auth/totp", "/auth/totp/recovery", authapi.PathAuthOIDCLink} {
		if rec := r.post(t, path, "", whole); rec.Code != http.StatusForbidden {
			t.Errorf("%s from an issuer's session answered %d (%s), want 403", path, rec.Code, rec.Body)
		}
	}
	passwordOnly(r.estate)
	restricted := r.issuerSession(t, true, true, clock)
	if rec := r.post(t, "/auth/totp", "", restricted); rec.Code != http.StatusOK {
		t.Errorf("the redemption's session asking for a seed answered %d (%s)", rec.Code, rec.Body)
	}
}

// A PERSON LINKS THEIR OWN ACCOUNT, AFTER A STEP-UP, THROUGH THE SESSION THEY
// ASKED FROM: the link names them and the subject the issuer returned; a return
// through another session links nobody; a subject somebody else holds is
// refused naming that; a proof older than the window is asked again first.
//
// Mutation: take the person from the flight without the session and the
// second row links; skip the step-up and the last row starts.
func TestAPersonLinksTheirOwnAccountThroughTheSessionThatAsked(t *testing.T) {
	t.Parallel()
	link := func(t *testing.T, r *issuerRig, cookie, returnWith string, p oidctest.Person) string {
		t.Helper()
		where, flight := r.start(t, authapi.PathAuthOIDCLink, "", cookie)
		back, err := r.issuer.Authorize(where, p)
		if err != nil {
			t.Fatalf("authorize: %v", err)
		}
		rec := r.returned(t, url.Values{"code": {back.Code}, "state": {back.State}}, flight, returnWith)
		screen, outcome := landedOn(t, rec)
		if !strings.HasPrefix(screen, "/dashboard#/account") {
			t.Errorf("landed on %q, want the account", screen)
		}
		return outcome
	}
	t.Run("through the session that asked", func(t *testing.T) {
		t.Parallel()
		r := newIssuerRig(t, nil)
		cookie := r.issuerSession(t, false, false, clock)
		if outcome := link(t, r, cookie, cookie, dana); outcome != "" {
			t.Fatalf("named %q", outcome)
		}
		r.estate.mu.Lock()
		defer r.estate.mu.Unlock()
		if len(r.estate.linkEdits) != 1 || r.estate.linkEdits[0].PersonID != r.estate.person.ID ||
			r.estate.linkEdits[0].Issuer != r.blindOf(t, issuerClient, dana) {
			t.Errorf("linked %+v, want the person and the subject", r.estate.linkEdits)
		}
	})
	t.Run("through another session", func(t *testing.T) {
		t.Parallel()
		r := newIssuerRig(t, nil)
		cookie := r.issuerSession(t, false, false, clock)
		other := r.issuerSession(t, false, false, clock)
		if outcome := link(t, r, cookie, other, dana); outcome != "issuer_flight_lost" {
			t.Errorf("named %q, want issuer_flight_lost", outcome)
		}
		r.estate.mu.Lock()
		defer r.estate.mu.Unlock()
		if len(r.estate.linkEdits) != 0 {
			t.Error("a return through another session linked somebody")
		}
	})
	t.Run("a subject somebody else holds", func(t *testing.T) {
		t.Parallel()
		r := newIssuerRig(t, nil)
		r.estate.mu.Lock()
		r.estate.links = map[string]string{r.blindOf(t, issuerClient, dana): "somebody-else"}
		r.estate.mu.Unlock()
		cookie := r.issuerSession(t, false, false, clock)
		if outcome := link(t, r, cookie, cookie, dana); outcome != "issuer_taken" {
			t.Errorf("named %q, want issuer_taken", outcome)
		}
	})
	t.Run("a proof older than the window", func(t *testing.T) {
		t.Parallel()
		r := newIssuerRig(t, nil)
		cookie := r.issuerSession(t, false, false, clock.Add(-2*time.Hour))
		rec := r.post(t, authapi.PathAuthOIDCLink, "", cookie)
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "step_up_required") {
			t.Errorf("answered %d (%s), want step_up_required", rec.Code, rec.Body)
		}
	})
}

// THE RETURN OF A LINK ASKS WHAT ITS START ASKED, since whoever has the key that a flight is
// sealed under writes one that no start let out: a session that proved nobody lately, that may
// only enrol or that an issuer proved links nothing. The time somebody took at the issuer is
// theirs, so a step-up that lapsed meanwhile counts.
//
// Mutations: ask for none of it; for each of the three alone; count the step-up as it stands on
// the return.
func TestTheReturnOfALinkAsksWhatItsStartAsked(t *testing.T) {
	t.Parallel()
	barely := clock.Add(time.Minute - config.DefaultStepUp)
	for name, tc := range map[string]struct {
		amend  func(row *iamdomain.SessionStart)
		issuer bool // the bearer says that an issuer proved it
		want   string
	}{
		"their step-up lapsed on the way": {},
		"it had lapsed before": {amend: func(row *iamdomain.SessionStart) {
			row.ProvedAt = fleettime.New(func() time.Time { return barely.Add(-2 * time.Minute) }, nil).Proved()
		}, want: "issuer_flight_lost"},
		"it may only enrol":   {amend: func(row *iamdomain.SessionStart) { row.EnrolmentOnly = true }, want: "issuer_flight_lost"},
		"an issuer proved it": {issuer: true, want: "issuer_flight_lost"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newIssuerRig(t, nil)
			cookie := r.issuerSession(t, false, false, barely)
			where, flight := r.start(t, authapi.PathAuthOIDCLink, "", cookie)
			r.estate.mu.Lock()
			row := &r.estate.starts[len(r.estate.starts)-1]
			if tc.amend != nil {
				tc.amend(row)
			}
			lineage, person := uuid.MustParse(row.Lineage), row.Person
			r.estate.mu.Unlock()
			if tc.issuer {
				var err error
				if cookie, err = fixtureSigner(t).Mint(session.Mint{Lineage: lineage, Person: person, StartPosition: 1, Issuer: true,
					SignedInAt: fleettime.StoredStarted(clock), AbsoluteExpiresAt: fleettime.StoredDeadline(clock.Add(72 * time.Hour))}); err != nil {
					t.Fatal(err)
				}
			}
			r.advance(2 * time.Minute)
			back, err := r.issuer.Authorize(where, dana)
			if err != nil {
				t.Fatalf("authorize: %v", err)
			}
			_, outcome := landedOn(t, r.returned(t, url.Values{"code": {back.Code}, "state": {back.State}}, flight, cookie))
			r.estate.mu.Lock()
			defer r.estate.mu.Unlock()
			if linked := len(r.estate.linkEdits); outcome != tc.want || (linked == 1) != (tc.want == "") {
				t.Errorf("they land naming %q with %d links made, want %q", outcome, linked, tc.want)
			}
		})
	}
}

// A NODE WITH NO ISSUER OFFERS NONE: its posture says so, and every route of
// the issuer's is 404, so every other way in is exactly what it was.
func TestANodeWithNoIssuerOffersNone(t *testing.T) {
	t.Parallel()
	posture := func(t *testing.T, h http.Handler) bool {
		t.Helper()
		rec, _ := send(t, h, http.MethodGet, auth.PathAuthConfig, "", "")
		var answer struct {
			IssuerSignIn bool `json:"issuer_sign_in"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil {
			t.Fatalf("decode: %v", err)
		}
		return answer.IssuerSignIn
	}
	plain := newSignInRig(t)
	h := guarded(t, plain)
	if posture(t, h) {
		t.Error("a node with no issuer says it signs people in through one")
	}
	if rec, _ := send(t, h, http.MethodPost, auth.PathAuthOIDCStart, "", ""); rec.Code != http.StatusNotFound {
		t.Errorf("the start answered %d on a node with no issuer, want 404", rec.Code)
	}
	if !posture(t, newIssuerRig(t, nil).handler) {
		t.Error("a node with an issuer does not say so")
	}
}

// A SESSION SAYS WHAT OPENED IT, so whoever confirms it's them is asked for what
// the step-up takes: a code from an issuer's session, whole or one that may only
// enrol, and that no issuer opened any other. SAID EITHER WAY, never left out.
//
// Mutations: say it of every session; read it off the request's whole issuer
// session alone; omit it where false.
func TestASessionSaysWhetherAnIssuerOpenedIt(t *testing.T) {
	t.Parallel()
	r := newIssuerRig(t, nil)
	for _, tc := range []struct {
		name               string
		issuer, restricted bool
	}{
		{"an issuer's", true, false},
		{"an issuer's that may only enrol", true, true},
		{"a password's", false, false},
		{"a password's that may only enrol", false, true},
	} {
		rec, _ := send(t, r.handler, http.MethodGet, "/auth/session", "",
			r.issuerSession(t, tc.issuer, tc.restricted, clock))
		var answer map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil || rec.Code != http.StatusOK {
			t.Fatalf("%s session answered %d (%s): %v", tc.name, rec.Code, rec.Body, err)
		}
		if said := answer["opened_by_issuer"]; said != tc.issuer {
			t.Errorf("%s session said opened_by_issuer %v, want %v", tc.name, said, tc.issuer)
		}
	}
}

// stepUpRoutes is the rig's guarded handler with two step-up routes beside the
// surface, each mounted on its real verb through the authority router: a
// machine token's mint (POST /iam/credentials) and a company document write
// (PATCH /config).
func stepUpRoutes(t *testing.T, r *issuerRig) http.Handler {
	t.Helper()
	b := bootstrapFor(t)
	arm, err := auth.NewSessions(auth.SessionsDeps{
		Signer: fixtureSigner(t), Directory: r.estate, Applier: r.estate,
		Chart: seatless{}, External: b.API.ExternalBase(),
		Now: func() time.Time { return clock },
	})
	if err != nil {
		t.Fatalf("build the session arm: %v", err)
	}
	mux := http.NewServeMux()
	r.svc.Routes(mux)
	// DECIDED AT THE RIG'S INSTANT, as the surface decides its own gestures,
	// so a proof is fresh or stale by the rig's clock and never the wall's.
	fleet := fleettime.New(func() time.Time { return clock }, nil)
	atClock := func(r *http.Request, p authz.Policy) authz.Decision {
		principal, how := iam.From(r.Context())
		if how == iam.Unknown {
			return authz.Decision{Err: iam.Reason(r.Context())}
		}
		var object authz.Object
		if p.Object != nil {
			object = p.Object(r)
		}
		return authz.Decide(r.Context(), principal, p.Action, object, authz.NoChart{}, fleet)
	}
	router := authz.NewRouter(mux, atClock, fleet)
	reached := func(w http.ResponseWriter, _ *http.Request) {
		httpjson.Write(w, http.StatusOK, map[string]string{"reached": "yes"})
	}
	for pattern, policy := range map[string]authz.Policy{
		"POST /iam/credentials": authz.Policy{Action: authz.ActionCredentialWrite,
			Object: func(*http.Request) authz.Object {
				return authz.Object{Kind: authz.KindPerson, Owner: r.estate.person.ID}
			}}.Creating(),
		"PATCH /config": {Action: authz.ActionConfigWrite},
	} {
		if err := router.Handle(pattern, policy, http.HandlerFunc(reached)); err != nil {
			t.Fatalf("mount %s: %v", pattern, err)
		}
	}
	return auth.New(&b, fleettime.New(nil, nil)).WithSessions(arm).Middleware(mux)
}

// A SIGN-IN THROUGH THE ISSUER IS NO STEP-UP: a session it opened is asked to
// confirm on every step-up route, an administrator's included, until the
// engine's own factor confirms it (ADR-0185). The issuer said who is at the
// keyboard; it proved nothing the engine asks a fresh proof of.
//
// Mutation: open the issuer's session proved now and both routes are served
// on the sign-in alone.
func TestASignInThroughTheIssuerIsNoStepUp(t *testing.T) {
	t.Parallel()
	r := newIssuerRig(t, nil)
	r.link(t, dana)
	r.estate.mu.Lock()
	r.estate.person.Grants = iam.AllGrants
	r.estate.mu.Unlock()
	h := stepUpRoutes(t, r)
	signedIn := cookieOf(r.signIn(t, dana), session.HostCookieName)
	if signedIn == nil {
		t.Fatal("the sign-in set no session cookie")
	}
	for _, route := range []struct{ method, path string }{
		{http.MethodPost, "/iam/credentials"}, {http.MethodPatch, "/config"},
	} {
		rec, _ := send(t, h, route.method, route.path, "{}", signedIn.Value)
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "step_up_required") {
			t.Errorf("%s %s on a fresh issuer sign-in answered %d (%s), want step_up_required",
				route.method, route.path, rec.Code, rec.Body)
		}
	}
	rec, confirmed := send(t, h, http.MethodPost, "/auth/step-up", `{"code":"`+appCode(t, clock)+`"}`,
		signedIn.Value)
	if rec.Code != http.StatusOK || confirmed == "" {
		t.Fatalf("the step-up answered %d (%s)", rec.Code, rec.Body)
	}
	if rec, _ := send(t, h, http.MethodPatch, "/config", "{}", confirmed); rec.Code != http.StatusOK {
		t.Errorf("a write after the factor's step-up answered %d (%s)", rec.Code, rec.Body)
	}
}

// A RETURN THAT MATCHES NO FLIGHT COUNTS FOR NOTHING AND SLOWS NOBODY: any
// page can send a browser to the callback with no flight cookie, so however
// many such returns arrive from one address, nothing is counted against it and
// the next real sign-in from there is served at once.
//
// Mutation: put a per-source curve before the state check, or count a return
// with no flight, and the sign-in after them is throttled or a row is counted.
func TestAReturnThatMatchesNoFlightSlowsNobody(t *testing.T) {
	t.Parallel()
	r := newIssuerRig(t, nil)
	r.link(t, dana)
	for i := range 2 * credential.CurveSteps {
		rec := r.returned(t, url.Values{"state": {"not-a-flights"}}, "", "")
		if _, outcome := landedOn(t, rec); outcome != "issuer_flight_lost" {
			t.Fatalf("return %d named %q, want issuer_flight_lost", i+1, outcome)
		}
	}
	if _, failures := r.audit.snapshot(); len(failures) != 0 {
		t.Errorf("counted %+v for returns that matched no flight", failures)
	}
	if screen, outcome := landedOn(t, r.signIn(t, dana)); screen != "/dashboard#/" || outcome != "" {
		t.Errorf("the sign-in after them landed on %q (%q), want the dashboard", screen, outcome)
	}
}

// SIGN-INS THROUGH THE ISSUER FROM ONE ADDRESS ARE NOT QUEUED: four people
// behind one office address return at once, and the issuer answers none of
// their exchanges until all four are in flight, so returns taken one at a
// time would never finish.
//
// Mutation: admit the returns one at a time (a per-source ticket) and the
// first exchange runs out its budget waiting for the others.
func TestConcurrentSignInsThroughTheIssuerAreNotQueued(t *testing.T) {
	t.Parallel()
	const people = 4
	r := newIssuerRig(t, nil)
	r.link(t, dana)
	type pending struct {
		query  url.Values
		flight string
	}
	var returns []pending
	for range people {
		where, flight := r.start(t, auth.PathAuthOIDCStart, "", "")
		back, err := r.issuer.Authorize(where, dana)
		if err != nil {
			t.Fatalf("authorize: %v", err)
		}
		returns = append(returns, pending{url.Values{"code": {back.Code}, "state": {back.State}}, flight})
	}
	r.issuer.HoldTokens(people)
	outcomes := make(chan string, people)
	for _, p := range returns {
		go func() {
			req := httptest.NewRequest(http.MethodGet, config.OIDCCallbackPath+"?"+p.query.Encode(), nil)
			req.RemoteAddr = "203.0.113.9:4711"
			req.AddCookie(&http.Cookie{Name: flightCookie, Value: p.flight})
			rec := httptest.NewRecorder()
			r.handler.ServeHTTP(rec, req)
			outcomes <- rec.Header().Get("Location")
		}()
	}
	for range people {
		if where := <-outcomes; where != "https://crewlet.example.com/dashboard#/" {
			t.Errorf("a sign-in among four at once landed on %q", where)
		}
	}
}
