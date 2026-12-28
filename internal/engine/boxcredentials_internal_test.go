package engine

import (
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/agent/phase"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/providers/llm/harness"
)

// boxedDesk is a desk that gives an agent's box what box says.
func boxedDesk(box string) string {
	return strings.Replace(moduletest.Desk, "\nauth:\n", "\n  box: {"+box+"}\nauth:\n", 1)
}

// boxLinesDoc is a company with a desk that sets DESK_TOKEN in the box of each agent
// on there: its QA agent is on and still writes that line itself, beside a
// provider-wide step setting it for every box, and its SRE agent is off there and
// keeps a line of its own.
const boxLinesDoc = "name: Acme\n" + moduletest.Installed + `
providers:
  llm:
    zulu:
      model: claude-sonnet-5
  sandbox:
    fake: true
    setup:
      - name: shared-desk
        env:
          DESK_TOKEN: "${SHARED_DESK}"
integrations:
  desk: {settings: {url: "https://desk.example.com", key: k}}
roles:
  - name: QA
    handle: qa
    llm: zulu
    integrations: {desk: {enabled: true}}
    sandbox:
      env:
        DESK_TOKEN: "${SHARED_DESK}"
  - name: SRE
    handle: sre
    llm: zulu
    integrations: {desk: {enabled: false}}
    sandbox:
      env:
        DESK_TOKEN: "${SHARED_DESK}"
`

// A LINE CREWLET'S OWN CREDENTIAL REPLACES IS SAID WHERE IT IS WRITTEN: the on
// agent's own line, and the provider-wide step's, naming the agents it is
// ignored for. The off agent's line is its own, and never said. Mutation: drop
// the advisory, or warn the off agent, and this goes red.
func TestALineAnIntegrationsCredentialReplacesIsSaid(t *testing.T) {
	t.Parallel()
	e := &Engine{environ: config.MapSource{"MODULE_DESK__TOKEN__QA": "fake-qa-token", "SHARED_DESK": "fake-shared-token"}}
	c := companyAt(t, e, boxLinesDoc, boxedDesk(`env: {DESK_TOKEN: "{agent.token}"}`))
	got := map[string]string{}
	for _, w := range BoxCredentialWarnings(c.Config) {
		got[w.Path] = w.Seat + ": " + w.Message
		// A PERSON IS TOLD IN THE RULE'S OWN WORDS, the line's subject as the item.
		if w.Title == "" || w.Person == "" || w.Item == "" {
			t.Errorf("%s carries no words for a person: %+v", w.Path, w)
		}
	}
	own, ok := got["roles[0].sandbox.env.DESK_TOKEN"]
	if !ok || !strings.HasPrefix(own, "qa: ") || !strings.Contains(own, "ignored") {
		t.Errorf("the on agent's own line is said as %q, want it ignored for qa (%v)", own, got)
	}
	shared, ok := got["providers.sandbox.setup[0].env.DESK_TOKEN"]
	if !ok || !strings.Contains(shared, "the box of qa") || strings.Contains(shared, "sre") {
		t.Errorf("the provider-wide line is said as %q, want it ignored for qa alone (%v)", shared, got)
	}
	if _, said := got["roles[1].sandbox.env.DESK_TOKEN"]; said || len(got) != 2 {
		t.Errorf("warnings = %v, want the two lines Crewlet replaces and nothing for the off agent", got)
	}

	// AND THE LAUNCH TAKES THE NAME FROM EVERY LAYER, so the seat's run is
	// handed its own token alone.
	seat := c.Org.AgentSeatByHandle("qa")
	run := launchEnvironment(t.Context(), e, c, seat, seatSandbox(c, "qa"), nil, e.boxDefaults(c.Config, "qa"))
	if _, kept := run.env["DESK_TOKEN"]; kept || run.credentials["DESK_TOKEN"] != "fake-qa-token" {
		t.Errorf("env = %v, credentials = %v: want the agent's own token alone", run.env, run.credentials)
	}
}

