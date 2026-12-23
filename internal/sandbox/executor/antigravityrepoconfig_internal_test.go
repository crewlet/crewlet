package executor

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/repoconfig"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/toolname"
)

// A RUN'S TRUSTS REACH THE HELPER IN THE SHAPE IT READS, AND ONLY ITS OWN
// HARNESS'S: the trusted keys and digests and each granted checkout's key by
// its directory, beside the rule bound, the server, hook and agent names
// Crewlet keeps for its own and the run's, and the home, held to the run's
// servers and not Crewlet's own, byte for byte;
// and a launch that handed none, handed them unread or handed another
// harness's is unread, never an empty list, which would tell the run its seat
// trusts nothing (ADR-0215).
//
// Mutations, each red: write a nil read as an empty trusted list; take
// another harness's read; drop Gitlet, Crewlet's own server, the run's
// names or the home; hold the home to Crewlet's own server.
func TestARunsTrustsReachTheHelperInTheShapeItReads(t *testing.T) {
	t.Parallel()
	p := Paths{Home: "/home/u"}
	launch := func(rc *sandbox.RepoConfigLaunch) string {
		spec := agyCheckouts
		spec.RepoConfig = agyRepoConfig(sandbox.RunRequest{RepoConfig: rc}, p, []string{"crewlet_ab12"},
			"crewlet_cd34", "crewlet-ef56ab")
		var config struct {
			RepoConfig json.RawMessage `json:"repoConfig"`
		}
		if err := json.Unmarshal(AntigravityCLI{}.checkoutHome(p).launchConfig(p, spec, nil), &config); err != nil {
			t.Fatal(err)
		}
		return string(config.RepoConfig)
	}
	read := sandbox.RepoConfigTrusts{Harness: repoconfig.AntigravityCLI,
		Trusted: []sandbox.RepoConfigTrusted{{RepoKey: "git:example.com/acme/api", Digest: "d0"}}}
	const tail = `"ruleMax":24000,"servers":["crewlet","crewlet_ab12"],"hooks":["crewlet_cd34"],` +
		`"agent":"crewlet-ef56ab","home":{"dir":"/home/u","roots":[".gemini/config",".agents",".agent","_agents",` +
		`"_agent"],"plugins":[".gemini/antigravity-cli",".gemini/antigravity-cli/builtin"],"agents":[".gemini",` +
		`".gemini/antigravity-cli"],"servers":["crewlet_ab12"]}}`
	unread := `{"harness":"antigravity-cli","unread":true,` + tail
	for name, tc := range map[string]struct {
		rc   *sandbox.RepoConfigLaunch
		want string
	}{
		"read": {&sandbox.RepoConfigLaunch{RepoConfigTrusts: read, Gitlet: map[string]string{"web": "gitlet:1"}},
			`{"harness":"antigravity-cli","trusted":[{"repoKey":"git:example.com/acme/api","digest":"d0"}],` +
				`"gitlet":{"web":"gitlet:1"},` + tail},
		"none handed":   {nil, unread},
		"handed unread": {&sandbox.RepoConfigLaunch{RepoConfigTrusts: sandbox.RepoConfigTrusts{Harness: repoconfig.AntigravityCLI, Unread: true}}, unread},
		"another harness's": {&sandbox.RepoConfigLaunch{RepoConfigTrusts: sandbox.RepoConfigTrusts{Harness: "claude-code",
			Trusted: read.Trusted}}, unread},
	} {
		if got := launch(tc.rc); got != tc.want {
			t.Errorf("%s: the launch config's repoConfig is\n%s\nwant\n%s", name, got, tc.want)
		}
	}
}

// AN UNTRUSTED CHECKOUT IS HANDED EVERY SPELLING'S RULES: a checkout that is
// no root loads none of them, so the launch hands each spelling's always-on
// rules after its AGENTS.md and GEMINI.md, as agy loads them from a root
// (measured on 1.5.30: every spelling alike).
//
// Mutation: hand `.agents/rules` alone.
func TestAnUntrustedAntigravityCheckoutIsHandedEverySpellingsRules(t *testing.T) {
	t.Parallel()
	raw, err := json.Marshal(agyCheckouts.Instructions)
	if err != nil {
		t.Fatal(err)
	}
	want := `[["AGENTS.md"],["GEMINI.md"]`
	for _, dir := range []string{".agents", ".agent", "_agents", "_agent"} {
		want += `,{"tree":"` + dir + `/rules","suffix":".md","form":"agy"}`
	}
	if got := string(raw); got != want+"]" {
		t.Errorf("an Antigravity checkout's instructions are %s, want %s]", got, want)
	}
}

// EVERY RUN IS TOLD HOW ITS CHECKOUTS' OWN CONFIG LOADS (ADR-0215): only at a
// trusted digest, from the next start; the rule naming what did not load at
// this one; the helper's repo-config command by its path in this box and the
// tool to pass its output to; what no trust can cover and why; and that a
// Gitlet repository cloned in the shell is trusted only once checked out
// with code_checkout.
//
// Mutations, each red: drop the paragraph; name the command without its
// path; drop the code_checkout sentence.
func TestEveryAntigravityRunIsToldHowItsCheckoutsConfigLoads(t *testing.T) {
	t.Parallel()
	p := Paths{Home: "/home/u"}
	system := AntigravityCLI{}.system(sandbox.RunRequest{System: "The seat's prompt."}, nil, p)
	for _, want := range []string{"loads only at a digest your seat trusts", "`" + agyRepoConfigList + "`",
		"`" + p.AgyNoteHelper() + " -adapter repo-config -harness antigravity-cli -dir <checkout>`",
		"`" + toolname.TrustRepositoryConfig + "`", "`" + toolname.CodeCheckout + "`", "follows more than 40 links",
		"a pipe, device or socket", "not UTF-8", "16384 files or 64 MiB", "`.agents`, `.agent`, `_agents` and `_agent`",
		"The seat's prompt."} {
		if !strings.Contains(system, want) {
			t.Errorf("the run's standing instructions do not say %q:\n%s", want, system)
		}
	}
}

