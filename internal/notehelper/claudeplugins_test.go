package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/repoconfig"
)

// teamMarket is settings that add the marketplace team by the folder at, and switch its
// plugin lint on.
func teamMarket(at string) string {
	return `{"extraKnownMarketplaces":{"team":{"source":{"source":"directory","path":"` + at + `"}}},"enabledPlugins":{"lint@team":true}}`
}

// teamList is the marketplace team's list, of one plugin, lint, at source, a JSON value.
func teamList(source string) string {
	return `{"name":"team","owner":{"name":"x"},"plugins":[{"name":"lint","source":` + source + `}]}`
}

// teamFiles is a marketplace of one plugin in the folder dir of a checkout.
func teamFiles(dir string) map[string]string {
	return map[string]string{dir + "/.claude-plugin/marketplace.json": teamList(`"./lint"`),
		dir + "/lint/.claude-plugin/plugin.json": `{"name":"lint"}`, dir + "/lint/hooks/hooks.json": `{"hooks":{}}`}
}

// manyPlugins is a marketplace at a checkout's root of one plugin more than a trust names
// folders, each in the folder in.
func manyPlugins(in string) map[string]string {
	files, listed := map[string]string{}, []string(nil)
	for i := range repoconfig.MaxPluginRoots + 1 {
		at := in + strings.Repeat("p", i+1)
		listed = append(listed, `{"name":"`+path.Base(at)+`","source":"./`+at+`"}`)
		files[at+"/hooks/hooks.json"] = `{}`
	}
	files[".claude-plugin/marketplace.json"] = `{"name":"team","plugins":[` + strings.Join(listed, ",") + `]}`
	return files
}

// knownList is where the rig's home keeps Claude Code's list of marketplaces.
func (r *claudeRig) knownList() string {
	return filepath.Join(r.home, ".claude", "plugins", "known_marketplaces.json")
}

// team gives the checkout api settings, beside files of its own.
func (r *claudeRig) team(t *testing.T, settings string, files map[string]string) {
	t.Helper()
	r.put(t, "api/.claude/settings.json", settings)
	for file, body := range files {
		r.put(t, "api/"+file, body)
	}
}

