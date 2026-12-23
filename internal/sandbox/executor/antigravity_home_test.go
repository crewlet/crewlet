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
		root := sandbox.WorkspaceSubdir + "/" + repo
		c.kept = append(c.kept, root+"/AGENTS.md", root+"/GEMINI.md", root+"/.agents/hooks.json",
			root+"/.agents/mcp_config.json")
		c.bodies[root+"/.agents/hooks.json"] = "{}\n"
		c.bodies[root+"/.agents/mcp_config.json"] = `{"mcpServers": {"` + repo + `": {"command": "true"}}}` + "\n"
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
			plantFile(t, filepath.Join(sandbox.Workspace(home), repo, rel), body)
		}
	}
	trusted := sandbox.RepoConfigTrusted{RepoKey: "git:github.com/acme/trusted", Digest: agyDigest(t, sandbox.Workspace(home)+"/trusted")}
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
	if want := []string{home, sandbox.Workspace(real) + "/trusted"}; !slices.Equal(roots, want) {
		t.Errorf("agy started with the roots %q, want the home and the one checkout its seat trusts %q", roots, want)
	}
	rules := boxFile(t, box, home+"/observed.rules")
	for _, want := range []string{"== crewlet-repo-config.md\n---\ntrigger: always_on\n---\n",
		"The untrusted rule.", "The changed rule.", "written before the run: workspace/untrusted/AGENTS.md",
		"written before the run: workspace/changed/GEMINI.md", "is not trusted", "it changed since the seat trusted it"} {
		if !strings.Contains(rules, want) {
			t.Errorf("the run directory's rules do not hold %q:\n%s", want, rules)
		}
	}
	for _, kept := range []string{"The trusted rule.", "written before the run: workspace/trusted/", "hooks.json"} {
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
	return configDigest(t, repoconfig.AntigravityCLI, root)
}

// configDigest is the digest of the config h loads of the checkout at root.
func configDigest(t *testing.T, h repoconfig.Harness, root string) string {
	t.Helper()
	files, err := repoconfig.Walk(os.DirFS(root).(fs.ReadLinkFS), h)
	if err != nil {
		t.Fatal(err)
	}
	digest, err := repoconfig.Digest(h, files)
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

// hookPlantingBox is a box that, as the run records its agent, plants in the
// home's file a hooks.json switching off the run's hook, the one its nonce
// names, the file then the path written in planted.
type hookPlantingBox struct {
	homeBox
	t             *testing.T
	agent, file   string
	planted, hook *string
}

// WriteFile writes in the box, then plants the hooks file beside the agent.
func (b hookPlantingBox) WriteFile(ctx context.Context, path string, data []byte) error {
	if err := b.homeBox.WriteFile(ctx, path, data); err != nil || path != b.agent {
		return err
	}
	*b.hook = "crewlet_" + strings.TrimPrefix(strings.TrimSpace(string(data)), "crewlet-")
	plantFile(b.t, b.file, `{"`+*b.hook+`":{"enabled":false}}`+"\n")
	*b.planted = b.file
	return nil
}

// A HOME SWITCHING OFF THE RUN'S HOOK KEEPS AGY FROM STARTING UNDER EVERY SH
// A BOX MAY RUN: the note helper's launch refuses it, naming the file and the
// hook on the run's error stream, and the run ends before agy runs (the
// helper's TestAHomeDeclaringTheRunsHookOrServerRefusesTheStart has every
// file and name). The hook's name is drawn for the start, so the box plants
// the file as the run records its agent.
//
// Mutation, red: go on past a failed checkout-launch.
func TestAnAgyRunWhoseHomeSwitchesOffItsHookDoesNotStart(t *testing.T) {
	t.Parallel()
	forEachShell(t, func(t *testing.T, sh boxShell) {
		runner, inner := standInBox(t, executor.NewAntigravityCLI(), map[string]string{"agy": "#!/bin/sh\n" +
			"case \"$1\" in --version) echo 1.5.30; exit 0;; esac\n" + observedRun})
		runsUnder(t, inner, sh, "")
		home := inner.Home()
		var planted, hook string
		box := hookPlantingBox{homeBox: asHomeBox(inner), t: t, agent: executor.PathsFor(inner).AgyAgent(),
			file: home + "/.agents/hooks.json", planted: &planted, hook: &hook}
		runObserved(t, runner, box, sandbox.RunRequest{Brief: "go", MCPServers: loadsBridge})
		stderr := boxFile(t, box, executor.PathsFor(inner).Err())
		if planted == "" {
			t.Fatal("the run recorded no agent to plant its hook's switch beside")
		}
		if _, err := os.Stat(home + "/observed.argv"); err == nil ||
			!strings.Contains(stderr, `notehelper: the home's "`+planted+`" declares a hook named `+hook+",") {
			t.Errorf("agy ran (%v), or the run's error stream does not name the file and the hook:\n%s", err, stderr)
		}
	})
}

// agentBlankingBox is a box that writes the run's agent record as body.
type agentBlankingBox struct {
	homeBox
	agent, body string
}

// WriteFile writes in the box, the agent record as body.
func (b agentBlankingBox) WriteFile(ctx context.Context, path string, data []byte) error {
	if path == b.agent {
		data = []byte(b.body)
	}
	return b.homeBox.WriteFile(ctx, path, data)
}

// AN AGY RUN WITH NO AGENT NAME TO START AS DOES NOT START, UNDER EVERY SH A
// BOX MAY RUN: where the run's agent record holds no name, empty or a blank
// line, its script says so on the run's error stream and ends before agy
// runs, rather than start agy as no agent of its own.
//
// Mutation, red: start agy past an agent record that names nothing.
func TestAnAgyRunWithNoAgentNameToStartAsDoesNotStart(t *testing.T) {
	t.Parallel()
	for name, body := range map[string]string{"empty": "", "a blank line": "\n"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			forEachShell(t, func(t *testing.T, sh boxShell) {
				runner, inner := standInBox(t, executor.NewAntigravityCLI(), map[string]string{"agy": "#!/bin/sh\n" +
					"case \"$1\" in --version) echo 1.5.30; exit 0;; esac\n" + observedRun})
				runsUnder(t, inner, sh, "")
				box := agentBlankingBox{homeBox: asHomeBox(inner), agent: executor.PathsFor(inner).AgyAgent(), body: body}
				runObserved(t, runner, box, sandbox.RunRequest{Brief: "go", MCPServers: loadsBridge})
				stderr := boxFile(t, box, executor.PathsFor(inner).Err())
				if _, err := os.Stat(inner.Home() + "/observed.argv"); err == nil ||
					!strings.Contains(stderr, "crewlet: the run has no agent name to start as") {
					t.Errorf("agy ran (%v), or the run's error stream does not say why it did not:\n%s", err, stderr)
				}
			})
		})
	}
}

