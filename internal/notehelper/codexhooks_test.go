package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/tomltext"
)

// spokenCodexEnv names the directory of a stand-in `codex app-server` over stdio ([spokenCodex]).
const spokenCodexEnv = "NOTEHELPER_TEST_SPOKEN_CODEX"

// spokenCodex answers initialize, and hooks/list as Codex does: with dir/hooks for the directory
// it runs in, nothing for another. It keeps its arguments in dir/argv and, once its stdin has ended,
// says so in dir/ended, which nothing that kills it leaves time for. Where dir/refused holds words
// it says them on stderr and ends with 3 before any answer.
func spokenCodex(dir string) int {
	note := func(name, text string) { _ = os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600) }
	note("argv", strings.Join(os.Args[1:], "\n"))
	if why, err := os.ReadFile(filepath.Join(dir, "refused")); err == nil { //nolint:gosec // the case's own file
		_, _ = os.Stderr.Write(why)
		return 3
	}
	hooks, _ := os.ReadFile(filepath.Join(dir, "hooks")) //nolint:gosec // the case's own file
	here, _ := os.Getwd()
	here, _ = filepath.EvalSymlinks(here)
	for dec := json.NewDecoder(os.Stdin); ; {
		var m wire
		if err := dec.Decode(&m); err != nil {
			if err == io.EOF { //nolint:errorlint // Decode's own, never wrapped
				note("ended", "by its stdin")
			}
			return 0
		}
		var result any = map[string]any{}
		if m.Method == "hooks/list" {
			var p struct{ Cwds []string }
			_ = json.Unmarshal(m.Params, &p)
			data := []any{}
			for _, cwd := range p.Cwds {
				listed := json.RawMessage(hooks)
				if cwd != here {
					listed = json.RawMessage("[]")
				}
				data = append(data, map[string]any{"cwd": cwd, "hooks": listed, "warnings": []string{}, "errors": []any{}})
			}
			result = map[string]any{"data": data}
		}
		if m.ID != nil {
			_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"id": m.ID, "result": result})
		}
	}
}

// askCodexHooks runs codex-hooks against a stand-in Codex that lists hooks, or refuses in these
// words, and is its status, its two lines, what it said on stderr and the stand-in's directory.
func askCodexHooks(t *testing.T, hooks, refused string) (code int, lines []string, stderr, dir string) {
	t.Helper()
	dir = t.TempDir()
	files := map[string]string{"hooks": hooks, "config": `{"wait_seconds":60,"room":98304}`}
	if refused != "" {
		files["refused"] = refused
	}
	for name, text := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	var out, errs bytes.Buffer
	code, ok := runOnce(t.Context(), []string{"-adapter", "codex-hooks", "-config", filepath.Join(dir, "config"), "--",
		"env", spokenCodexEnv + "=" + dir, self, "app-server", "-c", "x=1"}, os.Getenv, strings.NewReader(""), &out, &errs)
	if !ok {
		t.Fatal("codex-hooks is no adapter")
	}
	return code, strings.Split(out.String(), "\n"), errs.String(), dir
}

// EVERY HOOK CODEX LISTS FOR THE RUN'S DIRECTORY IS TRUSTED BY THE HASH IT NAMES, and the launch
// learns whether one can keep something from its model: Codex, asked over the stdio of a server
// started with the run's own arguments, whose stdin then ends rather than the server being killed.
//
// Mutations, each red: ask for another directory; drop the arguments; count the run's own hook, a
// disabled one or one of another event as one that can keep something; kill the server.
func TestEveryHookCodexListsForARunIsTrustedByTheHashItNames(t *testing.T) {
	t.Parallel()
	hook := func(key, event, source, trust string, enabled bool) string {
		raw, _ := json.Marshal(codexHook{Key: key, Event: event, Source: source, Enabled: enabled,
			Hash: "sha256:" + filepath.Base(key), Trust: trust})
		return string(raw)
	}
	kept := hook("kept", "userPromptSubmit", "user", "untrusted", true)
	for name, c := range map[string]struct {
		hooks       []string
		trust, keep string
	}{
		"none":                   {},
		"one that refuses notes": {[]string{kept}, `hooks.state={"kept"={trusted_hash="sha256:kept"}}`, "1"},
		"one after a tool": {[]string{hook("tool", "postToolUse", "user", "modified", true)},
			`hooks.state={"tool"={trusted_hash="sha256:tool"}}`, ""},
		"the run's own": {[]string{hook("/<session-flags>/own", "sessionStart", "sessionFlags", "untrusted", true)},
			`hooks.state={"/<session-flags>/own"={trusted_hash="sha256:own"}}`, ""},
		"one switched off": {[]string{hook("off", "sessionStart", "user", "untrusted", false)}, "", ""},
		"a managed one":    {[]string{hook("m", "preCompact", "mdm", "managed", true)}, "", "1"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			code, lines, stderr, dir := askCodexHooks(t, "["+strings.Join(c.hooks, ",")+"]", "")
			if want := []string{c.trust, c.keep, ""}; code != exitDone || !slices.Equal(lines, want) || stderr != "" {
				t.Errorf("exit %d, printing %q (%s), want 0 and %q", code, lines, stderr, want)
			}
			for file, want := range map[string]string{"argv": "app-server\n-c\nx=1", "ended": "by its stdin"} {
				if raw, err := os.ReadFile(filepath.Join(dir, file)); err != nil || string(raw) != want { //nolint:gosec // the case's own file
					t.Errorf("the server's %s: %q (%v), want %q", file, raw, err, want)
				}
			}
		})
	}
}

