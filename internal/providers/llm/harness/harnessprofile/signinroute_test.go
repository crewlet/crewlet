package harnessprofile

import (
	"slices"
	"testing"
)

// WHAT AN AGENT'S VARIABLES ARE TO THE TABLE where a name alone would mislead: an
// address an override adds to identity_env is of no route and so of every sign-in
// of a harness of one vendor, and an address named like a credential signs nothing
// in, also where the entry sets it too.
//
// Mutations, each red: read the addresses off the routes alone; count every
// credential-named variable the entry sets as a sign-in.
func TestAnAddressIsReadAsOneWhateverItIsNamed(t *testing.T) {
	t.Parallel()
	const gateway = "COMPANY_GATEWAY_URL"
	claude := mustBuiltin(t, "claude-code")
	claude.IdentityEnv = append(slices.Clone(claude.IdentityEnv), gateway)
	own := map[string]string{gateway: "https://gateway.example.com", "ANTHROPIC_API_KEY": "agents-key"}
	uses := claude.SignIns(own, nil, "some-model")
	if got := uses.Addresses(); !slices.Equal(got, []string{gateway}) {
		t.Errorf("the agent's addresses = %v, want %s", got, gateway)
	}
	if got := uses.AddressesOf("ANTHROPIC_API_KEY"); !slices.Equal(got, []string{gateway}) {
		t.Errorf("the addresses of the agent's key = %v, want %s", got, gateway)
	}

	pi := mustBuiltin(t, "pi")
	host := map[string]string{"KIMI_OAUTH_HOST": "https://auth.example.com"}
	if !IsCredentialName("KIMI_OAUTH_HOST") {
		t.Fatal("KIMI_OAUTH_HOST is not named like a credential, so this case holds nothing")
	}
	if got := pi.SignIns(host, host, "some-model").Own(); len(got) > 0 {
		t.Errorf("an address is read as the agent's own sign-in: %v", got)
	}
}

// A CLOUD'S OWN KEY SIGNS A HARNESS IN WHERE ITS ROUTE IS ON, and is a tool's
// variable where it is not.
//
// Mutations, each red: leave the routes out of the names; count one switched off.
func TestACloudsKeySignsInOnlyWhereItsRouteIsOn(t *testing.T) {
	t.Parallel()
	claude := mustBuiltin(t, "claude-code")
	const key = "AWS_BEARER_TOKEN_BEDROCK"
	for value, want := range map[string]bool{"1": true, "true": true, "0": false, "": false} {
		names := claude.CredentialEnvNames(map[string]string{"CLAUDE_CODE_USE_BEDROCK": value, key: "company-key"})
		if slices.Contains(names, key) != want {
			t.Errorf("with the switch %q, %s signs the harness in: %v, want %v", value, key, !want, want)
		}
	}
}

func mustBuiltin(t *testing.T, name string) Profile {
	t.Helper()
	p, ok := Builtin(name)
	if !ok {
		t.Fatalf("no profile %q", name)
	}
	return p
}
