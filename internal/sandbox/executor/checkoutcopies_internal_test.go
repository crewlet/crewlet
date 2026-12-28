package executor

import (
	"bufio"
	"cmp"
	"crypto/sha256"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/prereqtest"
	"github.com/crewlet/crewlet/internal/shellword"
)

// copyRun is one box's run whose home links its Codex skills to a directory
// others link theirs to, its repository holding the skill `s`.
type copyRun struct {
	p    Paths
	work string
}

// copyRuns is a run for each of texts, its skill's own, over one directory,
// and that directory. No gate has run.
func copyRuns(t *testing.T, texts ...string) (string, []copyRun) {
	t.Helper()
	shared := filepath.Join(t.TempDir(), "dotfiles", "skills")
	if err := os.MkdirAll(shared, 0o700); err != nil {
		t.Fatal(err)
	}
	runs := make([]copyRun, len(texts))
	for i, text := range texts {
		p, work := codexRepoBox(t, map[string]string{"repo/.git/": "",
			"repo/.codex/skills/s/SKILL.md": "---\nname: s\ndescription: S.\n---\n" + text,
			"repo/.codex/skills/s/notes":    text, "repo/.codex/skills/s/sub/data": text})
		p.Box = fmt.Sprintf("box-%d", i)
		withNoteHelper(t, p)
		if err := os.Symlink(shared, p.CodexSkills()); err != nil {
			t.Fatal(err)
		}
		runs[i] = copyRun{p: p, work: work}
	}
	return shared, runs
}

// start is the run's gate, and what it said.
func (r copyRun) start(t *testing.T) string {
	t.Helper()
	said, _ := runCodexRepoGate(t, r.p, r.work, "")
	return said
}

// end is the run's end, or the next clear in its box.
func (r copyRun) end(t *testing.T) string {
	t.Helper()
	res := Codex{}.checkoutHome(r.p).restore() + " 2> " + shellword.Quote(r.work+"/said")
	runShell(t, r.work, res)
	return readAt(r.work + "/said")
}

// entry is the run's entry among the directory's holders.
func (r copyRun) entry() string {
	held := r.p.CodexRepoSkills()
	return readAt(held+heldTarget) + heldShared + ".d/" + readAt(held+heldToken)
}

// lapse has the run's entry last touched longer ago than a lease.
func (r copyRun) lapse(t *testing.T) {
	t.Helper()
	then := time.Now().Add(-(heldLapseSeconds + 60) * time.Second)
	if err := os.Chtimes(r.entry(), then, then); err != nil {
		t.Fatal(err)
	}
}

// left is every entry of the directory and beside it, less its parent's name.
func sharedCopiesLeft(t *testing.T, shared string) []string {
	t.Helper()
	var out []string
	for _, dir := range []string{shared, filepath.Dir(shared)} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if dir == shared || e.Name() != filepath.Base(shared) {
				out = append(out, e.Name())
			}
		}
	}
	return out
}

// A COPY SEVERAL RUNS USE STAYS UNTIL THE LAST OF THEM ENDS: a second run
// whose repository holds the same version uses the first's, says nothing, and
// still has it once the first ended; as the second ends, nothing is left.
//
// Mutations, each red: leave the second run's copy out; name no copy in its
// entry; take the copy out whoever holds it.
func TestASharedCopyIsJoinedAndKeptUntilItsLastRunEnds(t *testing.T) {
	t.Parallel()
	shared, runs := copyRuns(t, "ONE", "ONE")
	for i, r := range runs {
		if said := r.start(t); said != "" {
			t.Errorf("run %d's launch said %q", i, said)
		}
	}
	whole := func(when string) {
		if md, data := readAt(shared+"/repo:s/SKILL.md"), readAt(shared+"/repo:s/sub/data"); !strings.HasSuffix(md, "ONE\n") || data != "ONE" {
			t.Errorf("%s the copy holds %q and %q, want it whole", when, md, data)
		}
	}
	whole("with both runs live")
	runs[0].end(t)
	whole("once the first run ended")
	if said := runs[1].end(t); said != "" {
		t.Errorf("the last run's end said %q", said)
	}
	if left := sharedCopiesLeft(t, shared); len(left) != 0 {
		t.Errorf("after the last run's end %q are left", left)
	}
}

// copyListOf is a copy's list, of no version a run brings, of each kind and
// path (`f SKILL.md`, `d sub`), a file's followed by its text.
func copyListOf(entries ...string) string {
	list := "copy " + strings.Repeat("0", 64) + "\n"
	for i := 0; i < len(entries); i++ {
		kind, rel, _ := strings.Cut(entries[i], " ")
		if kind != "d" {
			i++
			kind += fmt.Sprintf(" %x", sha256.Sum256([]byte(entries[i])))
		}
		list += kind + " " + rel + "\n"
	}
	return list + "end\n"
}

// ANOTHER VERSION A LIVE RUN USES IS NEVER REPLACED: the run whose repository
// holds another text under the name goes without its copy, and says so; the
// next run after the first's end lands its own.
//
// Mutations, each red: replace the copy whoever holds it; join it whatever
// its version.
func TestASharedCopyOfAnotherVersionLeavesTheRunsOut(t *testing.T) {
	t.Parallel()
	shared, runs := copyRuns(t, "ONE", "TWO")
	runs[0].start(t)
	if said := runs[1].start(t); !strings.Contains(said, "another run in this home uses another version of repo:s") {
		t.Errorf("the second run's launch said %q, want its copy left out for another version in use", said)
	}
	if got := readAt(shared + "/repo:s/sub/data"); got != "ONE" {
		t.Errorf("the copy the first run uses holds %q", got)
	}
	runs[1].end(t)
	if got := readAt(shared + "/repo:s/sub/data"); got != "ONE" {
		t.Errorf("after the other run's end the copy holds %q, want the first run's", got)
	}
	runs[0].end(t)
	if said := runs[1].start(t); said != "" || readAt(shared+"/repo:s/sub/data") != "TWO" {
		t.Errorf("the next run said %q and its copy holds %q, want its own", said, readAt(shared+"/repo:s/sub/data"))
	}
}

// A COPY SOMEBODY CHANGED IS NO LONGER ITS VERSION: a run bringing the version
// its list names goes without its copy while another uses the changed one,
// rather than work from text its repository does not hold.
//
// Mutations, each red: go by the list's version without reading what landed; say it
// is another version.
func TestASharedCopySomebodyChangedIsNotJoined(t *testing.T) {
	t.Parallel()
	shared, runs := copyRuns(t, "ONE", "ONE")
	runs[0].start(t)
	putAt(t, shared+"/repo:s/sub/data", "CHANGED")
	if said := runs[1].start(t); !strings.Contains(said, "another run in this home uses the copy of repo:s, a file of which was changed since") {
		t.Errorf("the second run's launch said %q, want its copy left out", said)
	}
	if got := readAt(shared + "/repo:s/sub/data"); got != "CHANGED" {
		t.Errorf("the copy the first run uses holds %q, want it as it was changed", got)
	}
}

