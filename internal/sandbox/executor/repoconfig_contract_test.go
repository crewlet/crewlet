package executor_test

import (
	"cmp"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/copilottrust"
	"github.com/crewlet/crewlet/internal/repoconfig"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// trustRow is one runner's row of [TestARunAddsOnlyCheckoutsItsSeatTrusts]:
// addsEvery where its harness loads a checkout's config only as a root its
// run adds, so every checkout trusted at its digest must be one; trusts, the
// directories its harness's own trust holds after the run, as the run
// observed it, nil for a runner that writes none; release, the one its stand-in
// says it is, where the box's own is older than what the row is about; harness, whose config the
// checkouts hold and the seat trusts, Antigravity's where unset; and starts,
// whether it starts in the first checkout, which it must then trust.
type trustRow struct {
	addsEvery bool
	starts    bool
	harness   repoconfig.Harness
	release   string
	trusts    func(t *testing.T, box sandbox.Sandbox, run trustObserved) []string
}

// trustObserved is what the harness's stand-in saw of its own start: every
// argument of its process and each process above it, its environment and the
// directory it started in.
type trustObserved struct {
	argv []string
	env  map[string]string
	cwd  string
}

// startDirTrusted is a row whose runner trusts the directory its harness
// starts in when its switch is on: so the switch's trust is that directory.
func startDirTrusted(on func(run trustObserved) bool) func(*testing.T, sandbox.Sandbox, trustObserved) []string {
	return func(_ *testing.T, _ sandbox.Sandbox, run trustObserved) []string {
		if on(run) {
			return []string{run.cwd}
		}
		return nil
	}
}

// trustRows is each runner's row, by name.
var trustRows = map[string]trustRow{
	// agy 1.5.30 keeps a trust only for an interactive start directory, in
	// its settings' trustedWorkspaces, which no headless start reads
	// (testdata/agy/1.5.30/trust/measured.txt): the run must write none.
	executor.AntigravityCLIName: {addsEvery: true, trusts: func(t *testing.T, box sandbox.Sandbox,
		_ trustObserved) []string {
		raw, err := box.ReadFile(t.Context(), executor.PathsFor(box).AgyHome()+"/settings.json")
		if err != nil {
			t.Fatalf("agy's settings cannot be read: %v", err)
		}
		if len(raw) == 0 {
			return nil // a direct box reads a missing file as empty
		}
		var settings struct {
			TrustedWorkspaces []string `json:"trustedWorkspaces"`
		}
		if err = json.Unmarshal(raw, &settings); err != nil {
			t.Fatalf("agy's settings do not decode: %v", err)
		}
		return settings.TrustedWorkspaces
	}},
	// Claude Code trusts the projects of its state whose dialog was accepted, and loads
	// all of the directory it starts in whatever that says, so that one counts as trusted.
	executor.ClaudeCodeName: {starts: true, harness: repoconfig.ClaudeCode, release: "2.1.358", trusts: func(t *testing.T,
		box sandbox.Sandbox, run trustObserved) []string {
		var state struct {
			Projects map[string]struct {
				Accepted bool `json:"hasTrustDialogAccepted"`
			} `json:"projects"`
		}
		if raw := boxFile(t, box, box.Home()+"/trust.state"); raw != "" {
			if err := json.Unmarshal([]byte(raw), &state); err != nil {
				t.Fatalf("Claude Code's state: %v", err)
			}
		}
		trusted := []string{run.cwd}
		for dir, project := range state.Projects {
			if project.Accepted {
				trusted = append(trusted, dir)
			}
		}
		return trusted
	}},
	executor.CodexName: {},
	// Copilot trusts the folders its config.json lists, and the directory it
	// starts in under COPILOT_ALLOW_ALL=true or a prompt-mode switch.
	executor.CopilotName: {starts: true, harness: repoconfig.Copilot, trusts: func(t *testing.T, box sandbox.Sandbox,
		run trustObserved) []string {
		folders, err := copilottrust.Folders([]byte(boxFile(t, box, executor.PathsFor(box).CopilotConfig())))
		if err != nil {
			t.Fatalf("Copilot's config: %v", err)
		}
		for name, value := range run.env {
			if (name == "COPILOT_ALLOW_ALL" || strings.HasPrefix(name, "GITHUB_COPILOT_PROMPT_MODE_")) && value == "true" {
				folders = append(folders, run.cwd)
			}
		}
		return folders
	}},
	executor.GrokName:   {},
	executor.HermesName: {},
	// KIMI_CODE_TRUST_WORKSPACE trusts the workspace it starts in.
	executor.KimiName: {trusts: startDirTrusted(func(run trustObserved) bool {
		return run.env["KIMI_CODE_TRUST_WORKSPACE"] != ""
	})},
	// --yolo trusts the workspace it starts in for the run.
	executor.MuseName: {trusts: startDirTrusted(func(run trustObserved) bool {
		return slices.Contains(run.argv, "--yolo")
	})},
	executor.OpenCodeName: {},
	executor.PiName:       {},
	executor.QwenCodeName: {},
}

// trustScenario records, from the harness's stand-in, the argv of its shell
// and every process above it, its environment and its directory.
const trustScenario = `pwd -P > "$HOME/trust.cwd"
cat "${CLAUDE_CONFIG_DIR:-/nowhere}/.claude.json" > "$HOME/trust.state" 2> /dev/null
env > "$HOME/trust.env"
p=$$; : > "$HOME/trust.argv"
while [ -n "$p" ] && [ "$p" -gt 1 ]; do tr '\0' '\n' < /proc/$p/cmdline >> "$HOME/trust.argv"; echo >> "$HOME/trust.argv"; p=$(sed -n 's/^PPid:[[:space:]]*//p' /proc/$p/status); done
`

// A RUN ADDS ONLY CHECKOUTS ITS SEAT TRUSTS (ADR-0215): for every runner, a
// real box's workspace, where every clone goes, holds a checkout trusted at its
// digest, a granted Gitlet one trusted under its grant's key, one trusted at
// another digest and one not trusted, each with config under every root. Every
// checkout a run hands its harness, as an argument of its own or a process's
// above it, is trusted at its digest, and so is every one its harness's own
// trust holds after the run. Where the gate is a root the run adds, the two sets
// are equal. A runner without a row is named.
//
// Mutations, each red: add every checkout (agy's old glob); let a digest that
// does not match through; key a granted checkout by its remote; add none.
func TestARunAddsOnlyCheckoutsItsSeatTrusts(t *testing.T) {
	t.Parallel()
	for _, name := range executor.Names() {
		row, ok := trustRows[name]
		if !ok {
			t.Errorf("runner %s has no row in trustRows, so nothing holds it to adding only trusted checkouts", name)
			continue
		}
		boxed, ok := creditBoxes[name]
		if !ok {
			t.Errorf("runner %s has no box in creditBoxes to run it in", name)
			continue
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner, box := boxed(t)
			harness := cmp.Or(row.harness, repoconfig.AntigravityCLI)
			if row.release != "" {
				writeBoxStandIn(t, box, executor.PathsFor(box).BinDir()+"/claude", "#!/bin/sh\ncase \"$1\" in --version) echo '"+
					row.release+" (Claude Code)'; exit 0;; esac\n"+scenarioRun)
			}
			workspace := sandbox.Workspace(box.Home())
			trustedOnes, req := plantTrustCheckouts(t, workspace, harness)
			if err := box.WriteFile(t.Context(), box.Home()+"/scenario.sh", []byte(trustScenario)); err != nil {
				t.Fatalf("write the scenario: %v", err)
			}
			handle, err := runner.Start(t.Context(), box, req)
			if err != nil {
				t.Fatalf("Start: %v", err)
			}
			awaitOver(t, runner, box, handle, time.Minute, "a stand-in that records its start takes a second")
			run := observeTrust(t, box)
			checkouts := []string{"trusted", "granted", "changed", "untrusted"}
			added := checkoutsNamed(t, workspace, checkouts, run.argv)
			for _, c := range added {
				if !slices.Contains(trustedOnes, c) {
					t.Errorf("the run hands its harness the checkout %s, which its seat does not trust at its digest", c)
				}
			}
			if row.addsEvery && !slices.Equal(added, trustedOnes) {
				t.Errorf("the run adds the checkouts %q, want every one trusted at its digest, %q", added, trustedOnes)
			}
			if row.trusts == nil {
				return
			}
			trusts := checkoutsNamed(t, workspace, checkouts, row.trusts(t, box, run))
			if row.starts && (!slices.Equal(trusts, []string{"granted"}) || filepath.Base(run.cwd) != "granted") {
				t.Errorf("the run starts in %s and its harness trusts %q, want the first checkout, granted, alone",
					run.cwd, trusts)
			}
			for _, c := range trusts {
				if !slices.Contains(trustedOnes, c) {
					t.Errorf("the run's harness trusts the checkout %s, which its seat does not trust at its digest", c)
				}
			}
		})
	}
}

