package executor

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// codexStartStandIn answers `config/read` as Codex does in the directory it is started in (measured, 0.180.0): the
// settings of a `.codex` there, the record's `there`, are a layer of their own, loaded and settled on where a flag
// says that very directory is trusted, or the record holds no `why` for loading none of it. Told to trust it, it
// refuses the settings in the words of `refuses`, and ends without a word where the record holds `dies`. Each of its
// starts is a line of `starts`. A rules file it is asked about it can't read where that begins with `broken`. The
// record's `above` is a directory over it that nobody decided about, and `below` what ranks under the home's settings
// where Codex is asked in that home itself.
const codexStartStandIn = `#!/bin/sh
rec=%s
if [ "$1" = execpolicy ]; then read -r word _ < "$4"; [ "$word" != broken ]; exit; fi
[ "$1" = app-server ] || exit 0
printf '%%s\n' "$*" >> "$rec/starts"
here=$(pwd -P | sed 's/[\\"]/\\&/g'); why=$(cat "$rec/why" 2> /dev/null); told=; config='{}'; layer=
for a; do [ "$a" != 'projects={"'"$here"'"={trust_level="trusted"}}' ] || { told=1; why=; }; done
i=0; while [ "$i" -lt 3 ] && IFS= read -r l; do i=$((i+1)); done
if [ -d .codex ]; then
  [ -z "$told" ] || [ ! -e "$rec/dies" ] || exit 3
  [ -z "$told" ] || [ ! -e "$rec/refuses" ] || { printf '%%s\n' '{"id":2,"error":{"code":-32600,"message":"'"$(cat "$rec/refuses")"'"}}'; exit 0; }
  [ -n "$why" ] || config=$(cat "$rec/there")
  layer='{"name":{"type":"project","dotCodexFolder":"'"$here"'/.codex"},"config":'"$(cat "$rec/there")${why:+,\"disabledReason\":\"$why\"}"'},'
  [ ! -e "$rec/above" ] || layer="$layer$(cat "$rec/above"),"
fi
below=; [ "$CODEX_HOME" != "$HOME/.codex" ] || below=$(cat "$rec/below" 2> /dev/null)
printf '%%s\n' '{"id":2,"result":{"config":'"$config"',"layers":[{"name":{"type":"sessionFlags"},"config":{}},'"$layer"'{"name":{"type":"user","file":"/h/config.toml"},"config":{}}'"$below"']}}'
`

// codexUndecidedWords are Codex's for a directory nobody decided about, as JSON holds them, and codexUntrustedWords
// those for one that is not to be trusted (read, config/src/loader/mod.rs at rust-v0.180.0).
const (
	codexUndecidedWords = `To load project-local config, hooks, and exec policies, add /w as a trusted project in /h/config.toml.`
	codexUntrustedWords = `/w is marked as untrusted in the effective configuration. To load project-local config, update its trust setting.`
)

