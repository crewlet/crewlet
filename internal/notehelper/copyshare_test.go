package main

import (
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// standInShare is a share whose lock's shell takes no real lock (the
// executor's does, and its tests drive both), for a run at state.
func standInShare(state string) *copyShare {
	return &copyShare{Held: state + "-copied", Box: "box",
		Lock: `printf t > "$1.lock"; echo t; read -r a || :; rm -f "$1.lock"`, Gone: `[ "$3" = "$(cat "$1.crewlet-shared.lock")" ] && rm -rf "$1/$2"`}
}

// A SKILLS DIRECTORY MOUNTED ON ITS OWN TAKES NO SHARED COPY, whatever its name
// holds: another box may mount it where its records are not seen, so nothing
// is recorded, landed or joined there, and the error is a copy's that no
// rename can place. Not parallel: it stands in for mountTable.
//
// Mutation: hold copies whatever the directory is, or read a mount's escaped
// name as it stands, and it goes red.
func TestADirectoryMountedOnItsOwnTakesNoSharedCopy(t *testing.T) {
	was := mountTable
	t.Cleanup(func() { mountTable = was })
	for _, name := range []string{"skills", "my skills"} {
		root, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		spec, state := checkoutSpec{Skills: filepath.Join(root, name), Share: standInShare(filepath.Join(root, "state"))}, root
		mountTable = filepath.Join(root, "mounts")
		table := "1 0 8:1 / / rw - ext4 a rw\n"
		if err = os.WriteFile(mountTable, []byte(table), 0o600); err != nil {
			t.Fatal(err)
		}
		held, err := holdCopies(t.Context(), state, spec, 0)
		if err != nil {
			t.Fatalf("%s: a directory that is no mount was not held: %v", name, err)
		}
		held.release()
		if err = os.WriteFile(mountTable, []byte(table+"2 1 8:1 /s "+strings.ReplaceAll(spec.Skills, " ", `\040`)+" rw - ext4 a rw\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err = holdCopies(t.Context(), state, spec, 0); !errors.Is(err, syscall.EXDEV) {
			t.Errorf("%s: holding copies in a directory mounted on its own answered %v, want it refused", name, err)
		}
	}
}

// treeOf is every file under dir, by its path there, with its text.
func treeOf(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := map[string]string{}
	if err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		raw, err := os.ReadFile(path)
		files[rel] = string(raw)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return files
}

// A COPY'S LIST NAMES EACH FILE BEFORE IT LANDS, into nothing and around what
// an earlier copy left alike, and SKILL.md lands last around it: a landing
// killed at any point left only files its list names, under no skill a harness
// lists. One that fails part way, a name taken from under it included, takes
// back what it landed and nothing else, its list again what it was; one whose
// lock was broken takes nothing back. Not parallel: it stands in for
// renameCopy.
//
// Mutations, each red: write the list after the files; land SKILL.md in its
// turn; leave what a failed landing landed; take it back without the lock;
// take back one changed since; leave the list as written; drop from it the
// directories an earlier copy left.
func TestACopysListIsWrittenBeforeItLands(t *testing.T) {
	t.Cleanup(func() { renameCopy = renameNoReplace })
	landing := map[string]string{"SKILL.md": "SKILL", "a": "A", "z/data": "DATA", copyMark: copyMarkText}
	theirs := func(to, _ string) error { return os.WriteFile(to, []byte("THEIRS"), 0o600) }
	for name, c := range map[string]struct {
		fresh  bool   // whether nothing stood there, the copy landing by one rename
		killed bool   // whether a killed landing of the copy left `a` there
		at     string // the entry whose landing goes wrong
		wrong  func(to, lock string) error
		err    error // of the landing, any where nil and wrong is set
		kept   bool  // whether the list is again what it was
		files  map[string]string
	}{
		"lands whole":               {fresh: true, files: landing},
		"fails whole":               {fresh: true, at: "built", wrong: func(string, string) error { return syscall.EIO }, err: syscall.EIO, kept: true},
		"lands around":              {files: landing},
		"finishes a killed landing": {killed: true, files: landing},
		"fails":                     {at: "SKILL.md", wrong: func(string, string) error { return syscall.EIO }, err: syscall.EIO, kept: true},
		"finds a name taken":        {at: "data", wrong: theirs, err: os.ErrExist, kept: true, files: map[string]string{"z/data": "THEIRS"}},
		"finds a name taken as it finishes a killed landing": {killed: true, at: "data", wrong: theirs, err: os.ErrExist, kept: true,
			files: map[string]string{"a": "A", "z/data": "THEIRS"}},
		"fails once one that landed was changed": {at: "SKILL.md", wrong: func(to, _ string) error {
			return errors.Join(os.WriteFile(filepath.Join(filepath.Dir(to), "a"), []byte("EDITED"), 0o600), syscall.EIO)
		}, err: syscall.EIO, kept: true, files: map[string]string{"a": "EDITED"}},
		"loses the lock": {at: "data", wrong: func(_, lock string) error { return os.WriteFile(lock, []byte("another"), 0o600) },
			files: map[string]string{"a": "A", "z/data": "DATA", copyMark: copyMarkText}},
	} {
		root, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		spec := checkoutSpec{Skills: filepath.Join(root, "skills"), Share: standInShare(filepath.Join(root, "state"))}
		final, built, at := filepath.Join(spec.Skills, "repo:s"), filepath.Join(root, "built"), filepath.Join(spec.Skills+copyLists, "repo:s")
		put := func(path, text string) {
			t.Helper()
			if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o700), os.WriteFile(path, []byte(text), 0o600)); err != nil {
				t.Fatal(err)
			}
		}
		put(built+"/SKILL.md", "SKILL")
		put(built+"/a", "A")
		put(built+"/z/data", "DATA")
		list, err := markCopy(built)
		if err != nil {
			t.Fatal(err)
		}
		was, whole, want := "", list.text(), map[string]string{}
		if !c.fresh {
			put(final+"/old/kept", "KEPT")
			want["old/kept"] = "KEPT"
			was, whole = "copy -\nd old\nend\n", strings.TrimSuffix(whole, "end\n")+"d old\nend\n"
			if c.killed {
				was = whole
				put(final+"/a", "A")
			}
			put(at, was)
		}
		held, err := holdCopies(t.Context(), root, spec, 0)
		if err != nil {
			t.Fatal(err)
		}
		var landed []string
		renameCopy = func(from, to string) error {
			if raw, err := os.ReadFile(at); err != nil || string(raw) != whole {
				t.Errorf("%s: %s landed under a list reading %q (%v)", name, from, raw, err)
			}
			landed = append(landed, filepath.Base(from))
			if filepath.Base(from) == c.at {
				if err := c.wrong(to, held.at+".lock"); err != nil {
					return err
				}
			}
			return renameNoReplace(from, to)
		}
		err = held.land(t.Context(), built, "repo:s", list)
		held.release()
		if (err != nil) != (c.wrong != nil) || c.err != nil && !errors.Is(err, c.err) {
			t.Errorf("%s: the landing answered %v", name, err)
		}
		if err == nil && !c.fresh && landed[len(landed)-1] != "SKILL.md" {
			t.Errorf("%s: landed in the order %q, want SKILL.md last", name, landed)
		}
		if !c.kept {
			was = whole
		}
		if raw, err := os.ReadFile(at); string(raw) != was || (err != nil) != (was == "") {
			t.Errorf("%s: the list reads %q (%v), want %q", name, raw, err, was)
		}
		maps.Copy(want, c.files)
		if got := treeOf(t, final); !maps.Equal(got, want) {
			t.Errorf("%s: the directory holds %q, want %q", name, got, want)
		}
	}
}

