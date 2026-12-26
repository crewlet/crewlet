package authapi_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/api/authapi"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam/credential"
	"github.com/crewlet/crewlet/internal/iam/session"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/statelog"
)

// lastStart is the session this estate was asked to open last.
func (e *estate) lastStart(t *testing.T) iamdomain.SessionStart {
	t.Helper()
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.starts) == 0 {
		t.Fatal("no session was opened")
	}
	return e.starts[len(e.starts)-1]
}

// invited is the surface over an estate holding one live invitation for dana.
func invited(o *authapi.Options) {
	o.Directory = invitedEstate{o.Directory.(*estate)}
	o.Sealer = stubSealer{address: "dana@example.com"}
}

// EVERY WAY IN STATES WHAT IT PROVED, which the session's record is judged on:
// the password that was checked and the factor beside it, the link the issuer
// vouched for, the credential the gesture itself just set, or the session it
// carries on. Mutation: leave the factor out of any row's proof, or name the
// replaced password after a change, and its row goes red.
func TestEveryWayInStatesWhatItProved(t *testing.T) {
	t.Parallel()
	type opened = iamdomain.SessionStart
	proof := func(p iamdomain.SessionProof) opened { return opened{Proof: p} }
	for _, tc := range []struct {
		name string
		does func(t *testing.T) (got, want opened)
	}{
		{"a password alone", func(t *testing.T) (opened, opened) {
			r := newSignInRig(t)
			passwordOnly(r.estate)
			r.signIn(t, "jane.doe", password, "")
			return r.estate.lastStart(t), proof(iamdomain.SessionProof{Password: "pw"})
		}},
		{"a password and an app code", func(t *testing.T) (opened, opened) {
			r := newSignInRig(t)
			r.signIn(t, "jane.doe", password, appCode(t, clock))
			return r.estate.lastStart(t), proof(iamdomain.SessionProof{Password: "pw", Factor: "app"})
		}},
		{"a password and a recovery code", func(t *testing.T) (opened, opened) {
			r := newSignInRig(t)
			r.signIn(t, "jane.doe", password, r.recovery[0])
			return r.estate.lastStart(t), proof(iamdomain.SessionProof{Password: "pw", Factor: "codes"})
		}},
		{"a step-up", func(t *testing.T) (opened, opened) {
			r := newStepUpRig(t, session.RowValid)
			r.stepUp(t)
			return r.estate.lastStart(t), proof(iamdomain.SessionProof{Password: "pw", Factor: "app"})
		}},
		{"a password change", func(t *testing.T) (opened, opened) {
			r, h, _ := holderRig(t)
			cookie := signedInWith(t, h, r.recovery[0])
			send(t, h, http.MethodPost, "/auth/password",
				codedChange(password, newPassword, r.recovery[1]), cookie)
			if len(r.estate.passwordSets) != 1 || r.estate.passwordSets[0].CredentialID == "" {
				t.Fatalf("the change set %+v, want one password under its own id", r.estate.passwordSets)
			}
			return r.estate.lastStart(t), proof(iamdomain.SessionProof{
				Password: r.estate.passwordSets[0].CredentialID, Factor: "codes"})
		}},
		{"an enrolment", func(t *testing.T) (opened, opened) {
			r := newIssuerRig(t, nil)
			passwordOnly(r.estate)
			restricted := r.issuerSession(t, false, true, clock)
			r.post(t, "/auth/totp", enrolmentBody(t), restricted)
			held := r.estate.person.Credentials
			return r.estate.lastStart(t), proof(iamdomain.SessionProof{
				Continues: &iamdomain.Counters{}, Factor: held[len(held)-1].ID})
		}},
		{"an invitation", func(t *testing.T) (opened, opened) {
			r := newSignInRigWith(t, invited)
			mux := http.NewServeMux()
			r.svc.Routes(mux)
			redeem(t, mux, "dana.sre")
			if len(r.estate.redemptions) != 1 || r.estate.redemptions[0].Password.ID == "" {
				t.Fatalf("redeemed %+v, want one password under its own id", r.estate.redemptions)
			}
			return r.estate.lastStart(t), proof(iamdomain.SessionProof{
				Password: r.estate.redemptions[0].Password.ID})
		}},
		{"an invitation through the issuer", func(t *testing.T) (opened, opened) {
			r := newIssuerRig(t, invited)
			r.redeemThroughIssuer(t)
			return r.estate.lastStart(t), proof(iamdomain.SessionProof{
				Issuer: r.blindOf(t, issuerClient, dana), VouchedAt: &iamdomain.Counters{}})
		}},
		{"the issuer", func(t *testing.T) (opened, opened) {
			r := newIssuerRig(t, nil)
			r.link(t, dana)
			r.signIn(t, dana)
			return r.estate.lastStart(t), proof(iamdomain.SessionProof{
				Issuer: r.blindOf(t, issuerClient, dana), VouchedAt: &iamdomain.Counters{}})
		}},
		{"the issuer and an app code", func(t *testing.T) (opened, opened) {
			r := factorRig(t, config.IssuerFactorEveryone, false)
			r.presentFactor(t, factorFlightOf(r.signIn(t, dana)), appCode(t, clock))
			return r.estate.lastStart(t), proof(iamdomain.SessionProof{
				Issuer: r.blindOf(t, issuerClient, dana), VouchedAt: &iamdomain.Counters{}, Factor: "app"})
		}},
		{"a step-up of an issuer's session", func(t *testing.T) (opened, opened) {
			r := newIssuerRig(t, nil)
			cookie := r.issuerSession(t, true, false, clock.Add(-2*time.Hour))
			r.post(t, "/auth/step-up", `{"code":"`+appCode(t, clock)+`"}`, cookie)
			return r.estate.lastStart(t), proof(iamdomain.SessionProof{
				Continues: &iamdomain.Counters{}, Factor: "app"})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, want := tc.does(t)
			if !reflect.DeepEqual(got.Proof, want.Proof) {
				t.Errorf("the session states %+v, want %+v", got.Proof, want.Proof)
			}
		})
	}
}

