package executor

import (
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// The record Qwen Code writes into an extension it installed from a repository (measured, 0.28.4 and 0.35.1), what
// the seat keeps of one, and where its directory lies.
const (
	qwenAcme       = qwenExtensions + "/acme"
	qwenAcmeRecord = `{
  "source": "https://example.com/acme",
  "type": "git",
  "ref": "v1",
  "gitCommit": "a1dd98a5db6a3cd80945629136dc95cba720b539",
  "originSource": "QwenCode",
  "externalContent": false
}`
	qwenAcmeKept = `{
  "source": "https://example.com/acme",
  "type": "git",
  "ref": "v1"
}`
)

// qwenFetchedFrom is the record the seat keeps of an extension Qwen Code fetched from source.
func qwenFetchedFrom(source string) string {
	return "{\n  \"source\": \"" + source + "\",\n  \"type\": \"git\"\n}"
}

// fetched has dir, in box's home, hold what an install of record's leaves: its files, a tree of its dependencies and
// what no set ever holds of one.
func fetched(t *testing.T, home, dir, record string) {
	t.Helper()
	for rel, content := range map[string]string{qwenInstalled: record, "deep/" + qwenInstalled: record,
		qwenManifest: `{"name": "` + path.Base(dir) + `", "version": "1.0.0"}`, "EXT.md": "Of " + dir + ".\n",
		"skills/x/SKILL.md": hermesSkill("x"), "node_modules/y/index.js": "1\n", ".git/HEAD": "x\n", ".env": "KEY=1\n"} {
		put(t, home, path.Join(dir, rel), content)
	}
}

// THE SHELL THAT SAVES A LISTING ITS READING OF WHAT A HARNESS FETCHED TAKES FOR THAT ONLY WHAT THE ENGINE DOES, under
// every shell a box may have: by its record, in the one layout that says so, whatever its directory is called. All it
// passes over is the rest of each such directory, so one it misjudged would hide what a run wrote itself. What it may
// leave to the engine is a name with a line's end in it, and a record not every grep reads whole. Find is handed no more
// of them than a set holds files.
//
// Mutations, each red: take any record for one, or one further down, which a run's own may hold; ask for the kind
// anywhere in a line; follow a link in a record's place; pass a name to find as a pattern; list them by lines with no
// eye to such a name; pass over the record too; set no bound; have the engine read a zero as part of a line.
func TestTheShellPassesOverWhatTheEngineTakesForFetched(t *testing.T) {
	t.Parallel()
	row, _ := memoryOf(QwenCodeName)
	of := qwenExtensionsScope.Folder.Packages
	says := func(line string) string { return "{\n  \"source\": \"x\",\n" + line + "\n}" }
	const git = `  "type": "git"`
	records := map[string]string{"git": says(git), "release": says(`  "type": "github-release",`), "npm": says(`  "type": "npm",`),
		"archive": says(`  "type": "archive-url"`), "link": says(`  "type": "link"`), "local": says(`  "type": "local"`),
		"snapshot": says(`  "type": "snapshot"`), "another word": says(`  "type": "github"`), "longer": says(`  "type": "git", "a": 1`),
		"one line": `{"source": "x", "type": "git"}`, "deeper": "{\n  \"a\": {\n    \"type\": \"git\"\n  }\n}",
		"carriage returns": "{\r\n  \"type\": \"git\"\r\n}", "zeros": "\x00" + git + "\x00",
		"no words": "\xff\xfe\n" + git + "\n", "empty": ""}
	want := []string{"git", "release", "npm", "archive", "zeros", "no words"}
	for _, name := range []string{"a[b]*?", `back\slash`, ".quiet", "..more", "-rf", "$HOME `x`", `qu'o"te`, "line\nend", "\nfirst",
		" blank "} {
		records[name], want = says(git), append(want, name)
	}
	slices.Sort(want)
	for _, sh := range boxShellsAndTools(t) {
		t.Run(sh.name, func(t *testing.T) {
			t.Parallel()
			// run is what find, handed the shell's words, goes over under dir, each by its path there.
			run := func(dir string) map[string]bool {
				tmp := t.TempDir()
				argv := append(slices.Clone(sh.argv), "-c", "set --; "+packagesPassed(dir, tmp, of)+
					"find "+shellword.Quote(dir)+` "$@" ! -type d -print0`)
				cmd := exec.CommandContext(t.Context(), argv[0], argv[1:]...) //nolint:gosec // the piece under test
				cmd.Dir = tmp
				out, err := cmd.Output()
				if err != nil {
					t.Fatalf("the piece fails: %v", err)
				}
				went := map[string]bool{}
				for f := range strings.SplitSeq(strings.TrimSuffix(string(out), "\x00"), "\x00") {
					went[strings.TrimPrefix(f, dir+"/")] = true
				}
				return went
			}
			dir := filepath.Join(t.TempDir(), "ext[1] *")
			files := map[string]string{}
			for name, record := range records {
				for rel, content := range map[string]string{of.Record: record, "more.md": "x", "deep/more.md": "x",
					"deep/" + of.Record: says(git)} {
					put(t, dir, name+"/"+rel, content)
					files[qwenExtensions+"/"+name+"/"+rel] = content
				}
			}
			put(t, dir, "none/more.md", "x")
			put(t, dir, of.Record, says(git)) // in no directory of its own
			link(t, filepath.Join("..", "git", of.Record), filepath.Join(dir, "linked", of.Record))
			put(t, dir, "linked/more.md", "x")
			is, went := row.packagesIn(files), run(dir)
			if len(is) != len(want) {
				t.Errorf("the engine takes %v for fetched, want the %d of them alone", keysOf(is), len(want))
			}
			for name := range records {
				over, lines := !went[name+"/more.md"], strings.Contains(name, "\n")
				if its := is[qwenExtensions+"/"+name]; its != slices.Contains(want, name) || over && (!its || lines) ||
					!over && its && !lines && name != "zeros" || went[name+"/deep/more.md"] == over || !went[name+"/"+of.Record] {
					t.Errorf("%q, fetched to the engine: %v, is passed over by the shell: %v, its record gone over: %v", name, its, over,
						went[name+"/"+of.Record])
				}
			}
			for _, name := range []string{"none/more.md", "linked/more.md", "linked/" + of.Record, of.Record} {
				if !went[name] {
					t.Errorf("%s is passed over, of a directory with no record of its own", name)
				}
			}

			many := t.TempDir()
			const past = 5
			for i := range executorkeep.HarnessSetMaxFiles + past {
				put(t, many, strconv.Itoa(i)+"/"+of.Record, says(git))
				put(t, many, strconv.Itoa(i)+"/more.md", "x")
			}
			if went := run(many); len(went) != executorkeep.HarnessSetMaxFiles+2*past {
				t.Errorf("of %d fetched ones find goes over %d files, want the records, and all of the %d past a set's bound",
					executorkeep.HarnessSetMaxFiles+past, len(went), past)
			}
		})
	}
}

// WHAT THE SHELL LEFT TO THE ENGINE IS PASSED OVER ALL THE SAME, whatever the listing says of it, and nothing that lies
// beside what was fetched: the directories are as many as a run has them, and the shell passes over a set's worth.
//
// Mutations, each red: leave any one list with it; pass over the record, or what is in no directory fetched.
func TestWhatTheShellDidNotPassOverTheEngineDoes(t *testing.T) {
	t.Parallel()
	row, _ := memoryOf(QwenCodeName)
	const rec, doc, beside = qwenAcme + "/" + qwenInstalled, qwenAcme + "/deep/EXT.md", qwenExtensions + "/acme2/EXT.md"
	both := func() []string { return []string{doc, beside} }
	read := memoryRead{files: map[string]string{rec: qwenAcmeRecord, doc: "x", beside: "x"},
		misnamed: map[string]string{doc: "x", beside: "x"}, executable: map[string]bool{rec: true, doc: true, beside: true},
		tooLarge: both(), unread: both(), links: both(), never: both()}
	read.passPackages(row)
	want := memoryRead{files: map[string]string{rec: qwenAcmeRecord, beside: "x"}, misnamed: map[string]string{beside: "x"},
		executable: map[string]bool{rec: true, beside: true}, tooLarge: []string{beside}, unread: []string{beside}, links: []string{beside},
		never: []string{beside}, packages: map[string]bool{qwenAcme: true}}
	if !reflect.DeepEqual(read, want) {
		t.Errorf("of the listing is left\n%+v\nwant\n%+v", read, want)
	}
}

// WHAT A HARNESS FETCHED IS THE SEAT'S BY WHERE IT IS FROM ALONE: a take hands back the record of each, less what only
// this box's copy says, and none of its files, whatever they are, nor names one: a tree, a link, one past every bound,
// one nobody may read. So they take no room of the seat's own, and a new commit of the same source is no change. In a
// new box stands the record alone, of which the harness fetches the rest.
//
// Mutations, each red: keep its files; hand back the record as it stands; name what is passed over; have the listing go
// over its files, which here are more than one reads.
func TestWhatAHarnessFetchedIsKeptByWhereItIsFrom(t *testing.T) {
	t.Parallel()
	r, box, home := qwenFolderBox(t)
	last := launchMemory(t, r, box, &sandbox.HarnessMemory{}, sandbox.MemorySetup{Made: true})
	fetched(t, home, qwenAcme, qwenAcmeRecord)
	fillMemory(t, filepath.Join(home, qwenAcme, "big"), memoryListingMaxBytes>>20+1)
	put(t, home, qwenAcme+"/bin/tool", "\x00\xff"+strings.Repeat("x", executorkeep.HarnessFileMaxBytes))
	link(t, "/etc/hosts", filepath.Join(home, qwenAcme, "linked"))
	put(t, home, qwenAcme+"/closed/f", "x")
	defer closeDir(t, filepath.Join(home, qwenAcme, "closed"))()
	put(t, home, ".qwen/QWEN.md", "The run's.\n")
	got, left := taken(t, r, box)
	if c := got[qwenAcme+"/"+qwenInstalled]; len(got) != 2 || !left.Empty() || c.Captured == nil || *c.Captured != qwenAcmeKept ||
		c.Kind != executorkeep.FileConfig || c.Digest != executorkeep.FileDigest(qwenAcmeKept) {
		t.Fatalf("the take hands back %v, the record as %+v, and leaves out %+v; want the run's file and the record alone, as\n%s",
			keysOf(got), c, left, qwenAcmeKept)
	}
	set := setOf(got)
	launchMemory(t, r, box, set, sandbox.MemorySetup{From: last})
	put(t, home, qwenAcme+"/"+qwenInstalled, strings.Replace(qwenAcmeRecord, "a1dd98a5", "ffffffff", 1))
	put(t, home, qwenAcme+"/EXT.md", "Newer.\n")
	if got, left = taken(t, r, box); len(got) != 0 || !left.Empty() {
		t.Errorf("of one the run brought up to date the take hands back %v and leaves out %+v, want nothing", keysOf(got), left)
	}

	r, box, home = qwenFolderBox(t)
	launchMemory(t, r, box, set, sandbox.MemorySetup{Made: true})
	if has := treeOf(t, filepath.Join(home, qwenExtensions)); len(has) != 3 ||
		readBoxFile(home, qwenAcme+"/"+qwenInstalled) != qwenAcmeKept {
		t.Errorf("a new box has %v of it, want its record alone", keysOf(has))
	}
	if got, left = taken(t, r, box); len(got) != 0 || !left.Empty() {
		t.Errorf("of one that did not come the take hands back %v and leaves out %+v, want nothing: the seat has it still",
			keysOf(got), left)
	}
	if err := os.RemoveAll(filepath.Join(home, qwenAcme)); err != nil {
		t.Fatal(err)
	}
	if got, left = taken(t, r, box); len(got) != 1 || !got[qwenAcme+"/"+qwenInstalled].Removed() || !left.Empty() {
		t.Errorf("of one the run took out the take hands back %v and leaves out %+v, want its removal", keysOf(got), left)
	}
}

// IN A KEPT BOX WHAT WAS FETCHED STANDS AS IT IS FOR AS LONG AS THE SEAT HAS IT FROM THERE, its record as its harness
// wrote it, however much that says of a marketplace, so a launch fetches nothing again: one from a place in the home
// too, whose path each box has as its own. One the seat has from elsewhere now, or has no more, or has files of its own
// at, goes whole, with the trees no clear goes into. IT IS THE SEAT'S ALL THE WHILE: a run that takes it out has the
// seat lose it, as in a new box.
//
// Mutations, each red: clear it at every launch; go by its name alone, or by its record as it stands, or as a skill's
// head is read; compare the home's path as it stands; leave what the clear doesn't list of one that goes; lay the seat's
// record over the harness's; take one that stands for the setup's.
func TestWhatWasFetchedStandsInAKeptBoxWhileTheSeatHasIt(t *testing.T) {
	t.Parallel()
	const rec = qwenAcme + "/" + qwenInstalled
	other, v2 := qwenFetchedFrom("https://example.com/other"), strings.Replace(qwenAcmeKept, "v1", "v2", 1)
	full := strings.Replace(qwenAcmeRecord, "{\n", "{\n  \"marketplaceConfig\": {\"name\": \""+
		strings.Repeat("m", 2*memorySkillHeadBytes)+"\"},\n", 1)
	near := strings.Replace(qwenAcmeKept, "https://example.com", "file://${BOX_HOME}/src", 1)
	for name, tc := range map[string]struct {
		next map[string]string // the seat's set by the next launch
		want map[string]string // what its directory then holds, nil for all that was fetched
	}{
		"from there still":   {map[string]string{rec: qwenAcmeKept}, nil},
		"from the home":      {map[string]string{rec: near}, nil},
		"from elsewhere":     {map[string]string{rec: other}, map[string]string{qwenInstalled: other}},
		"of another ref":     {map[string]string{rec: v2}, map[string]string{qwenInstalled: v2}},
		"the seat's no more": {map[string]string{}, map[string]string{}},
		"the seat's own now": {map[string]string{qwenAcme + "/" + qwenManifest: `{"name": "acme", "version": "9"}`},
			map[string]string{qwenManifest: `{"name": "acme", "version": "9"}`}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, box, home := qwenFolderBox(t)
			has, record := qwenAcmeKept, full
			if tc.next[rec] == near {
				has, record = near, strings.Replace(full, "https://example.com", "file://"+home+"/src", 1)
			}
			last := launchMemory(t, r, box, setOfFiles(map[string]string{rec: has}), sandbox.MemorySetup{Made: true})
			fetched(t, home, qwenAcme, record)
			was := treeOf(t, filepath.Join(home, qwenAcme))
			launchMemory(t, r, box, setOfFiles(tc.next), sandbox.MemorySetup{From: last})
			now := treeOf(t, filepath.Join(home, qwenAcme))
			if tc.want == nil {
				if !maps.Equal(now, was) {
					t.Errorf("its directory holds\n%.2000v\nwant it as it was\n%.2000v", now, was)
				}
			} else {
				files := map[string]string{}
				for at, entry := range now {
					if entry != "directory" {
						files[strings.TrimPrefix(at, "/")] = readBoxFile(home, qwenAcme+at)
					}
				}
				if _, stands := now[""]; !maps.Equal(files, tc.want) || stands != (len(tc.want) > 0) {
					t.Errorf("its directory holds %.2000v, want %v", now, tc.want)
				}
			}
			if got, left := taken(t, r, box); len(got) != 0 || !left.Empty() {
				t.Errorf("of a run that changed nothing the take hands back %v and leaves out %+v", keysOf(got), left)
			}
			if err := os.RemoveAll(filepath.Join(home, qwenAcme)); err != nil {
				t.Fatal(err)
			}
			if got, left := taken(t, r, box); !slices.Equal(keysOf(got), keysOf(tc.next)) || !left.Empty() ||
				slices.ContainsFunc(keysOf(got), func(p string) bool { return !got[p].Removed() }) {
				t.Errorf("of a run that took it out the take hands back %v and leaves out %+v, want its removal", keysOf(got), left)
			}
		})
	}
}

