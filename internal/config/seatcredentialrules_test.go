package config

import (
	"errors"
	"strings"
	"testing"
)

// atlassianEngine is a company whose Atlassian organization is on Cloud, which is what
// makes an agent's account there the engine's, and atlassianByHand one whose site is its
// own, where somebody hands each agent's token in.
const (
	atlassianEngine = `
integrations:
  atlassian: {deployment: cloud, org_id: o-1, api_key: "${ATLASSIAN_ORG_KEY}"}
  jira: {url: "https://acme.atlassian.net", token: "${JIRA_TOKEN}"}
`
	atlassianByHand = `
integrations:
  jira: {url: "https://jira.example.com", token: "${JIRA_TOKEN}", webhook_secret: "${JIRA_HOOK}"}
`
)

// jiraServer is a per-seat Jira tool server, so a seat's mcp_env.jira names a server the
// document declares.
const jiraServer = `
mcp_servers:
  - {name: jira, command: uvx, args: [mcp-atlassian], shared: false}
  - {name: weather, command: weather-mcp, shared: false}
`

// EVERY SEAT BLOCK SAYS WHETHER THE AGENT IS ON (D9: off until turned on).
func TestASeatBlockWithoutEnabledIsRefused(t *testing.T) {
	t.Parallel()
	err := rejects(t, `
name: Acme
roles:
  - {name: SRE, handle: sre, integrations: {jira: {project_role: "10101"}}}
`, "roles[0].integrations.jira.enabled")
	if !errors.Is(err, ErrMissing) {
		t.Fatalf("want ErrMissing, got %v", err)
	}
}

// D4b, BOTH MODES: where the engine provisions the integration, a seat names
// no credential for it in mcp_env; where it does not, the seat's own variable
// is how the credential arrives.
func TestAnMCPEnvCredentialFollowsTheIntegrationsMode(t *testing.T) {
	t.Parallel()
	seat := `
roles:
  - {name: SRE, handle: sre, integrations: {jira: {enabled: true, project_role: "10101", projects: [ENG]}}, mcp_env: {jira: {JIRA_API_TOKEN: "${SRE_JIRA}"}}}
`
	err := rejects(t, "name: Acme\n"+atlassianEngine+jiraServer+seat,
		"roles[0].mcp_env.jira.JIRA_API_TOKEN")
	if !strings.Contains(err.Error(), "provisions atlassian") {
		t.Fatalf("the refusal must say the engine provisions atlassian: %v", err)
	}
	// A SITE THE ENGINE CREATES NO ACCOUNT ON.
	if _, err := ParseCompany([]byte("name: Acme\n" + atlassianByHand + jiraServer + seat)); err != nil {
		t.Fatalf("a Jira credential handed in through mcp_env was refused: %v", err)
	}
	// A UNIT'S BLOCK IS EVERY MEMBER'S, so in engine mode it names none.
	rejects(t, "name: Acme\n"+atlassianEngine+jiraServer+`
units:
  - name: Ops
    id: ops
    mcp_env: {jira: {JIRA_API_TOKEN: "${OPS_JIRA}"}}
    roles: [{name: SRE, handle: sre}]
`, "units[0].mcp_env.jira.JIRA_API_TOKEN")
}

// A SEAT'S CREDENTIAL HAS ONE READER: shared with another seat, refused.
func TestASeatCredentialSharedWithAnotherSeatIsRefused(t *testing.T) {
	t.Parallel()
	err := rejects(t, "name: Acme\n"+jiraServer+`
roles:
  - {name: SRE, handle: sre, mcp_env: {weather: {KEY: "${WEATHER_KEY}"}}}
  - {name: CTO, handle: cto, mcp_env: {weather: {KEY: "${WEATHER_KEY}"}}}
`, "roles[1]")
	if !strings.Contains(err.Error(), `also named by seat "sre"`) {
		t.Fatalf("the refusal must name the other seat: %v", err)
	}
}