// A FOLDER OF PLUGINS IN THE CHECKOUT IS PART OF WHAT ITS SEAT TRUSTS: Claude Code runs
// its plugins' hooks and servers from there, so the run starts inside only while they are
// as they were trusted, and goes on doing so whatever else in the checkout changes.
//
// Mutation, red: walk the fixed roots alone; or take the checkout whole for a marketplace
// at its root; or a plugin's folder there out of the roots; or read the setting by one name.
func TestAFolderOfPluginsIsPartOfWhatItsSeatTrusts(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		at             string // HERE standing for the checkout
		by             string // the setting's name, "" for the one Claude Code writes itself
		files          map[string]string
		link           [2]string // a link and its target
		covered, other string
	}{
		"a folder":             {at: "./tools", files: teamFiles("tools"), covered: "tools/lint/hooks/hooks.json", other: "src/a.txt"},
		"a folder with no dot": {at: "tools", files: teamFiles("tools"), covered: "tools/README.md", other: "README.md"},
		"a folder by the setting's other name": {at: "./tools", by: "additionalMarketplaces", files: teamFiles("tools"),
			covered: "tools/lint/hooks/hooks.json", other: "src/a.txt"},
		"a folder deep down": {at: "./a/b/tools", files: teamFiles("a/b/tools"), covered: "a/b/tools/lint/h.sh", other: "a/b/x"},
		"a folder by its full path": {at: "HERE/tools", files: teamFiles("tools"),
			covered: "tools/lint/hooks/hooks.json", other: "src/a.txt"},
		"a folder through a link": {at: "./link", files: teamFiles("tools"), link: [2]string{"link", "tools"},
			covered: "tools/lint/hooks/hooks.json", other: "src/a.txt"},
		// Which the kernel would take for deep/tools.
		"a folder by a path up past a link": {at: "HERE/link/../tools", files: map[string]string{"deep/dir/x": "",
			"deep/tools/.claude-plugin/marketplace.json": teamList(`"./lint"`), "tools/.claude-plugin/marketplace.json": teamList(`"./lint"`),
			"tools/lint/hooks/hooks.json": `{}`}, link: [2]string{"link", "deep/dir"}, covered: "tools/lint/hooks/hooks.json", other: "deep/tools/x"},
		"more plugins than a trust names, in one folder": {at: ".", files: manyPlugins("plugins/"), covered: "plugins/p/hooks/hooks.json", other: "src/a.txt"},
		"the checkout itself": {at: "./", files: map[string]string{".claude-plugin/marketplace.json": teamList(`"./plugins/lint"`),
			"plugins/lint/hooks/hooks.json": `{}`}, covered: "plugins/lint/hooks/hooks.json", other: "plugins/README.md"},
		"the checkout's own list": {at: ".", files: map[string]string{".claude-plugin/marketplace.json": teamList(`"./plugins/lint"`),
			"plugins/lint/hooks/hooks.json": `{}`}, covered: ".claude-plugin/x", other: "src/a.txt"},
		"a plugin below the list's base": {at: ".", files: map[string]string{
			".claude-plugin/marketplace.json": `{"name":"team","metadata":{"pluginRoot":"./plugins"},"plugins":[{"name":"lint","source":"lint"}]}`,
			"plugins/lint/hooks/hooks.json":   `{}`}, covered: "plugins/lint/hooks/hooks.json", other: "lint/x"},
		"a plugin's folder behind a link": {at: ".", files: map[string]string{".claude-plugin/marketplace.json": teamList(`"./lint"`),
			"real/hooks/hooks.json": `{}`}, link: [2]string{"lint", "real"}, covered: "real/hooks/hooks.json", other: "src/a.txt"},
		"a plugin of another machine's beside it": {at: "tools", files: map[string]string{
			"tools/.claude-plugin/marketplace.json": teamList(`{"source":"git-subdir","url":"example/tools","path":"lint"}`)},
			covered: "tools/.claude-plugin/marketplace.json", other: "src/a.txt"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newClaudeRig(t, "api")
			settings := teamMarket(strings.ReplaceAll(tc.at, "HERE", filepath.Join(r.work, "api")))
			if tc.by != "" {
				settings = strings.Replace(settings, "extraKnownMarketplaces", tc.by, 1)
			}
			r.team(t, settings, tc.files)
			if tc.link[0] != "" {
				if err := os.Symlink(tc.link[1], filepath.Join(r.work, "api", tc.link[0])); err != nil {
					t.Fatal(err)
				}
			}
			r.trust(t, "api")
			if start, list, said := r.launch(t); start != "api" {
				t.Fatalf("the run starts in %q\n%s\n%s", start, list, said)
			}
			r.put(t, "api/"+tc.other, "changed")
			if start, list, _ := r.launch(t); start != "api" {
				t.Errorf("a change of %s keeps the run out:\n%s", tc.other, list)
			}
			r.put(t, "api/"+tc.covered, "changed")
			if start, list, _ := r.launch(t); start != "" || !strings.Contains(listed(list, "api"), "changed since the seat trusted it") {
				t.Errorf("%s changed, and the run starts in %q\n%s", tc.covered, start, list)
			}
		})
	}
}