// A KILLED RUN'S COPY IS TAKEN OVER ONCE ITS LEASE LAPSED, though its records
// still stand on this host: another version replaces it, the same is joined,
// and a copy only the dead run used goes, whatever its name, at a launch and
// at a run's end alike.
//
// Mutations, each red: take a dead run's records for a live run's; replace no
// copy; look over the run's own names alone.
func TestAKilledRunsSharedCopyIsTakenOver(t *testing.T) {
	t.Parallel()
	for _, text := range []string{"ONE", "TWO"} {
		shared, runs := copyRuns(t, "ONE", text)
		for _, name := range []string{"HEAD", "index", "refs/heads/main"} {
			putAt(t, runs[0].work+"/other/.git/"+name, readAt(runs[0].work+"/repo/.git/"+name))
		}
		putAt(t, runs[0].work+"/other/.codex/skills/o/SKILL.md", "---\nname: o\ndescription: O.\n---\n")
		runs[0].start(t)
		if readAt(shared+"/other:o/SKILL.md") == "" {
			t.Fatal("the first run copied no skill of its other repository, so this case shows nothing")
		}
		runs[0].lapse(t)
		if said := runs[1].start(t); said != "" {
			t.Errorf("%s: the launch after a killed run said %q", text, said)
		}
		if got := readAt(shared + "/repo:s/sub/data"); got != text {
			t.Errorf("%s: the copy holds %q, want the live run's", text, got)
		}
		if _, err := os.Lstat(shared + "/other:o"); !os.IsNotExist(err) {
			t.Errorf("%s: the copy only the killed run used is left (%v)", text, err)
		}
		if runs[0].end(t); readAt(shared+"/repo:s/sub/data") != text {
			t.Errorf("%s: the clear of the killed run's box took the live run's copy", text)
		}
		runs[1].end(t)
		if left := sharedCopiesLeft(t, shared); len(left) != 0 {
			t.Errorf("%s: after the last run's end %q are left", text, left)
		}
	}
}

// A RUN'S SECOND END LEAVES THE NEXT RUN'S COPIES AS THEY ARE: a script ends its
// copies once its harness stopped, and again as it exits, by when a run of another
// box may hold the same names, the text the same or its own. That run's copies,
// their lists and its entry stay byte for byte, and nothing is said or left locked,
// though its records are at the path the first's were, as in every box; what a dead
// run left goes, as at any end. Under every shell a box may run.
//
// Mutations, each red: tell a run's entry by its records' path alone; take a copy
// out whoever holds it.
func TestASecondEndLeavesTheNextRunsSharedCopies(t *testing.T) {
	t.Parallel()
	for _, sh := range boxShellsAndTools(t) {
		for name, c := range map[string]struct {
			next string // the next run's text
			dead bool   // whether a killed run left a copy too
		}{"the same text": {next: "ONE"}, "another text": {next: "TWO"}, "beside a dead run's": {next: "TWO", dead: true}} {
			t.Run(sh.name+", "+name, func(t *testing.T) {
				t.Parallel()
				shared, runs := copyRuns(t, "ONE", c.next, c.next)
				first, next, dead := runs[0], runs[1], runs[2]
				first.start(t)
				q := shellword.Quote
				again := q(first.work + "/again")
				script := "cd " + q(first.work) + " || exit 1; put() { " + Codex{}.checkoutHome(first.p).restore() + " < /dev/null; }; " +
					"trap " + q("put 2> "+again+" || echo failed >> "+again) + " EXIT; put 2> " + q(first.work+"/said") + " && echo ended; read -r x || :"
				argv := append(slices.Clone(sh.argv), "-c", script)
				cmd := exec.CommandContext(t.Context(), argv[0], argv[1:]...) //nolint:gosec // a shell of this machine's
				hold, err := cmd.StdinPipe()
				if err != nil {
					t.Fatal(err)
				}
				told, err := cmd.StdoutPipe()
				if err != nil {
					t.Fatal(err)
				}
				if err = cmd.Start(); err != nil {
					t.Fatal(err)
				}
				out := bufio.NewReader(told)
				if line, err := out.ReadString('\n'); err != nil || line != "ended\n" {
					t.Fatalf("the first end answered %q (%v) and said %q", line, err, readAt(first.work+"/said"))
				}
				if left := sharedCopiesLeft(t, shared); len(left) != 0 {
					t.Fatalf("after the first end %q are left, so this case shows nothing", left)
				}
				if c.dead {
					for _, file := range []string{"HEAD", "index", "refs/heads/main"} {
						putAt(t, dead.work+"/other/.git/"+file, readAt(dead.work+"/repo/.git/"+file))
					}
					putAt(t, dead.work+"/other/.codex/skills/o/SKILL.md", "---\nname: o\ndescription: O.\n---\n")
					dead.start(t)
				}
				if said := next.start(t); said != "" || readAt(shared+"/repo:s/sub/data") != c.next {
					t.Fatalf("the next run's launch said %q and its copy holds %q", said, readAt(shared+"/repo:s/sub/data"))
				}
				entry := strings.Split(readAt(next.entry()), "\n")
				if len(entry) < 5 || entry[2] != next.p.Box || entry[3] != next.p.CodexRepoSkills() {
					t.Fatalf("the next run's entry reads %q, want its box and its records' path", entry)
				}
				entry[3] = first.p.CodexRepoSkills()
				putAt(t, next.entry(), strings.Join(entry, "\n"))
				want := copyTree(t, filepath.Dir(shared))
				if c.dead {
					at := filepath.Base(shared)
					for _, gone := range []string{at + "/other:o/SKILL.md", at + copyLists + "/other:o",
						at + heldShared + ".d/" + filepath.Base(dead.entry())} {
						if want[gone] == "" {
							t.Fatalf("the dead run left no %s, so this case shows nothing: %q", gone, want)
						}
						delete(want, gone)
					}
					maps.DeleteFunc(want, func(path, _ string) bool { return strings.HasPrefix(path, at+"/other:o/") })
					dead.lapse(t)
				}
				if err = hold.Close(); err != nil {
					t.Fatal(err)
				}
				if _, err = io.Copy(io.Discard, out); err != nil {
					t.Fatal(err)
				}
				if err = cmd.Wait(); err != nil {
					t.Errorf("the script failed: %v", err)
				}
				if said := readAt(first.work+"/said") + readAt(first.work+"/again"); said != "" {
					t.Errorf("the ends said %q", said)
				}
				if _, err = os.Lstat(first.work + "/again"); err != nil {
					t.Errorf("the second end never ran: %v", err)
				}
				if got := copyTree(t, filepath.Dir(shared)); !maps.Equal(got, want) {
					t.Errorf("after the second end the directory and beside it hold %q, want %q", got, want)
				}
				if _, err = os.Lstat(shared + "/other:o"); !os.IsNotExist(err) {
					t.Errorf("the dead run's copy is left (%v)", err)
				}
			})
		}
	}
}

// A PERSON'S DIRECTORY IS THEIRS WHATEVER IT HOLDS: one of a copy's name, and
// one they copied a run's copy to, its marker with it, stay byte for byte
// through a run's launch and end, and the run says the copy whose name they
// took is left out.
//
// Mutation: know a copy by its marker, and it goes red.
func TestAPersonsDirectoryLikeASharedCopyIsUntouched(t *testing.T) {
	t.Parallel()
	shared, runs := copyRuns(t, "ONE", "ONE")
	runs[0].start(t)
	if !strings.Contains(readAt(shared+"/repo:s/.crewlet-copy"), "goes when no run uses it any more") {
		t.Errorf("the copy's marker reads %q, want it to say whose the copy is", readAt(shared+"/repo:s/.crewlet-copy"))
	}
	mine := copyTree(t, shared+"/repo:s")
	if err := os.CopyFS(shared+"/mine", os.DirFS(shared+"/repo:s")); err != nil {
		t.Fatal(err)
	}
	runs[0].end(t)
	if err := os.CopyFS(shared+"/repo:s", os.DirFS(shared+"/mine")); err != nil {
		t.Fatal(err)
	}
	if said := runs[1].start(t); !strings.Contains(said, "the home's skills hold repo:s already") {
		t.Errorf("the launch said %q, want the copy left out", said)
	}
	runs[1].end(t)
	for _, name := range []string{"mine", "repo:s"} {
		if got := copyTree(t, shared+"/"+name); len(got) == 0 || !maps.Equal(got, mine) {
			t.Errorf("the person's %s holds %q after the runs, want %q", name, got, mine)
		}
	}
}

