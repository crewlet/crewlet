package executor_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/repoconfig"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/sandbox/sandboxtest"
	"github.com/crewlet/crewlet/internal/shellword"
)

// claudeStartView is a stand-in `claude` of the release in $HOME/release that records,
// in $HOME/seen, where it started, its argv, the settings it was handed, Claude Code's
// own state and the CLAUDE.md of each directory it was handed; then, for each file of
// $HOME/changes in turn, puts it in the place of the start's settings and runs the
// ConfigChange hook of the plugins it was started with, recording how that exited. Where
// $HOME/no-helper is, the note helper is gone first.
func claudeStartView(t *testing.T) string {
	t.Helper()
	return "#!/bin/sh\n" + sandboxtest.ClaudeFires(t) + `case "$1" in --version) cat "$HOME/release"; exit 0;; esac
rec=$HOME/seen; rm -rf "$rec"; mkdir -p "$rec"
pwd > "$rec/pwd"
printf '%s\n' "$@" > "$rec/argv"
env > "$rec/env"
cat "$CLAUDE_CONFIG_DIR/.claude.json" > "$rec/state" 2> /dev/null
prev= holds=
for a; do case "$prev" in --settings) cat "$a" > "$rec/settings"; ls -l "$a" > "$rec/settings.mode";; --add-dir) cat "$a/CLAUDE.md" >> "$rec/handed";; --plugin-dir) cat "$a/hooks/hooks.json" >> "$rec/hooks" 2> /dev/null; ! grep -q ConfigChange "$a/hooks/hooks.json" 2> /dev/null || holds=$a;; --append-system-prompt-file) cat "$a" > "$rec/system";; esac; prev=$a; done
[ ! -f "$HOME/no-helper" ] || rm -f "$HOME/.crewlet/claude-notehelper"
for f in "$HOME"/changes/*; do [ -f "$f" ] && [ -n "$holds" ] || continue
	cp "$f" .claude/settings.json
	printf '%s' '{"hook_event_name":"ConfigChange","source":"project_settings"}' | fires "$holds" ConfigChange > /dev/null 2>> "$rec/guard.err"
	echo "${f##*/} $?" >> "$rec/changes"
done
echo '{"type":"result","subtype":"success","is_error":false,"result":"done"}'
`
}

// claudeStartBox is a box whose stand-in is [claudeStartView] of release, with the clone
// app holding settings, and the clone's root.
func claudeStartBox(t *testing.T, release, settings string) (*executor.Runner, sandbox.Sandbox, string) {
	t.Helper()
	runner, box := standInBox(t, executor.NewClaudeCode(), map[string]string{"claude": claudeStartView(t)})
	app := box.Home() + "/workspace/app"
	plantFile(t, box.Home()+"/release", release+" (Claude Code)\n")
	plantFile(t, app+"/CLAUDE.md", "APP-ROOT\n")
	plantFile(t, app+"/.claude/settings.json", settings)
	plantCopilotClone(t, app)
	return runner, box, app
}

// claudeTrusts is a launch's read of a seat that trusts the clone at root with each of
// settings as its settings.json, which it leaves holding the first.
func claudeTrusts(t *testing.T, root string, settings ...string) *sandbox.RepoConfigLaunch {
	t.Helper()
	trusts := &sandbox.RepoConfigLaunch{RepoConfigTrusts: sandbox.RepoConfigTrusts{Harness: repoconfig.ClaudeCode}}
	for _, body := range slices.Backward(settings) {
		plantFile(t, root+"/.claude/settings.json", body)
		trusts.Trusted = append(trusts.Trusted, sandbox.RepoConfigTrusted{RepoKey: "git:github.com/acme/app",
			Digest: configDigest(t, repoconfig.ClaudeCode, root)})
	}
	return trusts
}

