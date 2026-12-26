package settingsfile_test

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/settingsfile"
)

// settingsAt is a settings file called name in dir, read.
func settingsAt(t *testing.T, dir, name string) *settingsfile.File {
	t.Helper()
	at := filepath.Join(dir, name)
	if _, err := os.Lstat(at); errors.Is(err, fs.ErrNotExist) {
		write(t, at, "node:\n  id: a\n")
	}
	file, err := settingsfile.Read(at)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(file.Release)
	return file
}

func write(t *testing.T, at, text string) {
	t.Helper()
	if err := os.WriteFile(at, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

// WHAT THE NEXT START READS IS WHAT COUNTS: a file that reads as it did is the one the node runs with,
// however often it was written, and one that a link leads to another place for isn't, though it reads the
// same: what is put in its place would be put there.
//
// Mutation: compare no text, or no place.
func TestAFileIsTheSameWhileTheNextStartReadsTheSame(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	first, second, link := filepath.Join(dir, "1.yaml"), filepath.Join(dir, "2.yaml"), filepath.Join(dir, "crewlet.yaml")
	const was, is = "node:\n  id: a\n", "node:\n  id: b\n"
	write(t, first, was)
	write(t, second, was)
	lead := func(to string) {
		t.Helper()
		_ = os.Remove(link)
		if err := os.Symlink(to, link); err != nil {
			t.Fatal(err)
		}
	}
	lead(first)
	file := settingsAt(t, dir, "crewlet.yaml")
	reads := func(want string, same bool) {
		t.Helper()
		now, err := file.Now()
		if err != nil || string(now.Text()) != want || now.Same(file) != same || file.Same(now) != same {
			t.Fatalf("reads %q, the same %t (%v), want %q, %t", now.Text(), now.Same(file), err, want, same)
		}
	}
	reads(was, true)
	write(t, first, is)
	reads(is, false)
	write(t, first, was)
	reads(was, true)
	lead(second)
	reads(was, false)
	if string(file.Text()) != was || file.Path() != link {
		t.Errorf("the process was started with %q at %s, want what it read there", file.Text(), file.Path())
	}
	if err := os.Remove(second); err != nil {
		t.Fatal(err)
	}
	now, err := file.Now()
	if !errors.Is(err, fs.ErrNotExist) || now.Same(file) || file.Same(now) {
		t.Errorf("a file that is gone reads as %v, the same %t", err, now.Same(file))
	}
}

// NODES THAT GO BY ONE FILE FIND EACH OTHER, by whichever name each was given it, for as long as they do,
// and nobody who goes by a file of a like name.
//
// Mutation: name the lock after the link; leave the separator to stand in a file's name; count every lock
// file as held.
func TestNodesThatGoByOneFileFindEachOther(t *testing.T) {
	t.Parallel()
	dir, elsewhere := t.TempDir(), t.TempDir()
	a := settingsAt(t, dir, "crewlet.yaml")
	if err := os.Symlink(filepath.Join(dir, "crewlet.yaml"), filepath.Join(elsewhere, "mine.yaml")); err != nil {
		t.Fatal(err)
	}
	b := settingsAt(t, elsewhere, "mine.yaml")
	like, alike := settingsAt(t, dir, "crewlet.yaml.old"), settingsAt(t, dir, "crewlet.yaml@old")
	others := func(of *settingsfile.File, node string, want ...string) {
		t.Helper()
		if got, err := of.Others(node); err != nil || !slices.Equal(got, want) {
			t.Fatalf("%s finds %v (%v), want %v", node, got, err, want)
		}
	}
	for node, file := range map[string]*settingsfile.File{"node-a": a, "node-b": b, "node-c": like, "node-d": alike} {
		if err := file.Hold(t.Context(), node); err != nil {
			t.Fatal(err)
		}
	}
	others(a, "node-a", "node-b")
	others(b, "node-b", "node-a")
	others(like, "node-c")
	others(alike, "node-d")
	b.Release()
	b.Release()
	others(a, "node-a")
	if err := b.Hold(t.Context(), "node-b"); err != nil {
		t.Fatalf("a node's next process doesn't get its last one's place: %v", err)
	}
	others(a, "node-a", "node-b")
}

// WHO ELSE GOES BY THE FILE IS NEVER GUESSED: a lock that can't be looked at is an error that says whose.
//
// Mutation: pass such a lock over.
func TestALockThatCannotBeLookedAtIsAnError(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	file := settingsAt(t, dir, "crewlet.yaml")
	if err := os.Symlink(".crewlet.yaml@node-b.lock", filepath.Join(dir, ".crewlet.yaml@node-b.lock")); err != nil {
		t.Fatal(err)
	}
	if others, err := file.Others("node-a"); err == nil {
		t.Errorf("finds %v, want an error", others)
	}
}

// A PROCESS THAT DIDN'T GET ITS OWN LOCK can't tell who else goes by the file, and changes nothing in it, until it has
// it: nobody else sees that one either, and nothing says that the process before it has ended.
//
// Mutation: pass over the failure to tell the others, to make the change, or to look at one.
func TestAProcessWithoutItsLockChangesNothing(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	before, next := settingsAt(t, dir, "crewlet.yaml"), settingsAt(t, dir, "crewlet.yaml")
	if err := before.Hold(t.Context(), "node-a"); err != nil {
		t.Fatal(err)
	}
	at, stop := context.WithCancel(t.Context())
	stop()
	if err := next.Hold(at, "node-a"); err == nil {
		t.Fatal("two processes of one node have its lock")
	}
	if others, err := next.Others("node-a"); err == nil {
		t.Errorf("without its lock it finds %v, want an error", others)
	}
	if err := next.Make("node-a", next.Text(), []byte("node:\n  id: b\n"), byAda()); err == nil {
		t.Error("without its lock it changes the file")
	}
	if err := next.Staged("node-a", []byte("node:\n  id: b\n"), func(string) error { return nil }); err == nil {
		t.Error("without its lock it puts a copy beside the file")
	}
	if now, err := next.Now(); err != nil || !now.Same(next) {
		t.Errorf("the file holds %q (%v), want it as it was", now.Text(), err)
	}
	before.Release()
	if err := next.Hold(t.Context(), "node-a"); err != nil {
		t.Fatal(err)
	}
	if others, err := next.Others("node-a"); err != nil || len(others) != 0 {
		t.Errorf("with its lock it finds %v (%v), want nobody", others, err)
	}
	if err := next.Make("node-a", next.Text(), []byte("node:\n  id: b\n"), byAda()); err != nil {
		t.Errorf("with its lock it doesn't change the file: %v", err)
	}
}

// WHAT IS NO FILE ON A DISK is read, and nobody puts another in its place or says that they go by it, wherever
// the process stands.
//
// Mutation: hold a lock beside it, or look for one.
func TestWhatIsNoFileIsLeftAlone(t *testing.T) {
	t.Chdir(t.TempDir())
	write(t, ".@node-c.lock", "")
	read, given, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = read.Close() }()
	if _, err = given.WriteString("node:\n  id: a\n"); err != nil {
		t.Fatal(err)
	}
	if err = given.Close(); err != nil {
		t.Fatal(err)
	}
	file, err := settingsfile.Read(fmt.Sprintf("/dev/fd/%d", read.Fd()))
	if err != nil || string(file.Text()) != "node:\n  id: a\n" {
		t.Fatalf("reads %q (%v)", file.Text(), err)
	}
	if err = file.Hold(t.Context(), "node-a"); err != nil {
		t.Errorf("holds no place: %v", err)
	}
	if others, err := file.Others("node-b"); err != nil || len(others) != 0 {
		t.Errorf("finds %v (%v), want nobody", others, err)
	}
	if here, err := os.ReadDir("."); err != nil || len(here) != 1 {
		t.Errorf("leaves %v (%v), want nothing beside what was there", here, err)
	}
	var fixed *settingsfile.Fixed
	if err = file.Replaceable(); !errors.As(err, &fixed) || fixed.Why != "what is there is no file" {
		t.Errorf("a pipe is replaceable: %v", err)
	}
}
