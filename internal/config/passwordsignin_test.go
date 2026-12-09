package config_test

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
)

// WHOM sign_in.password_sign_in LETS IN (ADR-0185): everybody under everyone,
// a person holding admin under admins, nobody under off; unset is admins; and a
// value this build does not know, read off a newer peer's document, lets nobody
// in and is reported as off. Mutation: read an unknown value as everyone, or
// default to everyone, and a row fails.
func TestThePasswordSignInLetsInWhomItsValueNames(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		value         config.PasswordSignIn
		admin, member bool
	}{
		{config.PasswordEveryone, true, true},
		{config.PasswordAdmins, true, false},
		{config.PasswordOff, false, false},
		{"newer", false, false},
	} {
		if got := tc.value.Allows(true); got != tc.admin {
			t.Errorf("%q lets an administrator in: %v, want %v", tc.value, got, tc.admin)
		}
		if got := tc.value.Allows(false); got != tc.member {
			t.Errorf("%q lets a member in: %v, want %v", tc.value, got, tc.member)
		}
	}
	if got := (config.SignIn{}).Policy().PasswordSignIn; got != config.PasswordAdmins {
		t.Errorf("an unset password_sign_in reads as %q, want admins", got)
	}
	if got := (config.SignIn{PasswordSignIn: "newer"}).Policy().PasswordSignIn; got != config.PasswordOff {
		t.Errorf("an unknown password_sign_in reads as %q, want off", got)
	}
	c, err := signInCompany(t, "password_sign_in", "off")
	if err != nil || c.SignIn.Policy().PasswordSignIn != config.PasswordOff {
		t.Errorf("password_sign_in: off reads as %v (%v)", c.SignIn.Policy().PasswordSignIn, err)
	}
	_, err = signInCompany(t, "password_sign_in", "owners")
	if problems := config.Problems(err); len(problems) != 1 ||
		problems[0].Path != config.SignInPasswordSignInKey {
		t.Errorf("an unknown value answered %+v, want one refusal at its path", problems)
	}
}

// THE NODE'S LIMIT IS THE MOST IT ALLOWS: the policy a node enforces lets in no
// more than api.auth.limits.password_sign_in, a write letting in more is
// refused saying whom the node lets in, and letting more people in warns.
// Mutation: hold to the company's value alone, or compare the ranks the wrong
// way, and a row fails.
func TestThePasswordSignInIsHeldToTheNodesLimit(t *testing.T) {
	t.Parallel()
	limits := config.SignInLimits{PasswordSignIn: config.PasswordAdmins}
	everyone, _ := signInCompany(t, "password_sign_in", "everyone")
	off, _ := signInCompany(t, "password_sign_in", "off")
	if got := limits.Hold(everyone.SignIn.Policy()).PasswordSignIn; got != config.PasswordAdmins {
		t.Errorf("a company letting everyone in on a node allowing admins is held to %q", got)
	}
	if got := limits.Hold(off.SignIn.Policy()).PasswordSignIn; got != config.PasswordOff {
		t.Errorf("a company turning passwords off on a node allowing admins is held to %q", got)
	}
	problems := config.Problems(limits.Admit(everyone, off))
	if len(problems) != 1 || problems[0].Path != config.SignInPasswordSignInKey ||
		!strings.Contains(problems[0].Said, "only administrators") {
		t.Errorf("a write past the limit answered %+v, want one refusal naming whom it allows", problems)
	}
	if err := limits.Admit(off, everyone); err != nil {
		t.Errorf("a write within the limit is refused: %v", err)
	}
	warnings := config.SignInWeakens(everyone, off)
	if len(warnings) != 1 || warnings[0].Path != config.SignInPasswordSignInKey ||
		!strings.Contains(warnings[0].Message, "everyone") || warnings[0].Item != "off to everyone" {
		t.Errorf("letting everyone in warned %+v, want one warning naming whom it lets in", warnings)
	}
	if back := config.SignInWeakens(off, everyone); len(back) != 0 {
		t.Errorf("turning passwords off warned %+v", back)
	}
}

// A NODE WITH NO ISSUER LETS EVERY PASSWORD IN, whatever the company or the
// limit says: it has no other way in. With an issuer, the company's value
// stands within the limit, and an unknown limit is refused at start.
// Mutation: drop the issuer check in APIAuth.SignInPolicy and the first case
// locks everybody out of a node with nothing else to sign in with.
func TestANodeWithNoIssuerLetsEveryPasswordIn(t *testing.T) {
	t.Parallel()
	company := &config.Company{SignIn: config.SignIn{PasswordSignIn: config.PasswordOff}}
	plain := config.APIAuth{Limits: config.SignInLimits{PasswordSignIn: config.PasswordOff}}
	if got := plain.SignInPolicy(company).PasswordSignIn; got != config.PasswordEveryone {
		t.Errorf("a node with no issuer enforces password_sign_in %q, want everyone", got)
	}
	issuer := config.APIAuth{OIDC: config.APIOIDC{Issuer: "https://id.example.com", ClientID: "acme"}}
	if got := issuer.SignInPolicy(nil).PasswordSignIn; got != config.PasswordAdmins {
		t.Errorf("a node with an issuer and no company enforces %q, want the default admins", got)
	}
	if got := issuer.SignInPolicy(company).PasswordSignIn; got != config.PasswordOff {
		t.Errorf("a node with an issuer enforces %q, want the company's off", got)
	}
	issuer.Limits.PasswordSignIn = config.PasswordAdmins
	everyone := &config.Company{SignIn: config.SignIn{PasswordSignIn: config.PasswordEveryone}}
	if got := issuer.SignInPolicy(everyone).PasswordSignIn; got != config.PasswordAdmins {
		t.Errorf("a node limiting to admins enforces %q for a company letting everyone in", got)
	}
}