// A SESSION THAT CARRIES ANOTHER ON STATES WHERE THAT ONE WAS OPENED, off its
// signed bearer: what has ended it since ends the proof. Mutation: judge
// against the counters as they are when the session opens.
func TestASessionCarriedOnStatesWhereItWasOpened(t *testing.T) {
	t.Parallel()
	r := newIssuerRig(t, nil)
	r.link(t, dana)
	r.estate.counters = iamdomain.SessionOpened{Epoch: 4, Generation: 2}
	signedIn := cookieOf(r.signIn(t, dana), session.HostCookieName)
	if signedIn == nil {
		t.Fatal("the sign-in set no session cookie")
	}
	r.post(t, "/auth/step-up", `{"code":"`+appCode(t, clock)+`"}`, signedIn.Value)
	want := iamdomain.SessionProof{Factor: "app",
		Continues: &iamdomain.Counters{Epoch: 4, Generation: 2}}
	if got := r.estate.lastStart(t).Proof; !reflect.DeepEqual(got, want) {
		t.Errorf("the session states %+v, want %+v", got, want)
	}
}

// A PROOF THAT IS OVER IS REFUSED AS THE WAY IN ALREADY REFUSES, never a 503
// somebody retries: the generic refusal for a sign-in, an ended session for one
// that was to replace another. No cookie, nothing announced and one failure
// counted. Mutation: read [iamdomain.ErrProofOver] as any other error and every
// row is a 503.
func TestAProofThatIsOverIsTheWayInsOwnRefusal(t *testing.T) {
	t.Parallel()
	over := map[string]error{"OpenSession": iamdomain.ErrProofOver}
	spend := map[string]error{"SpendSecondFactor": iamdomain.ErrProofOver}
	for _, tc := range []struct {
		name string
		does func(t *testing.T) (*signInRig, *httptest.ResponseRecorder)
		code httpjson.Code
		// counted is the proof the failure is counted under.
		counted types.FailureMethod
	}{
		{"a sign-in", func(t *testing.T) (*signInRig, *httptest.ResponseRecorder) {
			r := newSignInRig(t)
			r.estate.refuse = over
			return r, r.signIn(t, "jane.doe", password, appCode(t, clock))
		}, httpjson.CodeSignInRefused, types.FailPassword},
		{"a sign-in's code, its person suspended since", func(t *testing.T) (*signInRig, *httptest.ResponseRecorder) {
			r := newSignInRig(t)
			r.estate.refuse = spend
			return r, r.signIn(t, "jane.doe", password, appCode(t, clock))
		}, httpjson.CodeSignInRefused, types.FailSecondFactor},
		{"a step-up", func(t *testing.T) (*signInRig, *httptest.ResponseRecorder) {
			r := newStepUpRig(t, session.RowValid)
			r.estate.refuse = over
			return r.signInRig, r.stepUp(t)
		}, httpjson.CodeSessionRevoked, types.FailPassword},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, rec := tc.does(t)
			if rec.Code != http.StatusUnauthorized ||
				!strings.Contains(rec.Body.String(), string(tc.code)) {
				t.Errorf("answered %d %s, want 401 %s", rec.Code, rec.Body, tc.code)
			}
			if c := cookieOf(rec, session.HostCookieName); c != nil && c.Value != "" {
				t.Error("a session cookie was set")
			}
			emitted, failures := r.audit.snapshot()
			if len(emitted) != 0 || len(failures) != 1 || failures[0].Method != tc.counted {
				t.Errorf("announced %v and counted %+v, want nothing and one failed sign-in", emitted, failures)
			}
		})
	}
}

