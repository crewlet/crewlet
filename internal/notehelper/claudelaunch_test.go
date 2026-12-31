package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// launched runs claude-launch as the script of a run that starts in dir does, own being the
// run's settings, and is what those then say and what it put into the run's stream.
func (r *claudeRig) launched(t *testing.T, dir, own string) (settings, stream string) {
	t.Helper()
	file := filepath.Join(t.TempDir(), "run.json")
	if err := os.WriteFile(file, []byte(own), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errs bytes.Buffer
	if code := runClaudeLaunch(t.Context(), flags{config: r.config, file: file, dir: dir}, nil, &out, &errs, r.getenv); code != exitDone {
		t.Fatalf("claude-launch exited %d: %s", code, errs.String())
	}
	if left, _ := filepath.Glob(file + ".*"); left != nil {
		t.Errorf("it leaves %q beside the run's settings", left)
	}
	return read(t, file), out.String()
}

// NO PLUGIN DECIDES WHICH AGENT A RUN IS, since one's list of tools takes the run's own away for
// its whole session: the run's settings name an agent nobody can define, and hold what they
// held. One that a settings file names counts, the last file's word that says any, as in a
// person's session, and then the run's settings are left as they are.
//
// Mutations, each red: name it over a settings file's; go by the home's alone, or by the first
// file that says.
func TestNoPluginDecidesWhichAgentARunIs(t *testing.T) {
	t.Parallel()
	const own = `{"env":{"A":"<b>&"},"cleanupPeriodDays":9999}`
	for name, tc := range map[string]struct {
		home, project, local string
		held                 bool
	}{
		"nothing said":                     {held: true},
		"the home's":                       {home: `{"agent":"lead"}`},
		"the home's, taken back":           {home: `{"agent":"lead"}`, project: `{"agent":""}`, held: true},
		"the start's":                      {project: `{"agent":"lead"}`},
		"the start's own, over none":       {project: `{"agent":""}`, local: `{"agent":"lead"}`},
		"an empty name":                    {home: `{"agent":""}`, held: true},
		"a name that is no text":           {home: `{"agent":5}`, held: true},
		"the home's, beside one such":      {home: `{"agent":"lead"}`, project: `{"agent":null}`},
		"settings that do not read":        {home: `{"agent":"lead"`, held: true},
		"settings that say something else": {home: `{"model":"m"}`, local: `{"env":{}}`, held: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newClaudeRig(t)
			r.launch(t)
			for at, body := range map[string]string{filepath.Join(r.home, ".claude"): tc.home, filepath.Join(r.work, ".claude"): tc.project} {
				if body != "" {
					writeTree(t, at, map[string]string{"settings.json": body})
				}
			}
			if tc.local != "" {
				r.put(t, ".claude/settings.local.json", tc.local)
			}
			settings, stream := r.launched(t, r.work, own)
			if stream != "" {
				t.Errorf("it puts %q into the stream of a run with no plugin", stream)
			}
			if !tc.held {
				if settings != own {
					t.Errorf("the run's settings became %s", settings)
				}
				return
			}
			var got map[string]any
			if err := json.Unmarshal([]byte(settings), &got); err != nil {
				t.Fatal(err)
			}
			if got["agent"] != "crewlet:none" || got["cleanupPeriodDays"] != 9999.0 || !strings.Contains(settings, `"A": "<b>&"`) {
				t.Errorf("the run's settings are %s, want what they held and an agent nobody defines", settings)
			}
		})
	}
}