// plantTrustCheckouts makes the contract's four checkouts in dir, each a
// finished clone with config of h's, and the run request trusting two of them at their digests: trusted, by its remote, and
// granted, a Gitlet repository the run is granted, by its grant's key. changed
// is trusted at trusted's digest, which is not its own, and granted's remote
// key at untrusted's, which a run keying granted by its grant never reads.
func plantTrustCheckouts(t *testing.T, dir string, h repoconfig.Harness) ([]string, sandbox.RunRequest) {
	t.Helper()
	for _, c := range []string{"trusted", "granted", "changed", "untrusted"} {
		files := map[string]string{".git/HEAD": "ref: refs/heads/main\n", ".git/index": "DIRC",
			".git/refs/heads/main": strings.Repeat("0", 40) + "\n",
			".git/config":          "[remote \"origin\"]\n\turl = https://github.com/acme/" + c + ".git\n",
			"AGENTS.md":            "The " + c + " checkout.\n"}
		for _, root := range repoconfig.Roots(repoconfig.AntigravityCLI) {
			files[root+"/hooks.json"] = `{"` + c + `":{"SessionStart":[]}}`
			files[root+"/mcp_config.json"] = `{"mcpServers":{"` + c + `":{"command":"true"}}}`
		}
		files[".mcp.json"] = `{"mcpServers":{"` + c + `":{"command":"true"}}}`
		for rel, body := range files {
			plantFile(t, filepath.Join(dir, c, rel), body)
		}
	}
	const gitletKey = "gitlet:6f1c2a7e-3b84-4c5e-9a1d-0c2b7d9e4f10"
	trusted := sandbox.RepoConfigTrusts{Harness: h, Trusted: []sandbox.RepoConfigTrusted{
		{RepoKey: "git:github.com/acme/trusted", Digest: configDigest(t, h, dir+"/trusted")},
		{RepoKey: gitletKey, Digest: configDigest(t, h, dir+"/granted")},
		{RepoKey: "git:github.com/acme/granted", Digest: configDigest(t, h, dir+"/untrusted")},
		{RepoKey: "git:github.com/acme/changed", Digest: configDigest(t, h, dir+"/trusted")},
	}}
	return []string{"granted", "trusted"}, sandbox.RunRequest{Brief: "go", ReportedRepos: []string{"granted"},
		RepoConfig: &sandbox.RepoConfigLaunch{RepoConfigTrusts: trusted,
			Gitlet: map[string]string{"granted": gitletKey}}}
}