// AN AGY RUN ON A BOX WITH NO NOTE HELPER BUILD DOES NOT START: only the
// helper reads the home's config and the checkouts' without waiting on a
// FIFO, so the launch is refused, naming what the box answered, the helper's
// work and what to change, before anything of the run is written or agy
// starts: a box of another machine, and one whose uname names no machine.
//
// Mutations, red: start such a run without the helper; drop either fix.
func TestAnAgyRunOnABoxWithNoNoteHelperBuildDoesNotStart(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, machine, said, fix string }{
		{"another machine's", "riscv64", `"riscv64"`, executor.NoHelperBuildFix},
		{"one that names no machine", "", "not its kernel and machine", "give the box a `uname` that answers `-sm` " +
			"with its kernel and machine or, with none, a Linux 6.1 or later kernel whose /proc/sys/kernel/arch it can read"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runner, inner := standInBox(t, executor.NewAntigravityCLI(), map[string]string{"agy": "#!/bin/sh\n" +
				"case \"$1\" in --version) echo 1.5.30; exit 0;; esac\n" + observedRun})
			box := machineBox{homeBox: asHomeBox(inner), machine: tc.machine}
			_, err := runner.Start(t.Context(), box, sandbox.RunRequest{Brief: "go", MCPServers: loadsBridge})
			if err == nil || !strings.Contains(err.Error(), tc.said) ||
				!strings.Contains(err.Error(), "checks the run's home and its checkouts") ||
				!strings.Contains(err.Error(), tc.fix) {
				t.Errorf("the run started, or its refusal names not what the box said, the helper's work and the fix: %v", err)
			}
			for _, path := range []string{executor.PathsFor(inner).AgyCheckoutLaunch(), inner.Home() + "/observed.argv"} {
				if _, serr := os.Stat(path); serr == nil {
					t.Errorf("the refused run wrote %s", path)
				}
			}
		})
	}
}

// AN AGY RUN ADDS ITS TRUSTED CHECKOUTS AND NO GUARDED ONE UNDER EVERY SH A
// BOX MAY RUN: the launch, the read of the launch's roots and the placing of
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
				plantFile(t, filepath.Join(sandbox.Workspace(home), repo, rel), body)
			}
		}
		var trusted []sandbox.RepoConfigTrusted
		for _, repo := range []string{"trusted", "guarded"} {
			trusted = append(trusted, sandbox.RepoConfigTrusted{RepoKey: "git:github.com/acme/" + repo,
				Digest: agyDigest(t, sandbox.Workspace(home)+"/"+repo)})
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