// A MARKETPLACE OF THE CHECKOUT'S THAT NO DIGEST COVERS KEEPS THE RUN OUT, and the run is
// told which and why, so that a repository's writers can put it right.
func TestAMarketplaceNoDigestCoversKeepsTheRunOut(t *testing.T) {
	t.Parallel()
	root := func(list string) map[string]string {
		return map[string]string{".claude-plugin/marketplace.json": list, "plugins/lint/hooks/hooks.json": `{}`}
	}
	with := func(files map[string]string, file, body string) map[string]string {
		files[file] = body
		return files
	}
	for name, tc := range map[string]struct {
		at    string
		files map[string]string
		home  map[string]string
		env   map[string]string
		says  string
	}{
		"a folder that is not there":      {at: "./gone", says: "no folder of this checkout"},
		"a folder beside it":              {at: "../web", says: "no folder of this checkout"},
		"a folder of the home's":          {at: "HOME/tools", home: teamFiles("tools"), says: "no folder of this checkout"},
		"a file":                          {at: "./tools", files: map[string]string{"tools": "x"}, says: "no folder of this checkout"},
		"a folder with no list":           {at: "./tools", files: map[string]string{"tools/a": "x"}, says: "has no .claude-plugin/marketplace.json"},
		"a list that does not read":       {at: "./tools", files: with(teamFiles("tools"), "tools/.claude-plugin/marketplace.json", `[`), says: "has no .claude-plugin/marketplace.json"},
		"a plugin that is all of it":      {at: ".", files: root(teamList(`"./"`)), says: "whose folder is the checkout itself"},
		"a plugin that is all, a dot":     {at: ".", files: root(teamList(`"."`)), says: "whose folder is the checkout itself"},
		"a plugin above the folder":       {at: "./tools", files: with(teamFiles("tools"), "tools/.claude-plugin/marketplace.json", teamList(`"../lint"`)), says: "no path below"},
		"a plugin up and down":            {at: ".", files: root(teamList(`"./plugins/../plugins/lint"`)), says: "no path below"},
		"a plugin by a full path":         {at: ".", files: root(teamList(`"/srv/lint"`)), says: "no path below"},
		"a plugin with no dot":            {at: ".", files: root(teamList(`"plugins/lint"`)), says: "no path below"},
		"a plugin of a git folder":        {at: ".", files: root(teamList(`{"source":"url","url":"file:///srv/lint"}`)), says: "not known to be a repository"},
		"a package that is a folder":      {at: ".", files: root(teamList(`{"source":"npm","package":"file:../lint"}`)), says: "not known to be a repository"},
		"a plugin of an unknown kind":     {at: ".", files: root(teamList(`{"source":"directory","path":"/srv"}`)), says: "not known to be a repository"},
		"more plugins than a trust names": {at: ".", files: manyPlugins(""), says: "keep them in one folder"},
		"a list of another name": {at: "./tools", files: with(teamFiles("tools"), "tools/.claude-plugin/marketplace.json",
			strings.Replace(teamList(`"./lint"`), "team", "tea", 1)), says: `calls itself "tea" in its .claude-plugin/marketplace.json`},
		"a list of no name": {at: "./tools", files: with(teamFiles("tools"), "tools/.claude-plugin/marketplace.json",
			`{"plugins":[{"name":"lint","source":"./lint"}]}`), says: `calls itself ""`},
		"a plugin that needs another marketplace's": {at: "./tools", files: with(teamFiles("tools"), "tools/lint/.claude-plugin/plugin.json",
			`{"name":"lint","dependencies":["fmt@other"]}`), says: "depends on a plugin of another marketplace"},
		"a list's plugin that needs another marketplace's": {at: "./tools", files: with(teamFiles("tools"), "tools/.claude-plugin/marketplace.json",
			`{"name":"team","plugins":[{"name":"lint","source":"./lint","dependencies":[{"name":"fmt","marketplace":"other"}]}]}`),
			says: "depends on a plugin of another marketplace"},
		"a seed": {at: "./tools", files: teamFiles("tools"), env: map[string]string{"CLAUDE_CODE_PLUGIN_SEED_DIR": "HOME/seed"},
			says: "CLAUDE_CODE_PLUGIN_SEED_DIR"},
		"one of that name of the machine's": {at: "./tools", files: teamFiles("tools"),
			home: map[string]string{"managed/a.json": `{"extraKnownMarketplaces":{"team":{"source":{"source":"github","repo":"example/tools"}}}}`},
			says: "the machine's settings add"},
		"a list of the box's that does not read": {at: "./tools", files: teamFiles("tools"),
			home: map[string]string{".claude/plugins/known_marketplaces.json": `{`}, says: "could not be read"},
		"a plugin folder outside the home": {at: "./tools", files: teamFiles("tools"), env: map[string]string{"CLAUDE_CODE_PLUGIN_CACHE_DIR": "HOME/../elsewhere"},
			says: "outside the home"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newClaudeRig(t, "api", "web")
			at := func(s string) string { return strings.ReplaceAll(s, "HOME", r.home) }
			r.team(t, teamMarket(at(tc.at)), tc.files)
			for file, body := range tc.home {
				writeTree(t, r.home, map[string]string{file: body})
			}
			for name, value := range tc.env {
				r.env[name] = at(value)
			}
			if name != "more plugins than a trust names" { // of which there is no digest
				r.trust(t, "api")
			}
			start, list, _ := r.launch(t, "api")
			if start != "" || !strings.Contains(listed(list, "api"), tc.says) {
				t.Errorf("the run starts in %q, told %q, want %q in it", start, listed(list, "api"), tc.says)
			}
			if _, err := os.Lstat(filepath.Join(r.home, "..", "elsewhere")); err == nil {
				t.Error("a folder was made outside the home")
			}
		})
	}
}

