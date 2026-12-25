package authapi_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/api/authapi"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iam/session"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/statelog"
)

// A TIER A TOKEN EXCHANGED FOR A SESSION IS A SESSION THAT WORKS — as the
// token, re-read from the configuration on every request.
//
// It used to be minted for the token's DERIVED principal id, which no
// directory row holds: once the start record applied, every request answered
// 401 and cleared the cookie, and before that it served a grantless nobody. A
// token the directory binds to a seat was refused the exchange outright. These
// cases run the exchange route and the guard together, over one identity
// estate that remembers the sessions the route opened, because each half was
// right on its own and the bug was the seam.

const (
	opsValue   = "a-tier-a-token-for-the-ops-team-01"
	boundValue = "a-tier-a-token-bound-to-a-seat-0002"
	boundSeat  = "platform-lead"
)

// exchangeRig is the sign-in surface and the guard over one estate.
type exchangeRig struct {
	t       *testing.T
	boot    config.Bootstrap
	estate  *sessionEstate
	chart   *seatChart
	handler http.Handler
}

// tokenBoot is a Tier A holding two tokens, one of which the identity
// directory binds to a seat, on a node that serves admin: the founder's token
// lists admin alone, and the session it opens carries every app admin
// includes beside it.
func tokenBoot(t *testing.T) config.Bootstrap {
	t.Helper()
	b := bootstrapFor(t)
	b.API.Auth.Admin = iam.AdminServe
	b.API.Auth.Tokens = []config.APIToken{
		{ID: "ops", Token: opsValue, Grants: []iam.Grant{iam.GrantAdmin}},
		{ID: "lead", Token: boundValue, Grants: []iam.Grant{iam.GrantWorklet}},
	}
	return b
}

func newExchangeRig(t *testing.T) *exchangeRig {
	t.Helper()
	r := &exchangeRig{
		t: t, boot: tokenBoot(t),
		estate: newSessionEstate(),
		chart: &seatChart{seats: map[string]session.Seat{
			boundSeat: {Handle: boundSeat, Kind: session.SeatKindHuman,
				Unit: "platform"},
		}},
	}
	r.estate.bindings[iam.TokenLogin("lead")] = session.PersonRow{
		Found: true, Stage: iam.StageActive, Login: iam.TokenLogin("lead"),
		Seat: boundSeat,
	}
	r.rebuild(r.boot)
	return r
}

// rebuild stands the guard and the surface up over a Tier A, keeping the
// estate — which is what a node restarted on an edited config file is.
func (r *exchangeRig) rebuild(b config.Bootstrap) {
	r.t.Helper()
	r.boot = b
	audit := &recordingAudit{}
	arm, err := auth.NewSessions(auth.SessionsDeps{
		Signer: fixtureSigner(r.t), Directory: r.estate, Applier: r.estate,
		Chart: r.chart, External: b.API.ExternalBase(),
		Now: func() time.Time { return clock },
	})
	if err != nil {
		r.t.Fatalf("NewSessions: %v", err)
	}
	guard := auth.New(&b, fleettime.New(nil, nil)).BindSeats(auth.SeatBindings{
		Directory: r.estate, Chart: r.chart,
	}).WithSessions(arm).WithAudit(audit)
	mux := http.NewServeMux()
	buildWith(r.t, b, func(o *authapi.Options) {
		o.Writer, o.Sessions = r.estate, r.estate
		o.Directory = sessionDirectory{estate: r.estate}
	}).Routes(mux)
	mux.HandleFunc("GET /probe", func(w http.ResponseWriter, req *http.Request) {
		p, how := iam.From(req.Context())
		if how != iam.Resolved {
			w.WriteHeader(http.StatusTeapot)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"login": p.Login, "kind": p.Kind, "seat": p.Seat,
			"grants":   p.Grants,
			"fresh":    p.Fresh(fleettime.New(nil, nil)),
			"operator": iam.ActorFor(p).OperatorID,
		})
	})
	r.handler = guard.Middleware(mux)
}

