package authapi_test

import (
	"encoding/json"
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
// vouched for, the credential the gesture itself just set (whose record the
// open then waits for), or the session it carries on. Mutation: leave the
// factor out of any row's proof, name the replaced password after a change, or
// drop where a redemption or an enrolment landed, and its row goes red.
func TestEveryWayInStatesWhatItProved(t *testing.T) {
	t.Parallel()
	type opened = iamdomain.SessionStart
	proof := func(p iamdomain.SessionProof) opened { return opened{Proof: p} }
	landedAt := func(p iamdomain.SessionProof, seq uint64) opened {
		return opened{Proof: p, After: statelog.Position{Stream: "CREWLET_IAM_LOG", Seq: seq}}
	}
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
			secret, err := credential.NewTOTPSecret()
			if err != nil {
				t.Fatal(err)
			}
			code, err := credential.TOTPCode(secret, credential.TOTPStep(clock))
			if err != nil {
				t.Fatal(err)
			}
			body, _ := json.Marshal(map[string]string{"secret": secret, "code": code})
			r.post(t, "/auth/totp", string(body), restricted)
			held := r.estate.person.Credentials
			return r.estate.lastStart(t), landedAt(iamdomain.SessionProof{
				Continues: &iamdomain.Counters{}, Factor: held[len(held)-1].ID}, 10)
		}},
		{"an invitation", func(t *testing.T) (opened, opened) {
			r := newSignInRigWith(t, invited)
			mux := http.NewServeMux()
			r.svc.Routes(mux)
			redeem(t, mux, "dana.sre")
			if len(r.estate.redemptions) != 1 || r.estate.redemptions[0].Password.ID == "" {
				t.Fatalf("redeemed %+v, want one password under its own id", r.estate.redemptions)
			}
			return r.estate.lastStart(t), landedAt(iamdomain.SessionProof{
				Password: r.estate.redemptions[0].Password.ID}, 12)
		}},
		{"an invitation through the issuer", func(t *testing.T) (opened, opened) {
			r := newIssuerRig(t, invited)
			where, flight := r.start(t, auth.PathAuthOIDCStart, `{"invitation":{"id":"`+
				invitationID+`","secret":"`+invitationSecret+`","login":"dana.lee","name":"Dana Lee"}}`, "")
			back, err := r.issuer.Authorize(where, dana)
			if err != nil {
				t.Fatalf("authorize: %v", err)
			}
			r.returned(t, url.Values{"code": {back.Code}, "state": {back.State}}, flight, "")
			return r.estate.lastStart(t), landedAt(iamdomain.SessionProof{
				Issuer: r.blindOf(t, issuerClient, dana)}, 12)
		}},
		{"the issuer", func(t *testing.T) (opened, opened) {
			r := newIssuerRig(t, nil)
			r.link(t, dana)
			r.signIn(t, dana)
			return r.estate.lastStart(t), proof(iamdomain.SessionProof{
				Issuer: r.blindOf(t, issuerClient, dana)})
		}},
		{"the issuer and an app code", func(t *testing.T) (opened, opened) {
			r := factorRig(t, config.IssuerFactorEveryone, false)
			r.presentFactor(t, factorFlightOf(r.signIn(t, dana)), appCode(t, clock))
			return r.estate.lastStart(t), proof(iamdomain.SessionProof{
				Issuer: r.blindOf(t, issuerClient, dana), Factor: "app"})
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
			if got.After != want.After {
				t.Errorf("the session waits for %v, want %v", got.After, want.After)
			}
		})
	}
}

// A SESSION THAT CARRIES ANOTHER ON STATES WHERE THAT ONE WAS OPENED, off its
// signed bearer: what has ended it since ends the proof. Mutation: state the
// counters as they stand now and a session signed out everywhere is confirmed.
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
// that was to replace another. No cookie, and nothing announced. Mutation: read
// [iamdomain.ErrProofOver] as any other error and every row is a 503.
func TestAProofThatIsOverIsTheWayInsOwnRefusal(t *testing.T) {
	t.Parallel()
	over := map[string]error{"OpenSession": iamdomain.ErrProofOver}
	spend := map[string]error{"SpendSecondFactor": iamdomain.ErrProofOver}
	for _, tc := range []struct {
		name string
		does func(t *testing.T) (*signInRig, *httptest.ResponseRecorder)
		code httpjson.Code
	}{
		{"a sign-in", func(t *testing.T) (*signInRig, *httptest.ResponseRecorder) {
			r := newSignInRig(t)
			r.estate.refuse = over
			return r, r.signIn(t, "jane.doe", password, appCode(t, clock))
		}, httpjson.CodeSignInRefused},
		{"a sign-in's code, its person suspended since", func(t *testing.T) (*signInRig, *httptest.ResponseRecorder) {
			r := newSignInRig(t)
			r.estate.refuse = spend
			return r, r.signIn(t, "jane.doe", password, appCode(t, clock))
		}, httpjson.CodeSignInRefused},
		{"a step-up", func(t *testing.T) (*signInRig, *httptest.ResponseRecorder) {
			r := newStepUpRig(t, session.RowValid)
			r.estate.refuse = over
			return r.signInRig, r.stepUp(t)
		}, httpjson.CodeSessionRevoked},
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
			if emitted, _ := r.audit.snapshot(); len(emitted) != 0 {
				t.Errorf("announced %v", emitted)
			}
		})
	}
}
