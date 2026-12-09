package queries_test

import (
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/config"
)

// THE ISSUER'S SIGN-IN CHOICES ARE ANSWERED WITH THE NODE THAT ENFORCES THEM:
// the company's value and default as rows a screen changes in place, every value
// they may take, the node's limits, and what the node enforces, which on a node
// with no issuer lets every password in. Mutation: answer the company's value
// as enforced, or drop the issuer check, and a row fails.
func TestTheIssuersSignInChoicesAreAnsweredWithTheNodeThatEnforcesThem(t *testing.T) {
	t.Parallel()
	company := &config.Company{Name: "Acme", SignIn: config.SignIn{
		PasswordSignIn: config.PasswordEveryone,
	}}
	issuer := &config.APIAuth{
		OIDC:   config.APIOIDC{Issuer: "https://id.example.com", ClientID: "acme"},
		Limits: config.SignInLimits{PasswordSignIn: config.PasswordAdmins, IssuerSecondFactor: config.IssuerFactorAdmins},
	}
	got := queries.SignInPolicyOf("node-a", issuer, company)
	if !got.IssuerSignIn || got.Policy.PasswordSignIn != config.PasswordAdmins ||
		got.Policy.IssuerSecondFactor != config.IssuerFactorAdmins {
		t.Errorf("a node with an issuer answers %t enforcing %+v, want admins for both",
			got.IssuerSignIn, got.Policy)
	}
	if got.Limits.PasswordSignIn != config.PasswordAdmins || got.Limits.IssuerSecondFactor != config.IssuerFactorAdmins {
		t.Errorf("the limits read %+v, want the node's", got.Limits)
	}
	rows := map[string]queries.SettingRow{}
	for _, r := range got.IssuerSettings {
		rows[r.Key] = r
	}
	password, factor := rows[config.SignInPasswordSignInKey], rows[config.SignInIssuerFactorKey]
	if password.Kind != queries.SettingChoice || password.Value != "everyone" || password.Default != "admins" ||
		!password.Set || !slices.Equal(password.Choices, []string{"everyone", "admins", "off"}) {
		t.Errorf("the password row is %+v, want the company's everyone, set, of three choices", password)
	}
	if factor.Value != "none" || factor.Default != "none" || factor.Set ||
		!slices.Equal(factor.Choices, []string{"none", "admins", "everyone"}) {
		t.Errorf("the factor row is %+v, want the unset none of three choices", factor)
	}
	plain := queries.SignInPolicyOf("node-a", &config.APIAuth{}, company)
	if plain.IssuerSignIn || plain.Policy.PasswordSignIn != config.PasswordEveryone {
		t.Errorf("a node with no issuer answers %t enforcing %q, want false and everyone",
			plain.IssuerSignIn, plain.Policy.PasswordSignIn)
	}
}
