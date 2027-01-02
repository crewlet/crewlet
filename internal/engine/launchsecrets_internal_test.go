package engine

import (
	"maps"
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/agent/phase"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/providers/llm/harness"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// A LAUNCH'S SECRETS ARE ITS CREDENTIAL POSITIONS, AND ONLY THOSE: what each
// reference in the run's environment resolved to, the seat's and the entry's alike,
// whole or a part; a variable whose name says it holds a credential; the entry's
// sign-in; a setup file that was one reference; and a login in a git setting's name or
// its value.
// Nothing else: a handle, a literal setting or a step's own script is no secret, and
// scrubbed by value it is lost from every kept transcript.
//
// Mutation: hand over the whole environment; drop a reference's value, the entry's or
// the seat's; count the entry's where the seat's variable won; stop reading a
// credential's name; take every git setting's name or none, every setup file, or the
// engine's identity facts as references → red.
func TestALaunchsSecretsAreItsCredentialPositionsAndOnlyThose(t *testing.T) {
	t.Setenv(config.HarnessHomeEnv, t.TempDir())
	t.Setenv("ENTRY_KEY", "sk-ant-company-entry-key")
	t.Setenv("PROXY_PASS", "the-proxys-own-password")
	t.Setenv("DEPLOY_KEY", "the-deploy-keys-own-body")
	t.Setenv("SEAT_EMAIL", "agent-engineer@example.com")
	t.Setenv("ENTRY_PROXY_PASS", "the-entrys-proxy-password")
	t.Setenv("ENTRY_TEAM", "the-entrys-value-the-seat-replaced")
	c := companyFor(t, `
name: Acme
providers:
  sandbox: {fake: true}
  llm:
    claude:
      model: claude-sonnet-5
      auth: {mode: api-key, api_key: "${ENTRY_KEY}"}
      env:
        ALL_PROXY: "http://entry:${ENTRY_PROXY_PASS}@proxy.example.com"
        TEAM: "${ENTRY_TEAM}"
        ENTRY_MODE: entry-settings
roles:
  - name: Engineer
    handle: agent-engineer
    email: "${SEAT_EMAIL}"
    llm: claude
`)
	seat := seatNamed(t, c, "Engineer")
	e := &Engine{}
	steps := []sandbox.SetupStep{{Name: "keys", Files: map[string]string{
		".ssh/id_ed25519": "${DEPLOY_KEY}",
		"setup.sh":        "git config user.name the-seats-own-script-line",
	}}}
	run := launchEnvironment(t.Context(), e, nil, seat, &org.RoleSandbox{Env: map[string]string{
		"HTTPS_PROXY": "http://agent:${PROXY_PASS}@proxy.example.com",
		"NPM_TOKEN":   "npm-token-written-in-the-document",
		"NODE_ENV":    "production-settings",
		"TEAM":        "the-seats-own-team",

		"GIT_CONFIG_COUNT":   "6",
		"GIT_CONFIG_KEY_0":   "core.abbrev",
		"GIT_CONFIG_VALUE_0": "12",
		"GIT_CONFIG_KEY_1":   "url.https://user:made-up-password@git.example.com/.insteadOf",
		"GIT_CONFIG_VALUE_1": "https://git.example.com/",
		"GIT_CONFIG_KEY_2":   "url.https://made-up-user-name@git.example.com/.insteadOf",
		"GIT_CONFIG_VALUE_2": "https://git.example.com/",
		"GIT_CONFIG_KEY_3":   "url.https://user:made-up%password@git.example.com/.insteadOf",
		"GIT_CONFIG_VALUE_3": "https://git.example.com/",
		"GIT_CONFIG_KEY_4":   "http.https://git.example.com/.sslVerify",
		"GIT_CONFIG_VALUE_4": "true",
		"GIT_CONFIG_KEY_5":   "http.https://git.example.com/.extraHeader",
		"GIT_CONFIG_VALUE_5": "Authorization: Bearer made-up-header-token",
	}}, steps, nil)
	member, err := c.Models.Head(seat, phase.Execute)
	if err != nil {
		t.Fatalf("the executor chain: %v", err)
	}
	agent := member.Provider.(*harness.Provider)
	executor := newExecutorEnv(agent, run)
	secrets := launchSecrets(agent, run, executor.env)

	for class, want := range map[string]string{
		"a reference inside a setting":        "the-proxys-own-password",
		"a reference in the entry's env":      "the-entrys-proxy-password",
		"a git setting's value":               "made-up-header-token",
		"a credential's name, written":        "npm-token-written-in-the-document",
		"the entry's sign-in":                 "sk-ant-company-entry-key",
		"a setup file that was one reference": "the-deploy-keys-own-body",
		"a git setting's name with a login":   "url.https://user:made-up-password@git.example.com/.insteadOf",
		"one with a user name alone":          "url.https://made-up-user-name@git.example.com/.insteadOf",
		"one that is no address as it stands": "url.https://user:made-up%password@git.example.com/.insteadOf",
	} {
		if !slices.Contains(secrets, want) {
			t.Errorf("%s (%q) is not among the launch's secrets: %q", class, want, secrets)
		}
	}
	for class, not := range map[string]string{
		"the seat's handle":                 "agent-engineer",
		"the seat's email, a fact":          "agent-engineer@example.com",
		"a setting written in the document": "production-settings",
		"one written in the entry":          "entry-settings",
		"a reference the seat's won over":   "the-entrys-value-the-seat-replaced",
		"a git setting's own value":         "https://git.example.com/",
		"the setting a reference is inside": "http://agent:the-proxys-own-password@proxy.example.com",
		"a setup step's own script":         "git config user.name the-seats-own-script-line",
		"a git setting's name":              "core.abbrev",
		"one with an address and no login":  "http.https://git.example.com/.sslVerify",
	} {
		if slices.Contains(secrets, not) {
			t.Errorf("%s (%q) is among the launch's secrets, and is no secret: %q", class, not, secrets)
		}
	}
}

// AN MCP SERVER'S URL HOLDS WHAT ITS REFERENCES RESOLVED TO, AND THE BOX'S
// SCRUB IS TOLD SO: a secret kept in a URL's path rather than a header is in
// the box's MCP configuration all the same, and matching none of redact's
// shapes, survived every capture unscrubbed. Both servers allow every tool,
// so both reach the box (one holding a tool at Needs approval is reached over
// the bridge instead, [sandboxMCP]); the case asserts both are in it first,
// or the stdio check passes on nothing.
//
// Mutation: leave the url's references off the server the box is handed, or
// render a server's url secret into a stdio server's fields → a check is red.
func TestAnMCPServersURLSecretIsHandedToTheScrub(t *testing.T) {
	t.Parallel()
	company := specCompany(t, `
name: Acme
providers:
  sandbox: {fake: true}
  llm:
    zulu:
      model: claude-sonnet-5
mcp_servers:
  - name: zapier
    transport: http
    shared: false
    url: "https://mcp.example.com/api/mcp/s/${ZAPIER_MCP_SECRET}/mcp"
    tools: {default: allow}
  - name: search
    command: "search-server"
    env:
      SEARCH_KEY: "${SEARCH_KEY}"
    tools: {default: allow}
roles:
  - name: CEO
    handle: ceo
    llm: zulu
`)
	seat := company.Org.AgentSeatByHandle("ceo")
	env := config.NewResolver(config.MapSource{
		"ZAPIER_MCP_SECRET": "zapier-path-secret-value", "SEARCH_KEY": "search-secret",
	})
	gate := &org.RoleSandbox{MCP: org.RoleSandboxMCP{Servers: []string{"zapier", "search"}}}

	got, withheld := sandboxMCP(t.Context(), env, company, seat, gate, nil)
	if len(withheld) != 0 {
		t.Fatalf("withheld = %+v: every reference resolves", withheld)
	}
	for _, server := range []string{"zapier", "search"} {
		if _, inBox := got[server]; !inBox {
			t.Fatalf("the box was handed %v, without %s: a server the box is not handed hands "+
				"the scrub nothing, and every check below would read nothing", slices.Sorted(maps.Keys(got)),
				server)
		}
	}
	if secrets := got["zapier"].Secrets; !slices.Equal(secrets, []string{"zapier-path-secret-value"}) {
		t.Errorf("the box's zapier server hands the scrub %q, want what its url's reference resolved to",
			secrets)
	}
	search, given := got["search"]
	switch {
	case !given:
		t.Fatalf("the box was not handed the search server, so its scrub is not checked: %+v", got)
	case len(search.Secrets) != 0:
		t.Errorf("a stdio server with no url hands the scrub %q from a url it has not got", search.Secrets)
	}
}
