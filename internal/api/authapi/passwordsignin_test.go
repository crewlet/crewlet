package authapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/api/authapi"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iam/session"
	"github.com/crewlet/crewlet/internal/iamdomain"
)

// THE COMPANY'S password_sign_in DECIDES WHO STILL SIGNS IN WITH A PASSWORD
// ON A NODE WITH AN ISSUER (ADR-0185).

// policyRig is an issuer rig whose company sets password_sign_in to p, its
// person an administrator where asked. The second factor is optional, so only
// the policy can restrict a session.
func policyRig(t *testing.T, p config.PasswordSignIn, admin bool,
	replace func(*authapi.Options)) *issuerRig {

	t.Helper()
	r := newIssuerRig(t, func(o *authapi.Options) {
		o.SignIn = func() config.SignInPolicy {
			policy := config.DefaultSignInPolicy()
			policy.SecondFactor = iam.SecondFactorOptional
			policy.PasswordSignIn = p
			return policy
		}
		if replace != nil {
			replace(o)
		}
	})
	if admin {
		r.estate.mu.Lock()
		r.estate.person.Grants = []iam.Grant{iam.GrantAdmin}
		r.estate.mu.Unlock()
	}
	return r
}

// credentials is a sign-in's or a step-up's body for the rig's person.
func credentials(pass, code string) string {
	body, _ := json.Marshal(map[string]string{"login": "jane.doe", "password": pass, "code": code})
	return string(body)
}

// WHO SIGNS IN WITH A PASSWORD: everyone under everyone, an administrator under
// admins, nobody under off. A refusal is said once the password proved itself,
// with or without the code, and opens nothing; a wrong password hears the one
// refusal every failed sign-in hears, so the policy's code is no oracle.
// Mutation: drop the check from Login and the refused rows sign in; check
// before the password and the wrong password's row names the policy.
func TestAPasswordSignInIsHeldToTheCompanysPasswordSignIn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		policy  config.PasswordSignIn
		admin   bool
		allowed bool
	}{
		{"everyone lets a member in", config.PasswordEveryone, false, true},
		{"admins lets an administrator in", config.PasswordAdmins, true, true},
		{"admins refuses a member", config.PasswordAdmins, false, false},
		{"off refuses an administrator", config.PasswordOff, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := policyRig(t, tc.policy, tc.admin, nil)
			rec := r.post(t, auth.PathAuthLogin, credentials(password, appCode(t, clock)), "")
			if tc.allowed {
				if rec.Code != http.StatusOK || r.startCount() != 1 {
					t.Fatalf("answered %d (%s) with %d sessions, want signed in", rec.Code, rec.Body,
						r.startCount())
				}
				return
			}
			for _, code := range []string{appCode(t, clock), ""} {
				rec := r.post(t, auth.PathAuthLogin, credentials(password, code), "")
				if rec.Code != http.StatusForbidden ||
					codeOf(t, rec) != "issuer_sign_in_required" {
					t.Errorf("with code %q answered %d (%s), want 403 issuer_sign_in_required",
						code, rec.Code, rec.Body)
				}
			}
			if r.startCount() != 0 {
				t.Errorf("opened %d sessions, want none", r.startCount())
			}
			wrong := r.post(t, auth.PathAuthLogin, credentials("not-the-passphrase-at-all", ""), "")
			if wrong.Code != http.StatusUnauthorized || codeOf(t, wrong) != "sign_in_refused" {
				t.Errorf("a wrong password answered %d (%s), want the generic refusal", wrong.Code, wrong.Body)
			}
		})
	}
}