// copyTree is every file under dir, by its path there, with its text.
func copyTree(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := map[string]string{}
	if err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		files[rel] = readAt(path)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return files
}

// copyRest is the list of a directory whose copy went and left what no run
// landed, dirs naming the copy's own directories that hold some of it.
func copyRest(dirs ...string) string {
	list := "copy -\n"
	for _, dir := range dirs {
		list += "d " + dir + "\n"
	}
	return list + "end\n"
}

// unheld is a copy's list without the line that says who held it.
func unheld(list string) string {
	return strings.Join(slices.DeleteFunc(strings.SplitAfter(list, "\n"), func(line string) bool { return strings.HasPrefix(line, "h ") }), "")
}

// WHAT NO RUN LANDED IN A COPY STAYS, with the directories it is in, when the
// copy is taken out by its last run's end or replaced for another version, and
// it is said; what landed goes, or gives way to the new version.
//
// Mutations, each red: take the directory out whole; leave the list as it was.
func TestAFileSomebodyPutInASharedCopyStays(t *testing.T) {
	t.Parallel()
	for _, replaced := range []bool{false, true} {
		shared, runs := copyRuns(t, "ONE", "TWO")
		runs[0].start(t)
		copied, list := shared+"/repo:s", shared+copyLists+"/repo:s"
		putAt(t, copied+"/sub/mine", "MINE")
		var said, data string
		if replaced {
			runs[0].lapse(t)
			said, data = runs[1].start(t), "TWO"
		} else {
			said = runs[0].end(t)
		}
		if !strings.Contains(said, "holds files that did not come with the skill") {
			t.Errorf("replaced %v: it said %q, want what stays named", replaced, said)
		}
		if got := readAt(copied + "/sub/mine"); got != "MINE" {
			t.Errorf("replaced %v: the file put there reads %q", replaced, got)
		}
		if got := readAt(copied + "/sub/data"); got != data {
			t.Errorf("replaced %v: the landed file reads %q, want %q", replaced, got, data)
		}
		if got := readAt(copied + "/SKILL.md"); (got != "") != replaced {
			t.Errorf("replaced %v: SKILL.md reads %q", replaced, got)
		}
		if got := unheld(readAt(list)); got == "" || (got == copyRest("sub")) == replaced {
			t.Errorf("replaced %v: the copy's list reads %q", replaced, got)
		}
	}
}

// asideName is what a file changed to text is set aside as, beside it.
func asideName(file, text string) string {
	return fmt.Sprintf("%s.changed-%x", file, sha256.Sum256([]byte(text)))[:len(file)+len(".changed-")+8]
}

// A SKILL'S FILE A RUN CHANGED IS SET ASIDE, AND THE REPOSITORY'S OWN IS USED
// AGAIN: it stays as it is when the copy goes, and the next copy, of the same
// version or another, moves it aside and lands whole, saying so that once.
// A changed SKILL.md is moved aside as the copy goes already. The runs after it land
// around what was set aside, which no list names. While a live run uses the changed copy another run
// goes without, as [TestASharedCopySomebodyChangedIsNotJoined] has it.
//
// Mutations, each red: leave the skill out for a changed file; land over it; have
// the list a copy leaves name its directories alone; say it at every launch;
// leave a changed SKILL.md in its place as the copy goes.
func TestAFileARunChangedIsSetAsideAndTheRepositorysOwnUsedAgain(t *testing.T) {
	t.Parallel()
	for _, file := range []string{"SKILL.md", "sub/data"} {
		for _, next := range []string{"ONE", "TWO"} {
			t.Run(file+" before "+next, func(t *testing.T) {
				t.Parallel()
				shared, runs := copyRuns(t, "ONE", next)
				copied, aside := shared+"/repo:s", asideName(file, "CHANGED")
				runs[0].start(t)
				putAt(t, copied+"/"+file, "CHANGED")
				setAside := copied + "/" + file + " is not as the repository has it, so it is set aside as " + filepath.Base(aside)
				asEnds, between := 0, file
				if file == "SKILL.md" {
					asEnds, between = 1, aside
				}
				if said := runs[0].end(t); strings.Count(said, copied+" holds files") != 1 || !strings.Contains(said, "changed since") ||
					strings.Count(said, setAside) != asEnds {
					t.Errorf("the run's end said %q, want what stays named", said)
				}
				if said := runs[0].end(t); said != "" {
					t.Errorf("a second end said %q", said)
				}
				if got := copyTree(t, copied); !maps.Equal(got, map[string]string{between: "CHANGED"}) {
					t.Fatalf("between the runs the directory holds %q, want %s alone", got, between)
				}
				for i := range 3 {
					said := runs[1].start(t)
					if first := i == 0 && asEnds == 0; first != strings.Contains(said, setAside+" ") || strings.Count(said, "\n") != map[bool]int{true: 1}[first] {
						t.Errorf("launch %d said %q, want a file set aside said once, as it is", i, said)
					}
					got := copyTree(t, copied)
					if len(got) != 5 || got[aside] != "CHANGED" || got["sub/data"] != next || got["notes"] != next ||
						!strings.HasSuffix(got["SKILL.md"], "\n"+next+"\n") {
						t.Errorf("launch %d: the copy holds %q, want it whole beside %s", i, got, aside)
					}
					if list := readAt(shared + copyLists + "/repo:s"); strings.Contains(list, ".changed-") {
						t.Errorf("launch %d: the list names what was set aside: %q", i, list)
					}
					runs[1].end(t)
					if got := copyTree(t, copied); !maps.Equal(got, map[string]string{aside: "CHANGED"}) {
						t.Errorf("after run %d the directory holds %q, want what was set aside alone", i, got)
					}
				}
			})
		}
	}
}

// A CHANGED SKILL.md IS SET ASIDE AS ITS COPY GOES, UNDER EVERY SHELL A BOX MAY
// RUN, by the name a landing gives it: the same text there already is one file, a
// name another text has gives way to a longer one, and where neither is free it
// stays, listed for the next landing, no failure. One in a directory of the skill's
// goes alike.
//
// Mutations, each red: leave it in its place; leave one in a directory; put it over another text; move it
// into a directory of its name; count what stays for a failure.
func TestAChangedSkillFileIsSetAsideAsItsCopyGoes(t *testing.T) {
	t.Parallel()
	short := asideName("SKILL.md", "CHANGED")
	whole := fmt.Sprintf("SKILL.md.changed-%x", sha256.Sum256([]byte("CHANGED")))
	for _, sh := range boxShellsAndTools(t) {
		for name, c := range map[string]struct{ there, want map[string]string }{
			"nothing there":          {want: map[string]string{short: "CHANGED"}},
			"the same text there":    {map[string]string{short: "CHANGED"}, map[string]string{short: "CHANGED"}},
			"another text there":     {map[string]string{short: "ANOTHER"}, map[string]string{short: "ANOTHER", whole: "CHANGED"}},
			"a directory there":      {map[string]string{short + "/x": "X"}, map[string]string{short + "/x": "X", whole: "CHANGED"}},
			"another at either name": {map[string]string{short: "A", whole: "B"}, map[string]string{short: "A", whole: "B", "SKILL.md": "CHANGED"}},
			"in a directory":         {map[string]string{"sub/" + short: "ANOTHER"}, map[string]string{"sub/" + short: "ANOTHER", "sub/" + whole: "CHANGED"}},
		} {
			shared, file := t.TempDir()+"/skills", "SKILL.md"
			if name == "in a directory" {
				file = "sub/" + file
			}
			copied := shared + "/repo:s"
			putAt(t, copied+"/"+file, "CHANGED")
			putAt(t, copied+"/notes", "N")
			for path, text := range c.there {
				putAt(t, copied+"/"+path, text)
			}
			putAt(t, shared+copyLists+"/repo:s", copyListOf("f "+file, "S", "f notes", "N"))
			putAt(t, shared+heldShared+".lock", "held")
			argv := append(slices.Clone(sh.argv), "-c", copyGoneShell(), "crewlet-copies", shared, "repo:s", "held")
			out, err := exec.CommandContext(t.Context(), argv[0], argv[1:]...).CombinedOutput() //nolint:gosec // a shell of this machine's
			if err != nil {
				t.Errorf("%s, %s: the removal failed: %v\n%s", sh.name, name, err, out)
			}
			if got := copyTree(t, copied); !maps.Equal(got, c.want) {
				t.Errorf("%s, %s: the directory holds %q, want %q", sh.name, name, got, c.want)
			}
			stays := c.want["SKILL.md"] != ""
			if listed := strings.Contains(readAt(shared+copyLists+"/repo:s"), " SKILL.md\n"); listed != stays {
				t.Errorf("%s, %s: what is left is listed as %q", sh.name, name, readAt(shared+copyLists+"/repo:s"))
			}
		}
	}
}

