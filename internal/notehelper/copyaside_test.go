package main

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// changedCopy is a copy `repo:s` of SKILL.md, a and sub/b built to land, its
// list, and what an earlier copy left where it lands: each of files, by its text,
// changed since it landed. No lock is held.
func changedCopy(t *testing.T, files map[string]string) (spec checkoutSpec, built string, list copyList) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	spec = checkoutSpec{Skills: filepath.Join(root, "skills"), Share: standInShare(filepath.Join(root, "state"))}
	built = filepath.Join(root, "built")
	for rel, text := range map[string]string{"SKILL.md": "SKILL", "a": "A", "sub/b": "B"} {
		writeAt(t, filepath.Join(built, rel), text)
	}
	if list, err = markCopy(built); err != nil {
		t.Fatal(err)
	}
	was := copyList{lines: []string{"d sub"}}
	for rel, text := range files {
		writeAt(t, filepath.Join(spec.Skills, "repo:s", rel), text)
		was.lines = append(was.lines, "f "+strings.Repeat("0", 64)+" "+rel)
	}
	writeAt(t, filepath.Join(spec.Skills+copyLists, "repo:s"), was.text())
	return spec, built, list
}

func writeAt(t *testing.T, path, text string) {
	t.Helper()
	if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o700), os.WriteFile(path, []byte(text), 0o600)); err != nil {
		t.Fatal(err)
	}
}

// asideOf is the name rel's text is set aside under, by n digits of its SHA-256.
func asideOf(rel, text string, n int) string {
	return rel + changedMark + fmt.Sprintf("%x", sha256.Sum256([]byte(text)))[:n]
}