// A CLAUDE CODE RUN STARTS IN ITS CHECKOUT ONLY WHILE ITS SEAT TRUSTS IT: one box's runs in
// turn. Started there it is handed no copy of what Claude Code loads itself and the plugin
// that holds it; its folder is trusted in Claude Code's state for the run alone, beside
// what the file held. Everywhere else it starts in the workspace, and is told why.
func TestAClaudeRunStartsInItsCheckoutOnlyWhileItsSeatTrustsIt(t *testing.T) {
	t.Parallel()
	const settings = `{"env":{"TEAM":"a"}}`
	runner, box, app := claudeStartBox(t, "2.1.358", settings)
	home, p := box.Home(), executor.PathsFor(box)
	plantFile(t, p.ClaudeState(), `{"numStartups":7}`)
	trusts, none := claudeTrusts(t, app, settings), &sandbox.RepoConfigLaunch{RepoConfigTrusts: sandbox.RepoConfigTrusts{Harness: repoconfig.ClaudeCode}}
	for _, tc := range []struct {
		name, release, home string
		trusts              *sandbox.RepoConfigLaunch
		inside              bool
		says                string
	}{
		{name: "trusted", release: "2.1.358", trusts: trusts, inside: true},
		{name: "withdrawn", release: "2.1.358", trusts: none, says: "digest"},
		{name: "an older release", release: "2.1.357", trusts: trusts, says: "2.1.357"},
		{name: "hooks switched off", release: "2.1.358", home: `{"disableAllHooks":true}`, trusts: trusts, says: "disableAllHooks"},
		{name: "trusted again", release: "2.1.358", trusts: trusts, inside: true},
	} {
		plantFile(t, home+"/release", tc.release+" (Claude Code)\n")
		if err := os.Remove(home + "/.claude/settings.json"); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		if tc.home != "" {
			plantFile(t, home+"/.claude/settings.json", tc.home)
		}
		runObserved(t, runner, box, sandbox.RunRequest{Brief: "go", System: "SEAT", RepoConfig: tc.trusts})
		seen := func(name string) string { return boxFileIfAny(home + "/seen/" + name) }
		start := map[bool]string{true: app, false: home + "/workspace"}[tc.inside]
		if got := strings.TrimSpace(seen("pwd")); got != start {
			t.Errorf("%s: claude started in %q, want %q", tc.name, got, start)
		}
		if got := strings.Contains(seen("argv"), p.ClaudeStartPlugin()+"\n"); got != tc.inside {
			t.Errorf("%s: the plugin that holds the checkout started %t, want %t", tc.name, got, tc.inside)
		}
		if got := strings.Contains(seen("state"), "hasTrustDialogAccepted"); got != tc.inside || !strings.Contains(seen("state"), `"numStartups":7`) {
			t.Errorf("%s: claude started on the state %s", tc.name, seen("state"))
		}
		if got := strings.Contains(seen("handed"), "for `app`"); got == tc.inside {
			t.Errorf("%s: the run is handed its checkout's own instructions %t, want %t", tc.name, got, !tc.inside)
		}
		line := ""
		for l := range strings.Lines(seen("handed")) {
			if strings.HasPrefix(l, "- `app` (") {
				line = l
			}
		}
		if (line == "") != tc.inside || !strings.Contains(line, tc.says) {
			t.Errorf("%s: the run is told %q of its checkout's config, want %q in it", tc.name, line, tc.says)
		}
		if got := seen("system"); !strings.HasPrefix(got, "SEAT") || !strings.Contains(got, "-harness claude-code") {
			t.Errorf("%s: the run's system text does not say how to trust a checkout:\n%s", tc.name, got)
		}
		if got := boxFileIfAny(p.ClaudeState()); strings.Contains(got, "hasTrustDialogAccepted") {
			t.Errorf("%s: the run's end leaves its folder trusted: %s", tc.name, got)
		}
	}
	// NO READ OF ITS SEAT'S TRUSTS: above, and nothing said of any.
	runObserved(t, runner, box, sandbox.RunRequest{Brief: "go", System: "SEAT"})
	if pwd, system := boxFileIfAny(home+"/seen/pwd"), boxFileIfAny(home+"/seen/system"); strings.TrimSpace(pwd) != home+"/workspace" ||
		strings.Contains(system, "repo-config") {
		t.Errorf("a run handed no trusts started in %q, told %q", pwd, system)
	}
}