// CODEX TRUSTS THE DIRECTORY A RUN STARTS IN WHERE NOBODY SAID WHETHER IT IS TO, for that run alone, and so has what
// the seat keeps in the `.codex` there. NOT A REPOSITORY'S, or one behind a link, which are no more the launch's to
// vouch for than they were. NOR WHERE WHAT THE BOX'S SETUP LEFT THERE would cost the run something: settings or
// command rules that Codex can't read, a server the launch gives, the run's own instructions. Its run starts without
// them, as it did before, and is told why. All else is read off the configuration the run will have.
//
// Mutations, each red: trust none; trust a repository's, or one behind a link; trust one somebody decided about, or
// whose words are not known; pass over any one of the costs, or refuse the run for it; say nothing, or a value;
// read the configuration it had without that trust, or without an organization's; name the directory by a link's
// path, or as it is written.
func TestCodexTrustsWhereARunStartsUnlessItCostsTheRun(t *testing.T) {
	t.Parallel()
	const fine = `{"project_doc_max_bytes":4096}`
	for name, tc := range map[string]struct {
		there string            // the settings of the directory's `.codex`, "" where it has none
		files map[string]string // more in the directory
		repo  string            // a checkout a launch found, by its path below the workspace, "-" for none
		link  bool              // the `.codex` is one
		why   string            // why Codex loads none of it, as JSON, the undecided words where not said
		above bool              // it stands below one nobody decided about, and somebody did about it
		org   bool              // a sign-in in the home, whose organization sets a limit
		does  string            // what it does once told to trust it: the name of a file of the record's
		asks  int               // how often it is asked, twice where not said
		said  []string          // what the run is told, nothing for one that is trusted
		as    int               // the limit the launch then reads, fine's where not said
	}{
		"settings that cost it nothing": {there: fine},
		"a folder of agents alone":      {there: `{}`, files: map[string]string{".codex/agents/a.toml": ""}, as: codexProjectDocMaxBytes},
		"a server of its own, and one taken out": {there: `{"project_doc_max_bytes":4096,"mcp_servers":{"docs":{"command":"x"},` +
			`"tracker":null},"developer_instructions":null}`},
		"a checkout below it":         {there: fine, repo: "repo"},
		"an organization's settings":  {there: `{}`, org: true, asks: 3, as: 2048},
		"rules Codex reads, and none": {there: fine, files: map[string]string{".codex/rules/a.rules": "fine\n", ".codex/rules/b.md": "broken\n", ".codex/rules/c.rules/d": "broken\n"}},

		"no folder":                         {asks: 1, as: codexProjectDocMaxBytes},
		"a repository's":                    {there: fine, repo: ".", asks: 1, as: codexProjectDocMaxBytes},
		"a folder that is a repository":     {there: fine, repo: ".codex", asks: 1, as: codexProjectDocMaxBytes},
		"a folder behind a link":            {there: fine, link: true, asks: 1, as: codexProjectDocMaxBytes},
		"one its home would have untrusted": {there: fine, why: codexUntrustedWords, asks: 1, as: codexProjectDocMaxBytes},
		"that below one nobody decided on":  {there: fine, why: codexUntrustedWords, above: true, as: codexProjectDocMaxBytes},
		"one in words of a later release":   {there: fine, why: "Not today.", asks: 1, as: codexProjectDocMaxBytes},
		"one its home trusts":               {there: fine, why: "-", asks: 1},

		"settings Codex can't read": {there: fine, does: "refuses", as: codexProjectDocMaxBytes,
			said: []string{"it can't read them: unknown variant … in `model`"}},
		"no answer": {there: fine, does: "dies", as: codexProjectDocMaxBytes,
			said: []string{"it did not say whether it can read them: it ended with exit status 3"}},
		"a server of the company's": {there: `{"mcp_servers":{"docs":{"command":"x"},"tracker":{"enabled":true}}}`, as: codexProjectDocMaxBytes,
			said: []string{"its config.toml changes the server tracker, which the launch gives the run"}},
		"one of Crewlet's own": {there: `{"mcp_servers":{"engines":{}}}`, as: codexProjectDocMaxBytes,
			said: []string{"its config.toml changes the server engines"}},
		"instructions of its own": {there: `{"developer_instructions":"Mine."}`, as: codexProjectDocMaxBytes,
			said: []string{"its developer_instructions stands in the place of the run's own instructions"}},
		"rules Codex can't read": {there: fine, as: codexProjectDocMaxBytes,
			files: map[string]string{".codex/rules/a b.rules": "broken\n", ".codex/rules/.c.rules": "broken\n", ".codex/rules/d.rules": "fine\n"},
			said:  []string{`it can't read the command rules ".codex/rules/a b.rules" and ".codex/rules/.c.rules"`}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			box, record := shortPathBox(t), t.TempDir()
			paths := PathsFor(box)
			writeHostProgram(t, paths.BinDir()+"/codex", fmt.Appendf(nil, codexStartStandIn, shellword.Quote(record)), 0o755)
			// The workspace behind a link, under a name that JSON and TOML both write otherwise.
			const odd = `an "odd" \name`
			work, dir := filepath.Join(paths.Home, sandbox.WorkspaceSubdir), filepath.Join(paths.Home, odd)
			if err := os.Rename(work, dir); err != nil {
				t.Fatal(err)
			}
			link(t, odd, work)
			if tc.why == "" {
				tc.why = codexUndecidedWords
			}
			if tc.why != "-" {
				put(t, record, "why", tc.why)
			}
			if tc.above {
				put(t, record, "above", `{"name":{"type":"project","dotCodexFolder":"/w/.codex"},"config":{},"disabledReason":"`+codexUndecidedWords+`"}`)
			}
			if put(t, record, "there", tc.there); tc.does != "" {
				put(t, record, tc.does, "unknown variant `a-value` in `model`")
			}
			if tc.there != "" && tc.link {
				put(t, paths.Home, "dotfiles/codex/x.md", "")
				link(t, filepath.Join(paths.Home, "dotfiles/codex"), filepath.Join(dir, codexFolder))
			} else if tc.there != "" {
				put(t, dir, ".codex/config.toml", "")
			}
			for rel, text := range tc.files {
				put(t, dir, rel, text)
			}
			if tc.repo != "" {
				found, err := json.Marshal([]string{path.Join(work, tc.repo)})
				if err != nil {
					t.Fatal(err)
				}
				putAt(t, paths.memoryCheckouts(), string(found))
			}
			req := codexRequest // a key signs it in, so no sign-in is asked under
			if tc.org {
				req.Env = nil
				put(t, record, "below", `,{"name":{"type":"`+codexOrganizationLayer+`"},"config":{"project_doc_max_bytes":2048}}`)
			}
			guarded, err := codexGuard(t.Context(), box, req, paths, "")
			if err != nil {
				t.Fatalf("the run is refused: %v", err)
			}
			asks, limit, trusts := 2, 4096, tc.said == nil && tc.asks != 1 && !tc.above
			if tc.asks != 0 {
				asks = tc.asks
			}
			if tc.as != 0 {
				limit = tc.as
			}
			if starts := strings.Count(readBoxFile(record, "starts"), "\n"); starts != asks {
				t.Errorf("Codex was asked %d times, want %d:\n%s", starts, asks, readBoxFile(record, "starts"))
			}
			there, want := strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(resolved(t, dir)), ""
			if trusts {
				want = `projects={"` + there + `"={trust_level="trusted"}}`
			}
			if guarded.trusts != want {
				t.Errorf("the run's Codex is told %q of the directory, want %q", guarded.trusts, want)
			}
			if guarded.docLimit != limit {
				t.Errorf("the limit on instructions reads %d, want %d", guarded.docLimit, limit)
			}
			if (guarded.said == "") != (tc.said == nil) || strings.Contains(guarded.said, "a-value") {
				t.Errorf("the run is told %q, want something: %t, and no value", guarded.said, tc.said != nil)
			}
			for _, says := range tc.said {
				if says = "command rules of " + resolved(t, dir) + "/.codex in this run: " + says; !strings.Contains(guarded.said, says) {
					t.Errorf("the run is told\n%q\nwant it to say\n%q", guarded.said, says)
				}
			}
		})
	}
}