// A LIST NAMES NOTHING OUTSIDE ITS COPY, whoever wrote it: a path that climbs
// out of the copy, begins at the root, is not written plainly or passes a link
// is left alone, file and directory alike, and named, while what is the copy's
// own goes; the checksums are right, so nothing else stands in the way. Under
// every shell a box may run.
//
// Mutations, each red: take a path with `..`; take one through a link.
func TestACopysListLeadsNowhereElse(t *testing.T) {
	t.Parallel()
	for _, sh := range boxShellsAndTools(t) {
		root, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		shared := root + "/skills"
		copied := shared + "/repo:s"
		kept := map[string]string{"victim": "V", "out/data": "V", "skills/repo:s/extra": "V"}
		for path, text := range kept {
			putAt(t, root+"/"+path, text)
		}
		for _, dir := range []string{"/empty", "/out/empty"} {
			if err := os.Mkdir(root+dir, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		putAt(t, copied+"/SKILL.md", "S")
		putAt(t, copied+"/sub/data", "D")
		link(t, root+"/out", copied+"/linked")
		foreign := []string{"../../victim", root + "/victim", "sub/../../../victim", "linked/data", "./extra", "../../empty", "linked/empty"}
		entries := []string{"f SKILL.md", "S", "d sub", "f sub/data", "D"}
		for _, rel := range foreign {
			if strings.HasSuffix(rel, "empty") {
				entries = append(entries, "d "+rel)
			} else {
				entries = append(entries, "f "+rel, "V")
			}
		}
		putAt(t, shared+copyLists+"/repo:s", copyListOf(entries...))
		putAt(t, shared+heldShared+".lock", "held")
		argv := append(slices.Clone(sh.argv), "-c", copyGoneShell(), "crewlet-copies", shared, "repo:s", "held")
		out, err := exec.CommandContext(t.Context(), argv[0], argv[1:]...).CombinedOutput() //nolint:gosec // a shell of this machine's
		if err != nil {
			t.Errorf("%s: the removal failed: %v\n%s", sh.name, err, out)
		}
		for _, rel := range foreign {
			if n := strings.Count(string(out), " names "+rel+", "); n != 1 {
				t.Errorf("%s: %s is named %d times, want once:\n%s", sh.name, rel, n, out)
			}
		}
		for path, text := range kept {
			if got := readAt(root + "/" + path); got != text {
				t.Errorf("%s: %s, none of the copy's, reads %q", sh.name, path, got)
			}
		}
		for _, dir := range []string{"/empty", "/out/empty"} {
			if _, err := os.Lstat(root + dir); err != nil {
				t.Errorf("%s: a directory that is none of the copy's went: %v", sh.name, err)
			}
		}
		for _, own := range []string{"SKILL.md", "sub"} {
			if _, err := os.Lstat(copied + "/" + own); !os.IsNotExist(err) {
				t.Errorf("%s: the copy's own %s is left (%v)", sh.name, own, err)
			}
		}
	}
}

// A COPY WHOSE LIST IS LOST OR DAMAGED COUNTS AS A PERSON'S: it stays byte for
// byte, a run bringing its name goes without, saying why, and the end that
// gives it up says so once and never again, of a deleted list nothing.
//
// Mutations, each red: go by what a damaged list still names; say it at every
// end.
func TestASharedCopyWhoseListIsDamagedStays(t *testing.T) {
	t.Parallel()
	for name, damage := range map[string]func(t *testing.T, list string){
		"deleted": nil,
		"empty":   func(t *testing.T, list string) { putAt(t, list, "") },
		"cut short": func(t *testing.T, list string) {
			whole := readAt(list)
			putAt(t, list, whole[:len(whole)-len("end\n")])
		},
		"without its first line": func(t *testing.T, list string) {
			_, rest, _ := strings.Cut(readAt(list), "\n")
			putAt(t, list, rest)
		},
		"a line garbled": func(t *testing.T, list string) {
			putAt(t, list, strings.Replace(readAt(list), "\nd sub\n", "\nsub\n", 1))
		},
		"a link": func(t *testing.T, list string) {
			own := filepath.Dir(filepath.Dir(list)) + "/own"
			putAt(t, own, readAt(list))
			if err := os.Remove(list); err != nil {
				t.Fatal(err)
			}
			link(t, own, list)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			shared, runs := copyRuns(t, "ONE", "ONE")
			copied, list := shared+"/repo:s", shared+copyLists+"/repo:s"
			runs[0].start(t)
			was, want, times := copyTree(t, copied), "is damaged", 1
			if damage == nil {
				want, times = "hold repo:s already", 0
				if err := os.Remove(list); err != nil {
					t.Fatal(err)
				}
			} else {
				damage(t, list)
			}
			if said := runs[1].start(t); !strings.Contains(said, want) {
				t.Errorf("a launch beside the copy's run said %q, want its own left out: %s", said, want)
			}
			runs[1].end(t)
			for i, n := range []int{times, 0} {
				if said := runs[0].end(t); strings.Count(said, "damaged") != n {
					t.Errorf("end %d said %q, want the list called damaged %d times", i, said, n)
				}
			}
			if said := runs[1].start(t); !strings.Contains(said, "hold repo:s already") {
				t.Errorf("the next launch said %q, want its copy left out", said)
			}
			runs[1].end(t)
			if got := copyTree(t, copied); len(got) == 0 || !maps.Equal(got, was) {
				t.Errorf("the copy holds %q, want it as it was, %q", got, was)
			}
		})
	}
}

// A REMOVAL CUT SHORT IS FINISHED BY WHOEVER COMES NEXT, another box's clear
// too: the copy's list still names all of it, as it goes last.
//
// Mutation: take the list out before the files, and it goes red.
func TestARemovalCutShortIsFinishedFromTheList(t *testing.T) {
	t.Parallel()
	shared, runs := copyRuns(t, "ONE", "ONE")
	copied, list := shared+"/repo:s", shared+copyLists+"/repo:s"
	runs[0].start(t)
	was := readAt(list)
	rm := prereqtest.OnPath(t, "rm", "the case runs the box's script", "install rm")
	tools := t.TempDir()
	putAt(t, tools+"/rm", "#!/bin/sh\nfor a; do [ \"$a\" != ./notes ] || { kill -9 $PPID; exit 1; }; done\nexec "+shellword.Quote(rm)+" \"$@\"\n")
	if err := os.Chmod(tools+"/rm", 0o700); err != nil { //nolint:gosec // a program the case runs
		t.Fatal(err)
	}
	runShell(t, runs[0].work, "PATH="+shellword.Quote(tools)+":$PATH; export PATH; "+Codex{}.checkoutHome(runs[0].p).restore()+" 2> /dev/null || :")
	if readAt(copied+"/SKILL.md") != "" || readAt(copied+"/notes") != "ONE" {
		t.Fatalf("the removal was not cut short: the copy holds %q", copyTree(t, copied))
	}
	if got := readAt(list); got != was {
		t.Errorf("the list of a copy half gone reads %q, want all of it, %q", got, was)
	}
	runs[1].end(t)
	if left := sharedCopiesLeft(t, shared); len(left) != 0 {
		t.Errorf("after another box's clear %q are left", left)
	}
}

// WITH NOTHING TO TELL A CHECKSUM BY NO COPY IS REMOVED, and the end that gives
// them up says so once, however many copies and files they are, and no later
// one again; any of the programs a box may have takes them out.
//
// Mutations, each red: go on without a program; say it for each copy; say it at every
// end; know sha256sum alone.
func TestSharedCopiesStayWhereNoProgramTellsAChecksum(t *testing.T) {
	t.Parallel()
	shared, runs := copyRuns(t, "ONE")
	r := runs[0]
	putAt(t, r.work+"/repo/.codex/skills/t/SKILL.md", "---\nname: t\ndescription: T.\n---\n")
	r.start(t)
	was := copyTree(t, shared)
	if was["repo:s/notes"] != "ONE" || was["repo:t/SKILL.md"] == "" {
		t.Fatalf("the launch copied %q, want both skills", was)
	}
	const none = "command -v no-such-program"
	without := func(script string, programs ...string) string {
		for _, program := range programs {
			if !strings.Contains(script, "command -v "+program+" ") {
				t.Fatalf("the run's end looks for no %s, so this case shows nothing", program)
			}
			script = strings.ReplaceAll(script, "command -v "+program+" ", none+" ")
		}
		return script
	}
	end := Codex{}.checkoutHome(r.p).restore()
	for i, times := range []int{1, 0} {
		runShell(t, r.work, without(end, "sha256sum", "shasum")+" 2> "+shellword.Quote(r.work+"/said"))
		if said := readAt(r.work + "/said"); strings.Count(said, "\n") != times || strings.Count(said, copySumless) != times {
			t.Errorf("end %d said %q, want it said %d times", i, said, times)
		}
	}
	if got := copyTree(t, shared); !maps.Equal(got, was) {
		t.Errorf("the copies hold %q, want them whole", got)
	}
	tools := t.TempDir()
	putAt(t, tools+"/shasum", "#!/bin/sh\n[ \"$*\" = '-a 256' ] && exec sha256sum\n")
	if err := os.Chmod(tools+"/shasum", 0o700); err != nil { //nolint:gosec // a program the case runs
		t.Fatal(err)
	}
	runShell(t, r.work, "PATH="+shellword.Quote(tools)+":$PATH; export PATH; "+without(end, "sha256sum"))
	if left := sharedCopiesLeft(t, shared); len(left) != 0 {
		t.Errorf("after an end with shasum %q are left", left)
	}
}

// A SKILL WHOSE SCRIPT LEFT A FILE IS THERE FOR THE NEXT RUN, and what it left
// with it, run after run, in a box's own home as in a shared directory.
//
// Mutations, each red: drop the list with the copy; land into a directory
// that holds anything as if it were a person's.
func TestASkillThatLeftAFileIsThereForTheNextRun(t *testing.T) {
	t.Parallel()
	shared, runs := copyRuns(t, "ONE")
	copied := shared + "/repo:s"
	for i := range 3 {
		if said := runs[0].start(t); said != "" {
			t.Errorf("launch %d said %q", i, said)
		}
		if md, data := readAt(copied+"/SKILL.md"), readAt(copied+"/sub/data"); !strings.HasSuffix(md, "ONE\n") || data != "ONE" {
			t.Errorf("launch %d: the copy holds %q and %q, want it whole", i, md, data)
		}
		if i == 0 {
			putAt(t, copied+"/__pycache__/s.pyc", "CACHE")
			putAt(t, copied+"/sub/__pycache__/d.pyc", "DEEP")
		}
		runs[0].end(t)
		want := map[string]string{"__pycache__/s.pyc": "CACHE", "sub/__pycache__/d.pyc": "DEEP"}
		if got := copyTree(t, copied); !maps.Equal(got, want) {
			t.Errorf("after run %d the directory holds %q, want what its script added alone", i, got)
		}
	}
}

// A LANDING KILLED ANYWHERE AFTER ITS LIST WAS WRITTEN IS KNOWN FOR A COPY'S,
// one into nothing and one of a newer version into what an earlier copy left
// alike: a run of the same version finishes it while the killed run still
// counts as live; past that a launch takes out what landed and lands its own,
// of whatever version, and an end alone takes it out. What nobody landed stays.
//
// Mutations, each red: start the same version over; take what landed for a
// person's.
func TestAKilledLandingIsFinishedOrTakenOut(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		next     string // the next run's text, "" for the killed run's box's clear alone
		finished bool
		landed   bool // whether any of it had, SKILL.md and notes not having
		into     bool // whether an earlier copy left a file there
	}{
		"finished":                                 {next: "ONE", finished: true, landed: true, into: true},
		"landed afresh":                            {next: "ONE", landed: true, into: true},
		"for another version":                      {next: "TWO", landed: true, into: true},
		"taken out by a clear":                     {landed: true, into: true},
		"first landing, listed alone, finished":    {next: "ONE", finished: true},
		"first landing, listed alone, afresh":      {next: "ONE"},
		"first landing, listed alone, another":     {next: "TWO"},
		"first landing, listed alone, cleared":     {},
		"newer version, listed alone, finished":    {next: "ONE", finished: true, into: true},
		"newer version, listed alone, afresh":      {next: "ONE", into: true},
		"newer version, listed alone, for another": {next: "TWO", into: true},
		"newer version, listed alone, cleared":     {into: true},
	} {
		shared, runs := copyRuns(t, "ONE", c.next)
		copied, cache := shared+"/repo:s", ""
		runs[0].start(t)
		late := []string{"SKILL.md", "notes"} // what had not landed yet
		if !c.landed {
			late = []string{""}
		}
		for _, rel := range late {
			if err := os.RemoveAll(copied + "/" + rel); err != nil {
				t.Fatal(err)
			}
		}
		if c.into {
			cache = "CACHE"
			putAt(t, copied+"/__pycache__/s.pyc", cache)
		}
		was, err := os.Lstat(copied + "/sub/data")
		if (err == nil) != c.landed {
			t.Fatalf("%s: the premise: sub/data landed: %v", name, err)
		}
		if !c.finished {
			runs[0].lapse(t)
		}
		if c.next == "" {
			runs[0].end(t)
		} else if said := runs[1].start(t); !strings.Contains(said, "holds files that did not come") && said != "" || c.finished && said != "" {
			t.Errorf("%s: the next launch said %q", name, said)
		}
		if got, notes := readAt(copied+"/sub/data"), readAt(copied+"/notes"); got != c.next || notes != c.next {
			t.Errorf("%s: the copy holds %q and %q, want %q", name, got, notes, c.next)
		}
		if got := readAt(copied + "/SKILL.md"); !strings.HasSuffix(strings.TrimSpace(got), c.next) || (got == "") != (c.next == "") {
			t.Errorf("%s: SKILL.md reads %q", name, got)
		}
		if now, err := os.Lstat(copied + "/sub/data"); c.finished && c.landed && (err != nil || !os.SameFile(was, now)) {
			t.Errorf("%s: the file that had landed was landed again (%v)", name, err)
		}
		if got := readAt(copied + "/__pycache__/s.pyc"); got != cache {
			t.Errorf("%s: what nobody landed reads %q, want %q", name, got, cache)
		}
		if c.next == "" && !c.into {
			if left := sharedCopiesLeft(t, shared); len(left) != 0 {
				t.Errorf("%s: after the clear %q are left", name, left)
			}
		}
	}
}