// NO SWITCH A RUN SETS LOADS A DIRECTORY'S CONFIG (ADR-0215): 1.5.30 adds a
// root only for `--add-dir` (measured: testdata/agy/1.5.30/trust/measured.txt),
// which the command takes from the roots alone, so its own flags name none,
// nor `--project` or `--new-project`; and the variables it pins and unsets
// are the update switch and the two that move agy's own directories.
//
// Mutations, each red: put an `--add-dir` in the command; pin another
// variable.
func TestNoSwitchAnAntigravityRunSetsLoadsADirectorysConfig(t *testing.T) {
	t.Parallel()
	cmd := agyCommand(sandbox.RunRequest{Model: "m", Effort: "high"})
	for _, flag := range []string{"--add-dir", "--project", "--new-project"} {
		if strings.Contains(cmd, flag) {
			t.Errorf("the command sets %s itself: %s", flag, cmd)
		}
	}
	if !strings.HasSuffix(cmd, ` "$@"`) {
		t.Errorf("the command takes its roots from nowhere but the script's arguments: %s", cmd)
	}
	pins := AntigravityCLI{}.Pins(t.Context(), sandbox.RunRequest{}, Paths{})
	want := Pinned{Name: "AGY_CLI_DISABLE_AUTO_UPDATE", Value: "true"}
	if len(pins) != 1 || pins[0] != want {
		t.Errorf("a run pins %+v, want the update switch alone", pins)
	}
	unset := AntigravityCLI{}.Output(Paths{}).Unset
	if got := strings.Join(unset, " "); got != "ANTIGRAVITY_CONFIG_REL_DIR ANTIGRAVITY_EXECUTABLE_DATA_DIR" {
		t.Errorf("a run unsets %q", unset)
	}
}

// A RUN'S LAUNCH HOLDS ITS HOME AND ITS CHECKOUTS TO THE NAMES IT STAGES: the
// servers of its mcp_config.json, the hook of its hooks.json and the agent
// its agent file names, Crewlet's own server added for the checkouts alone,
// so a home or a trusted checkout declaring or defining one is refused (the
// note helper's TestAHomeDeclaringTheRunsHookOrServerRefusesTheStart and
// TestATrustedCheckoutDeclaringTheRunsHookOrServerIsNotAdded); the home its
// own, with every root agy loads there.
//
// Mutations, each red: write the launch before the names are drawn; drop the
// run's servers, its hook, its agent or the home; leave the home unwritten.
func TestARunsLaunchHoldsItsHomeAndCheckoutsToTheNamesItStages(t *testing.T) {
	t.Parallel()
	box := agyBox()
	p := PathsFor(box)
	servers := map[string]sandbox.MCPServer{"crewlet": {Transport: sandbox.TransportHTTP, URL: "http://bridge.example.com/mcp"},
		"ci": {Command: "ci-mcp"}}
	if _, err := (AntigravityCLI{}).WriteConfig(t.Context(), box, sandbox.RunRequest{Brief: "go", MCPServers: servers},
		Session{}, p); err != nil {
		t.Fatalf("WriteConfig: %v", err)
	}
	var staged struct {
		MCPServers map[string]json.RawMessage `json:"mcpServers"`
	}
	var hooks map[string]json.RawMessage
	if err := json.Unmarshal([]byte(readBox(t, box, p.AgyStage()+"/.agents/mcp_config.json")), &staged); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(readBox(t, box, p.AgyStage()+"/.agents/hooks.json")), &hooks); err != nil {
		t.Fatal(err)
	}
	own := slices.Sorted(maps.Keys(staged.MCPServers))
	hook := slices.Collect(maps.Keys(hooks))
	agent := strings.TrimSuffix(readBox(t, box, p.AgyAgent()), "\n")
	var launch struct {
		RepoConfig struct {
			Servers []string `json:"servers"`
			Hooks   []string `json:"hooks"`
			Agent   string   `json:"agent"`
			Home    struct {
				Dir     string   `json:"dir"`
				Roots   []string `json:"roots"`
				Plugins []string `json:"plugins"`
				Agents  []string `json:"agents"`
				Servers []string `json:"servers"`
			} `json:"home"`
		} `json:"repoConfig"`
	}
	if err := json.Unmarshal([]byte(readBox(t, box, p.AgyCheckoutLaunch())), &launch); err != nil {
		t.Fatal(err)
	}
	got, home := launch.RepoConfig, launch.RepoConfig.Home
	if len(own) != 2 || len(hook) != 1 || agent == "" ||
		!slices.Equal(got.Servers, append([]string{config.ToolServerName}, own...)) ||
		!slices.Equal(got.Hooks, hook) || got.Agent != agent {
		t.Errorf("the launch holds checkouts to the servers %q, hooks %q and agent %q, want %q, %q and %q",
			got.Servers, got.Hooks, got.Agent, append([]string{config.ToolServerName}, own...), hook, agent)
	}
	if !slices.Equal(home.Servers, own) || home.Dir != p.Home ||
		!slices.Equal(home.Roots, append([]string{".gemini/config"}, agyRootDirs...)) ||
		!slices.Equal(home.Plugins, []string{".gemini/antigravity-cli", ".gemini/antigravity-cli/builtin"}) ||
		!slices.Equal(home.Agents, []string{".gemini", ".gemini/antigravity-cli"}) {
		t.Errorf("the launch holds the home %+v, want %s's roots held to the servers %q", home, p.Home, own)
	}
}