// resolved is the directory at, links followed.
func resolved(t *testing.T, at string) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(at)
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// WHAT A CODEX RUN SETS WHERE IT STARTS IS SET IN THE SEAT'S LATER RUNS, a setting at a time over what the box's
// setup sets there, as in the home, whose own stand apart. AND HELD TO MORE: Codex puts these settings over the
// home's, where a launch writes what it gives its run, key by key. So beside all that is refused in the home, the run's
// instructions and any key of a server the launch gives, the company's too, is; by a later launch as well.
//
// Mutations, each red: keep the file whole, or not at all; hold it to what the home's is held to alone; judge a server
// by Crewlet's own; lay one that a later launch gives.
func TestWhatACodexRunSetsWhereItStartsIsSetInTheSeatsLaterRuns(t *testing.T) {
	t.Parallel()
	const homes, setups = "model = \"homes\"\n", "spare = true\n"
	r, box, home := codexSettingsBox(t, homes)
	put(t, home, codexWorkConfigStored, setups)
	by := func(stored string, req sandbox.RunRequest) string {
		t.Helper()
		if req.Memory = (&sandbox.HarnessMemory{}); stored != "" {
			req.Memory = memoryOfFiles(sandbox.HarnessMemoryFile{Path: codexWorkConfigStored, Content: stored})
		}
		return launchBy(t, r, box, req)
	}
	last := by("", newBox)
	put(t, home, codexWorkConfigStored, "developer_instructions = \"Mine.\"\nmodel = \"runs\"\nspare = true\nweb_search = \"nonsense\"\n\n"+
		"[features]\ngoals = true\nhooks = false\n\n[[hooks.Stop]]\nhooks = [{ type = \"command\", command = \""+home+"/s.sh\" }]\n\n"+
		"[mcp_servers.docs]\nurl = \"https://example.com/mcp\"\n\n[mcp_servers.tracker]\nenabled = false\n\n[plugins.\"p@m\"]\nenabled = true\n")
	got, left := taken(t, r, box)
	const seats = "model = \"runs\"\n\n[features]\ngoals = true\n\n[[hooks.Stop]]\n\n[[hooks.Stop.hooks]]\ncommand = \"${BOX_HOME}/s.sh\"\n" +
		"type = \"command\"\n\n[mcp_servers.docs]\nurl = \"https://example.com/mcp\"\n\n[mcp_servers.tracker]\nenabled = false\n\n" +
		"[plugins.\"p@m\"]\nenabled = true\n"
	stored := keptOf(t, executorkeep.CodexConfig, codexWorkConfigStored, "", got)
	if stored != seats || len(got) != 1 {
		t.Errorf("of the run's settings the set keeps\n%s\nand %v, want these alone\n%s", stored, keysOf(got), seats)
	}
	there := func(entries ...string) []string {
		for i := range entries {
			entries[i] = codexWorkConfigStored + " " + entries[i]
		}
		return entries
	}
	if said, want := leftEntries(left), there("developer_instructions overrules_launch", "features.hooks overrules_launch",
		"web_search invalid"); !slices.Equal(said, want) {
		t.Errorf("left out are %q, want %q", said, want)
	}

	// The next launch gives its run a server by that name.
	req := codexRequest
	req.MemorySetup = sandbox.MemorySetup{From: last}
	by(stored, req)
	now := readBoxFile(home, codexWorkConfigStored)
	if !strings.HasPrefix(now, "model = \"runs\"\nspare = true\n") || strings.Contains(now, "tracker") ||
		!strings.Contains(now, "command = \""+home+"/s.sh\"\n") || !strings.Contains(now, "[mcp_servers.docs]\n") {
		t.Errorf("the seat's next run in the box has where it starts\n%s\nwant its own over the setup's, less what changes the launch's server", now)
	}
	if got := readBoxFile(home, codexConfigStored); got != homes {
		t.Errorf("the home's own settings are now\n%s", got)
	}
	got, left = taken(t, r, box)
	if said, want := leftEntries(left), there("mcp_servers.tracker overrules_launch"); len(got) != 0 || !slices.Equal(said, want) {
		t.Errorf("a run that left its settings alone hands back %v and leaves out %q, want %q", keysOf(got), said, want)
	}
}