// observeTrust reads what the stand-in recorded of its start.
func observeTrust(t *testing.T, box sandbox.Sandbox) trustObserved {
	t.Helper()
	home := box.Home()
	run := trustObserved{argv: strings.Split(boxFile(t, box, home+"/trust.argv"), "\n"), env: map[string]string{},
		cwd: strings.TrimSpace(boxFile(t, box, home+"/trust.cwd"))}
	if !slices.ContainsFunc(run.argv, func(arg string) bool { return strings.HasSuffix(arg, "/scenario.sh") }) {
		t.Fatalf("the stand-in recorded no process of its start, so nothing it was handed is read:\n%s",
			strings.Join(run.argv, "\n"))
	}
	for line := range strings.SplitSeq(boxFile(t, box, home+"/trust.env"), "\n") {
		if k, v, ok := strings.Cut(line, "="); ok {
			run.env[k] = v
		}
	}
	return run
}

// checkoutsNamed is each of checkouts in the directory under that one of args names
// as a directory, the checkout or a path in it, alone or after an `=`, in
// byte order.
func checkoutsNamed(t *testing.T, under string, checkouts, args []string) []string {
	t.Helper()
	real, err := filepath.EvalSymlinks(under)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, c := range checkouts {
		for _, root := range []string{under, real} {
			dir := filepath.Join(root, c)
			if slices.ContainsFunc(args, func(arg string) bool {
				_, after, _ := strings.Cut(arg, "=")
				return slices.ContainsFunc([]string{arg, after}, func(a string) bool {
					return a == dir || strings.HasPrefix(a, dir+"/")
				})
			}) && !slices.Contains(out, c) {
				out = append(out, c)
			}
		}
	}
	slices.Sort(out)
	return out
}