// ANYWHERE IN A SEAT: its own sealed names are readable; another seat's, or a
// company credential, are not.
func TestASeatReadsOnlyItsOwnSealedNames(t *testing.T) {
	t.Parallel()
	doc := `
name: Acme
integrations:
  jira: {url: "https://jira.example.com", token: "${JIRA_TOKEN}", webhook_secret: "${JIRA_HOOK}"}
roles:
  - {name: CTO, handle: cto}
  - name: SRE
    handle: sre
    sandbox: {env: {CHAT_TOKEN: %q}}
`
	if _, err := ParseCompany([]byte(strings.Replace(doc, "%q", `"${ATLASSIAN_TOKEN_SRE}"`, 1))); err != nil {
		t.Fatalf("a seat's own sealed name was refused in its sandbox: %v", err)
	}
	err := rejects(t, strings.Replace(doc, "%q", `"${ATLASSIAN_TOKEN_CTO}"`, 1), "roles[1]")
	if !strings.Contains(err.Error(), "seat cto's own credential") {
		t.Fatalf("the refusal must name the seat whose credential it is: %v", err)
	}
	err = rejects(t, strings.Replace(doc, "%q", `"${JIRA_HOOK}"`, 1), "roles[1]")
	if !strings.Contains(err.Error(), "company integration's credential") {
		t.Fatalf("the refusal must say it is the company's: %v", err)
	}
}

// seatSignInDoc is a company whose agent SRE runs its executor on chain, over
// the entries in llm, with its Jira lane on and box.
func seatSignInDoc(llm, chain, box string) string {
	return `
name: Acme` + atlassianEngine + `
providers:
  sandbox: {local: {}, default_run_in: direct}
  llm:
` + llm + `
roles:
  - name: SRE
    handle: sre
    llm: ` + chain + `
    integrations: {jira: {enabled: true, project_role: "10101", projects: [ENG]}}
    sandbox:
` + box
}

// copilotEntry is a GitHub Copilot CLI entry, which signs in by GITHUB_TOKEN.
const copilotEntry = `    cp:
      harness: copilot
      model: gpt-5.5
      auth: {mode: env}
      env: {GITHUB_TOKEN: "${COPILOT_KEY}"}
`

// A SEAT'S OWN VENDOR CREDENTIAL NEVER SIGNS ITS EXECUTOR IN:
// GITHUB_TOKEN set to the seat's own token is refused, in its env or a setup
// step's, where a member of its executor chain is Copilot, which signs in by
// that name. The same line beside an entry signed
// in by another name, and the seat's own model key under the same name, pass.
// Mutation: drop validateSeatSignIns from validateSeatAccess, and every
// refusal here is accepted.
func TestASeatsToolCredentialNeverSignsItsExecutorIn(t *testing.T) {
	t.Parallel()
	const line = `GITHUB_TOKEN: "${ATLASSIAN_TOKEN_SRE}"`
	claude := `    cc:
      harness: claude-code
      model: sonnet
      auth: {mode: api-key, api_key: "${ANTHROPIC_KEY}"}
`
	const jiraServerWords = "Give this agent the jira or confluence MCP server instead"
	for _, tc := range []struct {
		name, llm, chain, box, path, server string
	}{
		{name: "in its env", llm: copilotEntry, chain: "cp", server: jiraServerWords,
			box: "      env: {" + line + "}\n", path: "roles[0].sandbox.env.GITHUB_TOKEN"},
		{name: "in a setup step's env", llm: copilotEntry, chain: "cp", server: jiraServerWords,
			box:  "      setup: [{name: gh, env: {" + line + "}}]\n",
			path: "roles[0].sandbox.setup[0].env.GITHUB_TOKEN"},
		{name: "beside a fallback member", llm: claude + copilotEntry, chain: "[cc, cp]",
			server: jiraServerWords, box: "      env: {" + line + "}\n",
			path: "roles[0].sandbox.env.GITHUB_TOKEN"},
	} {
		err := rejects(t, seatSignInDoc(tc.llm, tc.chain, tc.box), tc.path)
		if !errors.Is(err, ErrConflict) ||
			!strings.Contains(err.Error(), "is also how providers.llm.cp, the copilot harness") ||
			!strings.Contains(err.Error(), tc.server) {
			t.Errorf("%s: %v, want a conflict naming the entry and %q", tc.name, err, tc.server)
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
			box: `      env: {GITHUB_TOKEN: "${SRE_COPILOT_KEY}"}` + "\n"},
	} {
		if _, err := ParseCompany([]byte(seatSignInDoc(tc.llm, "cp", tc.box))); err != nil {
			t.Errorf("%s was refused: %v", tc.name, err)
		}
	}
}