// WHAT THE BOX'S SETUP HAD FETCHED IS THE SETUP'S, in every run as the setup left it, or from where it had it: one a
// run changed, took out or made its own goes whole at the next launch, and its record stands there again, by which the
// harness fetches it. So does what a run fetched in the place of one the setup wrote. The seat's of its name stands
// aside, whichever of the two is fetched, and stays the seat's, a run that takes the setup's out or not.
//
// Mutations, each red: put the record back beside what the run left, or the setup's files beside what it fetched; lay
// the seat's in one directory with the setup's; drop the seat's from its set; take the setup's for the seat's.
func TestWhatTheSetupFetchedIsTheSetups(t *testing.T) {
	t.Parallel()
	const rec, manifest = qwenAcme + "/" + qwenInstalled, qwenAcme + "/" + qwenManifest
	box := func(t *testing.T, setups func(home string), seats map[string]string) (*Runner, sandbox.Sandbox, string, string) {
		t.Helper()
		r, box, home := qwenFolderBox(t)
		setups(home)
		return r, box, home, launchMemory(t, r, box, setOfFiles(seats), sandbox.MemorySetup{Made: true})
	}
	setup := func(home string) { fetched(t, home, qwenAcme, qwenAcmeRecord) }
	own := func(home string) { put(t, home, manifest, `{"name": "acme", "version": "setups"}`) }
	gone := func(t *testing.T, home string) {
		if err := os.RemoveAll(filepath.Join(home, qwenAcme)); err != nil {
			t.Fatal(err)
		}
	}
	for name, tc := range map[string]struct {
		setups func(home string)
		run    func(t *testing.T, home string)
		takes  []string          // what the take hands back
		said   []string          // and names
		then   map[string]string // what the next run has of it, nil for all the setup left
	}{
		"left alone": {setups: setup, run: func(*testing.T, string) {}},
		"brought up to date": {setup, func(t *testing.T, home string) {
			put(t, home, rec, strings.Replace(qwenAcmeRecord, "a1dd98a5", "ffffffff", 1))
			put(t, home, qwenAcme+"/new.md", "Newer.\n")
		}, nil, []string{rec + "  delivered"}, map[string]string{qwenInstalled: qwenAcmeRecord}},
		"taken out": {setup, gone, nil, nil, map[string]string{qwenInstalled: qwenAcmeRecord}},
		"made the run's own": {setup, func(t *testing.T, home string) {
			gone(t, home)
			put(t, home, qwenAcme+"/mine.md", "Mine.\n")
			put(t, home, qwenAcme+"/__pycache__/x.pyc", "x") // which no clear lists
		}, []string{qwenAcme + "/mine.md"}, nil, map[string]string{qwenInstalled: qwenAcmeRecord}},
		"one the setup wrote, fetched over": {own, func(t *testing.T, home string) {
			gone(t, home)
			fetched(t, home, qwenAcme, qwenAcmeRecord)
		}, []string{rec}, nil, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, b, home, last := box(t, tc.setups, nil)
			was := treeOf(t, filepath.Join(home, qwenAcme))
			tc.run(t, home)
			got, left := taken(t, r, b)
			if !slices.Equal(keysOf(got), tc.takes) || !slices.Equal(leftEntries(left), tc.said) {
				t.Errorf("the take hands back %q and leaves out %q, want %q and %q", keysOf(got), leftEntries(left), tc.takes, tc.said)
			}
			launchMemory(t, r, b, setOf(got), sandbox.MemorySetup{From: last})
			has := treeOf(t, filepath.Join(home, qwenAcme))
			if tc.then == nil && !maps.Equal(has, was) {
				t.Errorf("the next run has of it\n%v\nwant it as the setup left it\n%v", has, was)
			}
			for file, content := range tc.then {
				if len(has) != 1+len(tc.then) || readBoxFile(home, qwenAcme+"/"+file) != content {
					t.Errorf("the next run has of it %v, want the setup's record alone", has)
				}
			}
		})
	}

	for name, tc := range map[string]struct {
		setups func(home string)
		seats  map[string]string
	}{
		"the seat's from there too":        {setup, map[string]string{rec: qwenAcmeKept}},
		"the seat's from elsewhere":        {setup, map[string]string{rec: qwenFetchedFrom("https://example.com/other")}},
		"the seat's its own":               {setup, map[string]string{manifest: `{"name": "acme"}`, qwenAcme + "/mine.md": "Mine.\n"}},
		"the setup's its own":              {own, map[string]string{rec: qwenAcmeKept}},
		"the setup's its own, more of its": {own, map[string]string{rec: qwenAcmeKept, qwenAcme + "/mine.md": "Mine.\n"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			lone := t.TempDir()
			tc.setups(lone)
			r, b, home, last := box(t, tc.setups, tc.seats)
			want := treeOf(t, filepath.Join(lone, qwenAcme))
			for range 2 {
				if has := treeOf(t, filepath.Join(home, qwenAcme)); !maps.Equal(has, want) {
					t.Errorf("the run has\n%v\nwant the setup's alone\n%v", has, want)
				}
				if got, left := taken(t, r, b); len(got) != 0 || !left.Empty() {
					t.Errorf("the take hands back %v and leaves out %+v, want the seat's left as they are", keysOf(got), left)
				}
				last = launchMemory(t, r, b, setOfFiles(tc.seats), sandbox.MemorySetup{From: last})
			}
			gone(t, home)
			if got, left := taken(t, r, b); len(got) != 0 || !left.Empty() {
				t.Errorf("of a run that took the setup's out the take hands back %v and leaves out %+v", keysOf(got), left)
			}
		})
	}
}