// TWO SUBMISSIONS OF ONE INVITATION AT ONCE: one is signed in and the other is
// told the link is spent, which it is. Through the issuer the browser lands on
// the same outcome. Mutation: answer the record's refusal as any other failure
// and the second is a 503.
func TestOneInvitationSubmittedTwiceAtOnceSignsOneIn(t *testing.T) {
	t.Parallel()
	const secrets = `"secret":"` + invitationSecret + `","login":"dana.lee","name":"Dana Lee"`
	form := func(r *issuerRig, t *testing.T) *httptest.ResponseRecorder {
		return r.post(t, "/auth/invite/"+invitationID,
			`{`+secrets+`,"password":"a-perfectly-fine-passphrase"}`, "")
	}
	t.Run("two password forms", func(t *testing.T) {
		t.Parallel()
		r := newIssuerRig(t, invited)
		answers := make(chan *httptest.ResponseRecorder, 2)
		for range 2 {
			go func() { answers <- form(r, t) }()
		}
		var in, spent int
		for range 2 {
			rec := <-answers
			cookie := cookieOf(rec, session.HostCookieName)
			signedIn := cookie != nil && cookie.Value != ""
			switch {
			case rec.Code == http.StatusOK && signedIn:
				in++
			case rec.Code == http.StatusGone && !signedIn &&
				strings.Contains(rec.Body.String(), string(httpjson.CodeInviteSpent)):
				spent++
			default:
				t.Errorf("answered %d %s, signed in: %t", rec.Code, rec.Body, signedIn)
			}
		}
		if in != 1 || spent != 1 || len(r.estate.starts) != 1 {
			t.Errorf("%d signed in, %d told the link is spent, %d sessions; want one of each",
				in, spent, len(r.estate.starts))
		}
	})
	t.Run("the issuer's, after a password form's", func(t *testing.T) {
		t.Parallel()
		r := newIssuerRig(t, invited)
		where, flight := r.start(t, auth.PathAuthOIDCStart, `{"invitation":{"id":"`+
			invitationID+`",`+secrets+`}}`, "")
		back, err := r.issuer.Authorize(where, dana)
		if err != nil {
			t.Fatalf("authorize: %v", err)
		}
		if rec := form(r, t); rec.Code != http.StatusOK {
			t.Fatalf("the form answered %d %s", rec.Code, rec.Body)
		}
		rec := r.returned(t, url.Values{"code": {back.Code}, "state": {back.State}}, flight, "")
		if _, outcome := landedOn(t, rec); outcome != string(httpjson.CodeInviteSpent) {
			t.Errorf("landed on %q, want %s", outcome, httpjson.CodeInviteSpent)
		}
		if len(r.estate.starts) != 1 {
			t.Errorf("%d sessions opened, want the form's alone", len(r.estate.starts))
		}
	})
}