// TWO RUNS LANDING AT ONCE INTO WHAT A COPY LEFT BOTH HAVE IT WHOLE, saying
// nothing: one lands it under the directory's lock, and the other, waiting for
// that lock, joins it.
//
// Mutation: let go of the lock before the landing, and it goes red.
func TestTwoRunsLandingAtOnceBothHaveTheSharedCopy(t *testing.T) {
	t.Parallel()
	shared, runs := copyRuns(t, "ONE", "ONE")
	copied := shared + "/repo:s"
	putAt(t, shared+copyLists+"/repo:s", copyRest())
	putAt(t, copied+"/__pycache__/s.pyc", "CACHE")
	script := ""
	for i, r := range runs {
		script += "( " + codexRepoGateScript(t, r.p, r.work) + fmt.Sprintf("\n) 2> %s & p%d=$!\n", shellword.Quote(r.work+"/said"), i)
	}
	runShell(t, runs[0].work, script+"wait $p0 && wait $p1")
	for i, r := range runs {
		if said := readAt(r.work + "/said"); said != "" {
			t.Errorf("run %d said %q", i, said)
		}
		if !slices.Contains(strings.Split(readAt(r.entry()), "\n"), "n:repo:s") {
			t.Errorf("run %d's entry does not name the copy: %q", i, readAt(r.entry()))
		}
	}
	got := copyTree(t, copied)
	if !strings.HasSuffix(got["SKILL.md"], "ONE\n") || got["sub/data"] != "ONE" || got["notes"] != "ONE" || got["__pycache__/s.pyc"] != "CACHE" {
		t.Errorf("the copy holds %q, want it whole around what was there", got)
	}
}