// exchange posts a bearer to the exchange route and answers the cookie.
func (r *exchangeRig) exchange(value string) (*http.Cookie, int) {
	r.t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/auth/token", nil)
	req.Header.Set("Authorization", "Bearer "+value)
	rec := httptest.NewRecorder()
	r.handler.ServeHTTP(rec, req)
	for _, c := range rec.Result().Cookies() {
		if c.Value != "" {
			return c, rec.Code
		}
	}
	return nil, rec.Code
}

// probe presents a cookie and answers who the guard said it is.
func (r *exchangeRig) probe(cookie *http.Cookie) (map[string]any, *httptest.ResponseRecorder) {
	r.t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/probe", nil)
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	r.handler.ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return out, rec
}

func TestAnExchangedTierATokenIsASessionThatWorks(t *testing.T) {
	t.Parallel()
	r := newExchangeRig(t)
	cookie, status := r.exchange(opsValue)
	if status != http.StatusOK || cookie == nil {
		t.Fatalf("the exchange answered %d with cookie %v", status, cookie)
	}
	who, rec := r.probe(cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("the exchanged session answered %d (%s) — it validated "+
			"against a directory row the token does not have", rec.Code,
			rec.Body.String())
	}
	if who["login"] != iam.TokenLogin("ops") || who["kind"] != string(iam.KindMachine) {
		t.Errorf("the session acts as %v/%v, want the token itself",
			who["login"], who["kind"])
	}
	// THE ENTRY'S GRANTS AS THIS NODE'S POSTURE LETS IT CARRY THEM, on
	// this request: the token lists admin, this node serves it, and admin
	// includes every app — composed by the one function the bearer is.
	// The apps are read from iam.Apps, the one place an app is declared, so
	// an app added there is expected here with no second edit.
	got, _ := json.Marshal(who["grants"])
	want, _ := json.Marshal(append([]iam.Grant{iam.GrantAdmin}, iam.Apps...))
	if string(got) != string(want) {
		t.Errorf("the session carries grants %s, want the entry's admin and "+
			"every app it includes, %s", got, want)
	}
	// STEPPED UP BY CONSTRUCTION, as the bearer is.
	if who["fresh"] != true {
		t.Error("the exchanged session is not fresh, so break-glass through " +
			"a browser could reach no step-up surface")
	}
	// AND ITS WRITES NAME THE SESSION they came through, beside the token
	// as the author — as a person's session is recorded beside them — so a
	// break-glass write from a browser says which sign-in made it.
	// Mutation: drop Via from the exchanged principal and the operator is
	// the token's login.
	lineages := r.estate.lineages()
	if len(lineages) != 1 || who["operator"] != iam.SessionName(lineages[0]) {
		t.Errorf("the exchanged session writes through %v, want its own "+
			"session among %v", who["operator"], lineages)
	}
}

// REMOVING THE ENTRY ENDS THE SESSION, on the next request, with the cookie
// cleared — the token's own revocation path, which the session has to share.
func TestATokenRemovedFromTheConfigEndsItsSession(t *testing.T) {
	t.Parallel()
	r := newExchangeRig(t)
	cookie, status := r.exchange(opsValue)
	if status != http.StatusOK || cookie == nil {
		t.Fatalf("the exchange answered %d", status)
	}
	withoutOps := r.boot
	withoutOps.API.Auth.Tokens = slices.DeleteFunc(
		slices.Clone(r.boot.API.Auth.Tokens),
		func(tok config.APIToken) bool { return tok.ID == "ops" })
	r.rebuild(withoutOps)

	// A NODE THAT HAS NOT APPLIED THE START RECORD refuses it too: the
	// absent-row grace is for a record not yet applied, and a
	// configuration entry is never late.
	r.estate.setApplied(0)
	_, rec := r.probe(cookie)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("a session exchanged from a token no longer in the config "+
			"answered %d, want 401", rec.Code)
	}
	cleared := false
	for _, c := range rec.Result().Cookies() {
		if c.MaxAge < 0 {
			cleared = true
		}
	}
	if !cleared {
		t.Error("the ended session's cookie was not cleared, so the browser " +
			"re-presents a value that can never work again")
	}
}

