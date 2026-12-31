package executor

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/shellword"
	"github.com/crewlet/crewlet/internal/tomltext"
)

// codexLayered is `config/read`'s answer over layers, the highest first, as Codex lists them.
func codexLayered(t *testing.T, layers ...string) codexConfigRead {
	t.Helper()
	var read codexConfigRead
	answer := `{"id":2,"result":{"config":{},"layers":[` + strings.Join(layers, ",") + `]}}`
	if err := json.Unmarshal([]byte(answer), &read); err != nil {
		t.Fatal(err)
	}
	return read
}

// The layers of a box whose home is /home/b, by the name Codex gives each.
const (
	codexHomeAt    = `"type":"user","file":"/tmp/asked/box/.codex/config.toml"`
	codexStartAt   = `"type":"project","dotCodexFolder":"/home/b/workspace/.codex"`
	codexMachineAt = `"type":"system","file":"/etc/codex/config.toml"`
	codexFlagsAt   = `"type":"sessionFlags"`
	codexTeamAt    = `"type":"` + codexOrganizationLayer + `"`
)

// codexLayerOf is the layer named name, holding config.
func codexLayerOf(name, config string) string {
	return `{"name":{` + name + `},"config":` + config + `}`
}

// A PLUGIN IS ON WHERE THE HIGHEST SETTING THAT SAYS SO SWITCHES IT ON, as Codex loads its settings, and is
// known by the file of that one: in the home, where the run starts, at the machine or the organization. One
// Codex doesn't load counts for nothing, and with plugins switched off none is on.
//
// Mutations, each red: take the answer's merged settings, whose plugins the question itself switched off; go by
// the lowest layer; count one Codex doesn't load, or the command line's; name the question's own home; take a
// plugin nobody says is on for one that is off; part an id at its first `@`.
func TestAPluginIsOnWhereTheHighestSettingOfItSaysSo(t *testing.T) {
	t.Parallel()
	const (
		on      = `{"plugins":{"p@m":{"enabled":true}}}`
		off     = `{"plugins":{"p@m":{"enabled":false}}}`
		bare    = `{"plugins":{"p@m":{"mcp_servers":{}}}}`
		noneOn  = `{"features":{"plugins":false},"plugins":{"p@m":{"enabled":true}}}`
		someOn  = `{"features":{"plugins":true}}`
		asked   = `{"features":{"plugins":false}}`
		by      = "m: p@m by "
		atHome  = "~/.codex/config.toml"
		atStart = "~/workspace/.codex/config.toml"
	)
	of := codexLayerOf
	unloaded := strings.TrimSuffix(of(codexStartAt, on), "}") + `,"disabledReason":"untrusted"}`
	for name, tc := range map[string]struct {
		layers []string // the highest first
		want   string
	}{
		"in the home":          {[]string{of(codexHomeAt, on)}, by + atHome},
		"where the run starts": {[]string{of(codexStartAt, on), of(codexHomeAt, `{}`)}, by + atStart},
		"at the machine":       {[]string{of(codexHomeAt, `{}`), of(codexMachineAt, on)}, by + "/etc/codex/config.toml"},
		"by the organization": {[]string{of(codexHomeAt, `{}`), of(codexTeamAt, on)},
			by + "the configuration the organization of the box's Codex login manages"},
		"off above":                      {[]string{of(codexStartAt, off), of(codexHomeAt, on)}, ""},
		"on above one that is off":       {[]string{of(codexHomeAt, on), of(codexMachineAt, off)}, by + atHome},
		"by an entry that doesn't say":   {[]string{of(codexHomeAt, bare)}, by + atHome},
		"on below one that doesn't say":  {[]string{of(codexStartAt, bare), of(codexHomeAt, on)}, by + atHome},
		"off below one that doesn't say": {[]string{of(codexStartAt, bare), of(codexHomeAt, off)}, ""},
		"where Codex loads nothing":      {[]string{unloaded, of(codexHomeAt, `{}`)}, ""},
		"on the command line":            {[]string{of(codexFlagsAt, on), of(codexHomeAt, `{}`)}, ""},
		"with none on":                   {[]string{of(codexHomeAt, noneOn)}, ""},
		"with none on, for a question":   {[]string{of(codexFlagsAt, asked), of(codexHomeAt, on)}, by + atHome},
		"with some on again":             {[]string{of(codexStartAt, someOn), of(codexHomeAt, noneOn)}, by + atHome},
		"several": {[]string{of(codexStartAt, `{"plugins":{"b@m":{},"a@far":{}}}`), of(codexHomeAt, on)},
			"far: a@far by " + atStart + "\nm: b@m by " + atStart + ", p@m by " + atHome},
		"ids Codex parts at the last @": {[]string{of(codexHomeAt, `{"plugins":{"p@x@m":{},"p":{}}}`)},
			": p by " + atHome + "\nm: p@x@m by " + atHome},
		"nothing answered": {nil, ""},
	} {
		markets, err := codexLayered(t, tc.layers...).plugins("/home/b")
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, m := range markets {
			var plugins []string
			for _, p := range m.Plugins {
				plugins = append(plugins, p.Plugin+" by "+p.By)
			}
			got = append(got, m.Name+": "+strings.Join(plugins, ", "))
		}
		if said := strings.Join(got, "\n"); said != tc.want {
			t.Errorf("%s: on are\n%s\nwant\n%s", name, said, tc.want)
		}
	}
	if markets, err := (codexConfigRead{}).plugins("/home/b"); err != nil || len(markets) != 0 {
		t.Errorf("of no answer %v (%v) are on", markets, err)
	}
}

