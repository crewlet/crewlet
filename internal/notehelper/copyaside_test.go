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

// A LANDING THAT SETS FILES ASIDE MAY BE KILLED AT ANY STEP: the next one finds
// each changed file at its place or aside, once and whole, and the copy lands
// whole around them, one that landed meanwhile not taken for changed. Not
// parallel: it stands in for renameCopy.
//
// Mutations, each red: go by the list alone for what landed; keep an earlier
// copy's line for a file the new one brings.
func TestALandingKilledAsItSetsFilesAsideIsFinished(t *testing.T) {
	t.Cleanup(func() { renameCopy = renameNoReplace })
	want := map[string]string{"SKILL.md": "SKILL", "a": "A", "sub/b": "B", copyMark: copyMarkText,
		asideOf("SKILL.md", "MINE", 8): "MINE", asideOf("sub/b", "MINE TOO", 8): "MINE TOO"}
	steps := 1
	for step := 0; step < steps; step++ {
		for _, moved := range []bool{false, true} {
			spec, built, list := changedCopy(t, map[string]string{"SKILL.md": "MINE", "sub/b": "MINE TOO"})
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
				at++
				if at-1 != step {
					return renameNoReplace(from, to)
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
			if err = held.land(built, "repo:s", list); err == nil {
				t.Fatalf("step %d: the landing went on", step)
			}
			held.release()
			renameCopy = func(from, to string) error { at++; return renameNoReplace(from, to) }
			if held, err = holdCopies(t.Context(), filepath.Dir(built), spec, 0); err != nil {
				t.Fatal(err)
			}
			if err = held.land(again, "repo:s", list); err != nil {
				t.Errorf("killed at step %d, moved %v: the next landing failed: %v", step, moved, err)
			}
			held.release()
			if got := treeOf(t, filepath.Join(spec.Skills, "repo:s")); !maps.Equal(got, want) {
				t.Errorf("killed at step %d, moved %v: the directory holds %q, want %q", step, moved, got, want)
			}
			if got, err := held.readList("repo:s"); err != nil || got.text() != list.text() {
				t.Errorf("killed at step %d, moved %v: the list reads %q (%v), want the copy's own, %q", step, moved, got.lines, err, list.lines)
			}
			if !moved && step == 0 {
				steps = at - 1 // the steps of a landing whole, which the second was
			}
		}
	}
	if steps != 6 { // two set aside; .crewlet-copy, a, sub/b and SKILL.md landed
		t.Errorf("a landing has %d steps, want 6", steps)
	}
}

// WHAT IS SET ASIDE IS NAMED BY ITS TEXT AND BOUNDED: the same text again is one
// file; a text whose name another's holds, one somebody edited since, goes under
// a longer one; and of nine the oldest goes, said, while an edited one, a
// person's, is neither counted nor removed, nor one whose name gives no digits.
//
// Mutations, each red: keep a ninth; take one whose text is not its name's; put
// one over an edited one; drop the newest.
func TestWhatIsSetAsideIsNamedByItsTextAndBounded(t *testing.T) {
	t.Parallel()
	spec, built, list := changedCopy(t, map[string]string{"sub/b": "NEW"})
	copied := filepath.Join(spec.Skills, "repo:s")
	want := map[string]string{"SKILL.md": "SKILL", "a": "A", "sub/b": "B", copyMark: copyMarkText}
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
		if err = held.land(again, "repo:s", list); err != nil {
			t.Fatal(err)
		}
		return held.release()
	}
	said := land()
	oldest := asideOf("sub/b", "OLD 7", 8)
	want[asideOf("sub/b", "NEW", 16)] = "NEW"
	delete(want, oldest)
	if len(said) != 2 || !strings.Contains(said[0], filepath.Base(asideOf("sub/b", "NEW", 16))) || !strings.Contains(said[1], oldest) {
		t.Errorf("the landing said %q, want one set aside and the oldest removed", said)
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
		if err = held.land(built, "repo:s", list); err == nil || !strings.Contains(err.Error(), "hold repo:s/a, ") {
			t.Errorf("%s: the landing answered %v, want the skill left out naming it", name, err)
		}
		held.release()
		if names, err := filepath.Glob(at + "*"); err != nil || !slices.Equal(names, []string{at}) {
			t.Errorf("%s: %q stand there (%v), want it alone", name, names, err)
		}
	}
}
