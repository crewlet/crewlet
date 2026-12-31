package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/flock"
	"github.com/crewlet/crewlet/internal/procgroup/procgrouptest"
	"github.com/crewlet/crewlet/internal/programtest"
	"github.com/crewlet/crewlet/internal/tomltext"
)

// pluginCodexEnv names the directory of a stand-in `codex` whose plugins a case serves ([pluginCodex]).
const pluginCodexEnv = "NOTEHELPER_TEST_PLUGIN_CODEX"

// pluginCodex is a stand-in for what the plugins step runs of Codex, which goes by its home as
// 0.180.0 does (measured): `upgrade` has a marketplace's copy brought and its plugins that are on
// installed, `add` installs one from the copy and writes it into the home's settings, and a server
// brings Codex's own marketplace ([pluginCodexServer]).
//
// dir/served/<marketplace>/<plugin> holds a version, dir/holds/<plugin> the servers it declares,
// dir/faults/<marketplace> why it can't be fetched, dir/hangs/<marketplace> that it never answers,
// dir/leaves/<marketplace> that it leaves a git behind, and dir/login what `login status` says. It
// keeps its command lines in dir/calls and that git's pid in dir/git.
func pluginCodex(dir string) int {
	home, args := os.Getenv("CODEX_HOME"), os.Args[1:]
	kept(filepath.Join(dir, "calls"), strings.Join(args, " ")+"\n")
	refuse := func(words string, a ...any) int { fmt.Fprintf(os.Stderr, words+"\n", a...); return 1 }
	raw, _ := os.ReadFile(filepath.Join(home, "config.toml")) //nolint:gosec // the case's own file
	var set struct {
		Marketplaces map[string]struct {
			Kind   string `toml:"source_type"`
			Source string `toml:"source"`
		} `toml:"marketplaces"`
		Plugins map[string]struct {
			Enabled bool `toml:"enabled"`
		} `toml:"plugins"`
	}
	if err := tomltext.Decode(string(raw), &set); err != nil {
		return refuse("Error: %v", err)
	}
	install := func(market, plugin, version string) {
		at := filepath.Join(home, "plugins", "cache", market, plugin)
		_ = os.RemoveAll(at)
		_ = os.MkdirAll(filepath.Join(at, version), 0o700)
		if servers := textOf(filepath.Join(dir, "holds", plugin)); servers != "" {
			_ = os.WriteFile(filepath.Join(at, version, ".mcp.json"), []byte(servers), 0o600)
		}
	}
	switch name := args[len(args)-1]; {
	case args[0] == "login":
		if says := strings.TrimSpace(textOf(filepath.Join(dir, "login"))); says != "" {
			fmt.Fprintln(os.Stderr, says)
			return 0
		}
		return refuse("Not logged in")
	case args[0] == "app-server":
		return pluginCodexServer(dir, home)
	case strings.Join(args[:len(args)-1], " ") == "plugin marketplace upgrade --json --":
		copied := filepath.Join(home, ".tmp", "marketplaces", name)
		if set.Marketplaces[name].Kind != "git" {
			return refuse("Error: marketplace `%s` is not configured as a Git marketplace", name)
		}
		if hangs := stands(dir, "hangs", name); hangs || stands(dir, "leaves", name) {
			git := exec.Command("sleep", "600")
			git.SysProcAttr, git.Stderr = detached(), os.Stderr
			_ = git.Start()
			kept(filepath.Join(dir, "git"), strconv.Itoa(git.Process.Pid))
			if hangs {
				_ = git.Wait()
				return 1
			}
		}
		if why := textOf(filepath.Join(dir, "faults", name)); why != "" {
			return refuse("Failed to upgrade marketplace `%s`: %s\nError: 1 upgrade failure(s) occurred.", name, why)
		}
		served := versionsIn(filepath.Join(dir, "served", name))
		if maps.Equal(served, versionsIn(copied)) {
			return 0 // current: nothing is installed, what is missing included
		}
		_ = os.RemoveAll(copied)
		_ = os.MkdirAll(copied, 0o700)
		for plugin, version := range served {
			_ = os.WriteFile(filepath.Join(copied, plugin), []byte(version), 0o600)
			if set.Plugins[plugin+"@"+name].Enabled {
				install(name, plugin, version)
			}
		}
		return 0
	case strings.Join(args[:len(args)-1], " ") == "plugin add --json --":
		plugin, market, whole := strings.Cut(name, "@")
		if !whole {
			return refuse("Error: plugin requires --marketplace unless passed as <plugin>@<marketplace>")
		}
		if stands(dir, "hangs", market) {
			_ = exec.Command("sleep", "600").Run()
			return 1
		}
		root := filepath.Join(home, ".tmp", "marketplaces", market)
		switch kind := set.Marketplaces[market].Kind; {
		case kind == "local":
			root = set.Marketplaces[market].Source
		case market == codexOwnMarket:
			root = filepath.Join(home, ".tmp", "plugins")
		}
		version, known := versionsIn(root)[plugin]
		if set.Marketplaces[market].Kind == "git" && !stands(root) {
			return refuse("Error: failed to load configured marketplace snapshot(s):\n- `%s` at %s: "+
				"marketplace root does not contain a supported manifest", market, root)
		} else if !known {
			return refuse("Error: plugin `%s` was not found in marketplace `%s`", plugin, market)
		}
		if market == codexOwnMarket {
			version = textOf(root + ".sha")[:8]
		}
		install(market, plugin, version)
		_ = os.WriteFile(filepath.Join(home, "config.toml"), append(raw, "# written by codex plugin add\n"...), 0o600)
		return 0
	}
	return refuse("Error: no such command")
}