// AN ISSUER'S WORD HOLDS WHERE IT WAS GIVEN, and what ends a person's sessions
// ends it too: the generic refusal, counted, with no session and no cookie, and
// a code presented beside it not used up where it was over already. Mutations:
// state the counters read as the session opens; spend the code first.
func TestAnIssuersWordHoldsWhereItWasGiven(t *testing.T) {
	t.Parallel()
	signedOut := func(e *estate) { e.counters.Epoch++ }
	invalidated := func(e *estate) { e.counters.Generation++ }
	unlinked := func(e *estate) { e.links = nil }
	relinked := func(e *estate) {
		e.person.ID = "0192f00d-0000-7000-8000-0000000000cc"
		for blind := range e.links {
			e.links[blind] = e.person.ID
		}
	}
	heldForACode := func(since func(*estate)) func(t *testing.T) (*issuerRig, *httptest.ResponseRecorder, string) {
		return func(t *testing.T) (*issuerRig, *httptest.ResponseRecorder, string) {
			r := factorRig(t, config.IssuerFactorEveryone, false)
			flight := factorFlightOf(r.signIn(t, dana))
			r.estate.mu.Lock()
			since(r.estate)
			r.estate.mu.Unlock()
			rec := r.presentFactor(t, flight, appCode(t, clock))
			if len(r.estate.credentialOps) != 0 {
				t.Error("the code was used up on a sign-in that was over")
			}
			return r, rec, codeOf(t, rec)
		}
	}
	for _, tc := range []struct {
		name string
		does func(t *testing.T) (*issuerRig, *httptest.ResponseRecorder, string)
	}{
		{"held for a code, signed out everywhere", heldForACode(signedOut)},
		{"held for a code, every session invalidated", heldForACode(invalidated)},
		{"held for a code, unlinked", heldForACode(unlinked)},
		{"held for a code, linked to somebody else", heldForACode(relinked)},
		{"held for a code, signed out as it is recorded", func(t *testing.T) (*issuerRig, *httptest.ResponseRecorder, string) {
			r := factorRig(t, config.IssuerFactorEveryone, false)
			flight := factorFlightOf(r.signIn(t, dana))
			r.estate.sinceProved = func() { signedOut(r.estate) }
			rec := r.presentFactor(t, flight, appCode(t, clock))
			return r, rec, codeOf(t, rec)
		}},
		{"a sign-in", func(t *testing.T) (*issuerRig, *httptest.ResponseRecorder, string) {
			r := newIssuerRig(t, nil)
			r.link(t, dana)
			r.estate.sinceProved = func() { signedOut(r.estate) }
			rec := r.signIn(t, dana)
			_, outcome := landedOn(t, rec)
			return r, rec, outcome
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, rec, outcome := tc.does(t)
			if outcome != string(httpjson.CodeSignInRefused) || r.startCount() != 0 {
				t.Errorf("answered %q with %d sessions, want %s and none", outcome,
					r.startCount(), httpjson.CodeSignInRefused)
			}
			if c := cookieOf(rec, session.HostCookieName); c != nil && c.Value != "" {
				t.Error("a session cookie was set")
			}
			if _, failures := r.audit.snapshot(); len(failures) != 1 || failures[0].Method != types.FailIssuer {
				t.Errorf("counted %+v, want one failed sign-in through the issuer", failures)
			}
		})
	}
}

