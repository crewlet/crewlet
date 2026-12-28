package engine

import (
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/agent/phase"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/github"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/providers/llm/harness"
)

// boxLinesDoc is a company that provisions GitHub, whose QA agent is on and
// still writes the GITHUB_TOKEN line Crewlet now sets itself, beside a
// provider-wide step setting it for every box, and whose SRE agent is off at
// GitHub and keeps a line of its own.
const boxLinesDoc = `
name: Acme
providers:
  llm:
    zulu:
      model: claude-sonnet-5
  sandbox:
    fake: true
    setup:
      - name: shared-gh
        env:
          GITHUB_TOKEN: "${SHARED_GH}"
integrations:
  github:
    enabled: true
    webhook_secret: "${GITHUB_WEBHOOK_SECRET}"
    provisioning:
      org: acme
roles:
  - name: QA
    handle: qa
    llm: zulu
    integrations:
      github:
        enabled: true
        repos: [acme/backend]
        app_id: 101
        app_slug: acme-qa
        installation_id: 9001
        private_key: "${GITHUB_APP_KEY_QA}"
        permissions:
          contents: write
    sandbox:
      env:
        GITHUB_TOKEN: "${GITHUB_APP_TOKEN_QA}"
  - name: SRE
    handle: sre
    llm: zulu
    integrations:
      github: {enabled: false}
    sandbox:
      env:
        GITHUB_TOKEN: "${SHARED_GH}"
`

// A LINE CREWLET'S OWN CREDENTIAL REPLACES IS SAID WHERE IT IS WRITTEN: the on
// agent's own line, and the provider-wide step's, naming the agents it is
// ignored for. The off agent's line is its own, and never said. Mutation: drop
// the advisory, or warn the off agent, and this goes red.
func TestALineAnIntegrationsCredentialReplacesIsSaid(t *testing.T) {
	t.Parallel()
	c := specCompany(t, boxLinesDoc)
	got := map[string]string{}
	for _, w := range BoxCredentialWarnings(c.Config) {
		got[w.Path] = w.Seat + ": " + w.Message
		// A PERSON IS TOLD IN THE RULE'S OWN WORDS, the line's subject as the item.
		if w.Title == "" || w.Person == "" || w.Item == "" {
			t.Errorf("%s carries no words for a person: %+v", w.Path, w)
		}
	}
	own, ok := got["roles[0].sandbox.env.GITHUB_TOKEN"]
	if !ok || !strings.HasPrefix(own, "qa: ") || !strings.Contains(own, "ignored") {
		t.Errorf("the on agent's own line is said as %q, want it ignored for qa (%v)", own, got)
	}
	shared, ok := got["providers.sandbox.setup[0].env.GITHUB_TOKEN"]
	if !ok || !strings.Contains(shared, "the box of qa") || strings.Contains(shared, "sre") {
		t.Errorf("the provider-wide line is said as %q, want it ignored for qa alone (%v)", shared, got)
	}
	if _, said := got["roles[1].sandbox.env.GITHUB_TOKEN"]; said || len(got) != 2 {
		t.Errorf("warnings = %v, want the two lines Crewlet replaces and nothing for the off agent", got)
	}

	// AND THE LAUNCH TAKES THE NAME FROM EVERY LAYER, so the seat's run is
	// handed its own token alone.
	e := &Engine{}
	e.secretsMu.Lock()
	e.installSecrets(map[string]string{"GITHUB_APP_TOKEN_QA": "fake-qa-token", "SHARED_GH": "fake-shared-token"})
	e.secretsMu.Unlock()
	seat := c.Org.AgentSeatByHandle("qa")
	run := launchEnvironment(t.Context(), e, c, seat, seatSandbox(c, "qa"), nil, e.boxDefaults(c.Config, "qa"))
	if _, kept := run.env["GITHUB_TOKEN"]; kept || run.credentials["GITHUB_TOKEN"] != "fake-qa-token" {
		t.Errorf("env = %v, credentials = %v: want the agent's own token alone", run.env, run.credentials)
	}
}