// NEEDING A PLUGIN OF ITS OWN MARKETPLACE KEEPS NO RUN OUT.
func TestAPluginMayNeedAnotherOfItsMarketplace(t *testing.T) {
	t.Parallel()
	for _, needs := range []string{`["fmt"]`, `["fmt@team"]`, `[{"name":"fmt","version":"^1.0.0"}]`, `[{"name":"fmt","marketplace":"team"}]`} {
		if dependsBeyond(json.RawMessage(needs), "team") {
			t.Errorf("%s is taken for a plugin of another marketplace", needs)
		}
	}
}

// A START PUTS THE CHECKOUT'S MARKETPLACE INTO CLAUDE CODE'S OWN LIST, in the place of one
// of its name in another folder: left alone, that folder's hooks would run, and in a new
// home the checkout's would not. Every other entry keeps its bytes, the file its mode, and
// one that names the folder already, by whatever path, stays as it is. FOR THE RUN ALONE: its
// end, or the next start after one that was killed, has the list as it was, so that no run
// nobody judged loads the folder.
//
// Mutation, red: judge the folder by its text; put the entry in without looking; leave it
// there; or take it out for good.
func TestAStartListsTheCheckoutsFolderOfPlugins(t *testing.T) {
	t.Parallel()
	const other = `"other": {"source":{"source":"github","repo":"example/x"},"n":1.50}`
	for name, tc := range map[string]struct {
		before string // HERE standing for the folder, LINK for a link to it, "" for no list
		stays  bool
	}{
		"a new home":           {},
		"no such name":         {before: `{` + other + `}`},
		"another folder":       {before: `{"team":{"source":{"source":"directory","path":"HOME"},"installLocation":"HOME","lastUpdated":"x"},` + other + `}`},
		"a folder gone":        {before: `{` + other + `,"team":{"source":{"source":"directory","path":"/gone"},"installLocation":"/gone"}}`},
		"a repository":         {before: `{"team":{"source":{"source":"github","repo":"example/t"},"installLocation":"HOME"},` + other + `}`},
		"loaded from another":  {before: `{"team":{"source":{"source":"directory","path":"HERE"},"installLocation":"HOME"},` + other + `}`},
		"half of another":      {before: `{"team":{"source":{"source":"directory","path":"HOME"},"installLocation":"HERE"},` + other + `}`},
		"the folder":           {before: `{ "team": {"source":{"source":"directory","path":"HERE"},"installLocation":"HERE"}, ` + other + `}`, stays: true},
		"the folder by a link": {before: `{"team":{"source":{"source":"directory","path":"LINK"},"installLocation":"HERE","new":1},` + other + `}`, stays: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newClaudeRig(t, "api")
			r.team(t, teamMarket("./tools"), teamFiles("tools"))
			r.trust(t, "api")
			folder, link := filepath.Join(r.workdir(t), "api", "tools"), filepath.Join(r.home, "link")
			if err := os.Symlink(folder, link); err != nil {
				t.Fatal(err)
			}
			before := strings.NewReplacer("HERE", folder, "LINK", link, "HOME", r.home).Replace(tc.before)
			if before != "" {
				writeTree(t, r.home, map[string]string{".claude/plugins/known_marketplaces.json": before})
				if err := os.Chmod(r.knownList(), 0o640); err != nil {
					t.Fatal(err)
				}
			}
			if start, list, said := r.launch(t); start != "api" {
				t.Fatalf("the run starts in %q\n%s\n%s", start, list, said)
			}
			after := read(t, r.knownList())
			if tc.stays {
				if after != before {
					t.Errorf("a list that names the folder is written:\n%s\nwas\n%s", after, before)
				}
				return
			}
			var known map[string]struct {
				Source          struct{ Source, Path string }
				InstallLocation string
				LastUpdated     time.Time
			}
			if err := json.Unmarshal([]byte(after), &known); err != nil {
				t.Fatalf("%v in %s", err, after)
			}
			got := known["team"]
			if got.Source.Source != "directory" || !same(t, got.Source.Path, folder) || !same(t, got.InstallLocation, folder) || got.LastUpdated.IsZero() {
				t.Errorf("the list has %+v for the checkout's folder %s", got, folder)
			}
			if before == "" {
				return
			}
			if _, kept, _ := strings.Cut(other, ": "); !strings.Contains(after, `"other":`+kept) {
				t.Errorf("another entry's bytes changed:\n%s", after)
			}
			info, err := os.Stat(r.knownList())
			if err != nil || info.Mode().Perm() != 0o640 {
				t.Errorf("the list's mode is %v, %v", info.Mode(), err)
			}
			for what, end := range map[string]func(){
				"the run's end": func() {
					if code := runClaudeDistrust(t.Context(), flags{config: r.record()}, nil, nil, io.Discard, r.getenv); code != exitDone {
						t.Fatalf("claude-distrust exited %d", code)
					}
				},
				"a start in the workspace, the run before it killed": func() {
					trusted := r.trusted
					if start, list, _ := r.launch(t); start != "api" {
						t.Fatalf("the run starts in %q\n%s", start, list)
					}
					r.trusted = nil
					r.launch(t)
					r.trusted = trusted
				},
			} {
				end()
				if got := entriesOf(t, read(t, r.knownList())); !reflect.DeepEqual(got, entriesOf(t, before)) {
					t.Errorf("%s leaves the list as %s\nwant %s", what, got, before)
				}
			}
		})
	}
}