// AN EXCHANGED SESSION ANSWERS TO ITS TOKEN'S ID, NOT ITS VALUE.
//
// The guard re-composes the session from the entry under the token's id on
// every request: a new value under the same id leaves it working until its
// hour ends, carrying what the entry now grants (the documented residual). An
// operator cutting off a leaked value gives the token a new id, which ends the
// sessions on the next request, even on a node that has not applied the
// session's start record, because the configuration is never late.
//
// Mutations: answer the subject from the value and the rotated entry's session
// is refused; leave a renamed-away entry's subject able to act and the old
// id's session is served.
func TestAnExchangedSessionAnswersToItsTokensID(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		edit   func(*config.APIToken)
		want   int
		grants []any
	}{
		{"the value is rotated under the same id", func(tok *config.APIToken) {
			tok.Token = "a-rotated-tier-a-token-for-ops-0003"
			tok.Grants = []iam.Grant{iam.GrantWorklet}
		}, http.StatusOK, []any{string(iam.GrantWorklet)}},
		{"the token is given a new id", func(tok *config.APIToken) {
			tok.ID = "ops-2"
			tok.Token = "a-rotated-tier-a-token-for-ops-0003"
		}, http.StatusUnauthorized, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newExchangeRig(t)
			cookie, status := r.exchange(opsValue)
			if status != http.StatusOK || cookie == nil {
				t.Fatalf("the exchange answered %d", status)
			}
			if strings.Contains(cookie.Value, opsValue) {
				t.Fatal("the cookie carries the token's value")
			}
			edited := r.boot
			edited.API.Auth.Tokens = slices.Clone(r.boot.API.Auth.Tokens)
			for i := range edited.API.Auth.Tokens {
				if edited.API.Auth.Tokens[i].ID == "ops" {
					tc.edit(&edited.API.Auth.Tokens[i])
				}
			}
			r.rebuild(edited)
			for _, applied := range []uint64{1 << 40, 0} {
				r.estate.setApplied(applied)
				who, rec := r.probe(cookie)
				if rec.Code != tc.want {
					t.Errorf("at applied %d the session answered %d (%s), "+
						"want %d", applied, rec.Code, rec.Body.String(), tc.want)
					continue
				}
				if tc.grants != nil && !slices.Equal(who["grants"].([]any), tc.grants) {
					t.Errorf("at applied %d the session carries %v, want the "+
						"entry's grants now, %v", applied, who["grants"], tc.grants)
				}
			}
		})
	}
}

// A BOUND TOKEN'S EXCHANGE ACTS AS ITS SEAT, as its bearer does.
func TestABoundTokensExchangeActsAsItsSeat(t *testing.T) {
	t.Parallel()
	r := newExchangeRig(t)
	cookie, status := r.exchange(boundValue)
	if status != http.StatusOK || cookie == nil {
		t.Fatalf("a token the directory binds to a seat was refused the "+
			"exchange (%d)", status)
	}
	who, rec := r.probe(cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("the bound token's session answered %d: %s", rec.Code,
			rec.Body.String())
	}
	if who["seat"] != boundSeat || who["kind"] != string(iam.KindPerson) {
		t.Errorf("the bound token's session acts as %v (%v), want seat %s as "+
			"a person", who["seat"], who["kind"], boundSeat)
	}
}

// ONLY A PRESENTED TOKEN IS EXCHANGED: a session has no value to exchange.
func TestASessionIsNotExchangedForAnother(t *testing.T) {
	t.Parallel()
	r := newExchangeRig(t)
	cookie, _ := r.exchange(opsValue)
	req := httptest.NewRequest(http.MethodPost, "/auth/token", nil)
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	r.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("a session presented to the exchange answered %d, want 400",
			rec.Code)
	}
}

