package config_test

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
)

// WHOM sign_in.issuer_second_factor ASKS (ADR-0185): nobody under none, a
// person holding admin under admins, everybody under everyone; and a value
// this build does not know, read off a newer peer's document, asks everybody.
// Mutation: read an unknown value as none and the last row asks nobody.
func TestTheIssuerSecondFactorAsksWhomItsValueNames(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		value         config.IssuerSecondFactor
		admin, member bool
	}{
		{"", false, false},
		{config.IssuerFactorNone, false, false},
		{config.IssuerFactorAdmins, true, false},
		{config.IssuerFactorEveryone, true, true},
		{"newer", true, true},
	} {
		if got := tc.value.Asks(true); got != tc.admin {
			t.Errorf("%q asks an administrator: %v, want %v", tc.value, got, tc.admin)
		}
		if got := tc.value.Asks(false); got != tc.member {
			t.Errorf("%q asks a member: %v, want %v", tc.value, got, tc.member)
		}
	}
	c, err := signInCompany(t, "issuer_second_factor", "admins")
	if err != nil || c.SignIn.Policy().IssuerSecondFactor != config.IssuerFactorAdmins {
		t.Errorf("issuer_second_factor: admins reads as %v (%v)", c.SignIn.Policy().IssuerSecondFactor, err)
	}
	_, err = signInCompany(t, "issuer_second_factor", "owners")
	if problems := config.Problems(err); len(problems) != 1 ||
		problems[0].Path != config.SignInIssuerFactorKey {
		t.Errorf("an unknown value answered %+v, want one refusal at its path", problems)
	}
}

// THE NODE'S LIMIT IS A FLOOR: the policy a node enforces asks at least whom
// api.auth.limits.issuer_second_factor names, a write asking fewer is refused
// saying so, and lowering the company's value warns. Mutation: hold to the
// company's value alone, or compare the ranks the wrong way, and a row fails.
func TestTheIssuerSecondFactorIsHeldToTheNodesFloor(t *testing.T) {
	t.Parallel()
	limits := config.SignInLimits{IssuerSecondFactor: config.IssuerFactorAdmins}
	none, _ := signInCompany(t, "issuer_second_factor", "none")
	everyone, _ := signInCompany(t, "issuer_second_factor", "everyone")
	if got := limits.Hold(none.SignIn.Policy()).IssuerSecondFactor; got != config.IssuerFactorAdmins {
		t.Errorf("a company asking nobody on a node asking admins is held to %q", got)
	}
	if got := limits.Hold(everyone.SignIn.Policy()).IssuerSecondFactor; got != config.IssuerFactorEveryone {
		t.Errorf("a company asking everyone on a node asking admins is held to %q", got)
	}
	problems := config.Problems(limits.Admit(none, everyone))
	if len(problems) != 1 || problems[0].Path != config.SignInIssuerFactorKey ||
		!strings.Contains(problems[0].Said, "administrators") {
		t.Errorf("a write below the floor answered %+v, want one refusal naming the floor", problems)
	}
	if err := limits.Admit(everyone, none); err != nil {
		t.Errorf("a write above the floor is refused: %v", err)
	}
	warnings := config.SignInWeakens(none, everyone)
	if len(warnings) != 1 || warnings[0].Path != config.SignInIssuerFactorKey ||
		!strings.Contains(warnings[0].Message, "everyone") {
		t.Errorf("lowering it warned %+v, want one warning naming whom it stops asking", warnings)
	}
	if back := config.SignInWeakens(everyone, none); len(back) != 0 {
		t.Errorf("raising it warned %+v", back)
	}
}