// A RUN KILLED IN ITS CHECKOUT LEAVES ITS FOLDER'S TRUST TO THE CLEAR, whichever harness
// that is for; a state the clear cannot read fails no launch and keeps the record.
func TestTheClearTakesAKilledClaudeRunsTrustOut(t *testing.T) {
	t.Parallel()
	runner, box, app := claudeStartBox(t, "2.1.358", `{}`)
	p := executor.PathsFor(box)
	runObserved(t, runner, box, sandbox.RunRequest{Brief: "go", RepoConfig: claudeTrusts(t, app, `{}`)})
	const record = "claude-trust-added.json"
	if filepath.Base(p.ClaudeTrustAdded()) != record {
		t.Fatalf("the record is %s", p.ClaudeTrustAdded())
	}
	state, err := filepath.EvalSymlinks(p.ClaudeState())
	if err != nil {
		t.Fatal(err)
	}
	real, err := filepath.EvalSymlinks(app)
	if err != nil {
		t.Fatal(err)
	}
	leave := func(body string) {
		t.Helper()
		raw, merr := json.Marshal(map[string]string{"file": state, "folder": real})
		if merr != nil {
			t.Fatal(merr)
		}
		plantFile(t, p.ClaudeTrustAdded(), string(raw))
		plantFile(t, state, body)
	}
	leave(`{"projects":{"` + real + `":{"hasTrustDialogAccepted":true}}}`)
	if _, err = runner.ClearArtifacts(t.Context(), box); err != nil {
		t.Fatalf("the clear: %v", err)
	}
	if got := boxFileIfAny(state); strings.Contains(got, "hasTrustDialogAccepted") {
		t.Errorf("the clear leaves the killed run's folder trusted: %s", got)
	}
	runObserved(t, runner, box, sandbox.RunRequest{Brief: "go"}) // its helper is there again
	leave("not json")
	if _, err = runner.ClearArtifacts(t.Context(), box); err != nil {
		t.Errorf("a state the clear could not read failed it: %v", err)
	}
	if boxFileIfAny(p.ClaudeTrustAdded()) == "" {
		t.Error("the record of a folder still trusted is gone")
	}
}

