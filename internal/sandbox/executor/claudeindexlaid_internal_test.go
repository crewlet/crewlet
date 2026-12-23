package executor

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// laidIndex is an index of n notes as a launch hands it over for a run: the
// stored one, and the file laid in another order, here the reverse.
func laidIndex(n int) (stored string, laid sandbox.HarnessMemoryFile) {
	var lines []string
	for i := range n {
		lines = append(lines, fmt.Sprintf("- [Note %03d](n%03d.md) — says %d\n", i, i, i))
	}
	stored = strings.Join(lines, "")
	for i, j := 0, len(lines)-1; i < j; i, j = i+1, j-1 {
		lines[i], lines[j] = lines[j], lines[i]
	}
	return stored, sandbox.HarnessMemoryFile{Path: cm + claudeMemoryIndex, Content: strings.Join(lines, ""),
		Stored: executorkeep.FileDigest(stored)}
}

// takenIndex is the index's change a take of box answers, and what the set holds
// once it is applied onto stored, of a run that ended by itself or not; the change is nil where the take names none.
func takenIndex(t *testing.T, r *Runner, box sandbox.Sandbox, stored string, ended bool) (*executorkeep.FileChange, string) {
	t.Helper()
	take, err := r.TakeMemory(t.Context(), box, nil, nil, ended)
	if err != nil {
		t.Fatalf("TakeMemory: %v", err)
	}
	return mergedIndex(t, take, cm+claudeMemoryIndex, stored)
}

// mergedIndex is [takenIndex] of the index at index in take.
func mergedIndex(t *testing.T, take sandbox.MemoryTake, index, stored string) (*executorkeep.FileChange, string) {
	t.Helper()
	changes := changesByPath(take)
	if c, ok := changes[filepath.Join(filepath.Dir(index), executorkeep.ClaudeIndexMore)]; ok {
		t.Fatalf("the take hands on the engine's own file: %+v", c)
	}
	change, ok := changes[index]
	if !ok {
		return nil, stored
	}
	m, err := executorkeep.MergeOn(executorkeep.ClaudeMemoryIndex, &stored, change.Base, change.Captured)
	if err != nil {
		t.Fatalf("the change does not merge: %v", err)
	}
	if m.Content == nil {
		return &change, ""
	}
	return &change, *m.Content
}

