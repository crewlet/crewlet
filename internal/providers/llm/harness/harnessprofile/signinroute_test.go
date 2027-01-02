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

	const named = "MAKER_OAUTH_HOST"
	if !IsCredentialName(named) {
		t.Fatalf("%s is not named like a credential, so this case holds nothing", named)
	}
	several, err := Load("opencode", map[string]any{"sign_in_routes": []any{
		map[string]any{"id": "maker", "address": []any{named}, "signs": []any{"MAKER_API_KEY"}}}})
	if err != nil {
		t.Fatal(err)
	}
	host := map[string]string{named: "https://auth.example.com"}
	if got := several.SignIns(host, host, "some-model").Own(); len(got) > 0 {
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

// WHAT ONLY MAY SIGN A CLOUD'S CALLS IN IS THE AGENT'S SIGN-IN WHERE THE AGENT
// MEANS THAT CLOUD: by the cloud's address, by its own switch, or in place of the
// same credential of the entry's. A region beside the entry's switch means a tool.
//
// Mutations, each red: count a place beside the entry's switch, or as the address
// of a key that only displaces the entry's; forget the agent's switch; count a
// credential the entry sets to the same value, or one beneath a sign-in of the
// entry's that ranks above it; count a switch that is off.
func TestACloudsOwnKeysAreTheAgentsSignInOnlyWhereItMeansThatCloud(t *testing.T) {
	t.Parallel()
	claude := mustBuiltin(t, "claude-code")
	const on, id, region = "CLAUDE_CODE_USE_BEDROCK", "AWS_ACCESS_KEY_ID", "AWS_REGION"
	bearer := map[string]string{on: "1", "AWS_BEARER_TOKEN_BEDROCK": "company-bearer"}
	keys := map[string]string{on: "1", id: "company-id"}
	for name, tc := range map[string]struct {
		own, entry map[string]string
		want       []string
	}{
		"a region and keys beside the entry's switch": {own: map[string]string{region: "r", id: "tool"}, entry: bearer},
		"the cloud's address": {own: map[string]string{"ANTHROPIC_BEDROCK_BASE_URL": "https://agent.example.com", id: "own"},
			entry: bearer, want: []string{id}},
		"its own switch":             {own: map[string]string{on: "1", id: "own"}, entry: bearer, want: []string{id, on}},
		"the entry's keys, others":   {own: map[string]string{id: "own"}, entry: keys, want: []string{id}},
		"the entry's keys, the same": {own: map[string]string{id: "company-id"}, entry: keys},
		"the entry's keys beneath its bearer": {own: map[string]string{id: "tool"},
			entry: map[string]string{on: "1", id: "company-id", "AWS_BEARER_TOKEN_BEDROCK": "company-bearer"}},
		"a switch that is off":          {own: map[string]string{on: "0"}},
		"off where the entry has it on": {own: map[string]string{on: "0"}, entry: bearer, want: []string{on}},
	} {
		if got := claude.SignIns(tc.own, tc.entry, "some-model").Own(); !slices.Equal(got, tc.want) {
			t.Errorf("%s: the agent's own sign-in is %v, want %v", name, got, tc.want)
		}
	}
	// ANOTHER CLOUD TURNED OFF leaves the entry's on.
	uses := claude.SignIns(map[string]string{"CLAUDE_CODE_USE_VERTEX": "0", region: "r", "AWS_BEARER_TOKEN_BEDROCK": "own"}, bearer, "some-model")
	if got := uses.AddressesOf("AWS_BEARER_TOKEN_BEDROCK"); !slices.Equal(got, []string{region}) {
		t.Errorf("with another cloud turned off, the addresses of the agent's bearer are %v, want %s", got, region)
	}
	// A KEY THAT ONLY DISPLACES THE ENTRY'S goes to no address of the agent's.
	uses = claude.SignIns(map[string]string{region: "r", id: "tool"}, keys, "some-model")
	if got := uses.AddressesOf(id); len(got) != 0 {
		t.Errorf("a tool's key in place of the entry's has the addresses %v, want none", got)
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