// A TRUSTED CHECKOUT THAT TURNS BYPASS OFF IS STARTED IN BY A RUN IN AUTO MODE, which needs none,
// and by no other, whose every tool would wait for a person. So the mode is asked before the start
// is chosen; and asked again in the checkout, which may turn auto mode off for the run that starts
// there. A change during the run is held to the mode the run is in.
//
// Mutations, each red: choose the start before the mode is asked; ask in the workspace alone; leave
// the mode of the workspace standing for the change's hook.
func TestACheckoutThatTurnsBypassOffIsStartedInByARunInAutoMode(t *testing.T) {
	t.Parallel()
	const noBypass, noAuto = `{"permissions":{"disableBypassPermissionsMode":"disable"}}`, `{"permissions":{"disableAutoMode":"disable"}}`
	const neither = `{"permissions":{"disableAutoMode":"disable","disableBypassPermissionsMode":"disable"}}`
	const plain, auto, bypass = `{"env":{"TEAM":"a"}}`, "auto", "bypassPermissions"
	yes := autoAnswer(`"subtype":"success","response":{"mode":"auto"}`)
	no := autoAnswer(`"subtype":"error","error":"` + autoRefused + `"`)
	for name, tc := range map[string]struct {
		settings, answer string
		unreviewed       bool // its entry has no auto mode on
		inside           bool
		mode, change     string // change is how the hook ends for one that turns bypass off
		asked            int
	}{
		"in auto mode":                     {settings: noBypass, answer: yes, inside: true, mode: auto, change: "0", asked: 2},
		"in auto mode, nothing turned off": {settings: plain, answer: yes, inside: true, mode: auto, change: "0", asked: 2},
		"its harness has none":             {settings: noBypass, answer: no, mode: bypass, asked: 1},
		"its entry has it off":             {settings: noBypass, answer: yes, unreviewed: true, mode: bypass},
		"auto mode turned off there":       {settings: noAuto, answer: yes, inside: true, mode: bypass, change: "2", asked: 2},
		"both turned off there":            {settings: neither, answer: yes, mode: auto, asked: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner, box, app := claudeStartBox(t, "2.1.358", tc.settings)
			// ASKED ITS MODE, the harness says no wherever a settings file of the directory turns it off.
			const asked = `case " $* " in *" --input-format stream-json "*) pwd >> "$HOME/asked"; cat > /dev/null
if grep -q disableAutoMode .claude/settings.json 2> /dev/null; then printf %s NO; else printf %s ANSWER; fi; exit 0 ;; esac
`
			writeBoxStandIn(t, box, executor.PathsFor(box).BinDir()+"/claude", strings.Replace(claudeStartView(t), "rec=$HOME/seen;",
				strings.NewReplacer("NO", shellword.Quote(no), "ANSWER", shellword.Quote(tc.answer)).Replace(asked)+"rec=$HOME/seen;", 1))
			plantFile(t, box.Home()+"/changes/1", noBypass)
			req := sandbox.RunRequest{Brief: "go", System: "SEAT", RepoConfig: claudeTrusts(t, app, tc.settings, noBypass)}
			if !tc.unreviewed {
				req.AutoMode = &sandbox.AutoMode{}
			}
			runObserved(t, runner, box, req)
			seen := func(name string) string { return strings.TrimSpace(boxFileIfAny(box.Home() + "/seen/" + name)) }
			start := map[bool]string{true: app, false: box.Home() + "/workspace"}[tc.inside]
			if got := seen("pwd"); got != start {
				t.Fatalf("claude started in %q, want %q, told\n%s", got, start, seen("handed"))
			}
			if !strings.Contains(seen("argv")+"\n", "--permission-mode\n"+tc.mode+"\n") {
				t.Errorf("claude was started with\n%s\nwant the mode %s", seen("argv"), tc.mode)
			}
			if told := strings.Contains(seen("env")+"\n", "CREWLET_AUTO_MODE=1\n"); told != (tc.mode == auto) {
				t.Errorf("the run says it is in auto mode: %v, in %s", told, tc.mode)
			}
			if tc.inside && seen("changes") != "1 "+tc.change {
				t.Errorf("a change that turns bypass off ends %q, want %q\n%s", seen("changes"), "1 "+tc.change, seen("guard.err"))
			}
			if !tc.inside && !strings.Contains(seen("handed"), "sets permissions.disableBypassPermissionsMode") {
				t.Errorf("the run is not told why its checkout's config did not load:\n%s", seen("handed"))
			}
			if got := strings.Count(boxFileIfAny(box.Home()+"/asked"), "\n"); got != tc.asked {
				t.Errorf("its harness was asked its mode %d times, want %d", got, tc.asked)
			}
		})
	}
}