// WHAT STOPPED A REDEMPTION THROUGH THE ISSUER HAS A NAME OF ITS OWN where the person
// can act on it, since a landing carries no sentence: another login, another
// invitation, the account's own sign-in. What nobody could confirm is named as neither
// joined nor not. Mutations: land the JSON answer's own code; call an unconfirmed
// enrolment unavailable, which says nothing was done.
func TestARefusedRedemptionNamesWhatStoodInItsWay(t *testing.T) {
	t.Parallel()
	taken := func(field iamdomain.Unique) error { return &iamdomain.ErrTaken{Field: field, Value: "a-value"} }
	for _, tc := range []struct {
		name    string
		refused error
		want    string
	}{
		{"the login, taken meanwhile", taken(iamdomain.UniqueLogin), "issuer_login_taken"},
		{"the seat, taken meanwhile", taken(iamdomain.UniqueSeat), "issuer_seat_taken"},
		{"the account, linked meanwhile", taken(iamdomain.UniqueIssuer), "issuer_taken"},
		{"the address, enrolled meanwhile", taken(iamdomain.UniqueEmail), "invite_spent"},
		{"a login outside the rules", iamdomain.ErrInvalidLogin, "issuer_unfinished"},
		{"a lost race", fmt.Errorf("publish: %w", statelog.ErrConflict), "issuer_unfinished"},
		{"an outage", &statelog.Unavailable{Reason: statelog.ReasonBehind}, "issuer_unfinished"},
		{"nobody can say", nil, "issuer_unfinished"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newIssuerRig(t, invited)
			r.estate.refuse = map[string]error{"Redeem": tc.refused}
			r.estate.unresolved = map[string]bool{"Redeem": tc.refused == nil}
			rec := r.redeemThroughIssuer(t)
			if screen, outcome := landedOn(t, rec); screen != "/dashboard#/invite/"+invitationID || outcome != tc.want {
				t.Errorf("landed on %q naming %q, want the invitation naming %s", screen, outcome, tc.want)
			}
			if r.startCount() != 0 {
				t.Error("a session was opened")
			}
		})
	}
}

// SOMEBODY WHO JOINED IS TOLD SO WHATEVER KEPT THEIR SESSION FROM OPENING, by either
// way in: their link is spent, so the way on is the sign-in, and the session this
// browser held is ended, as joining said it would be. Mutation: answer the session's
// own refusal.
func TestSomebodyWhoJoinedIsToldSoWhateverTheirSessionCameTo(t *testing.T) {
	t.Parallel()
	refusing := func(err error) func(*estate) {
		return func(e *estate) { e.refuse = map[string]error{"OpenSession": err} }
	}
	for name, since := range map[string]func(*estate){
		"a proof that was over":       refusing(iamdomain.ErrProofOver),
		"an outage":                   refusing(&statelog.Unavailable{Reason: statelog.ReasonBehind}),
		"a lost race":                 refusing(fmt.Errorf("publish: %w", statelog.ErrConflict)),
		"this surface's own mistake":  refusing(iamdomain.ErrProofUnstated),
		"a session nobody can say of": func(e *estate) { e.unresolved = map[string]bool{"OpenSession": true} },
	} {
		left := func(t *testing.T, r *issuerRig, rec *httptest.ResponseRecorder) {
			t.Helper()
			if len(r.estate.closes) != 1 {
				t.Errorf("closed %v, want the session this browser held", r.estate.closes)
			}
			if c := cookieOf(rec, session.HostCookieName); c == nil || c.Value != "" || c.MaxAge >= 0 {
				t.Errorf("the session cookie is %+v, want it cleared", c)
			}
		}
		t.Run("the issuer: "+name, func(t *testing.T) {
			t.Parallel()
			r := newIssuerRig(t, invited)
			cookie := r.issuerSession(t, false, false, clock)
			since(r.estate)
			rec := r.redeemThroughIssuerIn(t, cookie)
			if screen, outcome := landedOn(t, rec); screen != "/dashboard#/login" || outcome != "issuer_joined" {
				t.Errorf("landed on %q naming %q, want the sign-in naming issuer_joined", screen, outcome)
			}
			left(t, r, rec)
		})
		t.Run("a password: "+name, func(t *testing.T) {
			t.Parallel()
			r := newIssuerRig(t, invited)
			cookie := r.issuerSession(t, false, false, clock)
			since(r.estate)
			rec := r.post(t, "/auth/invite/"+invitationID, `{"secret":"`+invitationSecret+
				`","login":"dana.lee","name":"Dana Lee","password":"a-perfectly-fine-passphrase"}`, cookie)
			if rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), `"joined"`) {
				t.Errorf("answered %d %s, want 202 joined", rec.Code, rec.Body)
			}
			left(t, r, rec)
		})
	}
}

