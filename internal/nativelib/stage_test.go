package nativelib

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	liba    = "the first library\n"
	libaSHA = "accc5c58586795aa2769ca02d6116de7cb538965a97441b57ba9d8e567e533a0"
)

var kept = []File{{Path: "lib/liba.so", SHA256: libaSHA}}

// keep stages and commits the library into dir.
func keep(t *testing.T, dir string) {
	t.Helper()
	final := filepath.Join(dir, "liba.so")
	staged, err := Stage(strings.NewReader(liba), final, libaSHA)
	if err != nil {
		t.Fatal(err)
	}
	if err := Commit(map[string]string{final: staged}); err != nil {
		t.Fatal(err)
	}
}

// A FILE THAT NO LONGER VERIFIES IS REPLACED, by a new file rather than
// rewritten: a process that has the old one mapped keeps its inode.
// Mutation: write the file in place, and the held file is the same one.
func TestAReplacedFileIsANewFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	keep(t, dir)
	lib := filepath.Join(dir, "liba.so")
	held, err := os.Open(lib)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	before, _ := held.Stat()
	if err := os.WriteFile(lib, []byte("half a libr"), 0o755); err != nil {
		t.Fatal(err)
	}
	if Verify(dir, kept) == nil {
		t.Fatal("a corrupt file verified")
	}
	keep(t, dir)
	if err := Verify(dir, kept); err != nil {
		t.Errorf("the replaced file does not verify: %v", err)
	}
	after, err := os.Stat(lib)
	if err != nil {
		t.Fatal(err)
	}
	if os.SameFile(before, after) {
		t.Error("the file was rewritten in place, not replaced")
	}
}

// A STAGED FILE IS KEPT ONLY WHEN IT IS THE PINNED ONE, and nothing of a
// mismatch is left.
func TestAStagedFileIsKeptOnlyWhenItMatchesItsPin(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	final := filepath.Join(dir, "liba.so")
	if _, err := Stage(strings.NewReader("not the library\n"), final, libaSHA); err == nil {
		t.Error("a file that does not match its pin was staged")
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Errorf("a refused stage left %d files", len(entries))
	}
	keep(t, dir)
	if err := Verify(dir, kept); err != nil {
		t.Error(err)
	}
}