// AN EXCHANGE IN A BROWSER SIGNED IN AS SOMEBODY ELSE ENDS THAT SESSION, as
// every fresh sign-in does.
//
// The exchange sets its own cookie over the one the browser sent, so the
// session that cookie named was held by no browser any more — and was left
// live on every node until its absolute deadline. The header wins the request
// and the cookie still names a session, which is closed under its own subject.
// The CONTROL is a browser holding no session, whose exchange closes nothing.
// Mutation: drop the close from the exchange and the held session still
// answers 200.
func TestAnExchangeInABrowserSignedInAsSomebodyElseEndsThatSession(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		held bool
	}{
		{"signed in as the ops token", true},
		{"signed in as nobody (the control)", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newExchangeRig(t)
			var held *http.Cookie
			if tc.held {
				held, _ = r.exchange(opsValue)
				if held == nil {
					t.Fatal("the first exchange set no cookie")
				}
			}
			req := httptest.NewRequest(http.MethodPost, "/auth/token", nil)
			req.Header.Set("Authorization", "Bearer "+boundValue)
			if held != nil {
				req.AddCookie(held)
			}
			rec := httptest.NewRecorder()
			r.handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("the exchange answered %d: %s", rec.Code,
					rec.Body.String())
			}
			closes := r.estate.closes()
			if !tc.held {
				if len(closes) != 0 {
					t.Errorf("a browser holding nothing closed %v", closes)
				}
				return
			}
			if len(closes) != 1 || closes[0].person != iam.TokenLogin("ops") {
				t.Fatalf("closed %v, want the held session under %s", closes,
					iam.TokenLogin("ops"))
			}
			if _, after := r.probe(held); after.Code != http.StatusUnauthorized {
				t.Errorf("the replaced session answered %d, want 401",
					after.Code)
			}
		})
	}
}

// AN EXCHANGE THAT OPENS NOTHING LEAVES THE BROWSER THE SESSION IT HOLDS.
// Mutation: end the held session before the new one is open.
func TestATokenExchangeThatFailsLeavesTheBrowserItsSession(t *testing.T) {
	t.Parallel()
	r := newExchangeRig(t)
	held, _ := r.exchange(opsValue)
	if held == nil {
		t.Fatal("the first exchange set no cookie")
	}
	r.estate.openErr = &statelog.Unavailable{Reason: statelog.ReasonBehind}
	req := httptest.NewRequest(http.MethodPost, "/auth/token", nil)
	req.Header.Set("Authorization", "Bearer "+boundValue)
	req.AddCookie(held)
	rec := httptest.NewRecorder()
	r.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable || len(rec.Result().Cookies()) != 0 {
		t.Fatalf("answered %d %s setting %v, want 503 and no cookie", rec.Code, rec.Body, rec.Result().Cookies())
	}
	if closes := r.estate.closes(); len(closes) != 0 {
		t.Errorf("closed %v on an exchange that opened nothing", closes)
	}
	if _, after := r.probe(held); after.Code != http.StatusOK {
		t.Errorf("the session it held answered %d, want 200", after.Code)
	}
}

// SIGNING OUT EVERYWHERE FROM A TOKEN'S SESSION ENDS EVERY SESSION THAT TOKEN
// OPENED — its subject is the token's login, so that is where the epoch moves.
func TestSigningOutEverywhereEndsATokensSessions(t *testing.T) {
	t.Parallel()
	r := newExchangeRig(t)
	first, _ := r.exchange(opsValue)
	second, _ := r.exchange(opsValue)
	req := httptest.NewRequest(http.MethodPost, "/auth/logout/all", nil)
	req.AddCookie(first)
	rec := httptest.NewRecorder()
	r.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("sign out everywhere answered %d: %s", rec.Code,
			rec.Body.String())
	}
	if _, after := r.probe(second); after.Code != http.StatusUnauthorized {
		t.Errorf("the token's other session answered %d after signing out "+
			"everywhere, want 401", after.Code)
	}
	// AND A FRESH EXCHANGE AFTER IT WORKS, because the session opens at the
	// epoch the sign-out moved to.
	third, _ := r.exchange(opsValue)
	if _, rec := r.probe(third); rec.Code != http.StatusOK {
		t.Errorf("an exchange after signing out everywhere answered %d",
			rec.Code)
	}
}

