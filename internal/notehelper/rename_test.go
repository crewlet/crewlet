package main

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// A MOVE THAT REPLACES NOTHING LANDS WHERE NOTHING STANDS, on every system the helper
// is built for: a checkout's skills reach the harness by it. Onto a file or an empty
// directory it fails, both left as they were.
//
// Mutations, each red: move by a plain rename; know no such rename on this system.
func TestAMoveThatReplacesNothing(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	at := func(name string) string { return filepath.Join(dir, name) }
	made := errors.Join(os.Mkdir(at("copy"), 0o700), os.Mkdir(at("empty"), 0o700),
		os.WriteFile(at("copy/SKILL.md"), []byte("ours"), 0o600), os.WriteFile(at("file"), []byte("theirs"), 0o600))
	if made != nil {
		t.Fatal(made)
	}
	for _, taken := range []string{"empty", "file"} {
		if err := renameNoReplace(at("copy"), at(taken)); !errors.Is(err, syscall.EEXIST) {
			t.Errorf("the move onto the %s answers %v, want EEXIST", taken, err)
		}
	}
	if err := renameNoReplace(at("copy"), at("free")); err != nil {
		t.Fatalf("the move to a free name: %v", err)
	}
	for name, want := range map[string]string{"free/SKILL.md": "ours", "file": "theirs"} {
		if got := read(t, at(name)); got != want {
			t.Errorf("%s holds %q, want %q", name, got, want)
		}
	}
	if left, err := os.ReadDir(at("empty")); err != nil || len(left) != 0 {
		t.Errorf("the empty directory holds %v (%v)", left, err)
	}
}

// TWO FILES CHANGE PLACES, each whole, on every system the helper is built for; a name
// nothing stands at is refused, and the other keeps its file.
//
// Mutations, each red: move the one over the other; know no such rename on this system.
func TestTwoNamesChangePlaces(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	a, b := filepath.Join(dir, "a"), filepath.Join(dir, "b")
	if err := errors.Join(os.WriteFile(a, []byte("was a"), 0o600), os.WriteFile(b, []byte("was b"), 0o640)); err != nil {
		t.Fatal(err)
	}
	if err := exchangeNames(a, b); err != nil {
		t.Fatal(err)
	}
	if gotA, gotB := read(t, a), read(t, b); gotA != "was b" || gotB != "was a" {
		t.Errorf("after the exchange a holds %q and b %q", gotA, gotB)
	}
	if err := exchangeNames(a, filepath.Join(dir, "none")); !errors.Is(err, os.ErrNotExist) || read(t, a) != "was b" {
		t.Errorf("the exchange with nothing answers %v and leaves %q", err, read(t, a))
	}
}

// ONLY AN ANSWER THAT NO SUCH RENAME IS KNOWN SENDS A CALLER ANOTHER WAY: what stands in
// the way, or another filesystem, is an answer of its own.
//
// Mutation: know EINVAL alone, which macOS doesn't answer.
func TestWhichAnswerKnowsNoSuchRename(t *testing.T) {
	t.Parallel()
	for err, want := range map[error]bool{
		syscall.EINVAL: true, syscall.ENOTSUP: true, syscall.ENOSYS: true, errors.ErrUnsupported: true,
		syscall.EEXIST: false, syscall.EXDEV: false, syscall.ENOENT: false, syscall.EPERM: false,
	} {
		if got := noSuchRename(renamed("a", "b", err)); got != want {
			t.Errorf("%v reads as no such rename known: %t, want %t", err, got, want)
		}
	}
	if err := renamed("a", "b", nil); err != nil || noSuchRename(err) {
		t.Errorf("a rename that went well answers %v", err)
	}
}