// EVERY PLUGIN SETTINGS SWITCH ON IS NAMED IN THE RUN'S STREAM, by the last file that says so, the
// machine's above all; one whose marketplace nothing adds that counts there is marked, since
// Claude Code goes by a folder's own marketplaces only where it trusts that very folder.
//
// Mutations, each red: write the line's type last; go by the first file; take any value but `true` for on; name one no
// marketplace brings; leave the machine's out; take a folder's marketplaces untrusted, or by a
// trust of the folder above; mark one of a list that does not read, or of Anthropic's own.
func TestEachPluginSwitchedOnIsNamedInTheStream(t *testing.T) {
	t.Parallel()
	const adds = `"extraKnownMarketplaces":{"team":{"source":{"source":"github","repo":"example/team"}}}`
	on := func(plugins string) string { return `{"enabledPlugins":{` + plugins + `}}` }
	named := func(entries ...string) string {
		return `{"type":"crewlet.claude_plugins","on":[` + strings.Join(entries, ",") + `]}` + "\n"
	}
	const home, project, local = "~/.claude/settings.json", "~/workspace/.claude/settings.json", "~/workspace/.claude/settings.local.json"
	entry := func(plugin, by, more string) string {
		return `{"plugin":"` + plugin + `","by":"` + by + `"` + more + `}`
	}
	const unknown = `,"unknown":true`
	for name, tc := range map[string]struct {
		files map[string]string // by their path in the home
		trust string            // the folder of the home whose trust the state holds
		want  string
	}{
		"one of the home's": {files: map[string]string{".claude/settings.json": `{` + adds + `,"enabledPlugins":{"lint@team":true}}`},
			want: named(entry("lint@team", home, ""))},
		"by the last file that says": {files: map[string]string{".claude/settings.json": `{` + adds + `,"enabledPlugins":{"b@team":true,"a@team":true,"c@team":true}}`,
			"workspace/.claude/settings.json": on(`"a@team":false,"b@team":true`), "workspace/.claude/settings.local.json": on(`"a@team":true,"c@team":false`)},
			want: named(entry("a@team", local, ""), entry("b@team", project, ""))},
		"none but by true": {files: map[string]string{".claude/settings.json": on(`"a@team":["1.0.0"],"b@team":"true","c@team":false,"d@team":null`)}},
		"none of no marketplace": {files: map[string]string{".claude/settings.json": on(
			`"crewlet@inline":true,"a@builtin":true,"b@skills-dir":true,"c@synced":true`)}},
		"the machine's above all": {files: map[string]string{".claude/settings.json": on(`"a@claude-plugins-official":true,"b@team":true`),
			"managed/m.json": `{` + adds + `,"enabledPlugins":{"a@claude-plugins-official":false,"b@team":true}}`},
			want: named(entry("b@team", "~/managed/m.json", ""))},
		"Anthropic's own marketplace": {files: map[string]string{".claude/settings.json": on(`"a@claude-plugins-official":true`)},
			want: named(entry("a@claude-plugins-official", home, ""))},
		"one that nothing adds": {files: map[string]string{".claude/settings.json": on(`"lint@team":true`)},
			want: named(entry("lint@team", home, unknown))},
		"one the home has listed": {files: map[string]string{".claude/settings.json": on(`"lint@team":true`), ".claude/plugins/known_marketplaces.json": `{"team":{}}`},
			want: named(entry("lint@team", home, ""))},
		"a list that does not read": {files: map[string]string{".claude/settings.json": on(`"lint@team":true`), ".claude/plugins/known_marketplaces.json": `[`},
			want: named(entry("lint@team", home, ""))},
		"the start's own": {files: map[string]string{"workspace/.claude/settings.json": `{` + adds + `,"enabledPlugins":{"lint@team":true}}`},
			want: named(entry("lint@team", project, unknown))},
		"the start's own, the folder above trusted": {files: map[string]string{"workspace/.claude/settings.json": `{` + adds + `,"enabledPlugins":{"lint@team":true}}`},
			trust: ".", want: named(entry("lint@team", project, unknown))},
		"the start's own, trusted": {files: map[string]string{"workspace/.claude/settings.json": `{` + adds + `,"enabledPlugins":{"lint@team":true}}`},
			trust: "workspace", want: named(entry("lint@team", project, ""))},
		"settings that do not read": {files: map[string]string{".claude/settings.json": `{"enabledPlugins":{"lint@team":true}`}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newClaudeRig(t)
			r.launch(t)
			writeTree(t, r.home, tc.files)
			if tc.trust != "" {
				at, err := filepath.EvalSymlinks(filepath.Join(r.home, tc.trust))
				if err != nil {
					t.Fatal(err)
				}
				writeTree(t, r.home, map[string]string{".claude.json": `{"projects":{"` + at + `":{"hasTrustDialogAccepted":true}}}`})
			}
			if _, got := r.launched(t, r.work, `{}`); got != tc.want {
				t.Errorf("it puts into the stream\n%swant\n%s", got, tc.want)
			}
		})
	}
}

// SETTINGS THAT CANNOT BE WRITTEN ARE A FAILURE THAT SAYS SO, never a run that is told nothing.
func TestARunWhoseSettingsAreGoneIsToldSo(t *testing.T) {
	t.Parallel()
	r := newClaudeRig(t)
	r.launch(t)
	var out, errs bytes.Buffer
	f := flags{config: r.config, file: filepath.Join(t.TempDir(), "gone.json"), dir: r.work}
	if code := runClaudeLaunch(t.Context(), f, nil, &out, &errs, r.getenv); code != exitError || !strings.Contains(errs.String(), "gone.json") {
		t.Errorf("claude-launch exited %d, saying %q", code, errs.String())
	}
}