// A PASSWORD THE COMPANY REFUSES ONLY SETS UP THE SECOND FACTOR: a person who
// holds none (an administrator's one-time link set their password) gets the
// session that may only enrol, and the enrolment ends it, answering the first
// recovery codes and no session; the person signs in through the issuer next.
// The control lets passwords in and opens a whole session.
// Mutation: open the whole session, or replace the restricted one on
// enrolment, and the off row reaches /iam or keeps a cookie.
func TestAPasswordTheCompanyRefusesOnlySetsUpTheSecondFactor(t *testing.T) {
	t.Parallel()
	t.Run("off", func(t *testing.T) {
		t.Parallel()
		r := policyRig(t, config.PasswordOff, true, nil)
		passwordOnly(r.estate)
		signedIn, first := send(t, r.handler, http.MethodPost, auth.PathAuthLogin,
			credentials(password, ""), "")
		if signedIn.Code != http.StatusOK || first == "" ||
			statusOf(signedIn) != "second_factor_enrolment_required" {
			t.Fatalf("the sign-in answered %d (%s), want the session that may only enrol",
				signedIn.Code, signedIn.Body)
		}
		if rec, _ := send(t, r.handler, http.MethodGet, "/iam/people", "", first); rec.Code != http.StatusForbidden {
			t.Errorf("the restricted session reached /iam/people (%d)", rec.Code)
		}
		enrolled := enrol(t, r, first)
		if cleared := cookieOf(enrolled, session.HostCookieName); cleared == nil || cleared.Value != "" {
			t.Errorf("the enrolment set %+v, want the session cookie cleared", cleared)
		}
		var answer struct {
			Status        string
			Session       *struct{ Status string }
			RecoveryCodes []string `json:"recovery_codes"`
		}
		_ = json.Unmarshal(enrolled.Body.Bytes(), &answer)
		if answer.Status != "enrolled" || answer.Session != nil || len(answer.RecoveryCodes) != 10 {
			t.Errorf("the enrolment answered %s, want enrolled, ten codes and no session", enrolled.Body)
		}
		r.estate.mu.Lock()
		starts, closes := len(r.estate.starts), slices.Clone(r.estate.closes)
		r.estate.mu.Unlock()
		if starts != 1 || len(closes) != 1 {
			t.Errorf("opened %d and closed %d sessions, want the restricted one opened and closed",
				starts, len(closes))
		}
		if rec, _ := send(t, r.handler, http.MethodGet, auth.PathAuthSession, "", first); rec.Code != http.StatusUnauthorized {
			t.Errorf("the restricted session still answers (%d) after the enrolment ended it", rec.Code)
		}
	})
	t.Run("everyone (the control)", func(t *testing.T) {
		t.Parallel()
		r := policyRig(t, config.PasswordEveryone, false, nil)
		passwordOnly(r.estate)
		signedIn, _ := send(t, r.handler, http.MethodPost, auth.PathAuthLogin, credentials(password, ""), "")
		if signedIn.Code != http.StatusOK || statusOf(signedIn) != "signed_in" {
			t.Errorf("the sign-in answered %d (%s), want a whole session", signedIn.Code, signedIn.Body)
		}
	})
}

// A STEP-UP WITH A PASSWORD IS HELD TO THE SAME RULE: a password session opened
// before the company turned passwords off confirms nothing with one. Its
// person signs in through the issuer instead.
// Mutation: drop the check from the step-up and the off row is served.
func TestAPasswordStepUpIsHeldToTheCompanysPasswordSignIn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		policy config.PasswordSignIn
		want   int
	}{
		{config.PasswordEveryone, http.StatusOK},
		{config.PasswordOff, http.StatusForbidden},
	} {
		r := policyRig(t, tc.policy, false, nil)
		cookie := r.issuerSession(t, false, false, clock.Add(-2*time.Hour))
		rec := r.post(t, auth.PathAuthStepUp, credentials(password, appCode(t, clock)), cookie)
		if rec.Code != tc.want {
			t.Errorf("under %s a password step-up answered %d (%s), want %d", tc.policy, rec.Code,
				rec.Body, tc.want)
		}
	}
}