// entriesOf is a list of marketplaces by name, each entry as its bytes stand.
func entriesOf(t *testing.T, list string) map[string]string {
	t.Helper()
	var held map[string]json.RawMessage
	if err := json.Unmarshal([]byte(list), &held); err != nil {
		t.Fatalf("%v in %s", err, list)
	}
	entries := map[string]string{}
	for name, entry := range held {
		entries[name] = string(entry)
	}
	return entries
}

// AN ENTRY SOMEBODY WROTE DURING THE RUN IS THEIRS: its end takes out its own alone.
func TestAnEntryWrittenDuringTheRunStays(t *testing.T) {
	t.Parallel()
	r := newClaudeRig(t, "api")
	r.team(t, teamMarket("./tools"), teamFiles("tools"))
	r.trust(t, "api")
	if start, list, _ := r.launch(t); start != "api" {
		t.Fatalf("the run starts in %q\n%s", start, list)
	}
	const theirs = `{"team":{"source":{"source":"github","repo":"example/t"},"installLocation":"/x"}}`
	writeTree(t, r.home, map[string]string{".claude/plugins/known_marketplaces.json": theirs})
	if code := runClaudeDistrust(t.Context(), flags{config: r.record()}, nil, nil, io.Discard, r.getenv); code != exitDone {
		t.Fatalf("claude-distrust exited %d", code)
	}
	if got := read(t, r.knownList()); got != theirs {
		t.Errorf("the list is %s, want %s", got, theirs)
	}
}

// WHAT CANNOT BE TAKEN OUT KEEPS NOTHING ELSE IN: a list that became read-only keeps no
// folder trusted, and no later start from its folder's trust, in a checkout without plugins
// of its own. What is still in stays on record, beside what such a start puts in, and goes
// once it can; until then a checkout with plugins of its own is started above.
//
// Mutations, each red: end the undo at the first that fails; drop the record; write a later
// start's over it; or trust no folder while one is there.
func TestAListThatCannotBeWrittenKeepsNothingElseIn(t *testing.T) {
	t.Parallel()
	r := newClaudeRig(t, "api", "web")
	r.team(t, teamMarket("./tools"), teamFiles("tools"))
	r.trust(t, "api")
	r.trust(t, "web")
	const before = `{"team":{"source":{"source":"directory","path":"/gone"},"installLocation":"/gone"}}`
	writeTree(t, r.home, map[string]string{".claude/plugins/known_marketplaces.json": before})
	trusted := func() bool { return strings.Contains(read(t, filepath.Join(r.home, ".claude.json")), claudeTrustKey) }
	undo := func() int {
		return runClaudeDistrust(t.Context(), flags{config: r.record()}, nil, nil, io.Discard, r.getenv)
	}

	if start, list, said := r.launch(t, "api"); start != "api" || !trusted() {
		t.Fatalf("the run starts in %q\n%s\n%s", start, list, said)
	}
	writable := func(mode fs.FileMode) {
		if err := os.Chmod(r.knownList(), mode); err != nil {
			t.Fatal(err)
		}
	}
	writable(0o400)
	if code := undo(); code == exitDone || trusted() {
		t.Errorf("the end exits %d with the list read-only, and the folder is trusted: %t", code, trusted())
	}
	if start, list, _ := r.launch(t, "api"); start != "" || !strings.Contains(listed(list, "api"), "an earlier run") {
		t.Errorf("a start with a list still read-only is in %q, told %q", start, listed(list, "api"))
	}
	if start, list, said := r.launch(t, "web"); start != "web" || !trusted() {
		t.Errorf("the checkout without plugins starts in %q, its folder trusted: %t\n%s\n%s", start, trusted(), list, said)
	}

	writable(0o600)
	if code := undo(); code != exitDone || trusted() {
		t.Errorf("the end exits %d with the list writable again, and a folder is trusted: %t", code, trusted())
	}
	if got := read(t, r.knownList()); !reflect.DeepEqual(entriesOf(t, got), entriesOf(t, before)) {
		t.Errorf("the list is left as %s, want %s", got, before)
	}
	if _, err := os.Stat(r.record()); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the record is still there: %v", err)
	}
}

