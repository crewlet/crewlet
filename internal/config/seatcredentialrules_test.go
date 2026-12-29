package config_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
)

// EVERY SEAT BLOCK SAYS WHETHER THE AGENT IS ON: it is off until turned on.
func TestASeatBlockWithoutEnabledIsRefused(t *testing.T) {
	t.Parallel()
	err := connected(t, `integrations: {stripe: {settings: {account: acme, secret_key: "${STRIPE_KEY}", live: true}}}
roles:
  - {name: Ada, integrations: {ssh: {level: read}, stripe: {settings: {nickname: ada-bot}}}}
`, true).Validate()
	if got := moduleFaults(err); !errors.Is(err, config.ErrMissing) ||
		!slices.Equal(got, []string{"roles[0].integrations.ssh.enabled", "roles[0].integrations.stripe.enabled"}) {
		t.Fatalf("refused at %q (%v), want both blocks' enabled", got, err)
	}
}

// A SEAT'S CREDENTIAL HAS ONE READER: shared with another seat, refused.
func TestASeatCredentialSharedWithAnotherSeatIsRefused(t *testing.T) {
	t.Parallel()
	err := connected(t, `mcp_servers:
  - {name: weather, command: weather-mcp, shared: false}
roles:
  - {name: Ada, mcp_env: {weather: {KEY: "${WEATHER_KEY}"}}}
  - {name: Bob, mcp_env: {weather: {KEY: "${WEATHER_KEY}"}}}
`, true).Validate()
	if got := moduleFaults(err); !slices.Equal(got, []string{"roles[0]", "roles[1]"}) ||
		!strings.Contains(err.Error(), `also named by seat "ada"`) {
		t.Fatalf("refused at %q: %v, want each seat told of the other", got, err)
	}
}

// ANYWHERE IN A SEAT its own sealed names are readable, and a company
// credential is not. Another seat's are TestAnAgentsSecretAtAModuleIsItsOwn's.
func TestASeatReadsNoCompanyCredential(t *testing.T) {
	t.Parallel()
	reading := func(name string) error {
		return connected(t, `integrations: {stripe: {settings: {account: acme, secret_key: "${STRIPE_KEY}", live: true}}}
roles:
  - name: Ada
    integrations: {stripe: {enabled: true, settings: {nickname: ada-bot}}}
    sandbox: {env: {CHAT_TOKEN: "${`+name+`}"}}
`, true).Validate()
	}
	if err := reading("MODULE_STRIPE__TOKEN__ADA"); err != nil {
		t.Errorf("a seat's own sealed name was refused in its sandbox: %v", err)
	}
	err := reading("STRIPE_KEY")
	if got := moduleFaults(err); !slices.Equal(got, []string{"roles[0]"}) ||
		!strings.Contains(err.Error(), "company integration's credential") {
		t.Errorf("refused at %q: %v, want it said to be the company's", got, err)
	}
}

// signingIn is a company whose agent Ada runs its executor on chain, over the
// entries in llm, is on at Stripe and has box.
func signingIn(t *testing.T, llm, chain, box string) *config.Company {
	t.Helper()
	return connected(t, `integrations: {stripe: {settings: {account: acme, secret_key: "${STRIPE_KEY}", live: true}}}
providers:
  sandbox: {local: {}, default_run_in: direct}
  llm:
`+llm+`
roles:
  - name: Ada
    llm: `+chain+`
    integrations: {stripe: {enabled: true, settings: {nickname: ada-bot}}}
    sandbox:
`+box, true)
}

// copilotEntry is a GitHub Copilot CLI entry, which signs in by GITHUB_TOKEN.
const copilotEntry = `    cp:
      harness: copilot
      model: gpt-5.5
      auth: {mode: env}
      env: {GITHUB_TOKEN: "${COPILOT_KEY}"}
`

// A SEAT'S OWN VENDOR CREDENTIAL NEVER SIGNS ITS EXECUTOR IN: GITHUB_TOKEN set
// to the seat's own token is refused, in its env or a setup step's, where a
// member of its executor chain is Copilot, which signs in by that name. The
// same line beside an entry signed in by another name, and the seat's own model
// key under the same name, pass.
//
// Mutation: drop validateSeatSignIns from validateSeatAccess, and every refusal
// here is accepted.
func TestASeatsToolCredentialNeverSignsItsExecutorIn(t *testing.T) {
	t.Parallel()
	const line = `GITHUB_TOKEN: "${MODULE_STRIPE__TOKEN__ADA}"`
	const claude = `    cc:
      harness: claude-code
      model: sonnet
      auth: {mode: api-key, api_key: "${ANTHROPIC_KEY}"}
`
	for _, tc := range []struct{ name, llm, chain, box, path string }{
		{name: "in its env", llm: copilotEntry, chain: "cp",
			box: "      env: {" + line + "}\n", path: "roles[0].sandbox.env.GITHUB_TOKEN"},
		{name: "in a setup step's env", llm: copilotEntry, chain: "cp",
			box:  "      setup: [{name: gh, env: {" + line + "}}]\n",
			path: "roles[0].sandbox.setup[0].env.GITHUB_TOKEN"},
		{name: "beside a fallback member", llm: claude + copilotEntry, chain: "[cc, cp]",
			box: "      env: {" + line + "}\n", path: "roles[0].sandbox.env.GITHUB_TOKEN"},
	} {
		err := signingIn(t, tc.llm, tc.chain, tc.box).Validate()
		if got := moduleFaults(err); !slices.Equal(got, []string{tc.path}) || !errors.Is(err, config.ErrConflict) ||
			!strings.Contains(err.Error(), "is also how providers.llm.cp, the copilot harness") ||
			!strings.Contains(err.Error(), "Give this agent the stripe tools instead") {
			t.Errorf("%s: refused at %q: %v, want a conflict naming the entry and the app", tc.name, got, err)
		}
	}

	for _, tc := range []struct{ name, llm, box string }{
		{name: "an entry signed in by another name", llm: `    cp:
      harness: opencode
      model: openrouter/qwen
      auth: {mode: env}
      env: {OPENROUTER_API_KEY: "${OPENROUTER_API_KEY}"}
`, box: "      env: {" + line + "}\n"},
		{name: "the seat's own model key", llm: copilotEntry,
			box: `      env: {GITHUB_TOKEN: "${ADA_COPILOT_KEY}"}` + "\n"},
	} {
		if err := signingIn(t, tc.llm, "cp", tc.box).Validate(); err != nil {
			t.Errorf("%s was refused: %v", tc.name, err)
		}
	}
}