// WHAT IS SAVED AND NOT APPLIED HERE YET IS SAID, NOT RETRIED: a redemption has
// spent its link and an enrolment's factor is held, so "try again" would only
// be refused. Each is a 202 naming the way on, through the issuer the sign-in
// screen's own outcome, with no session opened. A redemption leaves nobody signed
// in, as it said it would; an enrolment leaves the session it was made from.
// Mutations: open the session whatever the write answered; leave the held session,
// or its cookie, after either redemption.
func TestWhatIsSavedAndNotHereYetNamesTheWayOn(t *testing.T) {
	t.Parallel()
	saved := func(t *testing.T, rec *httptest.ResponseRecorder, status, wayOn string) {
		t.Helper()
		var body struct{ Status, Detail string }
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
		if rec.Code != http.StatusAccepted || body.Status != status || !strings.Contains(body.Detail, wayOn) {
			t.Errorf("answered %d %s, want 202 %s naming %q", rec.Code, rec.Body, status, wayOn)
		}
	}
	// signedOut is a browser whose session was ended and its cookie cleared.
	signedOut := func(t *testing.T, r *issuerRig, rec *httptest.ResponseRecorder) {
		t.Helper()
		if len(r.estate.closes) != 1 || r.startCount() != 1 {
			t.Errorf("closed %v with %d sessions opened, want the one it held closed and none opened",
				r.estate.closes, r.startCount()-1)
		}
		if c := cookieOf(rec, session.HostCookieName); c == nil || c.Value != "" || c.MaxAge >= 0 {
			t.Errorf("the session cookie is %+v, want it cleared", c)
		}
	}
	t.Run("a redemption", func(t *testing.T) {
		t.Parallel()
		r := newIssuerRig(t, invited)
		r.estate.pending = map[string]bool{"Redeem": true}
		rec := r.post(t, "/auth/invite/"+invitationID, `{"secret":"`+invitationSecret+
			`","login":"dana.lee","name":"Dana Lee","password":"a-perfectly-fine-passphrase"}`,
			r.issuerSession(t, false, false, clock))
		saved(t, rec, "joined", "Sign in with the password you chose")
		signedOut(t, r, rec)
	})
	t.Run("a redemption through the issuer", func(t *testing.T) {
		t.Parallel()
		r := newIssuerRig(t, invited)
		r.estate.pending = map[string]bool{"Redeem": true}
		rec := r.redeemThroughIssuerIn(t, r.issuerSession(t, false, false, clock))
		if screen, outcome := landedOn(t, rec); screen != "/dashboard#/login" || outcome != "issuer_joined" {
			t.Errorf("landed on %q naming %q, want the sign-in naming issuer_joined", screen, outcome)
		}
		signedOut(t, r, rec)
	})
	t.Run("an enrolment", func(t *testing.T) {
		t.Parallel()
		r := newIssuerRig(t, nil)
		passwordOnly(r.estate)
		restricted := r.issuerSession(t, false, true, clock)
		r.estate.pending = map[string]bool{"SetCredentials": true}
		before := r.startCount()
		rec := r.post(t, "/auth/totp", enrolmentBody(t), restricted)
		saved(t, rec, "enrolled", "Sign in again with a code")
		if len(rec.Result().Cookies()) != 0 {
			t.Errorf("set %v, want the browser's cookies left alone", rec.Result().Cookies())
		}
		if r.startCount() != before || len(r.estate.closes) != 0 {
			t.Errorf("opened %d sessions and closed %v, want neither", r.startCount()-before, r.estate.closes)
		}
	})
}

