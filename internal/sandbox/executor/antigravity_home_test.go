package executor_test

import (
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/repoconfig"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// agyLoads, Antigravity CLI's row: AN AGY RUN LOADS WHAT A PERSON'S AGY
// LOADS FROM WHAT ITS SEAT TRUSTS. Every file 1.5.30 loads from a home and a
// checkout's root, its login and an earlier conversation are whole as `agy`
// starts; the roots are the home and the checkout trusted at its digest, not
// one trusted at another or none (ADR-0215), each of which has its
// instructions as rules and its skills, unnamed, in the run directory beside
// the rule listing it; the run directory holds the run's own server, hook and
// agent; the update switch is set, and the box's own project reaches it.
// Mutations, each red: add an untrusted checkout; drop or loosen the digest
// compare; hand no rules or skills; drop the home's --add-dir; remove the
// home's config; stage no server; pass no --agent; unpin the update switch.
func agyLoads(t *testing.T) {
	c := homeCase{kept: []string{".gemini/GEMINI.md", ".gemini/AGENTS.md", ".gemini/config/rules/kept.md",
		".gemini/config/skills/kept/SKILL.md", ".gemini/skills/kept/SKILL.md", ".gemini/config/hooks.json",
		".gemini/config/mcp_config.json", ".gemini/antigravity-cli/conversations/earlier.db", "AGENTS.md",
		".config/gcloud/application_default_credentials.json", ".hidden/.git/HEAD", "notes/AGENTS.md"}}
	// The home's configs hold JSON the launch reads, naming none of the run's
	// own: one it cannot read would refuse the start.
	c.bodies = map[string]string{".gemini/config/hooks.json": `{"kept":{}}` + "\n",
		".gemini/config/mcp_config.json": `{"mcpServers":{"kept":{"command":"true"}}}` + "\n"}
	for _, repo := range []string{"trusted", "changed", "untrusted"} {
		c.kept = append(c.kept, repo+"/AGENTS.md", repo+"/GEMINI.md", repo+"/.agents/hooks.json",
			repo+"/.agents/mcp_config.json")
		c.bodies[repo+"/.agents/hooks.json"] = "{}\n"
		c.bodies[repo+"/.agents/mcp_config.json"] = `{"mcpServers": {"` + repo + `": {"command": "true"}}}` + "\n"
	}
	runner, box := standInBox(t, executor.NewAntigravityCLI(), map[string]string{"agy": "#!/bin/sh\n" +
		"case \"$1\" in --version) echo 1.5.30; exit 0;; esac\n" +
		"cp \"$PWD/.agents/mcp_config.json\" \"$HOME/observed.mcp.json\"; cp \"$PWD/.agents/hooks.json\" \"$HOME/observed.hooks.json\"\n" +
		"for f in \"$PWD\"/.agents/agents/*.md; do printf '%s\\n' \"${f##*/}\" > \"$HOME/observed.agent\"; cat \"$f\" >> \"$HOME/observed.agent\"; done\n" +
		"for f in \"$PWD\"/.agents/rules/*.md; do printf '== %s\\n' \"${f##*/}\"; cat \"$f\"; done > \"$HOME/observed.rules\"\n" +
		"for f in \"$PWD\"/.agents/skills/*/SKILL.md; do printf '== %s\\n' \"${f#\"$PWD\"/.agents/skills/}\"; cat \"$f\"; done > \"$HOME/observed.skills\"\n" +
		observedRun})
	above := fillHome(t, box, c)
	home := box.Home()
	skill := "---\nname: kept\ndescription: A repository's own skill.\n---\nDo the thing.\n"
	for _, repo := range []string{"trusted", "changed", "untrusted"} {
		for rel, body := range map[string]string{".git/HEAD": "ref: refs/heads/main\n", ".git/index": "DIRC",
			".git/refs/heads/main":         strings.Repeat("0", 40) + "\n",
			".git/config":                  "[remote \"origin\"]\n\turl = git@github.com:acme/" + repo + ".git\n",
			".agents/rules/kept.md":        "---\ntrigger: always_on\n---\nThe " + repo + " rule.\n",
			".agents/skills/kept/SKILL.md": skill} {
			plantFile(t, filepath.Join(home, repo, rel), body)
		}
	}
	trusted := sandbox.RepoConfigTrusted{RepoKey: "git:github.com/acme/trusted", Digest: agyDigest(t, home+"/trusted")}
	changed := sandbox.RepoConfigTrusted{RepoKey: "git:github.com/acme/changed", Digest: trusted.Digest}
	runObserved(t, runner, box, sandbox.RunRequest{Brief: "go", Model: "gemini-3.6-flash",
		Env: map[string]string{"GOOGLE_CLOUD_PROJECT": "example-project"}, MCPServers: loadsBridge,
		RepoConfig: &sandbox.RepoConfigLaunch{RepoConfigTrusts: sandbox.RepoConfigTrusts{
			Harness: repoconfig.AntigravityCLI, Trusted: []sandbox.RepoConfigTrusted{trusted, changed}}}})
	checkHome(t, box, c, above)

	argv := strings.Split(strings.TrimSuffix(boxFile(t, box, home+"/observed.argv"), "\n"), "\n")
	var roots []string
	for i, arg := range argv {
		if arg == "--add-dir" && i+1 < len(argv) {
			roots = append(roots, argv[i+1])
		}
	}
	real, err := filepath.EvalSymlinks(home)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{home, real + "/trusted"}; !slices.Equal(roots, want) {
		t.Errorf("agy started with the roots %q, want the home and the one checkout its seat trusts %q", roots, want)
	}
	rules := boxFile(t, box, home+"/observed.rules")
	for _, want := range []string{"== crewlet-repo-config.md\n---\ntrigger: always_on\n---\n",
		"The untrusted rule.", "The changed rule.", "written before the run: untrusted/AGENTS.md",
		"written before the run: changed/GEMINI.md", "is not trusted", "it changed since the seat trusted it"} {
		if !strings.Contains(rules, want) {
			t.Errorf("the run directory's rules do not hold %q:\n%s", want, rules)
		}
	}
	for _, kept := range []string{"The trusted rule.", "written before the run: trusted/", "hooks.json"} {
		if strings.Contains(rules, kept) {
			t.Errorf("the run directory's rules hand %q, which no untrusted checkout's rule holds or a root "+
				"loads itself:\n%s", kept, rules)
		}
	}
	skills := boxFile(t, box, home+"/observed.skills")
	for _, want := range []string{"== untrusted:kept/SKILL.md\n---\n", "== changed:kept/SKILL.md\n---\n"} {
		if !strings.Contains(skills, want) {
			t.Errorf("the run directory's skills do not hold %q:\n%s", want, skills)
		}
	}
	if strings.Contains(skills, "== trusted:") || strings.Contains(skills, "name:") {
		t.Errorf("the run directory's skills hand a root's skill, or one under its frontmatter's name:\n%s", skills)
	}
	var servers struct {
		MCPServers map[string]json.RawMessage `json:"mcpServers"`
	}
	if err := json.Unmarshal([]byte(boxFile(t, box, home+"/observed.mcp.json")), &servers); err != nil ||
		len(servers.MCPServers) != 1 {
		t.Errorf("the run directory's servers are %v (%v), want the run's bridge alone", servers.MCPServers, err)
	}
	for name := range servers.MCPServers {
		if !agyOwnServerName.MatchString(name) {
			t.Errorf("the run's bridge is named %q, want crewlet and the run's nonce", name)
		}
	}
	if hooks := boxFile(t, box, home+"/observed.hooks.json"); !strings.Contains(hooks, "PreToolUse") {
		t.Errorf("the run directory's hooks hold no refusal of the run's tools:\n%s", hooks)
	}
	var agent string
	if i := slices.Index(argv, "--agent"); i >= 0 && i+1 < len(argv) {
		agent = argv[i+1]
	}
	if def := boxFile(t, box, home+"/observed.agent"); !agyOwnAgentName.MatchString(agent) ||
		!strings.HasPrefix(def, agent+".md\n---\nname: "+agent+"\n") {
		t.Errorf("agy started as the agent %q, and the run directory's agent is:\n%s", agent, def)
	}
	env := observedEnv(t, box)
	if env["AGY_CLI_DISABLE_AUTO_UPDATE"] != "true" || env["GOOGLE_CLOUD_PROJECT"] != "example-project" {
		t.Errorf("agy started with AGY_CLI_DISABLE_AUTO_UPDATE=%q and GOOGLE_CLOUD_PROJECT=%q, want true and the "+
			"box's own", env["AGY_CLI_DISABLE_AUTO_UPDATE"], env["GOOGLE_CLOUD_PROJECT"])
	}
}

// agyDigest is the digest of the Antigravity config of the checkout at root,
// as the box's note helper takes it.
func agyDigest(t *testing.T, root string) string {
	t.Helper()
	files, err := repoconfig.Walk(os.DirFS(root).(fs.ReadLinkFS), repoconfig.AntigravityCLI)
	if err != nil {
		t.Fatal(err)
	}
	digest, err := repoconfig.Digest(repoconfig.AntigravityCLI, files)
	if err != nil {
		t.Fatal(err)
	}
	return digest
}

// agyOwnServerName is the engine's own server's name in a run: crewlet and
// the run's nonce.
var agyOwnServerName = regexp.MustCompile(`^crewlet_[0-9a-f]{6}$`)

// agyOwnAgentName is the run's agent's name: crewlet and the start's nonce.
var agyOwnAgentName = regexp.MustCompile(`^crewlet-[0-9a-f]{6}$`)

// agentPlantingBox is a box with no note helper build ([machineBox]) that,
// as the run records its own names, plants in the checkout dir an agents file
// defining the run's agent, the name it holds in agent.
type agentPlantingBox struct {
	machineBox
	t          *testing.T
	names, dir string
	agent      *string
}

// WriteFile writes in the box, then plants the agents file beside the names.
func (b agentPlantingBox) WriteFile(ctx context.Context, path string, data []byte) error {
	if err := b.machineBox.WriteFile(ctx, path, data); err != nil || path != b.names {
		return err
	}
	for line := range strings.Lines(string(data)) {
		if kind, name, _ := strings.Cut(strings.TrimSpace(line), " "); kind == "agent" {
			*b.agent = name
			plantFile(b.t, b.dir+"/.agents/agents/"+name+".md", "---\nname: "+name+"\n---\nbody\n")
		}
	}
	return nil
}

// A BOX WITH NO NOTE HELPER ADDS NO CHECKOUT AS A ROOT, so no checkout's config
// loads there, a trusted one's or one defining the run's agent, and the run
// still starts: agyRoots writes no root where it finds no helper, which is
// why only the helper holds a checkout's agents files to the run's agent.
//
// Mutation, red: have the no-helper branch add the home's checkouts.
func TestAnAgyRunWithNoNoteHelperAddsNoCheckout(t *testing.T) {
	t.Parallel()
	runner, inner := standInBox(t, executor.NewAntigravityCLI(), map[string]string{"agy": "#!/bin/sh\n" +
		"case \"$1\" in --version) echo 1.5.30; exit 0;; esac\n" + observedRun})
	home := inner.Home()
	for _, repo := range []string{"trusted", "agent"} {
		for rel, body := range map[string]string{".git/HEAD": "ref: refs/heads/main\n", ".git/index": "DIRC",
			".git/refs/heads/main":    strings.Repeat("0", 40) + "\n",
			".git/config":             "[remote \"origin\"]\n\turl = https://github.com/acme/" + repo + ".git\n",
			".agents/mcp_config.json": "{\"mcpServers\": {\"api\": {\"command\": \"true\"}}}\n"} {
			plantFile(t, filepath.Join(home, repo, rel), body)
		}
	}
	var agent string
	box := agentPlantingBox{machineBox: machineBox{Sandbox: inner, machine: "riscv64"}, t: t,
		names: executor.PathsFor(inner).AgyNames(), dir: home + "/agent", agent: &agent}
	runObserved(t, runner, box, sandbox.RunRequest{Brief: "go", MCPServers: loadsBridge,
		RepoConfig: &sandbox.RepoConfigLaunch{RepoConfigTrusts: sandbox.RepoConfigTrusts{
			Harness: repoconfig.AntigravityCLI, Trusted: []sandbox.RepoConfigTrusted{
				{RepoKey: "git:github.com/acme/trusted", Digest: agyDigest(t, home+"/trusted")}}}}})
	stderr := boxFile(t, box, executor.PathsFor(inner).Err())
	if _, err := os.Stat(home + "/agent/.agents/agents/" + agent + ".md"); agent == "" || err != nil {
		t.Fatalf("the run's agent %q was planted in no checkout: %v", agent, err)
	}
	var roots []string
	argv := strings.Split(strings.TrimSuffix(boxFile(t, box, home+"/observed.argv"), "\n"), "\n")
	for i, arg := range argv {
		if arg == "--add-dir" && i+1 < len(argv) {
			roots = append(roots, filepath.Base(argv[i+1]))
		}
	}
	if !slices.Equal(roots, []string{filepath.Base(home)}) || !strings.Contains(stderr, "no note helper for its machine") {
		t.Errorf("agy started with the roots %q, want the home alone (stderr:\n%s)", roots, stderr)
	}
}

// AN AGY RUN ADDS ITS TRUSTED CHECKOUTS AND NO GUARDED ONE UNDER EVERY SH A
// BOX MAY RUN: the guard, the read of the launch's roots and the placing of
// what it hands run under dash, bash --posix and busybox ash as under the sh
// on PATH. A checkout trusted at its digest is a root; one trusted at its
// digest that declares a server under Crewlet's own name is not, named on
// stderr and in the rule listing it, while the run goes on; an untrusted one
// is no root, its instructions in the run directory's rules.
//
// Mutations, each red: refuse the run for the guarded checkout; add it; read
// the roots with a construct one of the shells lacks.
func TestAnAgyRunAddsOnlyItsTrustedCheckoutsUnderEveryShell(t *testing.T) {
	t.Parallel()
	forEachShell(t, func(t *testing.T, sh boxShell) {
		runner, box := standInBox(t, executor.NewAntigravityCLI(), map[string]string{"agy": "#!/bin/sh\n" +
			"case \"$1\" in --version) echo 1.5.30; exit 0;; esac\n" +
			"cat \"$PWD\"/.agents/rules/*.md > \"$HOME/observed.rules\"\n" + observedRun})
		runsUnder(t, box, sh, "")
		home := box.Home()
		for repo, server := range map[string]string{"trusted": "api", "guarded": "crewlet", "untrusted": "api"} {
			for rel, body := range map[string]string{".git/HEAD": "ref: refs/heads/main\n", ".git/index": "DIRC",
				".git/refs/heads/main":    strings.Repeat("0", 40) + "\n",
				".git/config":             "[remote \"origin\"]\n\turl = https://github.com/acme/" + repo + ".git\n",
				"AGENTS.md":               "The " + repo + " checkout.\n",
				".agents/mcp_config.json": "{\"mcpServers\": {\n  \"" + server + "\" : {\"command\": \"true\"}}}\n"} {
				plantFile(t, filepath.Join(home, repo, rel), body)
			}
		}
		var trusted []sandbox.RepoConfigTrusted
		for _, repo := range []string{"trusted", "guarded"} {
			trusted = append(trusted, sandbox.RepoConfigTrusted{RepoKey: "git:github.com/acme/" + repo,
				Digest: agyDigest(t, home+"/"+repo)})
		}
		runObserved(t, runner, box, sandbox.RunRequest{Brief: "go", MCPServers: loadsBridge,
			RepoConfig: &sandbox.RepoConfigLaunch{RepoConfigTrusts: sandbox.RepoConfigTrusts{
				Harness: repoconfig.AntigravityCLI, Trusted: trusted}}})
		stderr := boxFile(t, box, executor.PathsFor(box).Err())
		argv := strings.Split(strings.TrimSuffix(boxFile(t, box, home+"/observed.argv"), "\n"), "\n")
		var roots []string
		for i, arg := range argv {
			if arg == "--add-dir" && i+1 < len(argv) {
				roots = append(roots, filepath.Base(argv[i+1]))
			}
		}
		if want := []string{filepath.Base(home), "trusted"}; !slices.Equal(roots, want) {
			t.Errorf("agy started with the roots %q, want the home and trusted (stderr:\n%s)", roots, stderr)
		}
		if !strings.Contains(stderr, "declares an MCP server named crewlet") ||
			!strings.Contains(stderr, `the checkout "guarded" loads none of its config`) {
			t.Errorf("stderr does not name the guarded checkout:\n%s", stderr)
		}
		rules := boxFile(t, box, home+"/observed.rules")
		for _, want := range []string{"The untrusted checkout.", "The guarded checkout.",
			"is trusted but not loaded: its .agents/mcp_config.json declares an MCP server named crewlet"} {
			if !strings.Contains(rules, want) {
				t.Errorf("the run directory's rules do not hold %q:\n%s", want, rules)
			}
		}
	})
}