// CODEX IS ASKED OF THE SETTINGS OF WHERE A RUN STARTS AS THE RUN LOADS THEM: over the home's as they lie, in a
// directory it trusts, with what either names beside it, by a path below the home too where the home's folder is
// a link. Of the box's own nothing is changed by it, and nothing of it is left. A launch asks again, once the home's
// settings are laid.
//
// Mutations, each red: ask of them as the home's; ask without the home's; link what the settings name from none, for
// one of the two files, or from beside the home's real folder alone; put the real workspace there; leave the
// question's directory; ask at a take alone.
func TestCodexIsAskedOfTheStartDirectorysSettingsAsTheRunLoadsThem(t *testing.T) {
	t.Parallel()
	const homes = "notify = [\"../workspace/the home's.md\"]\n"
	for name, folder := range map[string]string{"the home's folder": codexFolder, "the home's folder behind a link": "dots/of-codex"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, box, home := codexSettingsBox(t, homes)
			for _, rel := range []string{"workspace/.codex/mine.md", "workspace/notes/n.md", "workspace/the home's.md", "around/a.md",
				".codex/house.md", "workspace/.codex/unnamed.md", "workspace/unasked/u.md", "unasked/u.md"} {
				put(t, home, rel, "x")
			}
			if at := filepath.Join(home, codexFolder); folder != codexFolder {
				real := filepath.Join(home, folder)
				if err := errors.Join(os.MkdirAll(filepath.Dir(real), 0o755), os.Rename(at, real)); err != nil {
					t.Fatal(err)
				}
				link(t, folder, at)
			}
			settings, err := executorkeep.CodexConfig.Split("model = \"seats\"\nmodel_instructions_file = \"mine.md\"\n" +
				"notify = [\"../notes/n.md\", \"../../around/a.md\", \"../../.codex/house.md\"]\nweb_search = \"nonsense\"\n")
			if err != nil {
				t.Fatal(err)
			}
			paths := PathsFor(box)
			trees := func() [2]map[string]string {
				return [2]map[string]string{treeOf(t, filepath.Join(home, folder)), treeOf(t, filepath.Join(home, sandbox.WorkspaceSubdir))}
			}
			before := trees()
			faults, err := codexWorkConfig.Faults(t.Context(), box, layeredAsk{layeredIn: layeredIn{paths: paths},
				switches: "export ASKED_UNDER=switches;", seats: settings})
			if err != nil || !slices.Equal(faults, []string{"web_search"}) {
				t.Fatalf("at fault are %q (%v), want the one Codex can't read", faults, err)
			}
			if over := readBoxFile(home, "there-over"); over != homes {
				t.Errorf("Codex was asked over the home's settings\n%s\nwant\n%s", over, homes)
			}
			in := strings.Fields(readBoxFile(home, "there-asked-in"))
			if len(in) == 0 || !slices.Equal(slices.Sorted(slices.Values(in[1:])), []string{"config.toml", "mine.md"}) {
				t.Fatalf("Codex was asked in %q, want a `.codex` with the settings and the file they name there", in)
			}
			around := strings.Split(readBoxFile(home, "there-around"), "\n")
			for name, want := range map[string]bool{"notes": true, "the home's.md": true, "around": true, "house.md": true, "unasked": false} {
				if slices.Contains(around, name) != want {
					t.Errorf("around it is %q, want %s among it: %t", around, name, want)
				}
			}
			if env := "\n" + readBoxFile(home, "there-asked-env"); !strings.Contains(env, "\nHTTPS_PROXY=http://127.0.0.1:9\n") ||
				!strings.Contains(env, "\nASKED_UNDER=switches\n") || strings.Contains(env, "\nCODEX_HOME="+paths.CodexHome()+"\n") {
				t.Errorf("Codex was asked under\n%s\nwant the launch's switches, no way out and a home of its own", env)
			}
			if _, err = os.Lstat(in[0]); !os.IsNotExist(err) {
				t.Errorf("the question's directory stands after it (%v)", err)
			}
			if after := trees(); !maps.Equal(after[0], before[0]) || !maps.Equal(after[1], before[1]) {
				t.Errorf("the question left the home's folder and the workspace\n%v\nwant them as they stood\n%v", after, before)
			}
			if folder != codexFolder {
				return // a launch lays nothing behind it
			}
			launchBy(t, r, box, sandbox.RunRequest{MemorySetup: sandbox.MemorySetup{Made: true}, Memory: memoryOfFiles(
				sandbox.HarnessMemoryFile{Path: codexConfigStored, Content: "model = \"the seat's at home\"\n"},
				sandbox.HarnessMemoryFile{Path: codexWorkConfigStored, Content: "model = \"seats\"\nweb_search = \"nonsense\"\n"})})
			if now := readBoxFile(home, codexWorkConfigStored); now != "model = \"seats\"\n" {
				t.Errorf("the run has where it starts\n%s\nwant every setting but the one Codex can't read", now)
			}
			if over := readBoxFile(home, "there-over"); !strings.Contains(over, "the seat's at home") {
				t.Errorf("the launch asked of them over\n%s\nwant the home's settings as the run has them", over)
			}
		})
	}
}