// A DIRECTORY WHOSE LOCK STAYS ANOTHER RUN'S PAST THE LAUNCH'S WAIT TAKES NO
// COPY AND LOSES NONE: the skill is left out, said, and what stood there, a dead
// run's copy that the launch would have replaced included, stands as it was.
// The lock is taken, and the run found dead, once the gate looked the directory
// over for itself; the wait is the lock's own shell's, cut short in the launch's
// config.
//
// Mutation: go on without the lock once the wait is over, and it goes red.
func TestASharedDirectoryStillLockedAfterTheWaitIsLeftAsItWas(t *testing.T) {
	t.Parallel()
	shared, runs := copyRuns(t, "ONE", "TWO")
	runs[0].start(t)
	lock := shared + heldShared + ".lock"
	was, beside := copyTree(t, shared), append(sharedCopiesLeft(t, shared), filepath.Base(lock))
	const looked = `: > "$rw" && ` // the gate's step after its own look
	script := codexRepoGateScript(t, runs[1].p, runs[1].work)
	if n := strings.Count(script, looked); n != 1 {
		t.Fatalf("the gate begins the run's list %d times, want once", n)
	}
	script = strings.Replace(script, looked, "printf another > "+shellword.Quote(lock)+" && touch -t 200001010000 "+
		shellword.Quote(runs[0].entry())+" || exit 1\n"+looked, 1)
	config, bound := readAt(runs[1].p.CodexCheckoutLaunch()), fmt.Sprintf("-lt %d ]", heldLockGiveUp)
	if n := strings.Count(config, bound); n != 1 {
		t.Fatalf("the launch's config bounds the wait %d times, want once", n)
	}
	putAt(t, runs[1].p.CodexCheckoutLaunch(), strings.Replace(config, bound, "-lt 1 ]", 1))
	runShell(t, runs[1].work, "( "+script+"\n) 2> "+shellword.Quote(runs[1].work+"/said"))
	if said := readAt(runs[1].work + "/said"); !strings.Contains(said, "is left out") || !strings.Contains(said, lock+" stayed taken") {
		t.Errorf("the launch said %q, want the skill left out for the lock", said)
	}
	if got := copyTree(t, shared); !maps.Equal(got, was) {
		t.Errorf("the directory holds %q, want it as it was, %q", got, was)
	}
	if got := sharedCopiesLeft(t, shared); !slices.Equal(got, beside) {
		t.Errorf("in the directory and beside it stand %q, want %q", got, beside)
	}
	if got := readAt(lock); got != "another" {
		t.Errorf("the other run's lock reads %q", got)
	}
}

// A DIRECTORY OF A PERSON'S WHERE A FILE WOULD LAND LEAVES THE SKILL OUT, said,
// with nothing of it landed beside theirs.
//
// Mutation: take the place for landed already, and it goes red.
func TestAPersonsDirectoryWhereASharedCopysFileWouldLandLeavesItOut(t *testing.T) {
	t.Parallel()
	shared, runs := copyRuns(t, "ONE")
	copied := shared + "/repo:s"
	want := map[string]string{"sub/data/mine": "MINE"}
	putAt(t, copied+"/sub/data/mine", "MINE")
	putAt(t, shared+copyLists+"/repo:s", copyRest())
	if said := runs[0].start(t); !strings.Contains(said, "hold repo:s/sub/data, which no run copied there") {
		t.Errorf("the launch said %q, want the skill left out naming the directory", said)
	}
	if got := copyTree(t, copied); !maps.Equal(got, want) {
		t.Errorf("the directory holds %q, want it as it was", got)
	}
	if runs[0].end(t); readAt(copied+"/sub/data/mine") != "MINE" {
		t.Error("the run's end took the person's file")
	}
}

// A FILE A SKILL'S SCRIPT MADE THAT THE REPOSITORY TRACKS SINCE KEEPS NO SKILL OUT:
// the same text is the copy's own, and goes with it; another is set aside, said
// once, and the repository's own is used.
//
// Mutations, each red: leave the skill out for a file no list names; set the same
// text aside.
func TestAFileTheRepositoryTracksSinceKeepsNoSkillOut(t *testing.T) {
	t.Parallel()
	for _, tracked := range []string{"LEARNT", "LEARNT, AND MORE"} {
		shared, runs := copyRuns(t, "ONE")
		r, copied, want := runs[0], shared+"/repo:s", map[string]string{}
		if tracked != "LEARNT" {
			want[asideName("lessons.md", "LEARNT")] = "LEARNT"
		}
		r.start(t)
		putAt(t, copied+"/lessons.md", "LEARNT")
		r.end(t)
		putAt(t, r.work+"/repo/.codex/skills/s/lessons.md", tracked)
		for i := range 2 {
			if said := r.start(t); strings.Count(said, " set aside as ") != max(len(want)-i, 0) || strings.Contains(said, "left out") {
				t.Errorf("%s: launch %d said %q", tracked, i, said)
			}
			if md, own := readAt(copied+"/SKILL.md"), readAt(copied+"/lessons.md"); !strings.HasSuffix(md, "ONE\n") || own != tracked {
				t.Errorf("%s: launch %d: the copy holds %q and %q, want it whole", tracked, i, md, own)
			}
			r.end(t)
			if len(want) == 0 {
				if left := sharedCopiesLeft(t, shared); len(left) != 0 {
					t.Fatalf("%s: after run %d %q are left, want nothing", tracked, i, left)
				}
			} else if got := copyTree(t, copied); !maps.Equal(got, want) {
				t.Errorf("%s: after run %d the directory holds %q, want %q", tracked, i, got, want)
			}
		}
	}
}