// SIGNING OUT OF AN EXCHANGED SESSION ENDS IT, as it ends a person's: the close
// is recorded under the token's login, and the cookie — and every captured
// copy of it — then answers 401.
//
// The sign-in surface validated the presented cookie against the bare estate,
// where a token's login is no person, so it read the session as already over:
// it cleared this browser's cookie and closed nothing, while the guard went on
// serving the same bearer for the rest of its hour. Mutation: validate the
// sign-out against the estate alone and no close is written.
func TestSigningOutOfAnExchangedSessionEndsIt(t *testing.T) {
	t.Parallel()
	r := newExchangeRig(t)
	cookie, status := r.exchange(opsValue)
	if status != http.StatusOK || cookie == nil {
		t.Fatalf("the exchange answered %d", status)
	}
	req := httptest.NewRequest(http.MethodPost, "/auth/logout", nil)
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	r.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("the sign-out answered %d: %s", rec.Code, rec.Body.String())
	}
	closes := r.estate.closes()
	if len(closes) != 1 || closes[0].person != iam.TokenLogin("ops") {
		t.Fatalf("the sign-out wrote %v, want one close of the token's "+
			"session under %s", closes, iam.TokenLogin("ops"))
	}
	// A CAPTURED COPY OF THE COOKIE IS WHAT THE CLOSE IS FOR: the browser
	// that signed out has already dropped its own.
	if _, after := r.probe(cookie); after.Code != http.StatusUnauthorized {
		t.Errorf("the signed-out session's cookie answered %d, want 401",
			after.Code)
	}
}

// A TOKEN'S SESSION ENDS ANOTHER OF ITS OWN BY NAME, ON NO GRANT AT ALL.
//
// A session exchanged from a Tier A token is opened under the token's LOGIN,
// and the authority table's self arm compares the principal's id — so the
// named sign-out hands the table the caller's own id for a session whose owner
// is the caller's own subject. The `lead` token holds no admin, so
// read as anybody else's its own session would be refused. Mutation: ask the
// table about the owner as stored and the sign-out is refused 403.
func TestATokensSessionEndsAnotherOfItsOwnByName(t *testing.T) {
	t.Parallel()
	r := newExchangeRig(t)
	first, _ := r.exchange(boundValue)
	opened := r.estate.lineages()
	second, _ := r.exchange(boundValue)
	if first == nil || second == nil {
		t.Fatal("the bound token did not exchange")
	}
	var named string
	for _, lineage := range r.estate.lineages() {
		if !slices.Contains(opened, lineage) {
			named = lineage
		}
	}
	req := httptest.NewRequest(http.MethodPost, "/auth/logout/"+named, nil)
	req.AddCookie(first)
	rec := httptest.NewRecorder()
	r.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("ending its own other session answered %d: %s", rec.Code,
			rec.Body.String())
	}
	closes := r.estate.closes()
	if len(closes) != 1 || closes[0].lineage != named ||
		closes[0].person != iam.TokenLogin("lead") {
		t.Errorf("closed %v, want the named session under %s", closes,
			iam.TokenLogin("lead"))
	}
	if _, after := r.probe(second); after.Code != http.StatusUnauthorized {
		t.Errorf("the ended session answered %d, want 401", after.Code)
	}
	if _, still := r.probe(first); still.Code != http.StatusOK {
		t.Errorf("the session that asked answered %d, want it untouched",
			still.Code)
	}
}