// A LANDING MAY BE KILLED AT ANY STEP, one that sets files aside and one into
// nothing, by one rename or, where the filesystem knows none that replaces
// nothing, entry by entry: SKILL.md lands last, and the next landing finds each
// changed file at its place or aside, once and whole, and lands the copy whole
// around them, one that landed meanwhile not taken for changed. The list says many
// runs held the copy for as long as a changed file is in its place, so neither the
// killed run nor the one that held it before keeps one. Not parallel: it stands in
// for renameCopy.
//
// Mutations, each red: go by the list alone for what landed; keep an earlier copy's
// line for a file; leave a skill out where no such rename is known; land SKILL.md in
// its turn; name the landing run, or the earlier one, until all are aside.
func TestALandingKilledAtAnyStepIsFinished(t *testing.T) {
	t.Cleanup(func() { renameCopy = renameNoReplace })
	const earlier = "eeeeeeeeeeeeeeeeeeeeeeee" // the run that held the copy before
	for name, c := range map[string]struct {
		changed map[string]string
		einval  bool
		steps   int // the calls of a landing whole: a file's each, or the directory's
	}{
		"into nothing":                       {steps: 1},
		"into nothing, entry by entry":       {einval: true, steps: 5},
		"around changed files":               {changed: map[string]string{"SKILL.md": "MINE", "sub/b": "MINE TOO"}, steps: 6},
		"around changed files, by links too": {changed: map[string]string{"SKILL.md": "MINE", "sub/b": "MINE TOO"}, einval: true, steps: 6},
	} {
		want := map[string]string{"SKILL.md": "SKILL", "a": "A", "sub/b": "B", copyMark: copyMarkText}
		for rel, text := range c.changed {
			want[asideOf(rel, text, 8)] = text
		}
		move := func(from, to string) error {
			if c.einval {
				return &os.LinkError{Op: "rename", Old: from, New: to, Err: syscall.EINVAL}
			}
			return renameNoReplace(from, to)
		}
		// changing is whether a changed file is in its place, which the list says many hold.
		changing := func(held *heldCopies, when string) (is bool) {
			now, err := held.readList("repo:s")
			for rel, text := range c.changed {
				if raw, _ := os.ReadFile(filepath.Join(held.dir, "repo:s", rel)); string(raw) == text {
					if is = true; err != nil || now.holder != heldByMany {
						t.Errorf("%s: %s, the changed %s in its place, the holder reads %q (%v), want %q", name, when, rel, now.holder, err, heldByMany)
					}
				}
			}
			return is
		}
		for i := range c.steps * 4 {
			step, moved, slept := i/4, i%2 == 1, i/2%2 == 1 // slept: the earlier run lands next, not the killed one
			when := fmt.Sprintf("killed at step %d, moved %v, the earlier run next %v", step, moved, slept)
			spec, built, list := changedCopy(t, c.changed)
			if c.changed == nil {
				if err := os.RemoveAll(spec.Skills + copyLists); err != nil {
					t.Fatal(err)
				}
			} else {
				at := filepath.Join(spec.Skills+copyLists, "repo:s")
				was, err := readList(at)
				if err != nil {
					t.Fatal(err)
				}
				was.holder = earlier + " " + list.sum
				writeAt(t, at, was.text())
			}
			again := filepath.Join(filepath.Dir(built), "again")
			if err := os.CopyFS(again, os.DirFS(built)); err != nil {
				t.Fatal(err)
			}
			held, err := holdCopies(t.Context(), filepath.Dir(built), spec, 0)
			if err != nil {
				t.Fatal(err)
			}
			at := 0
			renameCopy = func(from, to string) error {
				changing(held, when+", as "+filepath.Base(from)+" moves")
				if at++; at-1 != step {
					return move(from, to)
				}
				if moved {
					if err := renameNoReplace(from, to); err != nil {
						t.Error(err)
					}
				}
				// Without its lock a landing undoes nothing, as a killed one does not.
				if err := os.WriteFile(held.at+".lock", []byte("another"), 0o600); err != nil {
					t.Error(err)
				}
				return syscall.EIO
			}
			if err = held.land(t.Context(), built, "repo:s", list); err == nil {
				t.Fatalf("%s: step %d: the landing went on", name, step)
			}
			held.release()
			whose := held.own(list.sum)
			if step < len(c.changed) {
				whose = heldByMany
			}
			killed, err := held.readList("repo:s")
			if err != nil || killed.holder != whose {
				t.Errorf("%s: %s: the holder reads %q (%v), want %q", name, when, killed.holder, err, whose)
			}
			final := filepath.Join(spec.Skills, "repo:s")
			_, gone := os.Lstat(final)
			alone := changing(held, when) || gone != nil // whether what the next run lands is its own alone
			got := treeOf(t, final)
			if got["SKILL.md"] == "SKILL" && (got["a"] != "A" || got["sub/b"] != "B") {
				t.Errorf("%s: %s: SKILL.md stands before all of its skill, %q", name, when, got)
			}
			last := ""
			renameCopy = func(from, to string) error {
				changing(held, when+", as the next moves "+filepath.Base(from))
				last = filepath.Base(to)
				return move(from, to)
			}
			if held, err = holdCopies(t.Context(), filepath.Dir(built), spec, 0); err != nil {
				t.Fatal(err)
			}
			if slept { // past the killed run's lease
				if err = os.Remove(held.entryPath()); err != nil {
					t.Fatal(err)
				}
				held.names, held.entry = nil, earlier
			}
			if err = held.land(t.Context(), again, "repo:s", list); err != nil {
				t.Errorf("%s: %s: the next landing failed: %v", name, when, err)
			}
			held.release()
			if got = treeOf(t, final); !maps.Equal(got, want) {
				t.Errorf("%s: %s: the directory holds %q, want %q", name, when, got, want)
			}
			if last != "" && last != "SKILL.md" && last != "repo:s" {
				t.Errorf("%s: %s: the next landing ended with %s, want SKILL.md", name, when, last)
			}
			if got, err := held.readList("repo:s"); err != nil || got.sum != list.sum || !slices.Equal(got.lines, list.lines) {
				t.Errorf("%s: %s: the list reads %q (%v), want the copy's own, %q", name, when, got.lines, err, list.lines)
			}
			holder := heldByMany
			if own := held.own(list.sum); alone || killed.holder == own {
				holder = own
			}
			if got, err := held.readList("repo:s"); err != nil || got.holder != holder {
				t.Errorf("%s: %s: once the next landed the holder reads %q (%v), want %q", name, when, got.holder, err, holder)
			}
		}
		// The steps are all there are.
		spec, built, list := changedCopy(t, c.changed)
		if c.changed == nil {
			if err := os.RemoveAll(spec.Skills + copyLists); err != nil {
				t.Fatal(err)
			}
		}
		held, err := holdCopies(t.Context(), filepath.Dir(built), spec, 0)
		if err != nil {
			t.Fatal(err)
		}
		steps := 0
		renameCopy = func(from, to string) error { steps++; return move(from, to) }
		if err = held.land(t.Context(), built, "repo:s", list); err != nil || steps != c.steps {
			t.Errorf("%s: a landing has %d steps (%v), want %d", name, steps, err, c.steps)
		}
		held.release()
	}
}

