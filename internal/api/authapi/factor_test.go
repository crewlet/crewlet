package authapi_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/api/authapi"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/iam"
)

// THE COMPANY'S issuer_second_factor ASKS THE ENGINE'S OWN FACTOR AFTER THE
// ISSUER'S SIGN-IN (ADR-0185).

// factorRig is an issuer rig whose company asks f, its person an admin or not.
func factorRig(t *testing.T, f config.IssuerSecondFactor, admin bool) *issuerRig {
	t.Helper()
	r := newIssuerRig(t, func(o *authapi.Options) {
		o.SignIn = func() config.SignInPolicy {
			p := config.DefaultSignInPolicy()
			p.IssuerSecondFactor = f
			return p
		}
	})
	if admin {
		r.estate.mu.Lock()
		r.estate.person.Grants = []iam.Grant{iam.GrantAdmin}
		r.estate.mu.Unlock()
	}
	r.link(t, dana)
	return r
}

// factorFlightOf is the factor flight a callback set: the last flight cookie,
// after the one clearing the sign-in's.
func factorFlightOf(rec *httptest.ResponseRecorder) string {
	var last string
	for _, c := range rec.Result().Cookies() {
		if c.Name == flightCookie {
			last = c.Value
		}
	}
	return last
}

// presentFactor posts a code with the factor flight, as the sign-in screen does.
func (r *issuerRig) presentFactor(t *testing.T, flight, code string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, auth.PathAuthOIDCFactor,
		strings.NewReader(`{"code":"`+code+`"}`))
	req.RemoteAddr = "203.0.113.9:4711"
	if flight != "" {
		req.AddCookie(&http.Cookie{Name: flightCookie, Value: flight})
	}
	rec := httptest.NewRecorder()
	r.handler.ServeHTTP(rec, req)
	return rec
}

func (r *issuerRig) startCount() int {
	r.estate.mu.Lock()
	defer r.estate.mu.Unlock()
	return len(r.estate.starts)
}

// WHO IS ASKED: nobody under none, an administrator and not a member under
// admins, everybody under everyone. Asked, the issuer's sign-in opens no
// session; the code then opens the issuer's session, under the issuer's own
// session, stepped up now. The issuer's `amr` claims a factor on every token
// the test issuer mints and changes nothing. Mutation: open the session
// before asking, or ask nobody, and a row goes red.
func TestAnIssuersSignInAsksTheEnginesOwnFactorWhereTheCompanySays(t *testing.T) {
	for _, c := range []struct {
		name   string
		policy config.IssuerSecondFactor
		admin  bool
		asked  bool
	}{
		{"none asks an administrator nothing", config.IssuerFactorNone, true, false},
		{"admins asks an administrator", config.IssuerFactorAdmins, true, true},
		{"admins asks a member nothing", config.IssuerFactorAdmins, false, false},
		{"everyone asks a member", config.IssuerFactorEveryone, false, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := factorRig(t, c.policy, c.admin)
			rec := r.signIn(t, dana)
			screen, outcome := landedOn(t, rec)
			if !c.asked {
				if screen != "/dashboard#/" || r.startCount() != 1 {
					t.Fatalf("landed on %q (%q) with %d sessions, want signed in", screen, outcome, r.startCount())
				}
				return
			}
			if outcome != "issuer_second_factor" || r.startCount() != 0 {
				t.Fatalf("landed on %q (%q) with %d sessions, want the factor asked and none opened",
					screen, outcome, r.startCount())
			}
			answer := r.presentFactor(t, factorFlightOf(rec), appCode(t, clock))
			if answer.Code != http.StatusOK || r.startCount() != 1 {
				t.Fatalf("the code answered %d (%s) with %d sessions, want one session", answer.Code,
					answer.Body, r.startCount())
			}
			r.estate.mu.Lock()
			start := r.estate.starts[0]
			r.estate.mu.Unlock()
			if start.IssuerSession == "" || start.ProvedAt.IsZero() {
				t.Errorf("opened %+v, want it under the issuer's session and proved now", start)
			}
			if bearer := bearerOf(t, r, answer); !bearer.Issuer {
				t.Errorf("the session's bearer is %+v, want it marked as the issuer's", bearer)
			}
		})
	}
}

// A PERSON ASKED A FACTOR THEY DO NOT HOLD IS REFUSED AND TOLD WHY, with no
// session: the issuer's word never stands in for it. Mutation: sign them in
// on the issuer's sign-in alone and a session opens.
func TestAnIssuersSignInWithNoFactorToAskIsRefusedAndSaysWhy(t *testing.T) {
	r := factorRig(t, config.IssuerFactorEveryone, false)
	passwordOnly(r.estate)
	if _, outcome := landedOn(t, r.signIn(t, dana)); outcome != "issuer_second_factor_missing" ||
		r.startCount() != 0 {
		t.Errorf("landed naming %q with %d sessions, want issuer_second_factor_missing and none",
			outcome, r.startCount())
	}
}

// THE CODE IS THE ENGINE'S, CHECKED AS A SIGN-IN'S IS: a wrong one opens
// nothing and leaves the flight for another try, no flight opens nothing, and
// a flight of another purpose is no factor's. Mutation: skip the code check,
// or accept any flight, and a session opens.
func TestAnIssuersFactorOpensNothingWithoutTheRightCodeAndItsFlight(t *testing.T) {
	r := factorRig(t, config.IssuerFactorEveryone, false)
	flight := factorFlightOf(r.signIn(t, dana))
	if rec := r.presentFactor(t, flight, "000000"); rec.Code != http.StatusUnauthorized || r.startCount() != 0 {
		t.Errorf("a wrong code answered %d with %d sessions, want 401 and none", rec.Code, r.startCount())
	}
	if rec := r.presentFactor(t, "", appCode(t, clock)); rec.Code != http.StatusUnauthorized || r.startCount() != 0 {
		t.Errorf("no flight answered %d with %d sessions, want 401 and none", rec.Code, r.startCount())
	}
	// A LINK'S FLIGHT NAMES THE PERSON TOO, and is no proof of an issuer's
	// sign-in: only a factor flight is.
	_, linkFlight := r.start(t, authapi.PathAuthOIDCLink, "", r.issuerSession(t, false, false, clock))
	before := r.startCount()
	if rec := r.presentFactor(t, linkFlight, appCode(t, clock)); rec.Code != http.StatusUnauthorized ||
		r.startCount() != before {
		t.Errorf("a link's flight answered %d with %d sessions, want 401 and none opened", rec.Code,
			r.startCount()-before)
	}
	if rec := r.presentFactor(t, flight, appCode(t, clock)); rec.Code != http.StatusOK ||
		r.startCount() != before+1 {
		t.Errorf("the right code after a wrong one answered %d (%s), want the session", rec.Code, rec.Body)
	}
}
