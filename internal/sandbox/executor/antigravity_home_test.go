package executor_test

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// agyLoads, Antigravity CLI's row: AN AGY RUN LOADS WHAT A PERSON'S AGY
// LOADS. A real box whose home holds every file 1.5.30 loads from a home and
// from a checkout's root (instructions, rules, skills, hooks, servers), its
// login and an earlier conversation: as `agy` starts, every one is whole; the
// home and each checkout directly in it are roots (`--add-dir`), a dot
// directory and a directory that is no checkout are not; the run directory
// holds the run's own server, hook and agent, which agy starts as; the variable that keeps agy from
// updating itself is set, and the box's own project reaches it as set.
// Mutations, each red: drop the checkout loop; drop the home's --add-dir;
// remove the home's config before the start; stage no server; pass no
// --agent; unpin the update switch.
func agyLoads(t *testing.T) {
	c := homeCase{kept: []string{".gemini/GEMINI.md", ".gemini/AGENTS.md", ".gemini/config/rules/kept.md",
		".gemini/config/skills/kept/SKILL.md", ".gemini/skills/kept/SKILL.md", ".gemini/config/hooks.json",
		".gemini/config/mcp_config.json", ".gemini/antigravity-cli/conversations/earlier.db", "AGENTS.md",
		".config/gcloud/application_default_credentials.json", "checkout/.git/HEAD", "checkout/AGENTS.md",
		"checkout/GEMINI.md", "checkout/.agents/rules/kept.md", "checkout/.agents/skills/kept/SKILL.md",
		"checkout/.agents/hooks.json", "checkout/.agents/mcp_config.json", ".hidden/.git/HEAD", "notes/AGENTS.md"}}
	runner, box := standInBox(t, executor.NewAntigravityCLI(), map[string]string{"agy": "#!/bin/sh\n" +
		"case \"$1\" in --version) echo 1.5.30; exit 0;; esac\n" +
		"cp \"$PWD/.agents/mcp_config.json\" \"$HOME/observed.mcp.json\"; cp \"$PWD/.agents/hooks.json\" \"$HOME/observed.hooks.json\"\n" +
		"for f in \"$PWD\"/.agents/agents/*.md; do printf '%s\\n' \"${f##*/}\" > \"$HOME/observed.agent\"; cat \"$f\" >> \"$HOME/observed.agent\"; done\n" +
		observedRun})
	above := fillHome(t, box, c)
	runObserved(t, runner, box, sandbox.RunRequest{Brief: "go", Model: "gemini-3.6-flash",
		Env: map[string]string{"GOOGLE_CLOUD_PROJECT": "example-project"}, MCPServers: loadsBridge})
	checkHome(t, box, c, above)

	argv := strings.Split(strings.TrimSuffix(boxFile(t, box, box.Home()+"/observed.argv"), "\n"), "\n")
	var roots []string
	for i, arg := range argv {
		if arg == "--add-dir" && i+1 < len(argv) {
			roots = append(roots, argv[i+1])
		}
	}
	if want := []string{box.Home(), box.Home() + "/checkout"}; !slices.Equal(roots, want) {
		t.Errorf("agy started with the roots %q, want the home and its one checkout %q", roots, want)
	}
	var servers struct {
		MCPServers map[string]json.RawMessage `json:"mcpServers"`
	}
	if err := json.Unmarshal([]byte(boxFile(t, box, box.Home()+"/observed.mcp.json")), &servers); err != nil ||
		len(servers.MCPServers) != 1 {
		t.Errorf("the run directory's servers are %v (%v), want the run's bridge alone", servers.MCPServers, err)
	}
	for name := range servers.MCPServers {
		if !agyOwnServerName.MatchString(name) {
			t.Errorf("the run's bridge is named %q, want crewlet and the run's nonce", name)
		}
	}
	if hooks := boxFile(t, box, box.Home()+"/observed.hooks.json"); !strings.Contains(hooks, "PreToolUse") {
		t.Errorf("the run directory's hooks hold no refusal of the run's tools:\n%s", hooks)
	}
	var agent string
	if i := slices.Index(argv, "--agent"); i >= 0 && i+1 < len(argv) {
		agent = argv[i+1]
	}
	if def := boxFile(t, box, box.Home()+"/observed.agent"); !agyOwnAgentName.MatchString(agent) ||
		!strings.HasPrefix(def, agent+".md\n---\nname: "+agent+"\n") {
		t.Errorf("agy started as the agent %q, and the run directory's agent is:\n%s", agent, def)
	}
	env := observedEnv(t, box)
	if env["AGY_CLI_DISABLE_AUTO_UPDATE"] != "true" || env["GOOGLE_CLOUD_PROJECT"] != "example-project" {
		t.Errorf("agy started with AGY_CLI_DISABLE_AUTO_UPDATE=%q and GOOGLE_CLOUD_PROJECT=%q, want true and the "+
			"box's own", env["AGY_CLI_DISABLE_AUTO_UPDATE"], env["GOOGLE_CLOUD_PROJECT"])
	}
}

// agyOwnServerName is the engine's own server's name in a run: crewlet and
// the run's nonce.
var agyOwnServerName = regexp.MustCompile(`^crewlet_[0-9a-f]{6}$`)

// agyOwnAgentName is the run's agent's name: crewlet and the start's nonce.
var agyOwnAgentName = regexp.MustCompile(`^crewlet-[0-9a-f]{6}$`)