// ONE THE SEAT HELD WITH ITS FILES AND HAS FROM SOMEWHERE NOW, AND THE OTHER WAY ROUND, IS WHAT THE RUN MADE OF IT,
// nothing of the first left in the set. Where two runs at once left both there, a launch lays the record alone, and the
// take hands back the end of the rest.
//
// Mutations, each red: hand back no removal of a file the harness's fetch replaced; lay a file of the seat's beside the
// record, or say nothing of it at the take.
func TestAFetchedOneAndOneOfTheSeatsOwnTakeEachOthersPlace(t *testing.T) {
	t.Parallel()
	const rec, manifest, doc = qwenAcme + "/" + qwenInstalled, qwenAcme + "/" + qwenManifest, qwenAcme + "/EXT.md"
	own := map[string]string{manifest: `{"name": "acme", "version": "1"}`, doc: "Mine.\n"}
	r, box, home := qwenFolderBox(t)
	last := launchMemory(t, r, box, setOfFiles(own), sandbox.MemorySetup{Made: true})
	if err := os.RemoveAll(filepath.Join(home, qwenAcme)); err != nil {
		t.Fatal(err)
	}
	fetched(t, home, qwenAcme, qwenAcmeRecord)
	got, left := taken(t, r, box)
	if !slices.Equal(keysOf(got), []string{rec, doc, manifest}) || !got[doc].Removed() || !got[manifest].Removed() || !left.Empty() {
		t.Fatalf("of one fetched in its place the take hands back %v and leaves out %+v, want the record and both files' end",
			keysOf(got), left)
	}
	launchMemory(t, r, box, setOf(got), sandbox.MemorySetup{From: last})
	if err := os.Remove(filepath.Join(home, rec)); err != nil {
		t.Fatal(err)
	}
	got, left = taken(t, r, box)
	if !got[rec].Removed() || got[doc].Captured == nil || got[manifest].Captured == nil ||
		got[qwenAcme+"/skills/x/SKILL.md"].Captured == nil {
		t.Errorf("of one the run made its own the take hands back %v and leaves out %+v, want its files and the record's end",
			keysOf(got), left)
	}

	r, box, home = qwenFolderBox(t)
	launchMemory(t, r, box, setOfFiles(map[string]string{rec: qwenAcmeKept, doc: "Mine.\n"}), sandbox.MemorySetup{Made: true})
	if has := treeOf(t, filepath.Join(home, qwenAcme)); len(has) != 2 {
		t.Errorf("the run has %v, want the record alone", has)
	}
	if got, left = taken(t, r, box); !slices.Equal(keysOf(got), []string{doc}) || !got[doc].Removed() || !left.Empty() {
		t.Errorf("the take hands back %v and leaves out %+v, want the end of the file beside the record", keysOf(got), left)
	}
}

// A BOX SET UP ANEW IS SHOWN NONE OF THE SEAT'S: a revert takes what was fetched with the rest, since the setup's
// steps may look at what stands there, and the next launch has it fetched again.
//
// Mutation: leave it there.
func TestARevertTakesWhatWasFetched(t *testing.T) {
	t.Parallel()
	r, box, home := qwenFolderBox(t)
	last := launchMemory(t, r, box, setOfFiles(map[string]string{qwenAcme + "/" + qwenInstalled: qwenAcmeKept}),
		sandbox.MemorySetup{Made: true})
	fetched(t, home, qwenAcme, qwenAcmeRecord)
	if _, err := r.RevertSetup(t.Context(), box, last); err != nil {
		t.Fatal(err)
	}
	if has := treeOf(t, filepath.Join(home, qwenAcme)); len(has) != 0 {
		t.Errorf("the setup's next steps find %v", keysOf(has))
	}
}