// WHAT CODEX'S COMMANDS GO BY FOR A MARKETPLACE IS ITS OWN SETTINGS AND ITS PLUGINS' ALONE, whichever files hold
// them, each value the highest's and as a settings file has it, so nothing else of the box's can end them.
//
// Mutations, each red: hand on every marketplace, or a plugin that is off; take one layer's part of it; write a
// whole number as another; leave Codex's own reports on.
func TestAMarketplacesCommandsGoByItsOwnSettingsAlone(t *testing.T) {
	t.Parallel()
	read := codexLayered(t,
		codexLayerOf(codexStartAt, `{"plugins":{"off@m":{"enabled":false}},
			"marketplaces":{"m":{"ref":"v2","every":24,"part":0.5,"nested":{"n":3}}}}`),
		codexLayerOf(codexHomeAt, `{"model":"x",
			"plugins":{"p@m":{"enabled":true},"off@m":{"enabled":true},"q@near":{},"r@lost":{}},
			"marketplaces":{"near":{"source_type":"local","source":"/srv/near"},
				"unused":{"source_type":"git","source":"https://example.com/u.git"},
				"m":{"source_type":"git","source":"https://example.com/m.git","ref":"v1",
					"sparse_paths":["a","b"],"auto_update":false}}}`))
	markets, err := read.plugins("/home/b")
	if err != nil {
		t.Fatal(err)
	}
	reports := map[string]any{"enabled": false}
	switched := func(id string) map[string]any { return map[string]any{id: map[string]any{"enabled": true}} }
	want := []struct {
		name string
		git  bool
		set  map[string]any
	}{
		{"lost", false, map[string]any{"analytics": reports, "plugins": switched("r@lost")}},
		{"m", true, map[string]any{"analytics": reports, "plugins": switched("p@m"),
			"marketplaces": map[string]any{"m": map[string]any{
				"source_type": "git", "source": "https://example.com/m.git", "ref": "v2", "auto_update": false,
				"sparse_paths": []any{"a", "b"}, "every": int64(24), "part": 0.5, "nested": map[string]any{"n": int64(3)}}}}},
		{"near", false, map[string]any{"analytics": reports, "plugins": switched("q@near"),
			"marketplaces": map[string]any{"near": map[string]any{"source_type": "local", "source": "/srv/near"}}}},
	}
	if len(markets) != len(want) {
		t.Fatalf("%d marketplaces are handed on, want %d: %+v", len(markets), len(want), markets)
	}
	for i, m := range markets {
		var set map[string]any
		if err := tomltext.Decode(m.Config, &set); err != nil {
			t.Fatalf("%s: %v\n%s", m.Name, err, m.Config)
		}
		if m.Name != want[i].name || m.Git != want[i].git || !reflect.DeepEqual(set, want[i].set) {
			t.Errorf("%s (by git %t) goes by\n%s\nwant %s (%t) by %v",
				m.Name, m.Git, m.Config, want[i].name, want[i].git, want[i].set)
		}
	}
}

