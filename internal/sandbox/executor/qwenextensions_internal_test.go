package executor

import (
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// qwenNamed is an extension's manifest that names it name, and qwenAgents an Agent Plugin's.
func qwenNamed(name string) string { return `{"name": "` + name + `", "version": "1.0.0"}` + "\n" }
func qwenAgents(name string) string {
	return `{"$schema": "https://agent-plugins.org/schemas/plugin/v1.json", "name": "` + name + `"}`
}

// WHAT A QWEN CODE RUN INSTALLS OR WRITES OF EXTENSIONS IS IN THE SEAT'S NEXT BOX: one it wrote and one copied from a
// directory of the box with their files, one from a repository by its record (memorypackages.go), one it linked as the
// link, which are on and where, with the home's path each box's own, and those the directory it starts in declares.
// NEVER THE VALUES A PERSON GAVE ONE, a sign-in of its git's, Qwen Code's own state and versions of them, or what an
// interrupted write left.
//
// Mutations, each red: drop the extensions' scope; drop any one name of its own; keep the switches as a whole file, or
// with this box's path; leave the link's record out.
func TestWhatAQwenRunInstallsIsInItsNextBox(t *testing.T) {
	t.Parallel()
	r, box, home := qwenFolderBox(t)
	launchMemory(t, r, box, &sandbox.HarnessMemory{}, sandbox.MemorySetup{Made: true})
	const at, script = qwenExtensions, qwenExtensions + "/mine/hooks/go.sh"
	switches := func(home string) string {
		return `{"acme": {"overrides": ["!` + home + `/*", "` + home + `/workspace/"]}, "mine": {"overrides": ["!` + home + `/*"]}}`
	}
	mine := map[string]string{at + "/mine/" + qwenManifest: qwenNamed("mine"), at + "/mine/EXT.md": "Mine.\n", script: "#!/bin/sh\n",
		at + "/mine/hooks/hooks.json": "{}\n", at + "/mine/skills/s/SKILL.md": hermesSkill("s")}
	files := map[string]string{at + "/copied/" + qwenInstalled: `{"source": "./made/copied", "type": "local"}`,
		at + "/copied/" + qwenManifest: qwenNamed("copied"), at + "/linked/" + qwenInstalled: `{"source": "./made/linked", "type": "link"}`,
		at + "/marketplaces.json": "[]\n"}
	maps.Copy(files, mine)
	// said are the files a person's word is in, one of each at a time, in whatever order.
	said := map[string]string{qwenSwitchesStored: switches("${BOX_HOME}"),
		qwenPreferencesStored: `{"favorites": ["mine"], "disabledMcpServers": {"acme": ["srv"]}}`,
		qwenDeclaredStored:    `{"version": 1, "extensions": {"far": ` + qwenDeclares0 + `}}`}
	for p, content := range files {
		put(t, home, p, content)
	}
	if err := os.Chmod(filepath.Join(home, script), 0o700); err != nil {
		t.Fatal(err)
	}
	fetched(t, home, qwenAcme, qwenAcmeRecord)
	for p, content := range said {
		put(t, home, p, strings.ReplaceAll(content, "${BOX_HOME}", home))
	}
	for _, p := range []string{at + "/mine/.env", at + "/mine/deep/.env", at + "/mine/.qwen-extension-git-credentials.json",
		at + "/mine/hooks/__pycache__/x.pyc", qwenSwitchesStored + ".0a1b2c3d4e5f.tmp", qwenPreferencesStored + ".0a1b2c3d4e5f.tmp",
		at + "/marketplaces.json.corrupted", qwenDeclaredStored + ".0a1b2c3d4e5f.tmp", ".qwen/extension-store/state.json",
		".qwen/extension-store/plugin-data/agent-plugins/0a1b/x", ".qwen/extension-versions/far/0a1b/" + qwenManifest} {
		put(t, home, p, "{}\n")
	}
	files[qwenAcme+"/"+qwenInstalled] = qwenAcmeKept
	got, left := taken(t, r, box)
	order := executorkeep.QwenExtensionState.(executorkeep.AnyOrder).AnyOrder
	for p, content := range files {
		if c := got[p]; c.Captured == nil || *c.Captured != content || c.Kind != executorkeep.FileConfig || c.Executable != (p == script) {
			t.Errorf("%s comes back as %+v, want it as configuration holding\n%s", p, c, content)
		}
	}
	for p, content := range said {
		if c := got[p]; c.Captured == nil || order(*c.Captured) != order(content) || c.Kind != executorkeep.FileConfig ||
			c.Format == executorkeep.WholeFile.Name() {
			t.Errorf("%s comes back as %+v, want it kept a word at a time, holding\n%s", p, c, content)
		}
	}
	if len(got) != len(files)+len(said) || !left.Empty() {
		t.Errorf("the take hands back %v and leaves out %+v, want the seat's %d alone", keysOf(got), left, len(files)+len(said))
	}

	r, box, home = qwenFolderBox(t)
	launchMemory(t, r, box, setOf(got), sandbox.MemorySetup{Made: true})
	for p, content := range files {
		info, err := os.Stat(filepath.Join(home, p))
		if err != nil || readBoxFile(home, p) != content || info.Mode()&0o100 != 0 != (p == script) {
			t.Errorf("in the next box %s holds %q (%v), want %q", p, readBoxFile(home, p), err, content)
		}
	}
	for p, content := range said {
		if text := readBoxFile(home, p); order(text) != order(strings.ReplaceAll(content, "${BOX_HOME}", home)) {
			t.Errorf("in the next box %s holds\n%s\nwant\n%s", p, text, content)
		}
	}
	stored := *got[qwenSwitchesStored].Captured
	if got, left = taken(t, r, box); len(got) != 0 || !left.Empty() {
		t.Errorf("of a run that changed nothing the take hands back %v and leaves out %+v", keysOf(got), left)
	}
	if err := os.RemoveAll(filepath.Join(home, at, "mine")); err != nil {
		t.Fatal(err)
	}
	put(t, home, qwenSwitchesStored, `{"acme": {"overrides": ["`+home+`/*"]}}`)
	got, left = taken(t, r, box)
	if now := keptOf(t, executorkeep.QwenExtensionState, qwenSwitchesStored, stored, got); !left.Empty() ||
		order(now) != order(`{"acme": {"overrides": ["${BOX_HOME}/*"]}}`) {
		t.Errorf("the seat's switches are now\n%s\nand left out are %+v", now, left)
	}
	if delete(got, qwenSwitchesStored); !slices.Equal(keysOf(got), slices.Sorted(maps.Keys(mine))) {
		t.Errorf("of one the run took out the take hands back %v, want each of its files", keysOf(got))
	}
	for p, c := range got {
		if !c.Removed() {
			t.Errorf("%s, which the run took out, comes back as %+v", p, c)
		}
	}
}

// A LINK TO NOTHING AMONG THE EXTENSIONS ENDS EVERY START (measured, 0.28.4 and 0.35.1), and a run that took away what
// it linked leaves one: it is gone by the next launch in the box, and the run's take names it. So is one that leads
// somewhere, and nothing is read of where: the link Qwen Code makes itself is a record, and kept.
//
// Mutations, each red: leave a link there alone; read one as a folder of skills has it read.
func TestALinkToNothingAmongTheExtensionsIsGoneByTheNextLaunch(t *testing.T) {
	t.Parallel()
	r, box, home := qwenFolderBox(t)
	last := launchMemory(t, r, box, &sandbox.HarnessMemory{}, sandbox.MemorySetup{Made: true})
	put(t, home, qwenExtensions+"/mine/"+qwenManifest, qwenNamed("mine"))
	put(t, home, "src/there/"+qwenManifest, qwenNamed("there"))
	put(t, home, "src/there/SKILL.md", hermesSkill("there"))
	links := []string{"gone", "there"}
	for _, name := range links {
		link(t, "../../src/"+name, filepath.Join(home, qwenExtensions, name))
	}
	got, left := taken(t, r, box)
	if len(got) != 1 || !slices.Equal(leftEntries(left), []string{qwenExtensions + "/gone  bad_path", qwenExtensions + "/there  bad_path"}) {
		t.Errorf("the take hands back %v and leaves out %q, want each link named", keysOf(got), leftEntries(left))
	}
	launchMemory(t, r, box, setOf(got), sandbox.MemorySetup{From: last})
	for _, name := range links {
		if to, err := os.Readlink(filepath.Join(home, qwenExtensions, name)); err == nil {
			t.Errorf("the next launch leaves a link to %s", to)
		}
	}
}

// extensionsIn is each extension of home as its run has it, its directory and its name.
func extensionsIn(t *testing.T, home string) []string {
	t.Helper()
	files := map[string]string{}
	for at, entry := range treeOf(t, filepath.Join(home, qwenExtensions)) {
		if entry != "directory" {
			files[qwenExtensions+at] = readBoxFile(home, qwenExtensions+at)
		}
	}
	var names []string
	for _, e := range qwenExtensionsOf(files) {
		names = append(names, e.dir+"="+e.name)
	}
	return names
}

// NO RUN STARTS WITH TWO EXTENSIONS OF ONE NAME, in whatever case, since 0.35.1 would not, nor 0.28.4 with two that
// differ in case alone (measured): of those the seat's set holds, two runs at once having left them, its run has one.
// What the box's setup left stays, or else the one whose directory has its name, as an install lays one, or the first.
// THE OTHER STAYS THE SEAT'S: its files are laid but for what names it, and the take says why. So it goes in a kept box
// too, where what the last run had fetched of it goes.
//
// Mutations, each red: give the run both; tell names apart by case; go by the directories' names; choose the setup's
// last, or by the paths alone, or withhold one of its own; leave one of two manifests; drop the other from the set, or
// say nothing of it; leave a fetched one standing.
func TestNoRunStartsWithTwoExtensionsOfOneName(t *testing.T) {
	t.Parallel()
	const plugin, record = qwenExtensions + "/zeta/" + qwenPlugin, qwenExtensions + "/acme/" + qwenInstalled
	manifest := func(dir string) string { return qwenExtensions + "/" + dir + "/" + qwenManifest }
	for name, tc := range map[string]struct {
		setups, seats map[string]string
		run           []string // each extension of the run's, its directory and its name
		withheld      []string
	}{
		"of other names": {seats: map[string]string{manifest("a"): qwenNamed("a"), manifest("b"): qwenNamed("b")},
			run: []string{"a=a", "b=b"}},
		"of two cases": {seats: map[string]string{manifest("Acme"): qwenNamed("Acme"), manifest("acme"): qwenNamed("acme")},
			run: []string{"Acme=Acme"}, withheld: []string{manifest("acme")}},
		"one in a directory of its name": {seats: map[string]string{manifest("a"): qwenNamed("zeta"), manifest("zeta"): qwenNamed("zeta"),
			qwenExtensions + "/a/EXT.md": "A.\n"}, run: []string{"zeta=zeta"}, withheld: []string{manifest("a")}},
		"in no directory of its name": {seats: map[string]string{manifest("a"): qwenNamed("x"), manifest("b"): qwenNamed("X"),
			manifest("c"): qwenNamed("x")}, run: []string{"a=x"}, withheld: []string{manifest("b"), manifest("c")}},
		"by two manifests": {seats: map[string]string{manifest("acme"): qwenNamed("acme"), plugin: qwenAgents("acme"),
			manifest("zeta"): qwenNamed("zeta")}, run: []string{"acme=acme"}, withheld: []string{plugin, manifest("zeta")}},
		"one fetched": {seats: map[string]string{record: qwenAcmeKept, manifest("a"): qwenNamed("ACME")}, run: []string{"acme=acme"},
			withheld: []string{manifest("a")}},
		"the setup's": {setups: map[string]string{manifest("z"): qwenNamed("Acme")},
			seats: map[string]string{record: qwenAcmeKept, manifest("a"): qwenNamed("a")},
			run:   []string{"a=a", "z=Acme"}, withheld: []string{record}},
		"the setup's where the seat has another": {setups: map[string]string{manifest("z"): qwenNamed("acme")},
			seats: map[string]string{manifest("z"): qwenNamed("z"), manifest("acme"): qwenNamed("acme")},
			run:   []string{"z=acme"}, withheld: []string{manifest("acme")}},
		"two of the setup's": {setups: map[string]string{manifest("a"): qwenNamed("x"), manifest("b"): qwenNamed("x")},
			run: []string{"a=x", "b=x"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, box, home := qwenFolderBox(t)
			for p, content := range tc.setups {
				put(t, home, p, content)
			}
			last := launchMemory(t, r, box, setOfFiles(tc.seats), sandbox.MemorySetup{Made: true})
			var said []string
			for _, p := range tc.withheld {
				said = append(said, p+"  same_name")
			}
			for range 2 {
				if has := extensionsIn(t, home); !slices.Equal(has, tc.run) {
					t.Errorf("the run has %q, want %q", has, tc.run)
				}
				for p, content := range tc.seats {
					if _, setups := tc.setups[p]; !setups && (readBoxFile(home, p) == content) == slices.Contains(tc.withheld, p) {
						t.Errorf("of the seat's, %s holds %q in the run", p, readBoxFile(home, p))
					}
				}
				if got, left := taken(t, r, box); len(got) != 0 || !slices.Equal(leftEntries(left), said) {
					t.Errorf("the take hands back %v and leaves out %q, want nothing but %q named", keysOf(got), leftEntries(left), said)
				}
				last = launchMemory(t, r, box, setOfFiles(tc.seats), sandbox.MemorySetup{From: last})
			}
		})
	}
	two := map[string]string{manifest("a"): qwenNamed("x"), manifest("b"): qwenNamed("x")}
	if left := qwenRivals(two, func(string) bool { return true }); len(left) != 0 {
		t.Errorf("of two of the setup's own a launch withholds %q, want neither", left)
	}
}

// ONE WITHHELD FOR ANOTHER'S NAME IS THE SEAT'S TO CHANGE: what a run writes in its place is kept over it, as no other
// run changed it meanwhile; and where a run had it fetched, its files go from the box with the launch that gives its
// name to another.
//
// Mutations, each red: hand back such a change with no base; say it is left out as well; leave what was fetched standing.
func TestAnExtensionWithheldForItsNameIsStillTheSeats(t *testing.T) {
	t.Parallel()
	r, box, home := qwenFolderBox(t)
	const loser = qwenExtensions + "/b/" + qwenManifest
	seats := map[string]string{qwenExtensions + "/a/" + qwenManifest: qwenNamed("x"), loser: qwenNamed("X")}
	launchMemory(t, r, box, setOfFiles(seats), sandbox.MemorySetup{Made: true})
	put(t, home, loser, qwenNamed("other"))
	got, left := taken(t, r, box)
	if c := got[loser]; len(got) != 1 || !left.Empty() || c.Captured == nil || *c.Captured != qwenNamed("other") || c.Base == nil ||
		executorkeep.ChangedMeanwhile(executorkeep.FileDigest(seats[loser]), c.Base.Digest, c.Digest) {
		t.Errorf("the take hands back %v, the manifest as %+v, and leaves out %+v; want it over the seat's", keysOf(got), c, left)
	}

	r, box, home = qwenFolderBox(t)
	const rec = qwenAcme + "/" + qwenInstalled
	last := launchMemory(t, r, box, setOfFiles(map[string]string{rec: qwenAcmeKept}), sandbox.MemorySetup{Made: true})
	fetched(t, home, qwenAcme, qwenAcmeRecord)
	launchMemory(t, r, box, setOfFiles(map[string]string{rec: qwenAcmeKept,
		qwenExtensions + "/ACME/" + qwenManifest: qwenNamed("ACME")}), sandbox.MemorySetup{From: last})
	if has := extensionsIn(t, home); !slices.Equal(has, []string{"ACME=ACME"}) || len(treeOf(t, filepath.Join(home, qwenAcme))) != 0 {
		t.Errorf("the run has %q, and %v where the other was fetched", has, treeOf(t, filepath.Join(home, qwenAcme)))
	}
}

// withheldOf is each entry of the file at p, of files, those a run starts with, that the launch gives it nothing of, by
// its key and why; but for those of setups, the box's setup's.
func withheldOf(t *testing.T, p string, files map[string]string, setups ...string) []string {
	t.Helper()
	row, _ := memoryOf(QwenCodeName)
	file := row.Layered[p]
	entries, err := executorkeep.BuiltinFormats()[row.formatOf(p)].Split(files[p])
	if err != nil {
		t.Fatalf("%s is no file of its format: %v", files[p], err)
	}
	in := layeredIn{at: p, files: files, under: func(key string) bool { return slices.Contains(setups, key) }}
	var out []string
	for _, e := range entries {
		if slices.Contains(setups, e.Key) {
			continue
		}
		why, does := file.Refuses(e, in)
		if (why == "") != (does == "") {
			t.Errorf("%s is refused as %q, saying %q", e.Text, why, does)
		}
		if why != "" {
			out = append(out, e.Key+" "+string(why))
		}
	}
	return out
}

// A SWITCH QWEN CODE DOESN'T START WITH IS IN NO RUN: one of another shape than a list of words, for a name no
// extension can have, or for a name the file has in another case, where the setup's stays, or the first (measured,
// 0.28.4 and 0.35.1). Each other one is the seat's, an empty list and one for no extension there is among them.
//
// Mutations, each red: drop any one case of qwenSwitchRefused; refuse both of two cases, or the setup's.
func TestNoRunHasASwitchQwenCodeDoesNotStartWith(t *testing.T) {
	t.Parallel()
	for switches, want := range map[string][]string{
		`{"acme": {"overrides": ["!/home/x/*", "/home/x/workspace/"]}, "a.b-c_D": {"overrides": []}}`: nil,
		`{"a": {"overrides": "!/*"}, "b": {"overrides": [1]}, "c": {"overrides": null}, "d": {"overrides": {"a": 1}}}`: {
			"a.overrides invalid", "b.overrides invalid", "c.overrides invalid", "d.overrides invalid"},
		`{"a": ["!/*"], "b": {"more": ["x"]}, "c": 5}`: {"a invalid", "b.more invalid", "c invalid"},
		`{"Acme": {"overrides": []}, "acme": {"overrides": []}, "ACME": {"overrides": []}}`: {
			"Acme.overrides same_name", "acme.overrides same_name"},
	} {
		if got := withheldOf(t, qwenSwitchesStored, map[string]string{qwenSwitchesStored: switches}); !slices.Equal(got, want) {
			t.Errorf("of\n%s\nno run has %q, want %q", switches, got, want)
		}
	}
	beside := map[string]string{qwenSwitchesStored: `{"Acme": {"overrides": []}, "acme": {"overrides": []}}`}
	if got := withheldOf(t, qwenSwitchesStored, beside, "acme.overrides"); !slices.Equal(got, []string{"Acme.overrides same_name"}) {
		t.Errorf("beside the setup's no run has %q, want the seat's", got)
	}
	nobodys := map[string]string{qwenSwitchesStored: `{"a b": {"overrides": []}}`}
	if got := withheldOf(t, qwenSwitchesStored, nobodys); len(got) != 1 || !strings.HasSuffix(got[0], " invalid") {
		t.Errorf("no run has %q of a name no extension can have, want it refused", got)
	}
}

// qwenDeclares0 is what a directory says of an extension it declares, as Qwen Code 0.35.1 writes it (measured).
const qwenDeclares0 = `{"source": {"type": "git", "source": "https://example.com/acme",
		"gitCommit": "a1dd98a5db6a3cd80945629136dc95cba720b539"},
	"versionKey": "git:https://example.com/acme:a1dd98a5db6a3cd80945629136dc95cba720b539", "enabled": true}`

// A DECLARATION QWEN CODE CAN'T READ IS IN NO RUN, since beside one it loads no extension at all, the home's included
// (measured, 0.35.1): each rule of its own here is broken alone. Nor is one of a name that another has in another
// case, in the file or in the home. Everything else is the seat's.
//
// Mutations, each red: drop any one rule of qwenDeclares, or any one case of qwenDeclarationRefused.
func TestNoRunHasADeclarationThatCostsItAllItsExtensions(t *testing.T) {
	t.Parallel()
	of := func(source, rest string) string { return `{"source": {` + source + `}, "versionKey": "k"` + rest + `}` }
	const git = `"type": "git", "source": "https://example.com/acme"`
	refused := func(declared string, files map[string]string) []string {
		t.Helper()
		run := map[string]string{qwenDeclaredStored: `{"version": 1, "extensions": {` + declared + `}}`}
		maps.Copy(run, files)
		return withheldOf(t, qwenDeclaredStored, run)
	}
	for _, read := range []string{qwenDeclares0, of(git, ""), of(git, `, "enabled": false, "settings": {"A": "1", "B": ""}, "more": []`),
		of(`"type": "git", "source": "git@example.com:acme.git"`, ""), of(`"type": "git", "source": "ssh://git@example.com/acme"`, ""),
		of(`"type": "git", "source": " https://example.com/acme "`, ""),
		of(`"type": "github-release", "source": "https://github.com/acme/acme", "releaseTag": "v1", "ref": "v1"`, ""),
		of(`"type": "npm", "source": "@acme/ext@1.0.0", "registryUrl": "https://npm.example.com"`, ""),
		of(`"type": "archive-url", "source": "https://example.com/acme.zip"`, ""), of(`"type": "local", "source": "./made/acme"`, ""),
		of(`"type": "link", "source": "./made/acme", "pluginName": "acme", "more": 1`, "")} {
		if got := refused(`"acme": `+read, nil); len(got) != 0 {
			t.Errorf("no run has %q of\n%s\nwant it given", got, read)
		}
	}
	for _, broken := range []string{`"x"`, `null`, `[]`, `{"versionKey": "k"}`, `{"source": "https://example.com/acme", "versionKey": "k"}`,
		`{"source": {` + git + `}}`, `{"source": {` + git + `}, "versionKey": ""}`, `{"source": {` + git + `}, "versionKey": " "}`,
		`{"source": {` + git + `}, "versionKey": 1}`, of(git, `, "enabled": "yes"`), of(git, `, "enabled": null`), of(git, `, "settings": []`),
		of(git, `, "settings": null`), of(git, `, "settings": {"A": 1}`), of(`"type": "git"`, ""), of(`"source": "x"`, ""),
		of(`"type": "git", "source": ""`, ""), of(`"type": "git", "source": " "`, ""), of(`"type": "snapshot", "source": "x"`, ""),
		of(`"type": "GIT", "source": "x"`, ""), of(git+`, "ref": ""`, ""), of(git+`, "ref": null`, ""), of(git+`, "gitCommit": 1`, ""),
		of(git+`, "releaseTag": " "`, ""), of(git+`, "pluginName": ""`, ""), of(git+`, "registryUrl": null`, ""),
		of(git+`, "credentialPersistence": "stored"`, ""), of(git+`, "installId": "x"`, ""),
		of(git+`, "registryUrl": "https://u@example.com"`, ""), of(git+`, "registryUrl": "https://example.com?a=b"`, ""),
		of(`"type": "git", "source": "https://u:p@example.com/acme"`, ""), of(`"type": "git", "source": "https://u@example.com/acme"`, ""),
		of(`"type": "git", "source": "https://example.com/acme?token=x"`, ""), of(`"type": "git", "source": "https://example.com/acme#v1"`, ""),
		of(`"type": "git", "source": "ssh://root@example.com/acme"`, ""), of(`"type": "git", "source": "ssh://git:p@example.com/acme"`, ""),
		of(`"type": "git", "source": "https://u:p@exa mple.com/%zz"`, "")} {
		if got := refused(`"acme": `+broken, nil); !slices.Equal(got, []string{"extensions.acme invalid"}) {
			t.Errorf("no run has %q of\n%s\nwant it refused as no declaration", got, broken)
		}
	}
	if got := refused(`"a b": `+qwenDeclares0, nil); len(got) != 1 || !strings.HasSuffix(got[0], " invalid") {
		t.Errorf("no run has %q of a name no extension can have, want it refused", got)
	}
	if got := refused(`"Acme": `+qwenDeclares0+`, "acme": `+qwenDeclares0, nil); !slices.Equal(got, []string{"extensions.acme same_name"}) {
		t.Errorf("of one name in two cases no run has %q, want the second", got)
	}
	homes := map[string]string{qwenExtensions + "/acme/" + qwenManifest: qwenNamed("acme")}
	for declared, want := range map[string][]string{"acme": nil, "ACME": {"extensions.ACME same_name"}, "other": nil} {
		if got := refused(`"`+declared+`": `+qwenDeclares0, homes); !slices.Equal(got, want) {
			t.Errorf("beside the home's acme no run has %q of %s, want %q", got, declared, want)
		}
	}
}

// WHAT A RUN IS NOT GIVEN OF ITS SWITCHES AND DECLARATIONS STANDS IN THE SEAT'S SET, and its take names it; what a run
// writes of the kind is not kept, and costs the seat none of the rest. The setup's part of each file, what else it says
// of the extensions among them, is in every run and never the seat's.
// An extension no run is given costs no declaration. IN A REPOSITORY'S CHECKOUT NOTHING IS DECLARED: what stands there
// is the repository's.
//
// Mutations, each red: lay any of the three whole, over the setup's; withhold the file for one entry; drop the entry from
// the set; judge the seat's without the setup's beside them, or beside an extension that is withheld; lay the
// declarations in a checkout.
func TestWhatNoRunHasOfItsExtensionsFilesStandsInTheSeatsSet(t *testing.T) {
	t.Parallel()
	const setups = `{"Acme": {"overrides": []}, "theirs": {"overrides": ["/*"]}}`
	const switches = `{"acme": {"overrides": ["!/*"]}, "mine": {"overrides": ["!/*"]}}`
	declare := func(names ...string) string {
		var all []string
		for _, name := range names {
			all = append(all, `"`+name+`": `+qwenDeclares0)
		}
		return `{"version": 1, "extensions": {` + strings.Join(all, ", ") + `}}`
	}
	declared := strings.Replace(declare("far", "broken"), `"broken": {"source": {"type": "git"`, `"broken": {"source": {"type": "gone"`, 1)
	const preferences = `{"scopes": {"mine": "user"}}`
	set := setOfFiles(map[string]string{qwenSwitchesStored: switches, qwenPreferencesStored: preferences, qwenDeclaredStored: declared})
	say := func(what string, format executorkeep.Format, got, want string) {
		t.Helper()
		if order := format.(executorkeep.AnyOrder).AnyOrder; order(got) != order(want) {
			t.Errorf("%s has\n%s\nwant\n%s", what, got, want)
		}
	}
	r, box, home := qwenFolderBox(t)
	put(t, home, qwenSwitchesStored, setups)
	put(t, home, qwenPreferencesStored, `{"favorites": ["theirs"]}`)
	launchMemory(t, r, box, set, sandbox.MemorySetup{Made: true})
	say("the run, of what else is said of them,", executorkeep.QwenExtensionState, readBoxFile(home, qwenPreferencesStored),
		`{"favorites": ["theirs"], "scopes": {"mine": "user"}}`)
	say("the run", executorkeep.QwenExtensionState, readBoxFile(home, qwenSwitchesStored),
		`{"Acme": {"overrides": []}, "theirs": {"overrides": ["/*"]}, "mine": {"overrides": ["!/*"]}}`)
	say("the directory it starts in", executorkeep.QwenWorkExtensions, readBoxFile(home, qwenDeclaredStored), declare("far"))
	put(t, home, qwenSwitchesStored, `{"Acme": {"overrides": []}, "theirs": {"overrides": ["/*"]}, "mine": {"overrides": ["/*"]},
		"new": {"overrides": 1}}`)
	put(t, home, qwenDeclaredStored, strings.Replace(declare("far", "near", "odd"), `"odd": {"source"`, `"odd": {"from"`, 1))
	got, left := taken(t, r, box)
	say("the seat's set", executorkeep.QwenExtensionState, keptOf(t, executorkeep.QwenExtensionState, qwenSwitchesStored, switches, got),
		`{"acme": {"overrides": ["!/*"]}, "mine": {"overrides": ["/*"]}}`)
	say("its set of what else is said", executorkeep.QwenExtensionState,
		keptOf(t, executorkeep.QwenExtensionState, qwenPreferencesStored, preferences, got), preferences)
	say("its set of declarations", executorkeep.QwenWorkExtensions,
		keptOf(t, executorkeep.QwenWorkExtensions, qwenDeclaredStored, declared, got),
		strings.Replace(declared, `"far":`, `"near": `+qwenDeclares0+`, "far":`, 1))
	if said, want := leftEntries(left), []string{qwenSwitchesStored + " acme.overrides same_name",
		qwenSwitchesStored + " new.overrides invalid", qwenDeclaredStored + " extensions.broken invalid",
		qwenDeclaredStored + " extensions.odd invalid"}; !slices.Equal(said, want) {
		t.Errorf("left out are %q, want %q", said, want)
	}

	r, box, home = qwenFolderBox(t)
	launchMemory(t, r, box, setOfFiles(map[string]string{qwenExtensions + "/Far/" + qwenManifest: qwenNamed("Far"),
		qwenExtensions + "/a/" + qwenManifest: qwenNamed("far"), qwenDeclaredStored: declare("Far")}), sandbox.MemorySetup{Made: true})
	say("the directory of a run given one of two", executorkeep.QwenWorkExtensions, readBoxFile(home, qwenDeclaredStored), declare("Far"))

	r, box, home = qwenFolderBox(t)
	repositoryWorkspace(t, box)
	launchMemory(t, r, box, set, sandbox.MemorySetup{Made: true})
	if text := readBoxFile(home, qwenDeclaredStored); text != "" {
		t.Errorf("a repository's checkout was given what the seat's runs declare\n%s", text)
	}
}

// A FILE OF EITHER KIND THAT QWEN CODE COULD NOT READ IS LEFT OUT WHOLE and named, what the seat has of it kept.
//
// Mutation: keep it as it stands.
func TestAFileOfExtensionsQwenCodeCannotReadIsNotKept(t *testing.T) {
	t.Parallel()
	r, box, home := qwenFolderBox(t)
	stored := map[string]string{qwenSwitchesStored: `{"mine": {"overrides": []}}`,
		qwenDeclaredStored: `{"version": 1, "extensions": {"acme": ` + qwenDeclares0 + `}}`}
	launchMemory(t, r, box, setOfFiles(stored), sandbox.MemorySetup{Made: true})
	put(t, home, qwenSwitchesStored, `["mine"]`)
	put(t, home, qwenDeclaredStored, `{"version": 2, "extensions": {}}`)
	if got, left := taken(t, r, box); len(got) != 0 || !slices.Equal(leftEntries(left), []string{qwenSwitchesStored + "  invalid",
		qwenDeclaredStored + "  invalid"}) {
		t.Errorf("the take hands back %v and leaves out %q, want both files named", keysOf(got), leftEntries(left))
	}
}

// WHAT AN EXTENSION IS CALLED IS WHAT QWEN CODE READS IT AS, an Agent Plugin's manifest before its own (read, 0.28.4
// and 0.35.1), a byte order mark and all; and a directory it loads nothing from names none.
//
// Mutations, each red: go by the directory; read either manifest alone, or a plugin.json of any kind; take a name Qwen
// Code refuses; go by a fetched one's manifest.
func TestWhatAnExtensionIsCalled(t *testing.T) {
	t.Parallel()
	dirs := map[string]map[string]string{
		"own": {qwenManifest: qwenNamed("its-own")}, "marked": {qwenManifest: "\uFEFF" + qwenNamed("marked")},
		"agents": {qwenPlugin: qwenAgents("agents"), qwenManifest: qwenNamed("qwens")}, "nobodys": {qwenPlugin: `{"name": "x"}`},
		"another": {qwenPlugin: `{"name": "x"}`, qwenManifest: qwenNamed("qwens")},
		"alike":   {qwenPlugin: qwenNamed("alike"), qwenManifest: qwenNamed("alike")},
		"broken":  {qwenManifest: `{"name": `}, "nameless": {qwenManifest: `{}`}, "refused": {qwenManifest: qwenNamed("a b")},
		"none": {"EXT.md": "x"}, "deep": {"more/" + qwenManifest: qwenNamed("deep")}, "fetched": {qwenInstalled: qwenAcmeKept},
		"linked": {qwenInstalled: `{"type": "link", "source": "./x"}`, qwenManifest: qwenNamed("x")},
		"copied": {qwenInstalled: `{"type": "local", "source": "./x"}`, qwenManifest: qwenNamed("there")},
		"a b":    {qwenInstalled: qwenAcmeKept},
	}
	files := map[string]string{qwenSwitchesStored: `{}`, qwenManifest: qwenNamed("home"), ".qwen/agents/" + qwenManifest: qwenNamed("x")}
	for dir, held := range dirs {
		for name, content := range held {
			files[path.Join(qwenExtensions, dir, name)] = content
		}
	}
	got := map[string]string{}
	for _, e := range qwenExtensionsOf(files) {
		got[e.dir] = e.name
	}
	if want := map[string]string{"own": "its-own", "marked": "marked", "agents": "agents", "another": "qwens", "alike": "alike",
		"fetched": "fetched", "linked": "linked", "copied": "there"}; !maps.Equal(got, want) {
		t.Errorf("the extensions are called %v, want %v", got, want)
	}
}

// WHAT THE SEAT KEEPS OF A RECORD IS WHAT QWEN CODE INSTALLS IT BY AGAIN, each of it and nothing that only this box's
// copy says or that says who signs in, and a launch takes it for a fetched one's as it does the record itself; of one
// that names no source, or that can't be read, nothing.
//
// Mutations, each red: drop any one member of qwenInstall; keep the commit, the release or the sign-in; lay it out
// another way.
func TestWhatTheSeatKeepsOfAnInstallIsWhereItIsFrom(t *testing.T) {
	t.Parallel()
	row, _ := memoryOf(QwenCodeName)
	const all = `"registryUrl": "u", "pluginName": "p", "autoUpdate": true, "allowPreRelease": true }`
	for _, kind := range []string{"git", "github-release", "npm", "archive-url"} {
		from := `{ "source": "s", "type": "` + kind + `"`
		more := `{ "gitCommit": "c", "releaseTag": "t", "credentialPersistence": "stored", "installId": "i", "versionKey": "v", ` +
			`"marketplaceConfig": {"a": 1}, "networkPolicy": "public", "source": "s", "type": "` + kind + `"`
		for record, want := range map[string]string{from + `, "ref": "r", ` + all: from + `, "ref": "r", ` + all,
			more + `, "ref": "r", ` + all: from + `, "ref": "r", ` + all, from + `, "ref": "", "autoUpdate": false }`: from + " }"} {
			got := qwenSource(record)
			if strings.Join(strings.Fields(got), " ") != want {
				t.Errorf("of %s the seat keeps\n%s\nwant %s", record, got, want)
			}
			if kept := map[string]string{qwenAcme + "/" + qwenInstalled: got}; !row.packagesIn(kept)[qwenAcme] {
				t.Errorf("what the seat keeps is no fetched one's record:\n%s", got)
			}
		}
	}
	for _, record := range []string{`{"source": "", "type": "git"}`, `{"type": "git"}`, `{"source": "s"`,
		`{"source": 1, "type": "git"}`, `[]`, ``} {
		if got := qwenSource(record); got != "" {
			t.Errorf("of %s the seat keeps\n%s\nwant nothing", record, got)
		}
	}
}