// A SEAT WITH THREE HUNDRED NOTES KEEPS THEM ALL: the box is given an index its
// harness loads whole and asks nobody to shorten, the rest beside it; a run that
// touched neither changes nothing, and one that saved a note leaves 301 lines
// stored, in the order they were stored in. What a run moves or drops of either
// file is that alone, and a file that is gone, one or both, drops nothing.
//
// Mutations, each red: lay the index in one file; take the second file as a
// note; take the first alone; read a file that is gone as emptied; keep no copy of
// it in the launch's record.
func TestASeatsLongIndexIsLaidInTwoFilesAndKeptAsOne(t *testing.T) {
	t.Parallel()
	const saved = "- [New](new.md) — [ENG] new\n"
	index := func(dir string) string { return filepath.Join(dir, claudeMemoryIndex) }
	more := func(dir string) string { return filepath.Join(dir, executorkeep.ClaudeIndexMore) }
	edit := func(t *testing.T, p, old, now string) {
		t.Helper()
		raw, err := os.ReadFile(p)
		if err != nil || !strings.Contains(string(raw), old) {
			t.Fatalf("%s does not hold %q (%v)", p, old, err)
		}
		if err = os.WriteFile(p, []byte(strings.Replace(string(raw), old, now, 1)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	const inFirst, inMore = "- [Note 299](n299.md) — says 299\n", "- [Note 000](n000.md) — says 0\n"
	for name, tc := range map[string]struct {
		run func(t *testing.T, dir string)
		// want is the stored index after the run, nil for one no take changes.
		want func(stored string) string
	}{
		"untouched": {run: func(*testing.T, string) {}},
		"a note saved": {
			run:  func(t *testing.T, dir string) { edit(t, index(dir), inFirst, inFirst+saved) },
			want: func(s string) string { return s + saved }},
		"a line dropped from each": {
			run:  func(t *testing.T, dir string) { edit(t, index(dir), inFirst, ""); edit(t, more(dir), inMore, "") },
			want: func(s string) string { return strings.Replace(strings.Replace(s, inFirst, "", 1), inMore, "", 1) }},
		"a line moved to the other file": {
			run: func(t *testing.T, dir string) {
				edit(t, index(dir), inFirst, "")
				edit(t, more(dir), inMore, inMore+inFirst)
			},
			want: func(s string) string { return s }},
		"the second file gone": {
			run: func(t *testing.T, dir string) {
				if err := os.Remove(more(dir)); err != nil {
					t.Fatal(err)
				}
			}},
		"both files gone": {
			run: func(t *testing.T, dir string) {
				for _, p := range []string{index(dir), more(dir)} {
					if err := os.Remove(p); err != nil {
						t.Fatal(err)
					}
				}
			}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, box, dir := memoryBox(t)
			stored, laid := laidIndex(300)
			launchClaudeMemory(t, r, box, &sandbox.HarnessMemory{Files: []sandbox.HarnessMemoryFile{laid}})
			if first := readBoxFile(dir, claudeMemoryIndex); strings.Count(first, "\n") != executorkeep.ClaudeIndexLines ||
				!strings.HasPrefix(first, inFirst) || !strings.Contains(readBoxFile(dir, executorkeep.ClaudeIndexMore), inMore) {
				t.Fatalf("MEMORY.md is laid %d lines, opening %.60q", strings.Count(first, "\n"), first)
			}
			tc.run(t, dir)
			change, got := takenIndex(t, r, box, stored, true)
			switch {
			case tc.want == nil && change != nil:
				t.Errorf("the take hands on a change of %d bytes, want none", change.Size)
			case tc.want != nil && change == nil:
				t.Error("the take hands on no change")
			case tc.want != nil && got != tc.want(stored):
				t.Errorf("the index is stored with %d lines, want %d as the run left them",
					strings.Count(got, "\n"), strings.Count(tc.want(stored), "\n"))
			}
		})
	}
}

// NO LINE WHOSE NOTE STANDS GOES WITH A FILE THAT IS GONE OR EMPTY, however the run
// ended and whether the index was laid in one file or two. A RUN THAT ENDED BY
// ITSELF takes a line out of a file that still holds some; one stopped as it wrote
// takes none, since a shell empties a file before it writes it, so what is cut
// short is what the run had not written yet. What it added or changed lands, and a
// note it deleted takes its line along.
//
// Mutations, each red: judge a stopped run's index as an ended one's, or an ended
// one's as a stopped one's; read an empty file of an ended run's as its word; keep
// the line a file stops inside; put back a line whose note is gone; read one of
// the two files alone; put none back in a file that is missing.
func TestOnlyARunThatEndedTakesALineOutOfItsIndex(t *testing.T) {
	t.Parallel()
	const newest, saved = "- [Note 299](n299.md) — says 299\n", "- [New](new.md) — new\n"
	remove := func(t *testing.T, dir string, names ...string) {
		t.Helper()
		for _, n := range names {
			if err := os.Remove(filepath.Join(dir, n)); err != nil {
				t.Fatal(err)
			}
		}
	}
	// cut leaves the file name of its bytes up to the first after, and add.
	cut := func(t *testing.T, dir, name, after, add string) {
		t.Helper()
		whole, _, ok := strings.Cut(readBoxFile(dir, name), after)
		if !ok {
			t.Fatalf("%s does not hold %q", name, after)
		}
		put(t, dir, name, whole+after+add)
	}
	same := func(s string) string { return s }
	const first, second = claudeMemoryIndex, executorkeep.ClaudeIndexMore
	for name, tc := range map[string]struct {
		notes int
		run   func(t *testing.T, dir string)
		want  func(stored string) string
		// ended is what is stored where the run ended by itself, nil where the
		// case says nothing of it.
		ended func(stored string) string
	}{
		"one file emptied":                    {3, func(t *testing.T, dir string) { put(t, dir, first, "") }, same, same},
		"one file missing":                    {3, func(t *testing.T, dir string) { remove(t, dir, first) }, same, same},
		"cut in the middle of a line's name":  {300, func(t *testing.T, dir string) { cut(t, dir, first, "- [Note 250](n2", "") }, same, nil},
		"cut in the middle of a line's words": {300, func(t *testing.T, dir string) { cut(t, dir, first, "(n250.md) — sa", "") }, same, nil},
		"cut inside a character": {300, func(t *testing.T, dir string) {
			cut(t, dir, first, "(n250.md) ", "\xe2\x80")
		}, same, nil},
		"the second cut":     {300, func(t *testing.T, dir string) { cut(t, dir, second, "(n050.md) — sa", "") }, same, nil},
		"the first emptied":  {300, func(t *testing.T, dir string) { put(t, dir, first, "") }, same, same},
		"the second emptied": {300, func(t *testing.T, dir string) { put(t, dir, second, "") }, same, same},
		"both missing":       {300, func(t *testing.T, dir string) { remove(t, dir, first, second) }, same, same},
		"a line taken out": {300, func(t *testing.T, dir string) { cut(t, dir, first, "(n250.md) — says 250\n", "") }, same,
			func(s string) string { // the pointer was cut with the rest of the file
				for i := 161; i < 250; i++ {
					s = strings.Replace(s, fmt.Sprintf("- [Note %03d](n%03d.md) — says %d\n", i, i, i), "", 1)
				}
				return s
			}},
		"a note saved, then the file cut": {300, func(t *testing.T, dir string) {
			put(t, dir, first, newest+saved+"- [Note 298](n29")
		}, func(s string) string { return s + saved }, nil},
		"a note deleted, then the file emptied": {300, func(t *testing.T, dir string) {
			remove(t, dir, "n299.md")
			put(t, dir, first, "")
		}, func(s string) string { return strings.Replace(s, newest, "", 1) },
			func(s string) string { return strings.Replace(s, newest, "", 1) }},
	} {
		for _, ended := range []bool{false, true} {
			want := tc.want
			if ended {
				want = tc.ended
			}
			if want == nil {
				continue
			}
			t.Run(fmt.Sprintf("%s, ended %v", name, ended), func(t *testing.T) {
				t.Parallel()
				r, box, dir := memoryBox(t)
				stored, laid := laidIndex(tc.notes)
				mem := &sandbox.HarnessMemory{Files: []sandbox.HarnessMemoryFile{laid}}
				for i := range tc.notes {
					mem.Files = append(mem.Files, sandbox.HarnessMemoryFile{Path: fmt.Sprintf("%sn%03d.md", cm, i), Content: "a note\n"})
				}
				launchClaudeMemory(t, r, box, mem)
				tc.run(t, dir)
				_, got := takenIndex(t, r, box, stored, ended)
				if want := want(stored); got != want {
					t.Errorf("the index is stored with %d lines, want %d", strings.Count(got, "\n"), strings.Count(want, "\n"))
				}
			})
		}
	}
}

// A LINE GOES ONLY WITH A NOTE THE TAKE REMOVES. A note stands by its path in the
// listing alone, whatever is known of its text, and one the launch did not restore,
// or the take cannot say is gone, stands too: its scope became a checkout, a link
// hides it, the harness keeps the memory where the launch does not put such a
// file, or the listing was cut short of it.
//
// Mutations, each red: ask for a note's text; take the line of one never restored;
// read a scope in a checkout as listed; judge a note without what a link holds,
// without what the launch put at the stated place, without the listing's end;
// pass over an index of a listing cut short.
func TestALineGoesOnlyWithANoteTheTakeRemoves(t *testing.T) {
	t.Parallel()
	const a, b, c = "- [A](a.md) — a\n", "- [B](b.md) — b\n", "- [C](c.md) — c\n"
	const team, gone = "- [T](team/t.md) — t\n- [U](team/u.md) — u\n", "- [Gone](gone.md) — its note was never stored\n"
	const agents = "- [Agents](agents.md) — ours\n- [Data](data.json) — figures\n"
	silent := map[string]func(t *testing.T, dir string){
		"emptied": func(t *testing.T, dir string) { put(t, dir, claudeMemoryIndex, "") },
		"missing": func(t *testing.T, dir string) {
			if err := os.Remove(filepath.Join(dir, claudeMemoryIndex)); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, tc := range map[string]struct {
		dir   string   // the index's, stored
		text  string   // the index, as stored
		notes []string // beside it, as stored
		at    string   // where in the home the harness keeps it, dir where ""
		run   func(t *testing.T, dir string)
		want  string
	}{
		"known by its path alone": {dir: claudeAutoMemoryStored, text: a + b + c + "- [Removed](r.md) — r\n" + gone,
			notes: []string{"a.md", "b.md", "c.md", "r.md"}, want: a + b + c + gone,
			run: func(t *testing.T, dir string) {
				put(t, dir, "b.md", strings.Repeat("x", executorkeep.HarnessFileMaxBytes+1))
				for _, n := range []string{"c.md", "r.md"} {
					if err := os.Remove(filepath.Join(dir, n)); err != nil {
						t.Fatal(err)
					}
				}
				link(t, "a.md", filepath.Join(dir, "c.md"))
			}},
		"its scope a checkout": {dir: claudeProjectAgentStored + "/reviewer", text: a + b + gone, notes: []string{"a.md", "b.md"},
			want: a + b + gone,
			run: func(t *testing.T, dir string) {
				if err := os.Mkdir(filepath.Join(filepath.Dir(dir), ".git"), 0o755); err != nil {
					t.Fatal(err)
				}
			}},
		"behind a link": {dir: claudeAutoMemoryStored, text: a + team, notes: []string{"a.md", "team/t.md", "team/u.md"}, want: a + team,
			run: func(t *testing.T, dir string) {
				elsewhere := filepath.Join(filepath.Dir(dir), "elsewhere")
				if err := os.Rename(filepath.Join(dir, "team"), elsewhere); err != nil {
					t.Fatal(err)
				}
				link(t, elsewhere, filepath.Join(dir, "team"))
			}},
		"not put at a stated place": {dir: claudeAutoMemoryStored, text: a + agents, notes: []string{"a.md", "agents.md", "data.json"},
			at: "notes", want: a + agents, run: func(*testing.T, string) {}},
	} {
		for how, silence := range silent {
			for _, ended := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s, %s, ended %v", name, how, ended), func(t *testing.T) {
					t.Parallel()
					r, box, _ := memoryBox(t)
					index := tc.dir + "/" + claudeMemoryIndex
					mem := memoryOfFiles(sandbox.HarnessMemoryFile{Path: index, Content: tc.text})
					for _, n := range tc.notes {
						mem.Files = append(mem.Files, sandbox.HarnessMemoryFile{Path: tc.dir + "/" + n, Content: "a note\n"})
					}
					dir := filepath.Join(PathsFor(box).Home, tc.dir)
					if tc.at != "" {
						dir = filepath.Join(PathsFor(box).Home, tc.at)
						saidAt(t, box, "~/"+tc.at+"/")
					}
					launchClaudeMemory(t, r, box, mem)
					if tc.at != "" {
						saidAt(t, box, "~/"+tc.at+"/")
					}
					if got := readBoxFile(dir, claudeMemoryIndex); got != tc.text {
						t.Fatalf("the premise: the launch laid\n%s", got)
					}
					tc.run(t, dir)
					silence(t, dir)
					take, err := r.TakeMemory(t.Context(), box, nil, nil, ended)
					if err != nil {
						t.Fatalf("TakeMemory: %v", err)
					}
					if _, got := mergedIndex(t, take, index, tc.text); got != tc.want {
						t.Errorf("the index is stored as\n%s\nwant\n%s", got, tc.want)
					}
				})
			}
		}
	}
	// cutShort is a find that ends early, short of MEMORY.md and the newest note.
	const cutShort = `find() { case " $* " in *" -print0 "*) command find "$@" | tr '\000' '\n' | ` +
		`grep -v -e '/MEMORY\.md$' -e '/n299\.md$' | tr '\n' '\000'; return 1 ;; esac; command find "$@"; }; eval "$2"`
	for _, ended := range []bool{false, true} {
		t.Run(fmt.Sprintf("its listing cut short, ended %v", ended), func(t *testing.T) {
			t.Parallel()
			r, box, dir := memoryBox(t)
			stored, laid := laidIndex(300)
			mem := memoryOfFiles(laid)
			for i := range 300 {
				mem.Files = append(mem.Files, sandbox.HarnessMemoryFile{Path: fmt.Sprintf("%sn%03d.md", cm, i), Content: "a note\n"})
			}
			launchClaudeMemory(t, r, box, mem)
			const saved = "- [New](new.md) — new\n"
			put(t, dir, executorkeep.ClaudeIndexMore, readBoxFile(dir, executorkeep.ClaudeIndexMore)+saved)
			take, err := r.TakeMemory(t.Context(), underShellBox{homeBox: asHomeBox(box), argv: []string{"sh", "-c", cutShort, "sh"}},
				nil, nil, ended)
			if err != nil {
				t.Fatalf("TakeMemory: %v", err)
			}
			if why := leftByPath(take)[claudeAutoMemoryStored]; why != executorkeep.LeftUnlisted {
				t.Fatalf("the premise: the scope is left out as %q, want %q", why, executorkeep.LeftUnlisted)
			}
			_, got := mergedIndex(t, take, cm+claudeMemoryIndex, stored)
			for line := range strings.Lines(stored + saved) {
				if !strings.Contains(got, line) {
					t.Fatalf("the index is stored with %d lines, short of %q", strings.Count(got, "\n"), line)
				}
			}
		})
	}
}

// OF A SCOPE THE TAKE READS NOTHING OF, or a first take's place, no index is made
// up. Mutation, red: put lines back where the launch laid none.
func TestAnIndexTheTakeDoesNotReadIsNotMadeUp(t *testing.T) {
	t.Parallel()
	row, _ := memoryOf(ClaudeCodeName)
	const index = cm + claudeMemoryIndex
	_, laid := laidIndex(300)
	first, rest := executorkeep.CutClaudeIndex(laid.Content)
	for _, ended := range []bool{false, true} {
		read := memoryRead{files: map[string]string{}}
		read.leftIndexes(row, memoryLaunch{First: map[string]string{index: first}, More: map[string]string{index: rest}}, ended,
			func(string) bool { return false }, func(string) bool { return true })
		if len(read.files) != 0 {
			t.Errorf("a scope not read gives an index of %d bytes, ended %v", len(read.files[index]), ended)
		}
	}
}

// WHAT A KILLED WRITE OF CLAUDE CODE'S OWN LEAVES BESIDE A NOTE IS NOBODY'S NOTE: the
// file it moves over the one it writes, and the one it rebuilds an index in.
// Mutation, red: declare neither name.
func TestAFileAKilledWriteLeftIsNoNote(t *testing.T) {
	t.Parallel()
	r, box, dir := memoryBox(t)
	_, laid := laidIndex(3)
	launchClaudeMemory(t, r, box, &sandbox.HarnessMemory{Files: []sandbox.HarnessMemoryFile{laid}})
	for _, name := range []string{"MEMORY.md.tmp.4242.9f3ac01b", "n001.md.tmp.4242.9f3ac01b", ".MEMORY.md.backfill-4242.tmp"} {
		put(t, dir, name, "half a no")
	}
	put(t, dir, "tmp.md", "a note\n")
	take, err := r.TakeMemory(t.Context(), box, nil, nil, false)
	if err != nil {
		t.Fatalf("TakeMemory: %v", err)
	}
	if got := changesByPath(take); len(got) != 1 || got[cm+"tmp.md"].Path == "" {
		t.Errorf("the take hands on %+v, want the one note", got)
	}
}

// AN INDEX A RUN NAMES A FILE IN TWICE MERGES BY LINE like any other: the same line
// again is none, another stands under the file's first, and what another run stored
// meanwhile lands beside it. Mutation, red: leave the second line where it is.
func TestAnIndexNamingAFileTwiceMergesByLine(t *testing.T) {
	t.Parallel()
	r, box, dir := memoryBox(t)
	stored, laid := laidIndex(3)
	launchClaudeMemory(t, r, box, &sandbox.HarnessMemory{Files: []sandbox.HarnessMemoryFile{laid}})
	const one, again = "- [Note 001](n001.md) — says 1\n", "- [Again](n001.md) — says it again\n"
	const theirs, saved = "- [Theirs](theirs.md) — another run's\n", "- [New](new.md) — new\n"
	put(t, dir, claudeMemoryIndex, laid.Content+one+again+saved)
	_, got := takenIndex(t, r, box, stored+theirs, true)
	// A new line is stored after the one it stood after in the run's order.
	want := strings.Replace(stored, one, saved+one+again, 1) + theirs
	if got != want {
		t.Errorf("the index is stored as\n%s\nwant\n%s", got, want)
	}
}

// A CHANGE THE INDEX'S FORMAT CANNOT SPLIT IS JUDGED ON THE COPY THE SET HOLDS,
// not on the order the box was given: a run that named a file by a name no key takes has its index
// merged whole, and on the box's own digest nobody's change would read as
// another's, the run's index lost. A person's removal of the file is asked the
// same. Mutations, each red: send the box's digest with the change; with the
// removal.
func TestAnIndexThatDoesNotSplitIsJudgedOnTheStoredCopy(t *testing.T) {
	t.Parallel()
	r, box, dir := memoryBox(t)
	stored, laid := laidIndex(3)
	mem := &sandbox.HarnessMemory{Files: []sandbox.HarnessMemoryFile{laid}}
	for i := range 3 {
		mem.Files = append(mem.Files, sandbox.HarnessMemoryFile{Path: fmt.Sprintf("%sn%03d.md", cm, i), Content: "a note\n"})
	}
	launchClaudeMemory(t, r, box, mem)
	put(t, dir, claudeMemoryIndex, laid.Content+"- [Odd](a,b.md) — odd\n")
	at := func() *executorkeep.FileBase {
		t.Helper()
		take, err := r.TakeMemory(t.Context(), box, nil, nil, true)
		if err != nil {
			t.Fatalf("TakeMemory: %v", err)
		}
		base := changesByPath(take)[cm+claudeMemoryIndex].Base
		if base == nil {
			t.Fatalf("the take hands on %+v, want the index's change", take.Changes)
		}
		return base
	}
	if base := at(); executorkeep.ChangedMeanwhile(executorkeep.FileDigest(stored), base.Digest, "the run's") {
		t.Error("the run's index reads as made on a copy somebody has replaced")
	}
	for _, name := range []string{claudeMemoryIndex, "n000.md", "n001.md", "n002.md"} { // its lines go with the notes
		if err := os.Remove(filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	if base := at(); base.Digest != executorkeep.FileDigest(stored) {
		t.Error("the removal names another copy than the stored one")
	}
}

// THE FILE BESIDE AN INDEX IS THE INDEX'S IN EVERY CASE, one the launch did not
// lay included: a run that shortens an index by moving lines there loses none.
// One the launch's config put there is the config's. Mutations, each red: join
// only what a launch laid; join a delivered file.
func TestAFileARunMakesBesideItsIndexIsTheIndexs(t *testing.T) {
	t.Parallel()
	r, box, dir := memoryBox(t)
	stored, laid := laidIndex(3)
	launchClaudeMemory(t, r, box, &sandbox.HarnessMemory{Files: []sandbox.HarnessMemoryFile{laid}})
	const moved = "- [Note 001](n001.md) — says 1\n"
	put(t, dir, claudeMemoryIndex, strings.Replace(laid.Content, moved, "", 1))
	put(t, dir, executorkeep.ClaudeIndexMore, moved)
	if _, got := takenIndex(t, r, box, stored, true); got != stored {
		t.Errorf("a line moved into a file of the run's own is stored as\n%s\nwant\n%s", got, stored)
	}

	read := memoryRead{files: map[string]string{cm + claudeMemoryIndex: laid.Content, cm + executorkeep.ClaudeIndexMore: "theirs\n"}}
	row, _ := memoryOf(ClaudeCodeName)
	read.joinIndexes(row, memoryLaunch{Delivered: map[string]string{cm + executorkeep.ClaudeIndexMore: "d"}})
	if read.files[cm+claudeMemoryIndex] != laid.Content || read.files[cm+executorkeep.ClaudeIndexMore] != "theirs\n" {
		t.Errorf("a file the launch's config put beside the index was joined to it: %q", read.files)
	}

	for name, unfit := range map[string]memoryRead{
		"too large": {files: map[string]string{cm + claudeMemoryIndex: laid.Content}, tooLarge: []string{cm + executorkeep.ClaudeIndexMore}},
		"unread":    {files: map[string]string{cm + claudeMemoryIndex: laid.Content}, unread: []string{cm + executorkeep.ClaudeIndexMore}},
		"too large together": {files: map[string]string{cm + claudeMemoryIndex: laid.Content,
			cm + executorkeep.ClaudeIndexMore: strings.Repeat("x", executorkeep.HarnessFileMaxBytes-10)}},
	} {
		unfit.joinIndexes(row, memoryLaunch{})
		if left := append(unfit.tooLarge, unfit.unread...); len(unfit.files) != 0 || len(left) != 1 || left[0] != cm+claudeMemoryIndex {
			t.Errorf("%s: the index reads as %d files and %q left, want it left whole", name, len(unfit.files), left)
		}
	}
}