// A RUN KILLED BETWEEN ITS RECORD AND ITS LIST PUT NOTHING IN, and its undo takes nothing
// out; one record undoes every marketplace it names, each with the entry before it.
func TestARecordIsUndoneByWhatTheListHolds(t *testing.T) {
	t.Parallel()
	entry := func(at string) string {
		return `{"source":{"source":"directory","path":"` + at + `"},"installLocation":"` + at + `"}`
	}
	for name, tc := range map[string]struct{ list, want string }{
		"both put in":    {`{"a":` + entry("/ours/a") + `,"b":` + entry("/ours/b") + `,"c":1}`, `{"a":` + entry("/was") + `,"c":1}`},
		"neither yet":    {`{"a":` + entry("/was") + `,"c":1}`, `{"a":` + entry("/was") + `,"c":1}`},
		"one of the two": {`{"a":` + entry("/ours/a") + `}`, `{"a":` + entry("/was") + `}`},
	} {
		dir := t.TempDir()
		list, record := filepath.Join(dir, "known.json"), filepath.Join(dir, "added.json")
		added := claudeAdded{Markets: []addedMarket{{List: list, Name: "a", Folder: "/ours/a", Was: json.RawMessage(entry("/was"))},
			{List: list, Name: "b", Folder: "/ours/b"}}}
		if err := errors.Join(os.WriteFile(list, []byte(tc.list), 0o600), added.write(record)); err != nil {
			t.Fatal(err)
		}
		left, err := distrustStart(record, io.Discard)
		if err != nil || len(left.Markets) != 0 {
			t.Errorf("%s: %v, with %+v still in", name, err, left)
		}
		if got := read(t, list); !reflect.DeepEqual(entriesOf(t, got), entriesOf(t, tc.want)) {
			t.Errorf("%s: the list is %s, want %s", name, got, tc.want)
		}
	}
}

// same reports whether a and b are one directory.
func same(t *testing.T, a, b string) bool {
	t.Helper()
	x, err := os.Stat(a)
	if err != nil {
		return false
	}
	y, err := os.Stat(b)
	if err != nil {
		t.Fatal(err)
	}
	return os.SameFile(x, y)
}

// A LIST THAT CANNOT BE HELD TO THE CHECKOUT'S FOLDER KEEPS THE RUN OUT, and one of a
// checkout that is not trusted is not touched.
func TestAListAStartCannotWriteKeepsTheRunOut(t *testing.T) {
	t.Parallel()
	const old = `{"team":{"source":{"source":"directory","path":"/gone"},"installLocation":"/gone"}}`
	for name, tc := range map[string]struct {
		make func(t *testing.T, r *claudeRig)
		says string
	}{
		"a link out of the home": {func(t *testing.T, r *claudeRig) {
			outside := filepath.Join(t.TempDir(), "known.json")
			if err := os.WriteFile(outside, []byte(old), 0o600); err != nil {
				t.Fatal(err)
			}
			writeTree(t, r.home, map[string]string{".claude/plugins/x": ""})
			if err := os.Symlink(outside, r.knownList()); err != nil {
				t.Fatal(err)
			}
		}, "outside the home"},
		"a read-only one": {func(t *testing.T, r *claudeRig) {
			writeTree(t, r.home, map[string]string{".claude/plugins/known_marketplaces.json": old})
			if err := os.Chmod(r.knownList(), 0o400); err != nil {
				t.Fatal(err)
			}
		}, "read-only"},
		"an untrusted checkout": {func(t *testing.T, r *claudeRig) {
			writeTree(t, r.home, map[string]string{".claude/plugins/known_marketplaces.json": old})
			r.trusted = nil
		}, "is not trusted"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newClaudeRig(t, "api")
			r.team(t, teamMarket("./tools"), teamFiles("tools"))
			r.trust(t, "api")
			tc.make(t, r)
			start, list, _ := r.launch(t)
			if start != "" || !strings.Contains(listed(list, "api"), tc.says) {
				t.Errorf("the run starts in %q, told %q, want %q in it", start, listed(list, "api"), tc.says)
			}
			if got := read(t, r.knownList()); got != old {
				t.Errorf("the list was written: %s", got)
			}
		})
	}
}