// withheldDoc is a company whose SRE agent is on at GitHub and whose
// executor runs GitHub Copilot CLI on the entry's own key under GITHUB_TOKEN,
// the name gh reads the agent's token by.
const withheldDoc = `
name: Acme
providers:
  sandbox: {fake: true}
  llm:
    cp:
      harness: copilot
      model: gpt-5.5
      auth: {mode: env}
      env: {GITHUB_TOKEN: "${COPILOT_KEY}"}
integrations:
  github:
    enabled: true
    webhook_secret: "${GITHUB_WEBHOOK_SECRET}"
    provisioning:
      org: acme
roles:
  - name: SRE
    handle: sre
    llm: cp
    integrations:
      github:
        enabled: true
        repos: [acme/backend]
        app_id: 102
        app_slug: acme-sre
        installation_id: 9002
        private_key: "${GITHUB_APP_KEY_SRE}"
        permissions:
          contents: write
`

// AN AGENT'S TOOL TOKEN NEVER SIGNS ITS MODEL IN: under a name its executor
// signs in by, Crewlet withholds the token from the box, leaving the name to
// the entry, and says so at the seat. Mutation: lay the credentials over the
// entry's without the sign-in filter, and the agent's token takes the name.
func TestAToolTokenUnderASignInNameIsWithheldAndSaid(t *testing.T) {
	t.Parallel()
	c := specCompany(t, withheldDoc)
	warnings := BoxCredentialWarnings(c.Config)
	if len(warnings) != 1 || warnings[0].Path != "roles[0].integrations" ||
		!strings.Contains(warnings[0].Message, "does not put the agent's own GitHub credential there") {
		t.Fatalf("warnings = %+v, want the withheld token said at the seat", warnings)
	}
	if w := warnings[0]; w.Title != config.BoxSignInAdvice.On(config.Warning{}).Title || w.Item == "" {
		t.Errorf("the withheld token carries %q / %q, want its rule's words and the variable", w.Title, w.Item)
	}
	e := &Engine{}
	e.secretsMu.Lock()
	e.installSecrets(map[string]string{"GITHUB_APP_TOKEN_SRE": "fake-agent-token", "COPILOT_KEY": "fake-model-key"})
	e.secretsMu.Unlock()
	seat := c.Org.AgentSeatByHandle("sre")
	run := launchEnvironment(t.Context(), e, c, seat, nil, nil, e.boxDefaults(c.Config, "sre"))
	member, err := c.Models.Head(seat, phase.Execute)
	if err != nil {
		t.Fatalf("executor chain: %v", err)
	}
	executor := newExecutorEnv(member.Provider.(*harness.Provider), run)
	if executor.env["GITHUB_TOKEN"] == "fake-agent-token" ||
		!slices.Equal(executor.withheld, []string{"GITHUB_TOKEN"}) {
		t.Errorf("env = %v, withheld = %v: want the agent's token withheld from the model's name",
			executor.env, executor.withheld)
	}
}

// copilotGitHubDoc is a company running GitHub whose builder's executor runs
// GitHub Copilot CLI on the login its home keeps (auth.mode subscription).
const copilotGitHubDoc = `
name: Acme
providers:
  sandbox: {fake: true}
  llm:
    cp:
      harness: copilot
      model: gpt-5.5
integrations:
  github:
    enabled: true
    webhook_secret: "${GITHUB_WEBHOOK_SECRET}"
    provisioning:
      org: acme
roles:
  - name: Builder
    handle: builder
    llm: cp
    integrations:
      github:
        enabled: true
        repos: [acme/backend]
        app_id: 101
        app_slug: acme-builder
        installation_id: 9001
        private_key: "${GITHUB_APP_KEY_BUILDER}"
        permissions:
          contents: write
`