// A FILE NO LIST NAMES AT A COPY'S PLACE IS TOLD BY ITS TEXT: the copy's own
// counts as landed, another is to be set aside, whether nothing or a part of the
// copy is listed there.
//
// Mutations, each red: leave the copy out for either; land over the same text.
func TestAFileNoListNamesIsToldByItsText(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	spec := checkoutSpec{Skills: filepath.Join(root, "skills"), Share: standInShare(filepath.Join(root, "state"))}
	built := filepath.Join(root, "built")
	for _, path := range []string{built + "/SKILL.md", built + "/a", spec.Skills + "/repo:s/SKILL.md", spec.Skills + "/repo:s/a"} {
		if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o700), os.WriteFile(path, []byte("TEXT"), 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	list, err := markCopy(built)
	if err != nil {
		t.Fatal(err)
	}
	held, err := holdCopies(t.Context(), root, spec, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer held.release()
	for _, listed := range []copyList{{}, {sum: list.sum, lines: list.lines[:1]}} {
		if err = held.writeList("repo:s", listed); err != nil {
			t.Fatal(err)
		}
		for text, want := range map[string][]string{"TEXT": nil, "ANOTHER": {"a"}} {
			writeAt(t, spec.Skills+"/repo:s/a", text)
			at, err := held.stands("repo:s", list)
			lands := slices.ContainsFunc(at.todo, func(line string) bool { return listedPath(line) == "a" })
			if err != nil || !slices.Equal(at.changed, want) || lands != (want != nil) {
				t.Errorf("with %q listed, a reading %s: %q are to be set aside and %q to land (%v), want %q set aside",
					listed.lines, text, at.changed, at.todo, err, want)
			}
		}
	}
}

// A LOCK ANSWERED AS A FIRING'S WAIT ENDS IS NOT HAD: the shell told to end lets
// go of it, so what came with it would be held by nothing.
//
// Mutation: take the answer whatever became of the wait, and it goes red.
func TestALockAnsweredAsTheWaitEndsIsNotHad(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	spec := checkoutSpec{Skills: filepath.Join(root, "skills"), Share: standInShare(filepath.Join(root, "state"))}
	spec.Share.Lock = `trap 'printf t > "$1.lock"; echo t; exit 0' TERM; while :; do sleep 0.02; done`
	held, err := holdCopies(t.Context(), root, spec, 200*time.Millisecond) // for the trap to be set first
	if err == nil {
		held.release()
	}
	if !errors.Is(err, errLockAwaited) {
		t.Errorf("the hold answered %v, want the lock waited for by a later firing", err)
	}
	if _, err = os.Lstat(spec.Skills + ".crewlet-shared.d"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("an entry was recorded without the lock (%v)", err)
	}
}

// A COPY OF ANOTHER VERSION NO RUN USES IS TAKEN OUT UNDER THE LOCK THE HELPER
// HOLDS, by its token, and the run's own lands.
//
// Mutation: give the removal another token, and it goes red.
func TestAnUnusedCopyOfAnotherVersionIsReplacedUnderTheLock(t *testing.T) {
	t.Parallel()
	spec, built, list := changedCopy(t, nil)
	writeAt(t, filepath.Join(spec.Skills, "repo:s", "SKILL.md"), "OTHER")
	writeAt(t, filepath.Join(spec.Skills+copyLists, "repo:s"), copyList{sum: strings.Repeat("0", 64), lines: list.lines[:1]}.text())
	held, err := holdCopies(t.Context(), filepath.Dir(built), spec, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer held.release()
	if err = held.land(t.Context(), built, "repo:s", list); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"SKILL.md": "SKILL", "a": "A", "sub/b": "B", copyMark: copyMarkText}
	if got := treeOf(t, filepath.Join(spec.Skills, "repo:s")); !maps.Equal(got, want) {
		t.Errorf("the directory holds %q, want the run's own, %q", got, want)
	}
}

// A LOCK ANOTHER RUN KEEPS PAST A FIRING'S WAIT is not had: nothing is
// recorded beside the directory or made in it, and the error says whose the
// lock is.
//
// Mutation: go on with the lock as it stands, and it goes red.
func TestALockKeptPastTheWaitHoldsNothing(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	spec := checkoutSpec{Skills: filepath.Join(root, "skills"), Share: standInShare(filepath.Join(root, "state"))}
	spec.Share.Lock = `while [ -e "$1.lock" ]; do sleep 0.02; done; ` + spec.Share.Lock
	lock := spec.Skills + ".crewlet-shared.lock"
	if err := os.WriteFile(lock, []byte("another"), 0o600); err != nil {
		t.Fatal(err)
	}
	held, err := holdCopies(t.Context(), root, spec, time.Millisecond)
	if err == nil {
		held.release()
	}
	if err == nil || !strings.Contains(err.Error(), "another run kept the lock") {
		t.Errorf("the hold answered %v, want the lock kept by another run", err)
	}
	if raw, err := os.ReadFile(lock); err != nil || string(raw) != "another" {
		t.Errorf("the other run's lock reads %q (%v)", raw, err)
	}
	if _, err = os.Lstat(spec.Skills + ".crewlet-shared.d"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("an entry was recorded without the lock (%v)", err)
	}
}