// A CODEX RUN WAITS FOR ITS PLUGINS AND GOES ON WHATEVER BECOMES OF THEM: the note helper brings them, by the very
// flags the run's server is started with, before anything else of the run's; one that fails is said on the run's
// error stream; a run asked to end meanwhile ends it. The setting it answers with is one more flag of that server's,
// and the rest reaches the run's stream as it stands. WITH NONE ON nothing is started.
//
// Mutations, each red: start it where none is on; don't wait; end the run where it fails, or say nothing; print the
// setting too, or what it said where there is nothing; start the server without the setting, or with an empty one;
// leave it running as the run ends.
func TestACodexRunGoesOnWhateverBecomesOfItsPlugins(t *testing.T) {
	t.Parallel()
	const starts, off = "the server starts by <-c> <a=\"b c\">", ` <-c> <plugins={"p@m"={}}>`
	forEachBoxShell(t, func(t *testing.T, sh shellHere) {
		for name, tc := range map[string]struct {
			config, helper, asked string
			out, said             string
			started, code         int
		}{
			"none on":        {helper: "echo never", out: starts + "\n"},
			"brought":        {config: "{}", helper: `sleep 0.2; echo; echo '{"a":1}'`, out: starts + "\n{\"a\":1}\n", started: 1},
			"nothing to say": {config: "{}", helper: "echo", out: starts + "\n", started: 1},
			"without a server": {config: "{}", helper: `echo 'plugins={"p@m"={}}'; echo '{"b":2}'`,
				out: starts + off + "\n{\"b\":2}\n", started: 1},
			"one that fails": {config: "{}", helper: "echo why >&2; exit 1", out: starts + "\n",
				said: "why\n" + codexPluginsUnbrought + "\n", started: 1},
			"asked to end": {config: "{}", helper: `echo $$ > "$0.pid"; exec sleep 600`, asked: "1",
				out: "ended\n", started: 1, code: 143},
		} {
			dir := t.TempDir()
			p := Paths{Home: dir, Box: "b"}
			put(t, p.WorkDir(), "keep", "")
			put(t, p.CodexRepo(), "keep", "")
			if err := os.WriteFile(p.CodexPlugins(), []byte(tc.config), 0o600); err != nil {
				t.Fatal(err)
			}
			helper := filepath.Join(dir, "helper")
			writeHostProgram(t, helper, []byte("#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$0.asked\"\n"+tc.helper+"\n"), 0o700)
			script := fmt.Sprintf("set -- -c 'a=\"b c\"'; endasked=%s rh=%s rr=%s\n",
				tc.asked, shellword.Quote(helper), shellword.Quote(p.CodexRepo())) +
				`end() { while [ ! -s "$rh.pid" ]; do sleep 0.02; done; kill "$1"; wait "$1" 2> /dev/null; echo ended; }` + "\n" +
				"endbefore() { exit 143; }\n" +
				codexPluginsBring(p) + "printf 'the server starts by'; printf ' <%s>' \"$@\"; echo\n" + codexPluginsSaid
			var out, said bytes.Buffer
			argv := append(slices.Clone(sh.argv), "-c", script)
			cmd := exec.CommandContext(t.Context(), argv[0], argv[1:]...) //nolint:gosec // the script under test
			cmd.Stdout, cmd.Stderr = &out, &said
			err := cmd.Run()
			if code := cmd.ProcessState.ExitCode(); out.String() != tc.out || said.String() != tc.said || code != tc.code {
				t.Errorf("%s: the script says %q and %q and ends with %d (%v), want %q, %q and %d",
					name, &out, &said, code, err, tc.out, tc.said, tc.code)
			}
			raw, _ := os.ReadFile(helper + ".asked") //nolint:gosec // the case's own file
			started := "-adapter codex-plugins -config " + p.CodexPlugins() + ` -- codex app-server -c a="b c"` + "\n"
			if want := strings.Repeat(started, tc.started); string(raw) != want {
				t.Errorf("%s: the note helper is started as\n%s\nwant %q", name, raw, want)
			}
		}
	})
}