// pluginCodexServer is an app-server that brings Codex's own marketplace up to date, holding its lock,
// from dir/served/openai-api-curated, whose revision is in dir/sha: ENDED BEFORE IT IS THROUGH it has
// brought nothing. dir/faults/openai-api-curated is why it can't, for its log. Asked for a tool server
// it says what dir/servers/<server> holds, nothing where that is `never`.
func pluginCodexServer(dir, home string) int {
	lock, err := flock.Try(filepath.Join(home, ".tmp", "plugins.sync.lock"))
	if err != nil {
		return 1
	}
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		for dec := json.NewDecoder(os.Stdin); ; {
			var m wire
			if dec.Decode(&m) != nil {
				return
			}
			var asked struct {
				Server string `json:"serverName"`
			}
			_ = json.Unmarshal(m.Params, &asked)
			var listed []json.RawMessage
			if of := textOf(filepath.Join(dir, "servers", asked.Server)); asked.Server != "" && of == "never" {
				continue
			} else if asked.Server != "" && of != "" {
				listed = append(listed, json.RawMessage(of))
			}
			if m.ID != nil {
				_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"id": m.ID, "result": map[string]any{"data": listed}})
			}
		}
	}()
	select {
	case <-ended:
		return 0
	case <-time.After(300 * time.Millisecond): //fixedwait:simulated the time the marketplace takes to come
	}
	if why := textOf(filepath.Join(dir, "faults", codexOwnMarket)); why != "" {
		if os.Getenv("RUST_LOG") == "codex_core_plugins=warn" && os.Getenv("LOG_FORMAT") == "json" {
			line, _ := json.Marshal(map[string]any{"level": "WARN", "target": "codex_core_plugins::manager",
				"fields": map[string]string{"message": "failed to sync curated plugins repo: " + why}})
			fmt.Fprintf(os.Stderr, "{\"level\":\"WARN\",\"fields\":{\"message\":\"another\"}}\n%s\n", line)
		}
	} else {
		copied := filepath.Join(home, ".tmp", "plugins")
		_ = os.RemoveAll(copied)
		_ = os.MkdirAll(copied, 0o700)
		for plugin, version := range versionsIn(filepath.Join(dir, "served", codexOwnMarket)) {
			_ = os.WriteFile(filepath.Join(copied, plugin), []byte(version), 0o600)
		}
		_ = os.WriteFile(copied+".sha", []byte(textOf(filepath.Join(dir, "sha"))), 0o600)
	}
	lock.Release()
	<-ended
	return 0
}

// kept adds text to the file at path, whatever else is adding to it.
func kept(path, text string) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600) //nolint:gosec // the case's own file
	if err == nil {
		_, _ = f.WriteString(text)
		_ = f.Close()
	}
}

// textOf is what the file at path holds, "" where there is none.
func textOf(path string) string {
	raw, _ := os.ReadFile(path) //nolint:gosec // the case's own file
	return string(raw)
}

// versionsIn is each plugin of a marketplace's stand-in, by its version.
func versionsIn(dir string) map[string]string {
	out := map[string]string{}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		out[e.Name()] = textOf(filepath.Join(dir, e.Name()))
	}
	return out
}

// stands reports whether there is anything at the path elems make.
func stands(elems ...string) bool {
	_, err := os.Stat(filepath.Join(elems...))
	return err == nil
}

// pluginBox is a box's Codex home, a directory of its runs', and a stand-in Codex to bring plugins into
// that home, with the directory it is steered by.
type pluginBox struct {
	home, run, codex, dir string
}

// boxSettings is the box's own config.toml, which no command may write.
const boxSettings = "model = \"gpt-6.3\"\n"

// newPluginBox is one whose stand-in serves files, by their paths in its directory. As a run has
// CODEX_HOME name the box's home, the stand-in goes by that, never by the machine's, wherever the step
// names no home of its own.
func newPluginBox(t *testing.T, files map[string]string) pluginBox {
	t.Helper()
	b := pluginBox{home: filepath.Join(t.TempDir(), ".codex"), run: t.TempDir(), dir: t.TempDir()}
	b.codex = filepath.Join(b.dir, "codex")
	self, err := os.Executable()
	if err == nil {
		err = os.MkdirAll(b.home, 0o700)
	}
	if err == nil {
		err = os.WriteFile(filepath.Join(b.home, "config.toml"), []byte(boxSettings), 0o600)
	}
	if err == nil {
		err = programtest.WriteFile(b.codex, fmt.Appendf(nil, `#!/bin/sh
case "${CODEX_HOME:-}" in '%s'/*) ;; *) CODEX_HOME='%s' ;; esac
export CODEX_HOME %s='%s' GORACE='%s'
exec '%s' "$@"
`, b.run, b.home, pluginCodexEnv, b.dir, procgrouptest.StandInRaceOptions(), self), 0o700)
	}
	if err != nil {
		t.Fatal(err)
	}
	b.serve(t, files)
	return b
}