// AN INVITATION THE COMPANY JOINS THROUGH ITS ISSUER ASKS NO PASSWORD: its view
// says how the person may join, and a redemption with a password is refused
// before anything is written. An invitation to an administrator's seat under
// admins may still set one.
// Mutation: drop the redemption's check and the member's row creates a
// person; report the view off the node alone and the admin row says no.
func TestAnInvitationTheCompanyJoinsThroughItsIssuerAsksNoPassword(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		policy   config.PasswordSignIn
		grants   []iam.Grant
		password bool
	}{
		{"off refuses a member's password", config.PasswordOff, nil, false},
		{"admins refuses a member's password", config.PasswordAdmins, nil, false},
		{"admins lets an administrator set one", config.PasswordAdmins, []iam.Grant{iam.GrantAdmin}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := policyRig(t, tc.policy, false, func(o *authapi.Options) {
				o.Directory = grantedInvitation{invitedEstate{o.Directory.(*estate)}, tc.grants}
				o.Sealer = stubSealer{address: "dana@example.com"}
			})
			req := httptest.NewRequest(http.MethodGet, "/auth/invite/"+invitationID, nil)
			req.Header.Set(authapi.InviteSecretHeader, invitationSecret)
			req.RemoteAddr = "203.0.113.9:4711"
			view := httptest.NewRecorder()
			r.handler.ServeHTTP(view, req)
			var shown struct {
				Password     bool `json:"password"`
				IssuerSignIn bool `json:"issuer_sign_in"`
			}
			if err := json.Unmarshal(view.Body.Bytes(), &shown); err != nil || view.Code != http.StatusOK {
				t.Fatalf("the view answered %d (%s)", view.Code, view.Body)
			}
			if shown.Password != tc.password || !shown.IssuerSignIn {
				t.Errorf("the view says password %t and issuer %t, want %t and true",
					shown.Password, shown.IssuerSignIn, tc.password)
			}
			body, _ := json.Marshal(map[string]string{"secret": invitationSecret,
				"login": "dana.lee", "name": "Dana Lee", "password": "another-long-passphrase"})
			rec := r.post(t, "/auth/invite/"+invitationID, string(body), "")
			r.estate.mu.Lock()
			redeemed := len(r.estate.redemptions)
			r.estate.mu.Unlock()
			switch {
			case tc.password && (rec.Code != http.StatusOK || redeemed != 1):
				t.Errorf("answered %d (%s) with %d redemptions, want one", rec.Code, rec.Body, redeemed)
			case !tc.password && (rec.Code != http.StatusForbidden || redeemed != 0 ||
				codeOf(t, rec) != "issuer_sign_in_required"):
				t.Errorf("answered %d (%s) with %d redemptions, want 403 and none", rec.Code, rec.Body, redeemed)
			}
		})
	}
}

// grantedInvitation is the invited estate's invitation carrying grants.
type grantedInvitation struct {
	invitedEstate
	grants []iam.Grant
}

func (g grantedInvitation) InvitationByID(ctx context.Context, id string) (iamdomain.InvitationRow, error) {
	row, err := g.invitedEstate.InvitationByID(ctx, id)
	row.Grants = g.grants
	return row, err
}

// WHAT A SIGN-IN PAGE AND A RESET LINK ARE TOLD: /auth/config says whom the
// company lets in with a password, and a reset link's view whether its own
// person may sign in with the password it sets.
// Mutation: report a constant, or the node's posture alone, and a row fails.
func TestTheSignInPageAndAResetLinkSayWhoSignsInWithAPassword(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		policy   config.PasswordSignIn
		admin    bool
		password bool
	}{
		{config.PasswordEveryone, false, true},
		{config.PasswordAdmins, false, false},
		{config.PasswordAdmins, true, true},
		{config.PasswordOff, true, false},
	} {
		r := policyRig(t, tc.policy, tc.admin, nil)
		rec, _ := send(t, r.handler, http.MethodGet, auth.PathAuthConfig, "", "")
		var posture struct {
			PasswordSignIn string `json:"password_sign_in"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &posture); err != nil || posture.PasswordSignIn != string(tc.policy) {
			t.Errorf("/auth/config says %q (%s), want %q", posture.PasswordSignIn, rec.Body, tc.policy)
		}
		id, secret := withResetLink(t, r.estate, nil)
		view := viewReset(t, r.handler, id, secret)
		var shown struct {
			Password bool `json:"password"`
		}
		if err := json.Unmarshal(view.Body.Bytes(), &shown); err != nil || shown.Password != tc.password {
			t.Errorf("under %s an admin %t's reset view says password %t (%s), want %t",
				tc.policy, tc.admin, shown.Password, view.Body, tc.password)
		}
	}
	plain := guarded(t, newSignInRig(t))
	rec, _ := send(t, plain, http.MethodGet, auth.PathAuthConfig, "", "")
	if !strings.Contains(rec.Body.String(), `"password_sign_in":"everyone"`) {
		t.Errorf("a node with no issuer says %s, want everyone", rec.Body)
	}
}