// THE SESSION ROUTE SAYS WHEN THE SESSION ENDS.
//
// `expires_at` was declared and never filled, so every answer said the session
// ended in the year 1. Mutation: drop the expiry read and it is absent.
func TestTheSessionRouteReadsAnExchangedSession(t *testing.T) {
	t.Parallel()
	r := newExchangeRig(t)
	cookie, _ := r.exchange(opsValue)
	req := httptest.NewRequest(http.MethodGet, "/auth/session", nil)
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	r.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /auth/session answered %d: %s", rec.Code,
			rec.Body.String())
	}
	var got struct {
		Login     string    `json:"login"`
		ExpiresAt time.Time `json:"expires_at"`
		StepUpDue bool      `json:"step_up_due"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got.Login != iam.TokenLogin("ops") {
		t.Errorf("login %q", got.Login)
	}
	if want := clock.Add(time.Hour).Truncate(time.Second); !got.ExpiresAt.Equal(want) {
		t.Errorf("expires_at %s, want the exchange's one-hour deadline %s",
			got.ExpiresAt, want)
	}
	if got.StepUpDue {
		t.Error("a session stepped up by construction reports a step-up due " +
			"— the break-glass credential must reach the step-up gestures")
	}
}

// A STEP-UP IS DUE THE MOMENT THE PRINCIPAL'S PROOF GOES STALE.
//
// A principal carries the instant its proof goes STALE, and the route used to
// read that as the instant the proof was GIVEN and add the window again — so a
// person half a window past stale was told nothing was due. Mutation: restore
// that arithmetic and this case reads not due.
func TestAStepUpIsDueOnceTheProofIsStale(t *testing.T) {
	t.Parallel()
	window := config.DefaultStepUp
	mux := http.NewServeMux()
	surface(t).Routes(mux)
	at := fleettime.New(func() time.Time { return clock }, nil)
	for _, tc := range []struct {
		name  string
		stale fleettime.Lapse
		due   bool
	}{
		{"half a window past stale", at.LapseIn(-window / 2), true},
		{"half a window before stale", at.LapseIn(window / 2), false},
	} {
		req := httptest.NewRequest(http.MethodGet, "/auth/session", nil)
		req = req.WithContext(iam.WithPrincipal(req.Context(), iam.Principal{
			ID: uuid.Must(uuid.NewV7()), Login: "jane.doe", Kind: iam.KindPerson,
			Stage: iam.StageActive, ReauthAt: tc.stale,
		}))
		req.Header.Set("Authorization", "Bearer whatever-the-guard-resolved")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		var got struct {
			StepUpDue bool      `json:"step_up_due"`
			ReauthAt  time.Time `json:"reauth_at"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &got)
		if got.StepUpDue != tc.due {
			t.Errorf("%s: step_up_due %v, want %v", tc.name, got.StepUpDue, tc.due)
		}
		if !got.ReauthAt.Equal(tc.stale.Shown()) {
			t.Errorf("%s: reauth_at %s, want the principal's %s", tc.name,
				got.ReauthAt, tc.stale.Shown())
		}
	}
}

// --- the estate --------------------------------------------------------- //

// sessionEstate is the identity estate as the exchange writes it and the guard
// reads it: sessions, revocation epochs and token bindings, and nobody enrolled.
type sessionEstate struct {
	stubWriter

	mu       sync.Mutex
	applied  uint64
	seq      uint64
	sessions map[string]sessionRow
	epochs   map[string]uint64
	bindings map[string]session.PersonRow
	closed   []closed

	// openErr, set, is what every session start answers.
	openErr error
}

type sessionRow struct {
	person string
	epoch  uint64
	ended  bool
}

// closed is one CloseSession the surface wrote.
type closed struct{ lineage, person string }

func newSessionEstate() *sessionEstate {
	return &sessionEstate{
		applied:  1 << 40,
		sessions: map[string]sessionRow{},
		epochs:   map[string]uint64{},
		bindings: map[string]session.PersonRow{},
	}
}

// lineages are the sessions this estate has opened.
func (e *sessionEstate) lineages() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]string, 0, len(e.sessions))
	for lineage := range e.sessions {
		out = append(out, lineage)
	}
	return out
}