// A CODEX THAT LISTS NO HOOKS IS SAID, never taken for one that has none: with how it ended, or
// that its answer is not one.
//
// Mutation: print two empty lines and end with 0, and a row goes red.
func TestACodexThatListsNoHooksIsSaid(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ hooks, refused, said string }{
		"it refuses its settings": {"[]", "no such key", "it ended with exit status 3"},
		"its answer is no list":   {`"none"`, "", "its answer is no list of hooks"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			code, lines, stderr, _ := askCodexHooks(t, c.hooks, c.refused)
			if code != exitError || !slices.Equal(lines, []string{""}) || !strings.Contains(stderr, c.said) {
				t.Errorf("exit %d, printing %q and saying %q, want 1, nothing and %q", code, lines, stderr, c.said)
			}
		})
	}
}

// THE SETTING HOLDS WHAT CODEX NEEDS TO RUN EACH HOOK IT WOULD NOT RUN, WHATEVER A KEY HOLDS,
// WITHIN ONE ARGUMENT, the run's own first: a plugin's two hashes apart, and nothing for a hook
// that is trusted, built in, managed or switched off. How many had no room is counted.
//
// Mutations, each red: write a key raw; give a plugin's hash whole; trust one switched off; take the
// hooks as they come; pass the room.
func TestTheSettingTrustsEachHookCodexWouldNotRun(t *testing.T) {
	t.Parallel()
	odd := "/h/a \"b\"\\c\n\t\x7f=ü:stop:0:0"
	hooks := []codexHook{
		{Key: odd, Source: "user", Enabled: true, Hash: "sha256:odd", Trust: "untrusted"},
		{Key: "plugin", Source: "plugin", Enabled: true, Hash: "sha256:declared/sha256:content", Trust: "modified"},
		{Key: "trusted", Source: "user", Enabled: true, Hash: "sha256:t", Trust: "trusted"},
		{Key: "builtin", Source: "system", Enabled: true, Hash: "sha256:b", Trust: "trusted"},
		{Key: "managed", Source: "mdm", Enabled: true, Hash: "sha256:m", Trust: "managed"},
		{Key: "off", Source: "user", Hash: "sha256:off", Trust: "untrusted"},
		{Key: "own", Source: codexFlagsSource, Enabled: true, Hash: "sha256:own", Trust: "untrusted"},
	}
	type state struct {
		Trusted string `toml:"trusted_hash"`
		Content string `toml:"trusted_content_hash"`
	}
	read := func(setting string) map[string]state {
		t.Helper()
		var got struct {
			Hooks struct{ State map[string]state }
		}
		if err := tomltext.Decode(setting, &got); err != nil || strings.Contains(setting, "\n") {
			t.Fatalf("the setting is no line of Codex's settings (%v): %q", err, setting)
		}
		return got.Hooks.State
	}
	setting, left := trustHooks(hooks, 4096)
	got := read(setting)
	want := map[string]state{odd: {Trusted: "sha256:odd"}, "plugin": {"sha256:declared", "sha256:content"}, "own": {Trusted: "sha256:own"}}
	if left != 0 || len(got) != len(want) {
		t.Errorf("trusted are %v, %d left out, want %v and none", got, left, want)
	}
	for key, w := range want {
		if got[key] != w {
			t.Errorf("%q is trusted by %v, want %v", key, got[key], w)
		}
	}
	short, left := trustHooks(hooks, len(setting)-1)
	if state := read(short); left != 1 || len(state) != 2 || state["own"] != want["own"] || len(short) >= len(setting) {
		t.Errorf("with a byte less of room, trusted are %v and %d left out, want the run's own, one more, and one", state, left)
	}
	if setting, left = trustHooks(hooks[2:6], 4096); setting != "" || left != 0 {
		t.Errorf("hooks that need no trust are given %q, %d left out", setting, left)
	}
}