// A SIGN-IN IS SETTLED BY WHAT ITS SESSION CAME TO. A proof that was over is a
// failure on the pair's curve, so the fourth is told to wait; an outage is
// neither a failure nor a success, so nobody waits for this node's trouble and
// nothing that was owed is forgiven. The browser's own session is left alone
// until the new one is open. Mutation: settle the attempt before the session
// opens, or end the held session first.
func TestASignInIsSettledByWhatItsSessionCameTo(t *testing.T) {
	t.Parallel()
	behind := &statelog.Unavailable{Reason: statelog.ReasonBehind}
	attempts := func(t *testing.T, r *signInRig, refused error, n, want int) *httptest.ResponseRecorder {
		t.Helper()
		var last *httptest.ResponseRecorder
		r.estate.refuse = map[string]error{"OpenSession": refused}
		for i := range n {
			if last = r.signIn(t, "jane.doe", password, ""); last.Code != want {
				t.Fatalf("attempt %d answered %d %s, want %d", i+1, last.Code, last.Body, want)
			}
		}
		return last
	}
	t.Run("a proof that was over", func(t *testing.T) {
		t.Parallel()
		r := newSignInRig(t)
		passwordOnly(r.estate)
		attempts(t, r, iamdomain.ErrProofOver, 3, http.StatusUnauthorized)
		if _, failures := r.audit.snapshot(); len(failures) != 3 || failures[0].Method != types.FailPassword {
			t.Errorf("counted %+v, want three failed sign-ins", failures)
		}
		attempts(t, r, iamdomain.ErrProofOver, 1, http.StatusTooManyRequests)
	})
	t.Run("an outage", func(t *testing.T) {
		t.Parallel()
		r := newSignInRig(t)
		passwordOnly(r.estate)
		attempts(t, r, behind, 5, http.StatusServiceUnavailable)
		if _, failures := r.audit.snapshot(); len(failures) != 0 {
			t.Errorf("counted %+v for this node's own trouble", failures)
		}
		attempts(t, r, iamdomain.ErrProofOver, 2, http.StatusUnauthorized)
		attempts(t, r, behind, 1, http.StatusServiceUnavailable)
		attempts(t, r, iamdomain.ErrProofOver, 1, http.StatusUnauthorized)
		attempts(t, r, iamdomain.ErrProofOver, 1, http.StatusTooManyRequests)
	})
	t.Run("a session opened", func(t *testing.T) {
		t.Parallel()
		r := newSignInRig(t)
		passwordOnly(r.estate)
		attempts(t, r, iamdomain.ErrProofOver, 2, http.StatusUnauthorized)
		attempts(t, r, nil, 1, http.StatusOK)
		attempts(t, r, iamdomain.ErrProofOver, 3, http.StatusUnauthorized)
		attempts(t, r, iamdomain.ErrProofOver, 1, http.StatusTooManyRequests)
	})
	t.Run("this surface's own mistake", func(t *testing.T) {
		t.Parallel()
		r := newSignInRig(t)
		passwordOnly(r.estate)
		attempts(t, r, iamdomain.ErrProofUnstated, 1, http.StatusInternalServerError)
	})
	t.Run("the browser's own session", func(t *testing.T) {
		t.Parallel()
		r, h, _ := holderRig(t)
		held := signedInWith(t, h, r.recovery[0])
		body := func(code string) string {
			return `{"login":"jane.doe","password":"` + password + `","code":"` + code + `"}`
		}
		r.estate.refuse = map[string]error{"OpenSession": iamdomain.ErrProofOver}
		send(t, h, http.MethodPost, "/auth/login", body(r.recovery[1]), held)
		if len(r.estate.closes) != 0 {
			t.Errorf("a refused sign-in closed %v", r.estate.closes)
		}
		r.estate.refuse = nil
		if rec, _ := send(t, h, http.MethodPost, "/auth/login", body(r.recovery[2]), held); rec.Code != http.StatusOK ||
			len(r.estate.closes) != 1 {
			t.Errorf("a sign-in answered %d and closed %v, want the session this browser held", rec.Code, r.estate.closes)
		}
	})
}