// A SKILLS DIRECTORY WHOSE FILESYSTEM KNOWS NO RENAME THAT REPLACES NOTHING TAKES
// A RUN'S COPIES ALL THE SAME, in a home of its own as in a shared one: whole, the
// same as by one rename, nothing left built and nothing said; a name taken is
// still left alone, and a copy that fails half way leaves nothing at its name. Not
// parallel: it stands in for renameCopy.
//
// Mutations, each red: leave the skill out; make the directory where one may be;
// leave half a copy; land SKILL.md in its turn.
func TestACopyLandsWhereNoRenameReplacesNothing(t *testing.T) {
	r := newRepoRun(t, map[string]string{"repo/.git/": "", "repo/.codex/skills/s/SKILL.md": "---\nname: s\n---\n",
		"repo/.codex/skills/s/sub/data": "DATA", "repo/.codex/skills/taken/SKILL.md": "---\nname: taken\n---\n",
		"repo/.codex/skills/fails/SKILL.md": "---\nname: fails\n---\n", "repo/.codex/skills/fails/data": "DATA"})
	writeAt(t, r.skills+"/repo:taken/own", "OWN")
	var landed []string
	renameCopy = func(from, to string) error {
		if strings.HasSuffix(to, "repo:fails/SKILL.md") {
			return syscall.EIO
		}
		landed = append(landed, filepath.Base(to))
		return &os.LinkError{Op: "rename", Old: from, New: to, Err: syscall.EINVAL}
	}
	t.Cleanup(func() { renameCopy = renameNoReplace })
	said := r.launchSaying(t)
	if strings.Contains(said, "skills/s is left out") || !strings.Contains(said, "hold repo:taken already") ||
		!strings.Contains(said, "skills/fails is left out") {
		t.Errorf("the launch said %q, want the taken name and the failed copy left out alone", said)
	}
	if at := slices.Index(landed, "repo:s"); at < 0 || len(landed) < at+3 || !slices.Equal(landed[at:at+3], []string{"repo:s", "data", "SKILL.md"}) {
		t.Errorf("the copies landed as %q, want SKILL.md last", landed)
	}
	want := map[string]string{"repo:s/SKILL.md": "---\nname: \"repo:s\"\n---\n", "repo:s/sub/data": "DATA", "repo:taken/own": "OWN"}
	if got := treeOf(t, r.skills); !maps.Equal(got, want) {
		t.Errorf("the skills hold %q, want %q", got, want)
	}
	if _, err := os.Lstat(filepath.Join(r.skills, "repo:fails")); !os.IsNotExist(err) {
		t.Errorf("a copy that failed left its directory (%v)", err)
	}
	if _, err := os.Lstat(filepath.Join(r.state, stagingDir)); !os.IsNotExist(err) {
		t.Errorf("the staging is left (%v)", err)
	}
	built, empty := filepath.Join(r.state, "built"), filepath.Join(r.skills, "empty")
	writeAt(t, built+"/SKILL.md", "SKILL")
	if err := os.Mkdir(empty, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := landEach(built, empty); !errors.Is(err, os.ErrExist) || len(treeOf(t, empty)) != 0 {
		t.Errorf("a landing where a directory came meanwhile answered %v, want it left as it is", err)
	}
	if _, err := os.Lstat(empty); err != nil {
		t.Errorf("the directory that came meanwhile went: %v", err)
	}
}

// WHAT IS SET ASIDE IS NAMED BY ITS TEXT AND BOUNDED: the same text again is one
// file; a text whose name another's holds, one somebody edited since, goes under
// a longer one; and of nine the oldest goes, said, while an edited one, a
// person's, is neither counted nor removed, nor one whose name gives no digits.
// SKILL.md's, which the ends of runs set aside, are counted as a copy lands.
//
// Mutations, each red: keep a ninth; take one whose text is not its name's; put
// one over an edited one; drop the newest; leave SKILL.md's uncounted.
func TestWhatIsSetAsideIsNamedByItsTextAndBounded(t *testing.T) {
	t.Parallel()
	spec, built, _ := changedCopy(t, map[string]string{"sub/b": "NEW"})
	writeAt(t, filepath.Join(built, "sub/SKILL.md"), "INNER")
	list, err := markCopy(built)
	if err != nil {
		t.Fatal(err)
	}
	copied := filepath.Join(spec.Skills, "repo:s")
	want := map[string]string{"SKILL.md": "SKILL", "sub/SKILL.md": "INNER", "a": "A", "sub/b": "B", copyMark: copyMarkText}
	old := time.Now().Add(-time.Hour)
	put := func(name, text string, age int) {
		t.Helper()
		writeAt(t, filepath.Join(copied, name), text)
		at := old.Add(-time.Duration(age) * time.Minute)
		if err := os.Chtimes(filepath.Join(copied, name), at, at); err != nil {
			t.Fatal(err)
		}
		want[name] = text
	}
	for i := range 8 {
		put(asideOf("sub/b", fmt.Sprint("OLD ", i), 8), fmt.Sprint("OLD ", i), i)
	}
	for i := range 9 {
		put(asideOf("SKILL.md", fmt.Sprint("OLD ", i), 8), fmt.Sprint("OLD ", i), i)
		put(asideOf("sub/SKILL.md", fmt.Sprint("OLD ", i), 8), fmt.Sprint("OLD ", i), i)
	}
	put(asideOf("sub/b", "NEW", 8), "EDITED SINCE", 100)
	put("sub/b"+changedMark+"mine", "A PERSON'S", 100)
	land := func() []string {
		t.Helper()
		held, err := holdCopies(t.Context(), filepath.Dir(built), spec, 0)
		if err != nil {
			t.Fatal(err)
		}
		again := filepath.Join(filepath.Dir(built), "again")
		if err = os.CopyFS(again, os.DirFS(built)); err != nil {
			t.Fatal(err)
		}
		if err = held.land(t.Context(), again, "repo:s", list); err != nil {
			t.Fatal(err)
		}
		return held.release()
	}
	said := land()
	oldest, oldestSkill := asideOf("sub/b", "OLD 7", 8), asideOf("SKILL.md", "OLD 8", 8)
	want[asideOf("sub/b", "NEW", 16)] = "NEW"
	delete(want, oldest)
	delete(want, oldestSkill)
	delete(want, "sub/"+oldestSkill)
	if len(said) != 4 || !strings.Contains(said[2]+said[3], "/repo:s/"+oldestSkill) || !strings.Contains(said[2]+said[3], "/repo:s/sub/"+oldestSkill) || !strings.Contains(said[0], filepath.Base(asideOf("sub/b", "NEW", 16))) || !strings.Contains(said[1], oldest) {
		t.Errorf("the landing said %q, want one set aside and the oldest of each removed", said)
	}
	if got := treeOf(t, copied); !maps.Equal(got, want) {
		t.Errorf("the directory holds %q, want %q", got, want)
	}
	// The same text again, as the next run writes it once more.
	writeAt(t, filepath.Join(copied, "sub/b"), "NEW")
	writeAt(t, filepath.Join(spec.Skills+copyLists, "repo:s"), copyList{lines: list.lines}.text())
	if said = land(); len(said) != 1 {
		t.Errorf("the same text again said %q, want it set aside alone", said)
	}
	if got := treeOf(t, copied); !maps.Equal(got, want) {
		t.Errorf("after the same text again the directory holds %q, want %q", got, want)
	}
}

// A FILE NO LONGER THERE TO READ OR NONE OF A RUN'S IS NOT SET ASIDE: a link, or
// a directory, somebody put where a run's file was is a person's, and leaves the
// skill out, named.
//
// Mutation: set aside whatever stands at a listed name, and it goes red.
func TestOnlyAFileIsSetAside(t *testing.T) {
	t.Parallel()
	for name, put := range map[string]func(at string) error{
		"a link":      func(at string) error { return os.Symlink("elsewhere", at) },
		"a directory": func(at string) error { return os.Mkdir(at, 0o700) },
	} {
		spec, built, list := changedCopy(t, map[string]string{"a": "MINE"})
		at := filepath.Join(spec.Skills, "repo:s", "a")
		if err := errors.Join(os.Remove(at), put(at)); err != nil {
			t.Fatal(err)
		}
		held, err := holdCopies(t.Context(), filepath.Dir(built), spec, 0)
		if err != nil {
			t.Fatal(err)
		}
		if err = held.land(t.Context(), built, "repo:s", list); err == nil || !strings.Contains(err.Error(), "hold repo:s/a, ") {
			t.Errorf("%s: the landing answered %v, want the skill left out naming it", name, err)
		}
		held.release()
		if names, err := filepath.Glob(at + "*"); err != nil || !slices.Equal(names, []string{at}) {
			t.Errorf("%s: %q stand there (%v), want it alone", name, names, err)
		}
	}
}