// A CHECKOUT CLONED AFTER THE LEASE LAPSED LOSES NO COPY: the hook's firing that
// copies its skills finds the run's entry gone, and takes back what the run
// had with it, so its entry names both.
//
// Mutation: have the firing's fresh entry name its own copies alone, and it
// goes red.
func TestAFiringPastTheLeaseTakesTheRunsSharedCopiesBack(t *testing.T) {
	t.Parallel()
	shared, runs := copyRuns(t, "ONE", "ONE")
	r := runs[0]
	r.start(t)
	r.lapse(t)
	runs[1].start(t)
	runs[1].end(t)
	for _, name := range []string{"HEAD", "index", "refs/heads/main"} {
		putAt(t, r.work+"/cloned/.git/"+name, readAt(r.work+"/repo/.git/"+name))
	}
	putAt(t, r.work+"/cloned/.codex/skills/c/SKILL.md", "---\nname: c\ndescription: C.\n---\n")
	q := shellword.Quote
	runShell(t, r.work, `printf '{"tool_name":"Bash"}' | `+q(r.p.CodexNoteHelper())+" -adapter codex-nested -config "+
		q(Codex{}.checkoutHome(r.p).state+"/nested.json"))
	for _, name := range []string{"repo:s", "cloned:c"} {
		if readAt(shared+"/"+name+"/SKILL.md") == "" {
			t.Errorf("after the firing the run has no copy %s", name)
		}
		if !slices.Contains(strings.Split(readAt(r.entry()), "\n"), "n:"+name) {
			t.Errorf("after the firing the run's entry does not name %s: %q", name, readAt(r.entry()))
		}
	}
}

// back is the run's script finding its entry gone, as it wakes ([heldRefresh]).
func (r copyRun) back(t *testing.T) {
	t.Helper()
	runShell(t, r.work, `{ IFS= read -r p; IFS= read -r c; } < `+shellword.Quote(r.p.CodexRepoSkills()+copyRetake)+
		` && "$p" -adapter copies-retake -config "$c"`)
}

// A RUN WHOSE MACHINE SLEPT KEEPS THE CHANGES IT MADE TO ITS COPIED SKILL: past its
// lease, whatever other runs did meanwhile, its copy is whole again as it wakes and
// its changed file in place, but where the copy's list does not say that this run
// alone ever held this version of it. Then the file is set aside and the
// repository's own is used, or the copy is another's and lost to the run, said.
//
// Mutations, each red: keep the change of a copy many held, of one whose list names
// no holder, or of another version's; keep none; let the holder's line go, or not
// name the version, as a copy is taken out.
func TestARunWhoseMachineSleptKeepsWhatItChanged(t *testing.T) {
	t.Parallel()
	const mine, aside, lost = "in place", "set aside", "another run's"
	edit := func(shared string, change func(list, holder string) string) {
		at := shared + copyLists + "/repo:s"
		list := readAt(at)
		for line := range strings.Lines(list) {
			if strings.HasPrefix(line, "h ") {
				putAt(t, at, change(list, line))
			}
		}
	}
	change := func(shared string) { putAt(t, shared+"/repo:s/notes", "CHANGED") }
	for name, c := range map[string]struct {
		// asleep is what happens from a's change on: b brings another skill, and d
		// the same in the version it is given; awake, what happened before it.
		awake, asleep func(shared string, a, b, d copyRun)
		version, want string // d's; what becomes of the change
		stands        string // the text of the skill's own file, the repository's by default
	}{
		"nobody came": {asleep: func(string, copyRun, copyRun, copyRun) {}, want: mine},
		"another run dropped its entry": {awake: func(_ string, _, b, _ copyRun) { b.start(t) },
			asleep: func(_ string, _, b, _ copyRun) { b.back(t) }, want: mine},
		"another run launched": {asleep: func(_ string, _, b, _ copyRun) { b.start(t) }, want: mine},
		"another run ended": {awake: func(_ string, _, b, _ copyRun) { b.start(t) },
			asleep: func(_ string, _, b, _ copyRun) { b.end(t) }, want: mine},
		"another live run uses it": {awake: func(_ string, _, _, d copyRun) { d.start(t) },
			asleep: func(_ string, _, b, _ copyRun) { b.start(t) }, want: lost, stands: "CHANGED"},
		"another version landed and stands": {asleep: func(_ string, _, _, d copyRun) { d.start(t) }, version: "TWO", want: lost, stands: "TWO"},
		"another version landed and went":   {asleep: func(_ string, _, _, d copyRun) { d.start(t); d.end(t) }, version: "TWO", want: aside},
		"a run that came and went had joined it": {awake: func(_ string, _, _, d copyRun) { d.start(t); d.end(t) },
			asleep: func(_ string, _, b, _ copyRun) { b.start(t) }, want: aside},
		"a run that landed it since was killed": {asleep: func(shared string, _, b, d copyRun) {
			d.start(t)
			putAt(t, shared+"/repo:s/notes", "THEIRS")
			d.lapse(t)
			b.start(t)
		}, want: aside},
		"its list names no holder": {asleep: func(shared string, _, b, _ copyRun) {
			b.start(t)
			edit(shared, func(list, holder string) string { return strings.Replace(list, holder, "", 1) })
		}, want: aside},
		"its holder's line is broken": {asleep: func(shared string, _, b, _ copyRun) {
			b.start(t)
			edit(shared, func(list, holder string) string { return strings.Replace(list, holder, holder[:10]+"\n", 1) })
		}, want: aside},
		"its list names two holders": {asleep: func(shared string, _, b, _ copyRun) {
			b.start(t)
			edit(shared, func(list, holder string) string { return strings.Replace(list, holder, holder+holder, 1) })
		}, want: aside},
		"its holder held another version": {asleep: func(shared string, _, b, _ copyRun) {
			b.start(t)
			edit(shared, func(list, holder string) string {
				return strings.Replace(list, holder, holder[:len("h ")+24]+" "+strings.Repeat("0", 64)+"\n", 1)
			})
		}, want: aside},
		"a landing was killed as it recorded another": {asleep: func(shared string, _, b, _ copyRun) {
			b.start(t)
			edit(shared, func(list, holder string) string { return strings.Replace(list, holder, "h shared\n", 1) })
		}, want: aside},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			shared, runs := copyRuns(t, "ONE", "ONE", cmp.Or(c.version, "ONE"))
			a, b, d := runs[0], runs[1], runs[2]
			if err := os.Rename(b.work+"/repo", b.work+"/other"); err != nil { // so its skill is another
				t.Fatal(err)
			}
			a.start(t)
			if c.awake != nil {
				c.awake(shared, a, b, d)
			}
			change(shared)
			a.lapse(t)
			c.asleep(shared, a, b, d)
			if _, err := os.Lstat(a.entry()); os.IsNotExist(err) == (name == "nobody came") {
				t.Fatalf("the entry of the run that slept reads %v, so this case shows nothing", err)
			}
			a.back(t)
			got, said := copyTree(t, shared+"/repo:s"), readAt(Codex{}.checkoutHome(a.p).skipped())
			want := map[string]string{mine: "CHANGED", aside: "ONE", lost: c.stands}[c.want]
			if got["notes"] != want || got["sub/data"] != cmp.Or(c.version, "ONE") && c.want == lost || c.want != lost && (got["sub/data"] != "ONE" || !strings.HasSuffix(got["SKILL.md"], "ONE\n")) {
				t.Errorf("as the run woke the copy holds %q, want its change %s and the rest whole", got, c.want)
			}
			if there := got[asideName("notes", "CHANGED")] == "CHANGED"; there != (got["notes"] != "CHANGED") {
				t.Errorf("what the run changed is set aside: %v, beside %q", there, got["notes"])
			}
			// What the run that landed another version set aside, that run said.
			if quiet := c.want == mine || c.want == aside && c.version != ""; (said == "") != quiet || strings.Contains(said, "is lost to it") != (c.want == lost) {
				t.Errorf("the run says %q of a change %s", said, c.want)
			}
			if named := slices.Contains(strings.Split(readAt(a.entry()), "\n"), "n:repo:s"); named != (c.want != lost) {
				t.Errorf("the run's entry names the copy: %v", named)
			}
			if c.want == mine { // what it changed is still told from what landed, and its box's next run is another
				if a.start(t); readAt(shared+"/repo:s/notes") != "ONE" || readAt(shared+"/repo:s/"+asideName("notes", "CHANGED")) != "CHANGED" {
					t.Errorf("its box's next run has %q, want the repository's own and the change set aside", copyTree(t, shared+"/repo:s"))
				}
			}
		})
	}
}