func (e *sessionEstate) setApplied(at uint64) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.applied = at
}

// AwaitApplied answers at once: this estate's applied position moves only when
// a case moves it, so a wait either has already arrived or never will.
func (e *sessionEstate) AwaitApplied(_ context.Context, position uint64) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.applied >= position {
		return nil
	}
	return context.DeadlineExceeded
}

func (e *sessionEstate) OpenSession(_ context.Context, in iamdomain.SessionStart) (
	iamdomain.SessionOpened, error) {

	e.mu.Lock()
	defer e.mu.Unlock()
	if e.openErr != nil {
		return iamdomain.SessionOpened{}, e.openErr
	}
	if in.Proof != (iamdomain.SessionProof{Token: true}) {
		return iamdomain.SessionOpened{}, fmt.Errorf("a token's session states %+v", in.Proof)
	}
	e.seq++
	epoch := e.epochs[in.Person]
	e.sessions[in.Lineage] = sessionRow{person: in.Person, epoch: epoch}
	return iamdomain.SessionOpened{
		Result: applied(statelog.Position{Stream: "CREWLET_IAM_LOG", Seq: e.seq}),
		Epoch:  epoch,
	}, nil
}

// CloseSession ends one session the way the applier would, and remembers the
// close so a case can say it was written.
func (e *sessionEstate) CloseSession(_ context.Context, lineage, person, _,
	_ string) (statelog.Result, error) {

	e.mu.Lock()
	defer e.mu.Unlock()
	e.seq++
	e.closed = append(e.closed, closed{lineage: lineage, person: person})
	if row, ok := e.sessions[lineage]; ok {
		row.ended = true
		e.sessions[lineage] = row
	}
	return applied(statelog.Position{Stream: "CREWLET_IAM_LOG", Seq: e.seq}), nil
}

// closes is every close written so far.
func (e *sessionEstate) closes() []closed {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.closed)
}

func (e *sessionEstate) Revoke(_ context.Context, person, _, _ string) (
	statelog.Result, error) {

	e.mu.Lock()
	defer e.mu.Unlock()
	e.epochs[person]++
	return applied(statelog.Position{}), nil
}

func (e *sessionEstate) Resolve(_ context.Context, lineage, person string) (
	session.Identity, error) {

	e.mu.Lock()
	defer e.mu.Unlock()
	out := session.Identity{Applied: e.applied}
	if row, ok := e.sessions[lineage]; ok && row.person == person {
		out.Session = session.LineageRow{Found: true, Ended: row.ended,
			Epoch: row.epoch}
	}
	// NOBODY IS ENROLLED: a token's subject has no person row, and the
	// epoch is read whether or not one exists.
	out.Person = session.PersonRow{Epoch: e.epochs[person]}
	return out, nil
}

func (e *sessionEstate) BoundSeat(_ context.Context, login string) (
	session.PersonRow, error) {

	e.mu.Lock()
	defer e.mu.Unlock()
	return e.bindings[login], nil
}

// sessionDirectory is the surface's directory over a session estate: nobody
// is enrolled, and a named session is held by whoever this estate opened it
// for.
type sessionDirectory struct {
	stubDirectory
	estate *sessionEstate
}

func (d sessionDirectory) SessionStanding(_ context.Context, lineage string,
	_ fleettime.Clock) (string, bool, error) {

	d.estate.mu.Lock()
	defer d.estate.mu.Unlock()
	row, ok := d.estate.sessions[lineage]
	if !ok {
		return "", false, nil
	}
	return row.person, !row.ended && row.epoch >= d.estate.epochs[row.person], nil
}

// seatChart is an organisation holding a fixed set of seats.
type seatChart struct{ seats map[string]session.Seat }

func (c *seatChart) Seat(_ context.Context, ref string) (session.Seat, bool, error) {
	seat, ok := c.seats[ref]
	return seat, ok, nil
}
