package config

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

// remoteCompany is a company whose one seat runs its executor on entry, with
// the catalogue sandbox.
func remoteCompany(sandbox, entry string) string {
	return "name: Acme\nproviders:\n  sandbox:\n" + sandbox + "  llm:\n    main: " + entry +
		"\nroles:\n  - name: SWE\n    llm: main\n"
}

const (
	remoteBlock = "    remote:\n      url: https://boxes.example.com\n      token: ${BOX_SERVICE_TOKEN}\n"
	keyedRemote = "{model: sonnet, run_in: remote, auth: {mode: api-key, api_key: \"${ANTHROPIC_API_KEY}\"}}"
)

// A REMOTE CATALOGUE RUNS a seat whose entry signs in with a key, and serves
// the remote cell alone.
func TestARemoteCatalogueRunsAKeyedEntry(t *testing.T) {
	t.Parallel()
	c, err := ParseCompany([]byte(remoteCompany(remoteBlock, keyedRemote)))
	if err != nil {
		t.Fatalf("refused:\n%v", err)
	}
	if cells := c.Providers.Sandbox.Cells(); !slices.Equal(cells, []Placement{PlacementRemote}) {
		t.Errorf("Cells = %v, want the remote cell alone", cells)
	}
	if _, reached := c.SandboxPlacements()[PlacementRemote]; !reached {
		t.Error("the remote cell is not reached, so no backend would be built for it")
	}
}

// THE BLOCK NAMES A SERVICE IT CAN REACH SAFELY: a URL, https off this host,
// and a token. Each refused at its own line.
func TestARemoteBlockIsHeldToItsService(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, block, path, says string }{
		{"no url", "    remote:\n      token: ${T}\n", "providers.sandbox.remote.url", "required"},
		{"plain http to another machine", "    remote:\n      url: http://boxes.example.com\n      token: ${T}\n",
			"providers.sandbox.remote.url", "https"},
		{"no token", "    remote:\n      url: https://boxes.example.com\n", "providers.sandbox.remote.token", "token"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := rejects(t, remoteCompany(tc.block, keyedRemote), tc.path)
			if !strings.Contains(err.Error(), tc.says) {
				t.Errorf("the refusal does not say %q:\n%v", tc.says, err)
			}
		})
	}
}

// EACH REACHED CELL NEEDS THE BLOCK THAT SERVES IT, and a remote block no run
// reaches is refused as configuring nothing. Mutation: drop the backend check,
// and a remote entry on a local catalogue validates and fails every launch.
func TestEachReachedCellNeedsTheBlockThatServesIt(t *testing.T) {
	t.Parallel()
	local := "    local: {}\n    default_run_in: direct\n"
	err := rejects(t, remoteCompany(local, keyedRemote), "providers.sandbox.remote")
	if !errors.Is(err, ErrMissing) || !strings.Contains(err.Error(), "providers.llm.main.run_in runs in the remote cell") {
		t.Errorf("a remote entry on a local catalogue = %v, want the remote block missing, naming the entry", err)
	}

	err = rejects(t, remoteCompany(remoteBlock, "{model: sonnet, run_in: direct}"), "providers.sandbox.local")
	if !errors.Is(err, ErrMissing) {
		t.Errorf("a direct entry on a remote catalogue = %v, want the local block missing", err)
	}

	err = rejects(t, remoteCompany(local+remoteBlock, "{model: sonnet}"), "providers.sandbox.remote")
	if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "no executor runs in the remote cell") {
		t.Errorf("a remote block nothing reaches = %v, want a conflict saying so", err)
	}

	err = rejects(t, "name: Acme\nproviders:\n  sandbox:\n    fake: true\n"+remoteBlock+
		"  llm:\n    main: {model: sonnet}\nroles:\n  - name: SWE\n    llm: main\n", "providers.sandbox.fake")
	if !errors.Is(err, ErrConflict) {
		t.Errorf("the double beside a remote block = %v, want a conflict", err)
	}
}

// A LOGIN THIS HOST KEEPS NEVER REACHES A BOX SERVICE: an entry placed in the
// remote cell that signs in with one is refused at its auth.mode. Mutation:
// drop the rule, and the document validates and every launch is refused.
func TestARemoteEntryMaySignInOnlyWithAKey(t *testing.T) {
	t.Parallel()
	err := rejects(t, remoteCompany(remoteBlock, "{model: sonnet, run_in: remote}"), "providers.llm.main.auth.mode")
	if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "never sent to a box service") {
		t.Errorf("a subscription entry in the remote cell = %v, want a conflict saying the login stays here", err)
	}
}