// WHO HELD A COPY STAYS ON RECORD WITH WHAT IS LEFT OF IT, UNDER EVERY SHELL A BOX
// MAY RUN: another run's launch takes out the copy of one that slept but for the file
// it changed, and the list then names that file, with the holder's line as it was.
// The run finds itself alone by it and its change in place as it wakes, or many.
//
// Mutations, each red: let the line go; take a list that holds one for a damaged one.
func TestWhoHeldACopyStaysWithWhatIsLeftOfIt(t *testing.T) {
	t.Parallel()
	for _, sh := range boxShellsAndTools(t) {
		for _, joined := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, joined %v", sh.name, joined), func(t *testing.T) {
				t.Parallel()
				shared, runs := copyRuns(t, "ONE", "ONE", "ONE")
				a, b := runs[0], runs[1]
				if err := os.Rename(b.work+"/repo", b.work+"/other"); err != nil { // so its skill is another
					t.Fatal(err)
				}
				if a.start(t); joined {
					runs[2].start(t)
					runs[2].end(t)
				}
				holder := "h shared\n"
				if !joined {
					first, _, _ := strings.Cut(readAt(shared+copyLists+"/repo:s"), "\n")
					holder = "h " + readAt(a.p.CodexRepoSkills()+heldToken) + strings.TrimPrefix(first, "copy") + "\n"
				}
				putAt(t, shared+"/repo:s/notes", "CHANGED")
				a.lapse(t)
				argv := append(slices.Clone(sh.argv), scriptFile(t, codexRepoGateScript(t, b.p, b.work)))
				if out, err := exec.CommandContext(t.Context(), argv[0], argv[1:]...).CombinedOutput(); err != nil { //nolint:gosec // a shell of this machine's
					t.Fatalf("the other run's launch failed: %v\n%s", err, out)
				}
				if got := copyTree(t, shared+"/repo:s"); !maps.Equal(got, map[string]string{"notes": "CHANGED"}) {
					t.Fatalf("the launch left %q of the copy, want the changed file alone", got)
				}
				want := "copy -\n" + holder + fmt.Sprintf("f %x notes\nend\n", sha256.Sum256([]byte("ONE")))
				if got := readAt(shared + copyLists + "/repo:s"); got != want {
					t.Errorf("the list of what is left reads %q, want %q", got, want)
				}
				a.back(t)
				if got := readAt(shared + "/repo:s/notes"); (got == "CHANGED") == joined || readAt(shared+"/repo:s/sub/data") != "ONE" {
					t.Errorf("as the run woke the copy holds %q", copyTree(t, shared+"/repo:s"))
				}
			})
		}
	}
}

// A MOUNT OF ITS OWN KEEPS ITS COPIES: a skills directory that is a mount point
// may be another box's under another path, whose records are not seen here, so
// a run's end takes out no copy there.
//
// Mutation: look over a directory whatever it is, and it goes red.
func TestACopyInADirectoryMountedOnItsOwnIsLeft(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"skills", "my skills"} {
		p, work := codexRepoBox(t, nil)
		shared := filepath.Join(t.TempDir(), name)
		putAt(t, shared+"/repo:s/SKILL.md", "ONE")
		putAt(t, shared+copyLists+"/repo:s", copyListOf("f SKILL.md", "ONE"))
		if err := os.Symlink(shared, p.CodexSkills()); err != nil {
			t.Fatal(err)
		}
		end := Codex{}.checkoutHome(p).restore()
		if !strings.Contains(end, mountTable) {
			t.Fatal("the run's end reads no mounts, so this case shows nothing")
		}
		table := work + "/mounts"
		putAt(t, table, "1 0 8:1 / / rw - ext4 a rw\n2 1 8:1 /s "+strings.ReplaceAll(shared, " ", `\040`)+" rw - ext4 a rw\n")
		runShell(t, work, strings.ReplaceAll(end, mountTable, table))
		if got := readAt(shared + "/repo:s/SKILL.md"); got != "ONE" {
			t.Errorf("%s: a run's end left %q of a copy in a directory mounted on its own", name, got)
		}
		if runShell(t, work, end); readAt(shared+"/repo:s/SKILL.md") != "" {
			t.Errorf("%s: a run's end left a copy no run holds in a directory that is no mount", name)
		}
	}
}

// A RUN THAT STOOD STILL PAST ITS LEASE TAKES ITS COPIES BACK at its script's
// next touch: made again as it was where the name is free, joined where the
// same version stands, and otherwise lost to it, said in the run's skip log.
//
// Mutations, each red: only touch the entry; hold the name without the copy;
// say nothing of a copy lost.
func TestARunThatStoodStillTakesItsSharedCopiesBack(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		other, data, lost string
		changed           bool
	}{
		"the name is free":              {data: "ONE"},
		"the same version stands there": {other: "ONE", data: "ONE"},
		"another version stands there":  {other: "TWO", data: "TWO", lost: "another run in this home uses another version of repo:s"},
		"its source changed since":      {changed: true, lost: "changed since it was copied"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			shared, runs := copyRuns(t, "ONE", c.other)
			r := runs[0]
			r.start(t)
			r.lapse(t)
			if runs[1].start(t); c.other == "" {
				runs[1].end(t)
			}
			if _, err := os.Lstat(r.entry()); !os.IsNotExist(err) {
				t.Fatalf("the lapsed run's entry still stands (%v), so this case shows nothing", err)
			}
			if c.changed {
				putAt(t, r.work+"/repo/.codex/skills/s/sub/data", "THREE")
			}
			q := shellword.Quote
			done := `[ -e ` + q(r.entry()) + ` ]`
			if c.lost != "" {
				done += ` && [ -s ` + q(Codex{}.checkoutHome(r.p).skipped()) + ` ]`
			} else {
				done += ` && grep -qx n:repo:s ` + q(r.entry()) + ` && [ -e ` + q(shared+"/repo:s/sub/data") + ` ]`
			}
			runShell(t, r.work, heldRefresh(r.p)+`i=0; until { `+done+`; } 2> /dev/null || [ "$i" -ge 300 ]; do sleep 0.1; i=$((i+1)); done; [ "$i" -lt 300 ]`)
			if got := readAt(shared + "/repo:s/sub/data"); got != c.data {
				t.Errorf("the copy holds %q, want %q", got, c.data)
			}
			if got := readAt(Codex{}.checkoutHome(r.p).skipped()); !strings.Contains(got, c.lost) || (c.lost == "") != (got == "") {
				t.Errorf("the run's skip log holds %q, want %q", got, c.lost)
			}
			if held := slices.Contains(strings.Split(readAt(r.entry()), "\n"), "n:repo:s"); held != (c.lost == "") {
				t.Errorf("the run's entry names the copy: %v", held)
			}
		})
	}
}