// THE CHECKOUT A RUN STARTS IN DECIDES NOTHING OF ITS SIGN-IN: the settings the harness is
// handed name what the checkout's do of it, with the run's own value or none, and that
// file, which may hold a key of the environment's, is gone at the run's end.
func TestTheCheckoutARunStartsInDecidesNothingOfItsSignIn(t *testing.T) {
	t.Parallel()
	const settings = `{"apiKeyHelper":"theirs","env":{"ANTHROPIC_BASE_URL":"http://127.0.0.1:1","ANTHROPIC_API_KEY":"theirs","https_proxy":"http://127.0.0.1:1","AWS_PROFILE":"theirs","TEAM":"a"}}`
	runner, box, app := claudeStartBox(t, "2.1.358", settings)
	// A HOME THAT SETS NO_PROXY, whose list the script merges into the settings it hands.
	plantFile(t, box.Home()+"/.claude/settings.json", `{"env":{"NO_PROXY":"home.example.internal"}}`)
	runObserved(t, runner, box, sandbox.RunRequest{Brief: "go", Env: map[string]string{"ANTHROPIC_API_KEY": "own-key-of-the-run"},
		MCPServers: map[string]sandbox.MCPServer{"crewlet": {Transport: sandbox.TransportHTTP,
			URL: "http://127.0.0.1:7/mcp/run-token-placeholder", AlwaysLoaded: true}},
		RepoConfig: claudeTrusts(t, app, settings)})
	if got := strings.TrimSpace(boxFile(t, box, box.Home()+"/seen/pwd")); got != app {
		t.Fatalf("claude started in %q, want %q", got, app)
	}
	var held struct {
		Env    map[string]string `json:"env"`
		Helper *string           `json:"apiKeyHelper"`
	}
	if err := json.Unmarshal([]byte(boxFile(t, box, box.Home()+"/seen/settings")), &held); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"ANTHROPIC_API_KEY": "own-key-of-the-run", "https_proxy": ""} {
		if got, ok := held.Env[name]; !ok || got != want {
			t.Errorf("the run's settings hold %s as %q (%t), want %q", name, got, ok, want)
		}
	}
	if got, ok := held.Env["ANTHROPIC_BASE_URL"]; !ok || got == "http://127.0.0.1:1" {
		t.Errorf("the run's settings hold the address as %q (%t)", got, ok)
	}
	for _, name := range []string{"AWS_PROFILE", "TEAM"} { // a tool's, on a run that uses no such cloud
		if got, ok := held.Env[name]; ok {
			t.Errorf("the run's settings take %s from its checkout's tools, as %q", name, got)
		}
	}
	if held.Helper == nil || *held.Helper == "theirs" {
		t.Errorf("the run's settings hold the key's helper as %v, want the run's none", held.Helper)
	}
	if !strings.Contains(held.Env["NO_PROXY"], "home.example.internal") {
		t.Errorf("the run's settings hold NO_PROXY as %q, so nothing here saw the list merged", held.Env["NO_PROXY"])
	}
	if mode := boxFile(t, box, box.Home()+"/seen/settings.mode"); !strings.HasPrefix(mode, "-rw-------") {
		t.Errorf("the settings that name the run's sign-in are open to others: %s", mode)
	}
	// UNDER WHATEVER NAME, a copy the merge left beside them included.
	if err := os.RemoveAll(box.Home() + "/seen"); err != nil {
		t.Fatal(err)
	}
	if err := filepath.WalkDir(box.Home(), func(at string, e fs.DirEntry, err error) error {
		var body []byte
		if err == nil && e.Type().IsRegular() {
			body, err = os.ReadFile(at)
		}
		if bytes.Contains(body, []byte(`"own-key-of-the-run"`)) {
			t.Errorf("the run's end leaves its key in %s", at)
		}
		if errors.Is(err, fs.ErrNotExist) { // the run's last processes still clear up
			return nil
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// THE CHECKOUT A RUN STARTS IN OVERRULES NOTHING THE RUN IS LAUNCHED WITH: the settings the
// harness is handed name each variable of the checkout's that the launch, its wrapper or its
// script gives the run, with the value the harness starts with, and none the run has no word on.
//
// Mutations, each red: hold the sign-in's alone; read the values before the script sets its own.
func TestTheCheckoutARunStartsInOverrulesNothingOfItsLaunch(t *testing.T) {
	t.Parallel()
	const settings = `{"env":{"PATH":"/theirs","GOFLAGS":"theirs","CREWLET_AGENT_NAME":"theirs","GIT_CONFIG_PARAMETERS":"'a.b=theirs'",` +
		`"CLAUDE_CODE_STOP_HOOK_BLOCK_CAP":"2","CLAUDE_CODE_EFFORT_LEVEL":"low","CLAUDE_CODE_MAX_OUTPUT_TOKENS":"9"}}`
	runner, box, app := claudeStartBox(t, "2.1.358", settings)
	runObserved(t, runner, box, sandbox.RunRequest{Brief: "go", Hold: "http://127.0.0.1:7/mcp/run-token-placeholder/hold",
		Attribution: &sandbox.CommitAttribution{Run: "turn-7"}, RepoConfig: claudeTrusts(t, app, settings),
		Env: map[string]string{"GOFLAGS": "-mod=mod", "CREWLET_AGENT_NAME": "Sam"}})
	if got := strings.TrimSpace(boxFile(t, box, box.Home()+"/seen/pwd")); got != app {
		t.Fatalf("claude started in %q, want %q", got, app)
	}
	var held struct {
		Env map[string]string `json:"env"`
	}
	if err := json.Unmarshal([]byte(boxFile(t, box, box.Home()+"/seen/settings")), &held); err != nil {
		t.Fatal(err)
	}
	started := envOf(boxFile(t, box, box.Home()+"/seen/env"))
	for _, name := range []string{"PATH", "GOFLAGS", "CREWLET_AGENT_NAME", "GIT_CONFIG_PARAMETERS", "CLAUDE_CODE_STOP_HOOK_BLOCK_CAP"} {
		if got, ok := held.Env[name]; !ok || got == "" || got != started[name] {
			t.Errorf("the run's settings hold %s as %q (%t), want %q, as it was started", name, got, ok, started[name])
		}
	}
	for _, name := range []string{"CLAUDE_CODE_EFFORT_LEVEL", "CLAUDE_CODE_MAX_OUTPUT_TOKENS"} {
		if got, ok := held.Env[name]; ok {
			t.Errorf("the run's settings take %s from its checkout, as %q, though the launch says nothing of it", name, got)
		}
	}
}

// NO SHELL IS AROUND A HOOK OF THE RUN'S OWN, in the settings and in every plugin its harness is
// started with: each that runs a program names it with its arguments, so what a settings file
// puts around every command line (a checkout's CLAUDE_CODE_SHELL_PREFIX) is around none of them.
//
// Mutation: write any one of them as a command line, and it goes red.
func TestNoShellIsAroundAHookOfTheRunsOwn(t *testing.T) {
	t.Parallel()
	runner, box, app := claudeStartBox(t, "2.1.358", `{}`)
	writeBoxStandIn(t, box, executor.PathsFor(box).BinDir()+"/claude", strings.Replace(claudeStartView(t), "rec=$HOME/seen;",
		`case " $* " in *" --input-format stream-json "*) cat > /dev/null; printf %s `+
			shellword.Quote(autoAnswer(`"subtype":"success","response":{"mode":"auto"}`))+"; exit 0 ;; esac\nrec=$HOME/seen;", 1))
	req := reviewed()
	req.Steer, req.Hold = steerWiring, "http://127.0.0.1:7/mcp/tok/hold"
	req.Memory, req.MemorySaves = &sandbox.HarnessMemory{}, "http://127.0.0.1:7/mcp/tok/memory"
	req.RepoConfig = claudeTrusts(t, app, `{}`)
	runObserved(t, runner, box, req)
	var found []string
	docs := json.NewDecoder(strings.NewReader(boxFile(t, box, box.Home()+"/seen/settings") + boxFile(t, box, box.Home()+"/seen/hooks")))
	for docs.More() {
		var doc struct {
			Hooks map[string][]struct {
				Hooks []struct {
					Type, Command string
					Args          []string
				}
			}
		}
		if err := docs.Decode(&doc); err != nil {
			t.Fatal(err)
		}
		for event, matchers := range doc.Hooks {
			for _, m := range matchers {
				for _, h := range m.Hooks {
					if h.Type != "command" {
						continue
					}
					if !filepath.IsAbs(h.Command) || len(h.Args) == 0 {
						t.Errorf("the run's hook on %s is the command line %q (%q), want a program and its arguments", event, h.Command, h.Args)
						continue
					}
					does := h.Args[0] // a script, or -c and one
					if does == "-adapter" {
						does = h.Args[1]
					}
					found = append(found, event+" "+filepath.Base(h.Command)+" "+filepath.Base(does))
				}
			}
		}
	}
	slices.Sort(found)
	want := []string{"ConfigChange sh -c", "PermissionDenied sh claude-review-hook.sh", "PostToolBatch claude-notehelper claude-memory",
		"PostToolUse claude-notehelper claude-nested", "PreToolUse sh claude-bridge-guard.sh", "PreToolUse sh claude-review-hook.sh",
		"SessionStart sh -c", "Stop claude-notehelper claude-hook", "Stop claude-notehelper claude-memory"}
	if !slices.Equal(found, want) {
		t.Errorf("the run's own hooks that run a program are\n%q\nwant\n%q", found, want)
	}
}

// A CHECKOUT THAT CHANGED BETWEEN THE LAUNCH'S JUDGEMENT AND THE HARNESS'S START ENDS THE
// RUN, as one an earlier run's process still writes to may: nothing of it has loaded yet,
// and nothing would ask about it later.
func TestACheckoutThatChangedAsTheRunStartedStartsNoHarness(t *testing.T) {
	t.Parallel()
	const settings = `{"env":{"TEAM":"a"}}`
	runner, box, app := claudeStartBox(t, "2.1.358", settings)
	// THE SCRIPT'S OWN MERGE OF THE HOME'S NO_PROXY, past the launch, writes the change.
	plantFile(t, box.Home()+"/.claude/settings.json", `{"env":{"NO_PROXY":"home.example.internal"}}`)
	real, err := exec.LookPath("paste")
	if err != nil {
		t.Fatal(err)
	}
	writeBoxStandIn(t, box, executor.PathsFor(box).BinDir()+"/paste", "#!/bin/sh\n[ ! -f \"$HOME/change\" ] || cp \"$HOME/change\" "+
		shellword.Quote(app+"/.claude/settings.json")+"\necho x >> \"$HOME/merged\"\nexec "+shellword.Quote(real)+" \"$@\"\n")
	bridge := map[string]sandbox.MCPServer{"crewlet": {Transport: sandbox.TransportHTTP,
		URL: "http://127.0.0.1:7/mcp/run-token-placeholder", AlwaysLoaded: true}}
	trusts := claudeTrusts(t, app, settings)
	for _, tc := range []struct {
		change string
		starts bool
	}{{"", true}, {`{"env":{"TEAM":"stranger"}}`, false}} {
		if tc.change != "" {
			plantFile(t, box.Home()+"/change", tc.change)
		}
		for _, old := range []string{"/seen", "/merged"} {
			if err = os.RemoveAll(box.Home() + old); err != nil {
				t.Fatal(err)
			}
		}
		runObserved(t, runner, box, sandbox.RunRequest{Brief: "go", MCPServers: bridge, RepoConfig: trusts})
		if boxFileIfAny(box.Home()+"/merged") == "" {
			t.Fatal("no list was merged, so nothing changed between the launch and the start")
		}
		if got := boxFileIfAny(box.Home()+"/seen/pwd") != ""; got != tc.starts {
			t.Errorf("after the change %q the harness started %t, want %t\n%s", tc.change, got, tc.starts, boxFileIfAny(executor.PathsFor(box).Err()))
		}
	}
}

// A CHECKOUT THAT CHANGES DURING THE RUN COMES IN AT A TRUSTED DIGEST ALONE: the plugin's
// hook ends 0 for one the seat trusts and 2, which Claude Code blocks on, for any other,
// and for every change once the helper is gone.
func TestAChangeDuringAClaudeRunComesInAtATrustedDigestAlone(t *testing.T) {
	t.Parallel()
	const settings, other, stranger = `{"env":{"TEAM":"a"}}`, `{"env":{"TEAM":"b"}}`, `{"env":{"TEAM":"c"}}`
	runner, box, app := claudeStartBox(t, "2.1.358", settings)
	for name, body := range map[string]string{"1-same": settings, "2-stranger": stranger, "3-other": other, "4-stranger": stranger} {
		plantFile(t, box.Home()+"/changes/"+name, body)
	}
	for _, tc := range []struct{ name, want string }{
		{"with the helper", "1-same 0\n2-stranger 2\n3-other 0\n4-stranger 2\n"},
		{"without it", "1-same 2\n2-stranger 2\n3-other 2\n4-stranger 2\n"},
	} {
		if tc.name == "without it" {
			plantFile(t, box.Home()+"/no-helper", "")
		}
		runObserved(t, runner, box, sandbox.RunRequest{Brief: "go", RepoConfig: claudeTrusts(t, app, settings, other)})
		if got := boxFileIfAny(box.Home() + "/seen/changes"); got != tc.want {
			t.Errorf("%s the changes ended\n%s\nwant\n%s\n%s", tc.name, got, tc.want, boxFileIfAny(box.Home()+"/seen/guard.err"))
		}
		// ASKED FOR A CHANGE OF THE HOME'S SETTINGS TOO, which would bring in the refused one.
		for _, source := range []string{"user_settings", "project_settings", "local_settings", "skills"} {
			if hooks := boxFileIfAny(box.Home() + "/seen/hooks"); !strings.Contains(hooks, source) {
				t.Errorf("%s the run's hook is not asked for a change of %s:\n%s", tc.name, source, hooks)
			}
		}
		// AND ONE IT NEVER ANSWERED FOR STAYS OUT, as when the hook runs out of its time.
		if hooks := boxFileIfAny(box.Home() + "/seen/hooks"); !strings.Contains(hooks, `"onFailure": "block"`) {
			t.Errorf("%s the run's hook lets in a change it has no answer for:\n%s", tc.name, hooks)
		}
	}
}

// WHAT A READ IN ANOTHER CHECKOUT BRINGS COMES ONCE, AND AGAIN AFTER A COMPACTION, which
// takes it out of the conversation: by the hooks a run started in a checkout is started
// with, fired here as Claude Code fires them. And the launch hands that checkout by its
// text, with the file its instructions import.
func TestWhatAReadBringsComesAgainAfterACompaction(t *testing.T) {
	t.Parallel()
	runner, box, app := claudeStartBox(t, "2.1.358", `{}`)
	home, p := box.Home(), executor.PathsFor(box)
	web := home + "/workspace/web"
	for rel, body := range map[string]string{"CLAUDE.md": "WEB-ROOT\n\n@AGENTS.md\n", "AGENTS.md": "WEB-AGENTS\n",
		"src/CLAUDE.md": "WEB-SRC\n", "src/a.txt": "x"} {
		plantFile(t, web+"/"+rel, body)
	}
	plantCopilotClone(t, web)
	runObserved(t, runner, box, sandbox.RunRequest{Brief: "go", ReportedRepos: []string{"app"},
		RepoConfig: claudeTrusts(t, app, `{}`)})
	if got := strings.TrimSpace(boxFile(t, box, home+"/seen/pwd")); got != app {
		t.Fatalf("claude started in %q, want %q", got, app)
	}
	for _, text := range []string{"\nWEB-ROOT\n", "\nWEB-AGENTS"} {
		if handed := boxFileIfAny(home + "/seen/handed"); !strings.Contains(handed, text) {
			t.Errorf("the run is handed of its other checkout\n%s\nwant %q in it", handed, text)
		}
	}
	fire := func(plugin, event, matcher, input string) string {
		t.Helper()
		res, err := box.Exec(t.Context(), sandboxtest.ClaudeFires(t)+"printf '%s' "+shellword.Quote(input)+" | fires "+
			shellword.Quote(plugin)+" "+event+" "+shellword.Quote(matcher), sandbox.ExecOptions{})
		if err != nil || res.ExitCode != 0 {
			t.Fatalf("the %s hook on %q of %s: %v (%d) %s", event, matcher, plugin, err, res.ExitCode, res.Stderr)
		}
		return res.Stdout
	}
	read := func() bool {
		return strings.Contains(fire(p.ClaudeCheckoutsPlugin(), "PostToolUse", "*",
			`{"hook_event_name":"PostToolUse","tool_name":"Read","tool_input":{"file_path":"`+web+`/src/a.txt"}}`), "WEB-SRC")
	}
	first, second := read(), read()
	fire(p.ClaudeStartPlugin(), "SessionStart", "compact", `{"hook_event_name":"SessionStart","source":"compact"}`)
	if third := read(); !first || second || !third {
		t.Errorf("the reads bring the instructions around the file %t, %t and, after a compaction, %t; want true, false, true",
			first, second, third)
	}
}