// serve writes files into the stand-in's directory, taking away those that are to hold nothing.
func (b pluginBox) serve(t *testing.T, files map[string]string) {
	t.Helper()
	for name, text := range files {
		at := filepath.Join(b.dir, name)
		err := os.MkdirAll(filepath.Dir(at), 0o700)
		if err == nil && text == "" {
			err = os.Remove(at)
		} else if err == nil {
			err = os.WriteFile(at, []byte(text), 0o600)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
}

// asked is the command lines the stand-in was started with since the last time it was asked for.
func (b pluginBox) asked(t *testing.T) []string {
	t.Helper()
	at := filepath.Join(b.dir, "calls")
	calls := strings.Split(strings.TrimSuffix(textOf(at), "\n"), "\n")
	if err := os.Remove(at); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return calls
}

// leftNothing checks that the git a command left is not running any more.
func (b pluginBox) leftNothing(t *testing.T) {
	t.Helper()
	git, err := strconv.Atoi(textOf(filepath.Join(b.dir, "git")))
	if err != nil {
		t.Fatalf("no command left a git: %v", err)
	}
	if runs, err := procgrouptest.Running(git); err != nil || runs {
		t.Errorf("the git a command left still runs (%v)", err)
	}
}

// has is every plugin the box's Codex has, as marketplace/plugin/version.
func (b pluginBox) has(t *testing.T) []string {
	t.Helper()
	found, err := filepath.Glob(filepath.Join(b.home, "plugins", "cache", "*", "*", "*"))
	if err != nil {
		t.Fatal(err)
	}
	for i, at := range found {
		found[i], _ = filepath.Rel(filepath.Join(b.home, "plugins", "cache"), at)
	}
	return found
}

// aMarket is a marketplace as a launch names it, its settings as the engine writes them: fetched by
// git, a folder, or known to Codex by itself where source is "".
func aMarket(name, source string, plugins ...string) pluginMarket {
	m := pluginMarket{Name: name, Git: strings.HasPrefix(source, "https:")}
	if source != "" {
		kind := map[bool]string{true: "git", false: "local"}[m.Git]
		m.Config = fmt.Sprintf("[marketplaces.%s]\nsource_type = %q\nsource = %q\n", name, kind, source)
	}
	for _, p := range plugins {
		if !strings.Contains(p, "@") && name != "" {
			p += "@" + name
		}
		m.Config += fmt.Sprintf("[plugins.%q]\nenabled = true\n", p)
		m.Plugins = append(m.Plugins, switchedPlugin{Plugin: p, By: "~/.codex/config.toml"})
	}
	return m
}

// bring runs codex-plugins for markets, seconds its bound where a plugin is missing, with key as the
// run's API key, and is what it says. It leaves nothing of its own and the box's settings as they were.
func (b pluginBox) bring(ctx context.Context, t *testing.T, seconds int, key string, markets ...pluginMarket) codexPluginsLine {
	t.Helper()
	line, setting := b.step(ctx, t, key, pluginsConfig{Fetch: seconds, Refresh: 600, Spare: 600, Markets: markets})
	if setting != "" || len(line.Without) > 0 {
		t.Errorf("the run is to go without the servers %+v, by %q", line.Without, setting)
	}
	return line
}

// step is [pluginBox.bring] by config, with the setting the run's server is to be started with.
func (b pluginBox) step(ctx context.Context, t *testing.T, key string, by pluginsConfig) (codexPluginsLine, string) {
	t.Helper()
	at := filepath.Join(b.run, "config")
	by.Home, by.Dir, by.KeyEnv = b.home, filepath.Join(b.run, "homes"), "KEY"
	config, err := json.Marshal(by)
	if err == nil {
		err = os.WriteFile(at, config, 0o600)
	}
	if err != nil {
		t.Fatal(err)
	}
	var out, errs bytes.Buffer
	code, _ := runOnce(ctx, []string{"-adapter", "codex-plugins", "-config", at, "--", b.codex, "app-server", "-c", "x=1"},
		func(name string) string { return map[string]string{"KEY": key}[name] }, strings.NewReader(""), &out, &errs)
	if code != exitDone || errs.Len() > 0 {
		t.Fatalf("codex-plugins ended with %d: %s", code, errs.String())
	}
	if stands(b.run, "homes") {
		t.Error("the homes its commands ran in are still there")
	}
	if got := textOf(filepath.Join(b.home, "config.toml")); got != boxSettings {
		t.Errorf("the box's own settings were written:\n%s", got)
	}
	setting, event, whole := strings.Cut(out.String(), "\n")
	var line codexPluginsLine
	if event != "" {
		err = json.Unmarshal([]byte(event), &line)
	}
	if err != nil || !whole || event != "" && line.Type != codexPluginsEvent {
		t.Fatalf("it says %q (%v)", out.String(), err)
	}
	return line, setting
}

// said is a line as a case writes it: "fetched NAME", and "PLUGIN: WHY" or "PLUGIN (MARKET): WHY" of
// what is missing.
func (l codexPluginsLine) said() []string {
	var out []string
	for _, name := range l.Fetched {
		out = append(out, "fetched "+name)
	}
	for _, m := range l.Missing {
		at := m.Plugin
		if m.Market != "" {
			at += " (" + m.Market + ")"
		}
		out = append(out, at+": "+m.Why)
	}
	return out
}

// WHAT A RUN'S SETTINGS SWITCH ON IS IN ITS BOX BEFORE IT STARTS, by Codex's own commands: a
// marketplace git fetches brings its plugins, one that is a folder has each installed, and a plugin
// its marketplace lacks is named with the file that asks for it and Codex's reason. THE BOX'S OWN
// SETTINGS ARE NOT WRITTEN, which `plugin add` does to the home it runs in.
//
// Mutations, each red: run the commands in the box's own home; upgrade the folder; add what the
// upgrade brought; leave the plugin no marketplace has unsaid; take an upgrade whose git goes on for
// one that failed.
func TestWhatACodexRunsSettingsSwitchOnIsThereBeforeItStarts(t *testing.T) {
	t.Parallel()
	near := t.TempDir()
	b := newPluginBox(t, map[string]string{"served/far/lint": "1.0", "served/far/other": "3.0", "leaves/far": "x"})
	if err := os.WriteFile(filepath.Join(near, "tool"), []byte("0.1"), 0o600); err != nil {
		t.Fatal(err)
	}
	line := b.bring(t.Context(), t, 600, "", aMarket("far", "https://example.com/far.git", "lint", "gone"),
		aMarket("near", near, "tool"), aMarket("", "", "lone"))
	want := []string{"fetched far", "gone@far: plugin `gone` was not found in marketplace `far`",
		"lone: plugin requires --marketplace unless passed as <plugin>@<marketplace>"}
	if got := line.said(); !slices.Equal(got, want) {
		t.Errorf("it says\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if len(line.Missing) > 0 && line.Missing[0].By != "~/.codex/config.toml" {
		t.Errorf("the plugin that is missing is switched on by %q", line.Missing[0].By)
	}
	if got, want := b.has(t), []string{"far/lint/1.0", "near/tool/0.1"}; !slices.Equal(got, want) {
		t.Errorf("the box has %q, want %q", got, want)
	}
	asked := b.asked(t)
	slices.Sort(asked)
	if want := []string{"plugin add --json -- gone@far", "plugin add --json -- lone", "plugin add --json -- tool@near",
		"plugin marketplace upgrade --json -- far"}; !slices.Equal(asked, want) {
		t.Errorf("Codex was asked\n%s\nwant\n%s", strings.Join(asked, "\n"), strings.Join(want, "\n"))
	}
	b.leftNothing(t)
}

// A MARKETPLACE IS BROUGHT UP TO DATE IN A BOX THAT HAS ITS PLUGINS TOO: Codex would do it beside the
// run, taking a changed plugin's folder from under it. One that can't be leaves the run what is there,
// unsaid, and what is still missing is installed from the copy.
//
// Mutations, each red: ask only where a plugin is missing; name a marketplace's fault though its
// copy is there.
func TestACodexMarketplaceIsBroughtUpToDateInAKeptBox(t *testing.T) {
	t.Parallel()
	b := newPluginBox(t, map[string]string{"served/far/lint": "1.0", "served/far/late": "1.0"})
	far := aMarket("far", "https://example.com/far.git", "lint")
	b.bring(t.Context(), t, 600, "", far)
	b.serve(t, map[string]string{"served/far/lint": "2.0"})
	if got := b.bring(t.Context(), t, 600, "", far).said(); !slices.Equal(got, []string{"fetched far"}) {
		t.Errorf("it says %q", got)
	}
	if got := b.has(t); !slices.Equal(got, []string{"far/lint/2.0"}) {
		t.Errorf("the box has %q", got)
	}
	b.serve(t, map[string]string{"served/far/lint": "3.0", "faults/far": "fatal: no route to it"})
	far = aMarket("far", "https://example.com/far.git", "lint", "late")
	if got := b.bring(t.Context(), t, 600, "", far).said(); len(got) > 0 {
		t.Errorf("of a marketplace whose copy is there it says %q", got)
	}
	if got := b.has(t); !slices.Equal(got, []string{"far/late/1.0", "far/lint/2.0"}) {
		t.Errorf("the box has %q", got)
	}
}

// A PLUGIN OF A FOLDER IS THE RUN'S AS IT STANDS THERE NOW, in a box that has it too: Codex goes by the
// copy it made of one, whatever has become of the folder since (measured, 0.180.0). So one whose folder
// has it no more is missing, as in a new box, and the run goes without that copy and what it brings. Not
// so one that Codex took too long over: nobody knows then what its folder has.
//
// Mutations, each red: install it only where it is missing; leave the run the copy of one its folder
// lacks, or have a server of it tried; take the one Codex took too long over for gone.
func TestACodexPluginOfAFolderIsThereAsItStandsNow(t *testing.T) {
	t.Parallel()
	const (
		needs = `{"mcpServers":{"%s":{"command":"x","required":true}}}`
		add   = "plugin add --json -- tool@near"
		serve = "app-server -c x=1"
		off   = `plugins={"tool@near"={enabled=false}}`
	)
	near, b := t.TempDir(), newPluginBox(t, map[string]string{"holds/tool": fmt.Sprintf(needs, "t"), "holds/p": fmt.Sprintf(needs, "s"),
		"served/far/p": "1.0"})
	tool := filepath.Join(near, "tool")
	gone := []string{"tool@near: plugin `tool` was not found in marketplace `near`"}
	for _, step := range []struct {
		name, holds, has, setting string
		said, asked               []string
		alone, unmade, late       bool // with no other plugin, no home to ask Codex in, and too little time
	}{
		{name: "it", holds: "0.1", has: "near/tool/0.1", asked: []string{serve, add}},
		{name: "a newer one", holds: "0.2", has: "near/tool/0.2", asked: []string{serve, add}},
		{name: "nothing", has: "near/tool/0.2", setting: off, asked: []string{serve + " -c " + off, add}, said: gone},
		{name: "nothing, of all plugins", alone: true, has: "near/tool/0.2", setting: off, asked: []string{add}, said: gone},
		{name: "one nobody can ask for", unmade: true, holds: "0.3", has: "near/tool/0.2", asked: []string{serve}},
		{name: "what takes too long", late: true, holds: "0.3", has: "near/tool/0.2"}, // it may not have come to ask
	} {
		by := pluginsConfig{Fetch: 600, Refresh: 600, Spare: 600,
			Markets: []pluginMarket{aMarket("near", near, "tool"), aMarket("far", "https://example.com/far.git", "p")}}
		err := os.WriteFile(tool, []byte(step.holds), 0o600)
		if step.holds == "" {
			err = os.RemoveAll(tool)
		}
		if step.alone {
			by.Markets = by.Markets[:1]
		}
		if homes := filepath.Join(b.run, "homes"); step.unmade && err == nil {
			err = errors.Join(os.MkdirAll(homes, 0o700), os.WriteFile(filepath.Join(homes, "0"), nil, 0o600))
		}
		if err != nil {
			t.Fatal(err)
		}
		if step.late {
			b.serve(t, map[string]string{"hangs/near": "x"})
			by.Refresh = 1
		}
		line, setting := b.step(t.Context(), t, "", by)
		if got := slices.DeleteFunc(line.said(), func(s string) bool { return s == "fetched far" }); !slices.Equal(got, step.said) ||
			setting != step.setting {
			t.Errorf("where the folder holds %s it says %q, and has the run started with %q", step.name, got, setting)
		}
		if got := b.has(t); !slices.Equal(got, []string{"far/p/1.0", step.has}) {
			t.Errorf("where the folder holds %s the box has %q, want %s", step.name, got, step.has)
		}
		asked := slices.DeleteFunc(b.asked(t), func(s string) bool { return s == "plugin marketplace upgrade --json -- far" })
		if slices.Sort(asked); step.asked != nil && !slices.Equal(asked, step.asked) {
			t.Errorf("where the folder holds %s Codex was asked %q, want %q", step.name, asked, step.asked)
		}
	}
}

// A MARKETPLACE THAT NEVER ANSWERS HOLDS UP NO OTHER, and a run that is told to end waits for none and
// leaves nothing running: Codex waits for it without end, and what ends Codex leaves its git, which is
// in a group of its own (measured).
//
// Mutations, each red: fetch one after another; run the commands past their context; end nothing of
// what is left.
func TestACodexMarketplaceThatNeverAnswersHoldsUpNoOther(t *testing.T) {
	t.Parallel()
	b := newPluginBox(t, map[string]string{"hangs/mute": "x", "served/far/lint": "1.0"})
	ctx, tell := context.WithTimeout(t.Context(), 3*time.Minute)
	defer tell()
	go func() {
		for ctx.Err() == nil && (!stands(b.dir, "git") || !stands(b.home, "plugins", "cache", "far", "lint", "1.0")) {
			time.Sleep(5 * time.Millisecond) //fixedwait:liveness
		}
		tell()
	}()
	line := b.bring(ctx, t, 600, "", aMarket("mute", "https://example.com/mute.git", "a", "b"),
		aMarket("far", "https://example.com/far.git", "lint"))
	line.Fetched = nil // far's command may have been ended before it was over
	want := []string{"a@mute (mute): context canceled", "b@mute (mute): context canceled"}
	if got := line.said(); !slices.Equal(got, want) {
		t.Errorf("it says %q, want %q", got, want)
	}
	if got := b.has(t); !slices.Equal(got, []string{"far/lint/1.0"}) {
		t.Errorf("the box has %q", got)
	}
	b.leftNothing(t)
}

// FETCHING PLUGINS TAKES NO LONGER THAN ITS BOUND, AND A RUN IS TOLD WHICH RAN OUT: the whole of it,
// or half where Codex's own marketplace is to come after the others.
//
// Mutations, each red: bound nothing (the case never ends); name no bound; give the others all of it.
func TestFetchingACodexRunsPluginsIsBounded(t *testing.T) {
	t.Parallel()
	mute := aMarket("mute", "https://example.com/mute.git", "a")
	for name, c := range map[string]struct {
		markets []pluginMarket
		want    string
	}{
		"alone": {markets: []pluginMarket{mute}, want: "a@mute (mute): it took longer than 2s"},
		"before Codex's own": {markets: []pluginMarket{mute, aMarket(codexOwnMarket, "", "gh")},
			want: "a@mute (mute): it took longer than 1s"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newPluginBox(t, map[string]string{"hangs/mute": "x"})
			if got := b.bring(t.Context(), t, 2, "k", c.markets...).said(); len(got) == 0 || got[0] != c.want {
				t.Errorf("it says %q, want %q first", got, c.want)
			}
		})
	}
}

// CODEX'S OWN MARKETPLACE COMES BY A SERVER, which is waited for until it lets its lock go: ended
// sooner it has fetched nothing. The others come first, which that server would else be fetching too;
// an older version is replaced by what its revision brings, and where it can't be fetched Codex's
// log says why.
//
// Mutations, each red: end the server once it answers; have the server first; install only what no
// version is there of; leave the log unread.
func TestCodexsOwnMarketplaceComesByAServerThatIsWaitedFor(t *testing.T) {
	t.Parallel()
	b := newPluginBox(t, map[string]string{"served/far/lint": "1.0", "served/openai-api-curated/gh": "x",
		"sha": "0123456789abcdef"})
	own, far := aMarket(codexOwnMarket, "", "gh"), aMarket("far", "https://example.com/far.git", "lint")
	if got := b.bring(t.Context(), t, 600, "", own, far).said(); !slices.Equal(got, []string{"fetched far"}) {
		t.Errorf("it says %q", got)
	}
	if got := b.has(t); !slices.Equal(got, []string{"far/lint/1.0", "openai-api-curated/gh/01234567"}) {
		t.Errorf("the box has %q", got)
	}
	want := []string{"login status", "plugin marketplace upgrade --json -- far", "app-server -c x=1",
		"plugin add --json -- gh@openai-api-curated"}
	if got := b.asked(t); !slices.Equal(got, want) {
		t.Errorf("Codex was asked\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	b.serve(t, map[string]string{"sha": "fedcba9876543210"})
	if got := b.bring(t.Context(), t, 600, "", own).said(); len(got) > 0 {
		t.Errorf("it says %q", got)
	}
	if got := b.has(t); !slices.Equal(got, []string{"far/lint/1.0", "openai-api-curated/gh/fedcba98"}) {
		t.Errorf("after the marketplace changed the box has %q", got)
	}
	b.serve(t, map[string]string{"sha": "89abcdef01234567", "served/openai-api-curated/gh": ""})
	said := b.bring(t.Context(), t, 600, "", own).said()
	if got := b.has(t); len(said) > 0 || !slices.Contains(got, "openai-api-curated/gh/fedcba98") {
		t.Errorf("once the marketplace has it no more it says %q and the box has %q, want the older one kept", said, got)
	}

	lone := newPluginBox(t, map[string]string{"faults/openai-api-curated": "git sync failed for curated plugin sync: git " +
		"ls-remote curated plugins repo failed with status exit status: 128: fatal: unable to access it"})
	wantOwn := []string{"gh@openai-api-curated (openai-api-curated): fatal: unable to access it"}
	if got := lone.bring(t.Context(), t, 600, "", own).said(); !slices.Equal(got, wantOwn) {
		t.Errorf("of one that can't be fetched it says %q, want %q", got, wantOwn)
	}
}

// A SERVER THAT NEVER BEGINS TO FETCH IS NOT WAITED FOR ANY LONGER THAN IT TAKES ONE TO BEGIN.
//
// Mutation, red: wait for the lock until the bound.
func TestAServerThatNeverFetchesItsMarketplaceIsNotWaitedFor(t *testing.T) {
	t.Parallel()
	b := newPluginBox(t, nil)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	s := pluginStep{pluginsConfig: pluginsConfig{Home: b.home, Fetch: 600, Refresh: 600}, mark: pluginsMark + "=x1",
		serve:     []string{"env", spokenCodexEnv + "=" + b.dir, self, "app-server"},
		ownBegins: time.Millisecond, ownEnds: time.Minute}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	if why := s.syncOwn(ctx); why != "" || ctx.Err() != nil {
		t.Errorf("it says %q (%v)", why, ctx.Err())
	}
	if got := textOf(filepath.Join(b.dir, "ended")); got == "" {
		t.Error("the server was not ended by its stdin")
	}
}

// A CHATGPT ACCOUNT'S PLUGINS ARE CODEX'S TO FETCH, BESIDE THE RUN: signed in to one, nothing is done
// and nothing said of its marketplaces. Any other run is told that it has none of them. Where the box
// has the plugin nothing is asked at all.
//
// Mutations, each red: never ask how the run is signed in; ask though it signs in with a key; take
// a login by API key for an account; install one that is there anew, as a folder's is.
func TestAnAccountsPluginsAreLeftToCodex(t *testing.T) {
	t.Parallel()
	missing := []string{"gh@openai-curated: plugin `gh` was not found in marketplace `openai-curated`"}
	const status, add = "login status", "plugin add --json -- gh@openai-curated"
	for name, c := range map[string]struct {
		login, key  string
		there       bool
		asked, want []string
	}{
		"signed in with ChatGPT":  {login: "Logged in using ChatGPT", asked: []string{status}},
		"by an access token":      {login: "Logged in using access token", asked: []string{status}},
		"by a key at home":        {login: "API key configured - sk-...x", asked: []string{status, add}, want: missing},
		"not at all":              {asked: []string{status, add}, want: missing},
		"with a key of the run's": {login: "Logged in using ChatGPT", key: "k", asked: []string{add}, want: missing},
		"one that is there":       {login: "Logged in using ChatGPT", there: true, asked: []string{""}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newPluginBox(t, map[string]string{"login": c.login + "\n"})
			if c.there {
				if err := os.MkdirAll(filepath.Join(b.home, "plugins", "cache", "openai-curated", "gh", "1.0"), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if got := b.bring(t.Context(), t, 600, c.key, aMarket("openai-curated", "", "gh")).said(); !slices.Equal(got, c.want) {
				t.Errorf("it says %q, want %q", got, c.want)
			}
			if got := b.asked(t); !slices.Equal(got, c.asked) {
				t.Errorf("Codex was asked %q, want %q", got, c.asked)
			}
		})
	}
}

// A TOOL SERVER THAT A PLUGIN REQUIRES IS TRIED BEFORE THE RUN, AND SWITCHED OFF WHERE IT DOESN'T
// START, said in the run's own words: Codex would start no session, in this run and every later one of
// the seat. One that starts stays, one that nobody requires is not tried, and one that is another's by
// the same name is left alone. Each is waited for twice the limit Codex has for it, its own if it names
// one, and a little past that.
//
// Mutations, each red: try every server a plugin has; go by its name alone; wait for a silent one by
// Codex's own limit though it names another, or for that once; take a file of another form for none;
// hand Codex's words on, which may hold a key; switch the whole plugin off.
func TestAToolServerAPluginRequiresIsTriedBeforeTheRun(t *testing.T) {
	t.Parallel()
	const (
		off  = `plugins={"p@far"={mcp_servers={"s"={enabled=false}}}}`
		gone = `No such file or directory (os error 2)`
	)
	needs := func(limit string) string {
		return `{"mcpServers":{"s":{"command":"x","required":true` + limit + `},"t":{"command":"y"}}}`
	}
	of := func(plugin, failed string) string {
		said := map[string]any{"name": "s"} // null where there is none, as Codex says it
		for key, value := range map[string]string{"pluginId": plugin, "toolsError": failed} {
			if said[key] = nil; value != "" {
				said[key] = value
			}
		}
		raw, _ := json.Marshal(said)
		return string(raw)
	}
	for name, c := range map[string]struct {
		holds, server, setting, why string
		untried                     bool
	}{
		"that doesn't start": {holds: needs(""), server: of("p@far", "MCP startup failed: "+gone), setting: off,
			why: "its program could not be started: No such file or directory"},
		"that never answers, by its own limit": {holds: needs(`,"startup_timeout_sec":0.25,"startup_timeout_ms":9e9`),
			server: "never", setting: off, why: "it gave no answer within 1.5s"},
		"and by one in milliseconds": {holds: needs(`,"startup_timeout_ms":125`), server: "never", setting: off,
			why: "it gave no answer within 1.25s"},
		"that starts":            {holds: needs(""), server: of("p@far", "")},
		"that Codex doesn't say": {holds: needs("")},
		"of another's":           {holds: needs(""), server: of("", gone)},
		"of another plugin's":    {holds: needs(""), server: of("q@far", gone)},
		"at an address, in a file that is nothing else": {holds: `{"s":{"url":"https://example.com","required":true}}`,
			server:  of("p@far", "MCP startup failed: "+codexUnreached("https://example.com/mcp?key=placeholder")),
			setting: off, why: "it could not be reached"},
		"that nobody requires": {holds: `{"mcpServers":{"s":{"command":"x","required":false}}}`, untried: true},
		"beside an option that is required": {holds: `{"userConfig":{"token":{"type":"string","required":true}},` +
			`"mcpServers":{"s":{"command":"x"}}}`, untried: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newPluginBox(t, map[string]string{"served/far/p": "1.0", "holds/p": c.holds})
			if c.server != "" {
				b.serve(t, map[string]string{"servers/s": c.server})
			}
			by := pluginsConfig{Fetch: 600, Refresh: 600, Spare: 600,
				Markets: []pluginMarket{aMarket("far", "https://example.com/far.git", "p")}}
			if c.server == "never" {
				by.Spare = 1
			}
			line, setting := b.step(t.Context(), t, "", by)
			var want []withoutServer
			if c.why != "" {
				want = []withoutServer{{Plugin: "p@far", By: "~/.codex/config.toml", Server: "s", Why: c.why}}
			}
			if setting != c.setting || !slices.Equal(line.Without, want) {
				t.Errorf("the run goes without %+v, by %q, want %+v by %q", line.Without, setting, want, c.setting)
			}
			if tried := slices.Contains(b.asked(t), "app-server -c x=1"); tried == c.untried {
				t.Errorf("the plugin's servers are tried: %t", tried)
			}
		})
	}
}

// A SERVER THAT A PLUGIN REQUIRES HAS THE LIMIT CODEX GIVES IT, its own, by the second before the
// millisecond, or Codex's, and the longest of two that are declared for one name; past a day it is a
// day, which a limit no duration can count would otherwise be nothing.
//
// Mutations, each red: count an endless one; go by the milliseconds first, or take them for seconds;
// go by the last that is declared.
func TestARequiredServerHasTheLimitCodexGivesIt(t *testing.T) {
	t.Parallel()
	for limits, want := range map[string]time.Duration{
		``: 30 * time.Second, `,"startup_timeout_sec":2.5`: 2500 * time.Millisecond, `,"startup_timeout_ms":1500`: 1500 * time.Millisecond,
		`,"startup_timeout_ms":9e9,"startup_timeout_sec":1`: time.Second, `,"startup_timeout_sec":1e10`: 24 * time.Hour,
		`,"startup_timeout_sec":3}},{"s":{"url":"y","required":true,"startup_timeout_sec":1`: 3 * time.Second,
	} {
		var declared any
		if err := json.Unmarshal([]byte(`[{"s":{"command":"x","required":true`+limits+`}}]`), &declared); err != nil {
			t.Fatalf("%s: %v", limits, err)
		}
		found := map[string]time.Duration{}
		requiredIn(declared, found)
		if len(found) != 1 || found["s"] != want {
			t.Errorf("by %q the limits are %v, want %s", limits, found, want)
		}
	}
}

// WHY A PLUGIN IS NOT THERE IS SAID IN THE WORDS THAT NAME THE FAULT, git's own before Codex's account
// of its command: as 0.180.0 printed each (measured).
//
// Mutations, each red: say the whole of it; keep the count of failures; keep Codex's account of git;
// say again what is its own cause.
func TestWhyACodexPluginIsMissingIsSaidInTheWordsThatNameTheFault(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ said, market, want string }{
		"no connection": {market: "far", said: "Failed to upgrade marketplace `far`: git ls-remote marketplace source failed " +
			"with status exit status: 128: fatal: unable to access 'http://127.0.0.1:1/far.git/': Failed to connect\n" +
			"Error: 1 upgrade failure(s) occurred.\n",
			want: "fatal: unable to access 'http://127.0.0.1:1/far.git/': Failed to connect"},
		"no rights": {market: "far", said: "Failed to upgrade marketplace `far`: git ls-remote marketplace source failed " +
			"with status exit status: 128: fatal: Could not read from remote repository.\n\nPlease make sure you have the " +
			"correct access rights\nand the repository exists.\nError: 1 upgrade failure(s) occurred.\n",
			want: "fatal: Could not read from remote repository. Please make sure you have the correct access rights and " +
				"the repository exists."},
		"a git that says nothing": {market: "far", said: "Failed to upgrade marketplace `far`: git clone failed with status " +
			"exit status: 1\nError: 1 upgrade failure(s) occurred.\n", want: "git clone failed with status exit status: 1"},
		"another name": {market: "other", said: "Failed to upgrade marketplace `other`: upgraded marketplace name `another` " +
			"does not match configured marketplace `other`\nError: 1 upgrade failure(s) occurred.\n",
			want: "upgraded marketplace name `another` does not match configured marketplace `other`"},
		"no such plugin": {said: "WARNING: proceeding, even though\nError: plugin `gone` was not found in marketplace `far`\n",
			want: "plugin `gone` was not found in marketplace `far`"},
		"with what caused it": {said: "Error: missing plugin.json\n\nCaused by:\n    no such file\n",
			want: "missing plugin.json Caused by: no such file"},
		"no folder": {said: "Error: plugin source path is not a directory: /h/nest\n\nCaused by:\n    plugin source path is not a " +
			"directory: /h/nest\n", want: "plugin source path is not a directory: /h/nest"},
		"words of no form Codex has": {said: "Segmentation fault\n", want: "Segmentation fault"},
		"no words":                   {want: "exit status 9"},
		"more than a note shows": {said: "Error: " + strings.Repeat("word ", 400),
			want: openingWords(strings.TrimSpace(strings.Repeat("word ", 400)), maxPluginWhy)},
	} {
		if got := codexFault(c.said, c.market, errors.New("exit status 9")); got != c.want {
			t.Errorf("%s: it says %q, want %q", name, got, c.want)
		}
	}
}

// WHAT A COMMAND SAYS IS HELD FROM A LINE'S BEGINNING where it says more than is kept: half a secret
// at the cut is not known for one by what takes them out.
//
// Mutations, each red: keep the line the bound cut; keep the beginning.
func TestWhatIsKeptOfACommandsWordsBeginsWithALine(t *testing.T) {
	t.Parallel()
	var said lastSaid
	fmt.Fprint(&said, "first line\nsk-secret-half\n")
	if got := said.String(); got != "first line\nsk-secret-half\n" {
		t.Errorf("of a few words it keeps %q", got)
	}
	after := strings.Repeat("a line of it\n", maxPluginSaid)[:maxPluginSaid-len("half\n")]
	fmt.Fprint(&said, after)
	if got := said.String(); got != after {
		t.Errorf("of many it keeps %d bytes from %.40q on, want the %d after the line that was cut", len(got), got, len(after))
	}
}