// THE GITHUB APP'S TOKEN NEVER SIGNS COPILOT IN: Copilot takes GITHUB_TOKEN
// (or GH_TOKEN) before the login its home keeps, an installation token
// included (measured on 1.0.129), so a Copilot executor's box is handed no
// GITHUB_TOKEN, said at the seat, and keeps the token file git's helper and
// gh read.
//
// Mutation: drop GH_TOKEN and GITHUB_TOKEN from the copilot profile's
// sign_in_env — the app's token reaches the box as GITHUB_TOKEN.
func TestAGitHubAppTokenNeverSignsCopilotIn(t *testing.T) {
	t.Parallel()
	c := specCompany(t, copilotGitHubDoc)
	warnings := BoxCredentialWarnings(c.Config)
	if len(warnings) != 1 || warnings[0].Item != github.BoxTokenEnv ||
		!strings.Contains(warnings[0].Message, "does not put the agent's own GitHub credential there") {
		t.Fatalf("warnings = %+v, want the withheld GITHUB_TOKEN said at the seat", warnings)
	}
	e := &Engine{}
	e.secretsMu.Lock()
	e.installSecrets(map[string]string{"GITHUB_APP_TOKEN_BUILDER": "ghs_fake-installation-token"})
	e.secretsMu.Unlock()
	seat := c.Org.AgentSeatByHandle("builder")
	run := launchEnvironment(t.Context(), e, c, seat, nil, nil, e.boxDefaults(c.Config, "builder"))
	member, err := c.Models.Head(seat, phase.Execute)
	if err != nil {
		t.Fatalf("executor chain: %v", err)
	}
	executor := newExecutorEnv(member.Provider.(*harness.Provider), run)
	if _, handed := executor.env[github.BoxTokenEnv]; handed ||
		!slices.Equal(executor.withheld, []string{github.BoxTokenEnv}) {
		t.Errorf("env = %v, withheld = %v: want the app's token withheld from Copilot's sign-in name",
			executor.env, executor.withheld)
	}
	file := ""
	for _, step := range run.setup {
		if step.Name == integrationFilesStep {
			file = step.Files[github.BoxTokenFile]
		}
	}
	if file != "ghs_fake-installation-token" {
		t.Errorf("the box's %s holds %q, want the app's token for git and gh", github.BoxTokenFile, file)
	}
}

// TWO ACCOUNTS AT ONE APP AND ONE VARIABLE for them in the box, or one host for git to
// sign in to: said once at the agent, on the account that has not got it, and to nobody
// who has only one. Mutation: name the account that has it, or say it of every agent.
func TestTwoAccountsForOneBoxSettingAreSaidAtTheAgent(t *testing.T) {
	t.Parallel()
	cfg, err := config.ParseCompanyDocument([]byte("name: Acme\n" + moduletest.Installed + `integrations:
  desk: {settings: {url: "https://desk.example.com", key: k}}
  desk_eu: {module: desk, settings: {url: "https://eu.desk.example.com", key: k}}
roles:
  - {name: QA, handle: qa, integrations: {desk: {enabled: true}, desk_eu: {enabled: true}}}
  - {name: SRE, handle: sre, integrations: {desk_eu: {enabled: true}}}
`))
	if err != nil {
		t.Fatal(err)
	}
	for box, want := range map[string]struct{ item, says string }{
		`env: {DESK_TOKEN: "{agent.token}"}`: {"DESK_TOKEN", "both set DESK_TOKEN in the box of qa"},
		`git: {host: git.example.com, user: x, password: "{agent.token}"}`: {"git.example.com",
			"both sign git in to git.example.com in the box of qa"},
	} {
		boxed := strings.Replace(moduletest.Desk, "\nauth:\n", "\n  box: {"+box+"}\nauth:\n", 1)
		if err := cfg.AttachModules(t.Context(), moduletest.Packages{moduletest.Digest: boxed}); err != nil {
			t.Fatal(err)
		}
		warnings := BoxCredentialWarnings(cfg)
		if len(warnings) != 1 || warnings[0].Item != want.item || !strings.Contains(warnings[0].Message, want.says) ||
			warnings[0].Path != "roles[0].integrations.desk_eu" {
			t.Errorf("warnings = %+v, want %s said once, at the QA's second account", warnings, want.item)
		}
	}
}