// A CODE THAT WAS RIGHT CLIMBS NOBODY'S CURVE: its person suspended before it
// could be recorded, the sign-in is refused and counted on its own pair, and the
// person's curve, which every address shares, owes nothing. Mutation: refuse it
// as a wrong code and the fourth address waits.
func TestARightCodeRefusedForItsPersonClimbsNoCurveOfTheirs(t *testing.T) {
	t.Parallel()
	r := newSignInRig(t)
	r.estate.refuse = map[string]error{"SpendSecondFactor": iamdomain.ErrProofOver}
	mux := http.NewServeMux()
	r.svc.Routes(mux)
	for i, from := range []string{"203.0.113.1", "203.0.113.2", "203.0.113.3", "203.0.113.4"} {
		if rec := signInFrom(t, mux, from, "jane.doe", password, appCode(t, clock)); rec.Code != http.StatusUnauthorized ||
			codeOf(t, rec) != string(httpjson.CodeSignInRefused) {
			t.Errorf("address %d answered %d %s, want the ordinary refusal", i+1, rec.Code, rec.Body)
		}
	}
	if _, failures := r.audit.snapshot(); len(failures) != 4 {
		t.Errorf("counted %+v, want each refused sign-in", failures)
	}
}

// redeemThroughIssuer redeems the rig's invitation through the issuer as dana
// and answers the callback's response.
func (r *issuerRig) redeemThroughIssuer(t *testing.T) *httptest.ResponseRecorder {
	t.Helper()
	return r.redeemThroughIssuerIn(t, "")
}

// redeemThroughIssuerIn is redeemThroughIssuer in a browser holding cookie.
func (r *issuerRig) redeemThroughIssuerIn(t *testing.T, cookie string) *httptest.ResponseRecorder {
	t.Helper()
	where, flight := r.start(t, auth.PathAuthOIDCStart, `{"invitation":{"id":"`+
		invitationID+`","secret":"`+invitationSecret+`","login":"dana.lee","name":"Dana Lee"}}`, cookie)
	back, err := r.issuer.Authorize(where, dana)
	if err != nil {
		t.Fatalf("authorize: %v", err)
	}
	return r.returned(t, url.Values{"code": {back.Code}, "state": {back.State}}, flight, cookie)
}

// enrolmentBody is an enrolment's second leg: a fresh seed and its code.
func enrolmentBody(t *testing.T) string {
	t.Helper()
	secret, err := credential.NewTOTPSecret()
	if err != nil {
		t.Fatal(err)
	}
	code, err := credential.TOTPCode(secret, credential.TOTPStep(clock))
	if err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(map[string]string{"secret": secret, "code": code})
	return string(body)
}