// A PLUGIN LOADED FROM A FOLDER THE TRUSTED CONFIG DOES NOT COVER ENDS THE RUN BY NAME,
// however it came there; one the checkout switches on that did not load is said, and
// ends nothing; and the home's own plugins, the run's and Claude Code's are nobody's to end.
//
// Mutation, red: judge by a plugin's name; or let one in the checkout go unlooked at.
func TestAPluginFromAFolderNobodyTrustedEndsTheRun(t *testing.T) {
	t.Parallel()
	const lint = `{"name":"lint","path":"HERE/tools/lint","source":"lint@team"}`
	for name, tc := range map[string]struct {
		event       string // the init event, or its plugins where it begins with a [
		ends, warns string
		above       bool
	}{
		"its own":                              {event: `[` + lint + `]`},
		"its own by a link":                    {event: `[{"name":"lint","path":"HERE/link/lint","source":"lint@team"}]`},
		"another folder's":                     {event: `[{"name":"lint","path":"HOME/old/lint","source":"lint@team"}]`, ends: `"lint@team" from "HOME/old/lint"`},
		"another of the checkout's":            {event: `[` + lint + `,{"name":"x","path":"HERE/src","source":"x@y"}]`, ends: `"x@y" from "HERE/src"`},
		"the checkout itself":                  {event: `[` + lint + `,{"name":"x","path":"HERE","source":"x@y"}]`, ends: `"x@y" from "HERE",`},
		"a skill's folder":                     {event: `[` + lint + `,{"name":"s","path":"HERE/.claude/skills/api-held","source":"s@skills-dir"}]`},
		"a skill's folder at home":             {event: `[` + lint + `,{"name":"s","path":"HOME/.claude/skills/s","source":"s@skills-dir"}]`},
		"the run's own":                        {event: `[` + lint + `,{"name":"crewlet","path":"HOME/.crewlet/p","source":"crewlet@inline"}]`},
		"Claude Code's":                        {event: `[` + lint + `,{"name":"b","path":"builtin","source":"b@builtin"}]`},
		"the home's":                           {event: `[` + lint + `,{"name":"h","path":"/srv/h","source":"h@home"}]`},
		"one of its list's on another machine": {event: `[` + lint + `,{"name":"away","path":"HOME/.claude/plugins/cache/team/away/1","source":"away@team"}]`},
		"that one in another folder":           {event: `[` + lint + `,{"name":"away","path":"HOME/old/lint","source":"away@team"}]`, ends: `"away@team" from "HOME/old/lint"`},
		"its own from where that one lies": {event: `[{"name":"lint","path":"HOME/.claude/plugins/cache/team/away/1","source":"lint@team"}]`,
			ends: `"lint@team" from`},
		"one of a repository's":       {event: `[` + lint + `,{"name":"far","path":"HOME/.claude/plugins/cache/far/far/1","source":"far@far"}]`},
		"one that was a repository's": {event: `[` + lint + `,{"name":"far","path":"/srv/far","source":"far@far"}]`, ends: `"far@far" from "/srv/far"`},
		"none of its own":             {event: `[]`, warns: `the plugin "lint@team", which the repository's .claude/settings.json switches on`},
		"no plugins stated":           {event: `{"type":"system","subtype":"init"}`, warns: "could not tell which plugins"},
		"no paths stated":             {event: `[{"name":"lint","source":"lint@team"}]`},
		"another event":               {event: `{"type":"system","subtype":"status","plugins":[{"name":"lint","path":"/x","source":"lint@team"}]}`, warns: "could not tell which plugins"},
		"no JSON":                     {event: `{"type"`, warns: "could not tell which plugins"},
		"a start in the workspace":    {event: `[{"name":"lint","path":"/x","source":"lint@team"}]`, above: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newClaudeRig(t, "api")
			settings := `{"extraKnownMarketplaces":{"team":{"source":{"source":"directory","path":"./tools"}},"far":{"source":{"source":"github","repo":"example/far"}}},` +
				`"enabledPlugins":{"lint@team":true,"far@far":true,"off@team":false}}`
			files := teamFiles("tools")
			files["tools/.claude-plugin/marketplace.json"] = `{"name":"team","plugins":[{"name":"lint","source":"./lint"},` +
				`{"name":"away","source":{"source":"github","repo":"example/away"}}]}`
			r.team(t, settings, files)
			writeTree(t, r.home, map[string]string{"old/lint/a": "", ".claude/plugins/cache/far/far/1/a": "", ".claude/plugins/cache/team/away/1/a": ""})
			if err := os.Symlink("tools", filepath.Join(r.work, "api", "link")); err != nil {
				t.Fatal(err)
			}
			if !tc.above {
				r.trust(t, "api")
			}
			if start, list, said := r.launch(t); (start == "") != tc.above {
				t.Fatalf("the run starts in %q\n%s\n%s", start, list, said)
			}
			at := strings.NewReplacer("HERE", filepath.Join(r.work, "api"), "HOME", r.home).Replace
			event := at(tc.event)
			if strings.HasPrefix(event, "[") {
				event = `{"type":"system","subtype":"init","cwd":"/x","plugins":` + event + `}`
			}
			// By what the start judged, whatever the checkout's settings say by now.
			r.put(t, "api/.claude/settings.json", `{}`)
			stream := filepath.Join(t.TempDir(), "stream")
			if err := os.WriteFile(stream, []byte(event+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			var out, errs bytes.Buffer
			if code := runClaudePlugins(t.Context(), flags{config: r.config, stream: stream}, nil, &out, &errs, r.getenv); code != exitDone {
				t.Fatalf("claude-plugins exited %d: %s", code, errs.String())
			}
			ends := strings.TrimPrefix(out.String(), claudePluginsKept+"\n")
			if out.Len() == 0 {
				t.Error("it says neither that the run goes on nor why not")
			}
			for what, held := range map[string][2]string{"ends the run": {at(tc.ends), ends}, "says": {at(tc.warns), errs.String()}} {
				if want, got := held[0], held[1]; want == "" && got != "" || !strings.Contains(got, want) {
					t.Errorf("it %s with %q, want %q", what, got, want)
				}
			}
		})
	}
}

// A LOOK THAT FAILED IS NO YES: the script ends a run whose plugins nobody saw.
func TestALookThatCannotReadWhatTheStartJudgedFails(t *testing.T) {
	t.Parallel()
	r := newClaudeRig(t, "api")
	r.trust(t, "api")
	if start, list, _ := r.launch(t); start != "api" {
		t.Fatalf("the run starts in %q\n%s", start, list)
	}
	if err := os.Remove(filepath.Join(r.state, startPluginsFile)); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if code := runClaudePlugins(t.Context(), flags{config: r.config}, nil, &out, io.Discard, r.getenv); code == exitDone || out.Len() > 0 {
		t.Errorf("claude-plugins exited %d, saying %q", code, out.String())
	}
}

// WHAT A SEAT IS PRINTED TO TRUST NAMES THE FOLDER OF PLUGINS, with its files counted, and
// digests as a launch does.
func TestWhatASeatTrustsNamesItsFolderOfPlugins(t *testing.T) {
	t.Parallel()
	r := newClaudeRig(t, "api")
	r.team(t, teamMarket("./tools"), teamFiles("tools"))
	r.trust(t, "api")
	got, err := repoConfigOf(filepath.Join(r.work, "api"), "claude-code", "")
	if err != nil {
		t.Fatal(err)
	}
	if got.Digest != r.trusted[0].Digest {
		t.Errorf("it is printed at %s, and a launch asks for %s", got.Digest, r.trusted[0].Digest)
	}
	at := slices.IndexFunc(got.Roots, func(root repoConfigRoot) bool { return root.Path == "tools" })
	if at < 0 || got.Roots[at].Files != 3 {
		t.Errorf("the roots printed are %+v, want tools with 3 files", got.Roots)
	}
}