// AN AGENT'S TOOL TOKEN NEVER SIGNS ITS MODEL IN: under a name its executor signs in
// by, Crewlet withholds the token from the box, leaving the name to the entry, and says
// so at the seat. The token's file stays, for the tools that read it. A name an entry
// signs in by is one its env sets, and one its harness takes before the login its home
// keeps: GitHub Copilot CLI takes GITHUB_TOKEN so, an app's token included (measured on
// 1.0.129).
//
// Mutations, each red: lay the credentials over the entry's without the sign-in filter;
// drop GITHUB_TOKEN from the copilot profile's sign_in_env.
func TestAToolTokenUnderASignInNameIsWithheldAndSaid(t *testing.T) {
	t.Parallel()
	const name, path = "GITHUB_TOKEN", ".crewlet/apps/desk/token"
	for entry, signsIn := range map[string]string{
		"its own key":          `, auth: {mode: env}, env: {GITHUB_TOKEN: "${COPILOT_KEY}"}`,
		"its home's own login": "",
	} {
		t.Run(entry, func(t *testing.T) {
			t.Parallel()
			e := &Engine{environ: config.MapSource{"MODULE_DESK__TOKEN__SRE": "fake-agent-token", "COPILOT_KEY": "fake-model-key"}}
			c := companyAt(t, e, "name: Acme\n"+moduletest.Installed+`
providers:
  sandbox: {fake: true}
  llm:
    cp: {harness: copilot, model: gpt-5.5`+signsIn+`}
integrations:
  desk: {settings: {url: "https://desk.example.com", key: k}}
roles:
  - {name: SRE, handle: sre, llm: cp, integrations: {desk: {enabled: true}}}
`, boxedDesk(`env: {GITHUB_TOKEN: "{agent.token}", DESK_HOME: "{box.folder}"}, files: {token: "{agent.token}"}`))
			warnings := BoxCredentialWarnings(c.Config)
			if len(warnings) != 1 || warnings[0].Path != "roles[0].integrations" || warnings[0].Item != name ||
				!strings.Contains(warnings[0].Message, "does not put the agent's own Acme Desk credential there") {
				t.Fatalf("warnings = %+v, want the withheld token said at the seat", warnings)
			}
			if w := warnings[0]; w.Title != config.BoxSignInAdvice.On(config.Warning{}).Title {
				t.Errorf("the withheld token carries %q, want its rule's words", w.Title)
			}
			seat := c.Org.AgentSeatByHandle("sre")
			run := launchEnvironment(t.Context(), e, c, seat, nil, nil, e.boxDefaults(c.Config, "sre"))
			member, err := c.Models.Head(seat, phase.Execute)
			if err != nil {
				t.Fatalf("executor chain: %v", err)
			}
			executor := newExecutorEnv(member.Provider.(*harness.Provider), run)
			if executor.env[name] == "fake-agent-token" || !slices.Equal(executor.withheld, []string{name}) {
				t.Errorf("env = %v, withheld = %v: want the agent's token withheld from the model's name",
					executor.env, executor.withheld)
			}
			file := ""
			for _, step := range run.setup {
				if step.Name == integrationFilesStep {
					file = step.Files[path]
				}
			}
			if file != "fake-agent-token" {
				t.Errorf("the box's %s holds %q, want the agent's token for its tools", path, file)
			}
		})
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
		if err := cfg.AttachModules(t.Context(), moduletest.Packages{moduletest.Digest: boxedDesk(box)}); err != nil {
			t.Fatal(err)
		}
		warnings := BoxCredentialWarnings(cfg)
		if len(warnings) != 1 || warnings[0].Item != want.item || !strings.Contains(warnings[0].Message, want.says) ||
			warnings[0].Path != "roles[0].integrations.desk_eu" {
			t.Errorf("warnings = %+v, want %s said once, at the QA's second account", warnings, want.item)
		}
	}
}
