package machine_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/machine"
)

// A TREE HOLDS ITS OWN REGULAR FILES AND NO MORE: a path that is one file is its
// size, what a symbolic link points at is somebody else's, a file with two names is one, also in two
// trees that are measured together, and a path nobody has made yet holds nothing, since a node sizes
// itself before it has written anything.
//
// Mutations: stat what a link names, and the file outside counts; answer a missing
// path with an error, and a node's first start is one it cannot measure; count each name, or
// each length and time once.
func TestATreeHoldsItsOwnFilesAndNoMore(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	tree := filepath.Join(dir, "tree")
	if err := os.MkdirAll(filepath.Join(tree, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, size := range map[string]int{"outside": 4000, "tree/a": 1, "tree/sub/b": 20, "tree/sub/c": 20} {
		if err := os.WriteFile(filepath.Join(dir, name), make([]byte, size), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(filepath.Join(dir, name), time.Time{}, time.Unix(1, 0)); err != nil { // All as old, so two are alike.
			t.Fatal(err)
		}
	}
	if err := os.Link(filepath.Join(tree, "sub", "b"), filepath.Join(tree, "b")); err != nil {
		t.Fatal(err)
	}
	for name, to := range map[string]string{"tree/file": "outside", "tree/dir": "."} {
		if err := os.Symlink(filepath.Join(dir, to), filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	for path, want := range map[string]int64{"tree": 41, "tree/sub/b": 20, "tree/not/made/yet": 0} {
		if got, err := machine.TreeBytes(filepath.Join(dir, path)); err != nil || got != want {
			t.Errorf("%s holds %d bytes (%v), want %d", path, got, err, want)
		}
	}
	if got, err := machine.TreeBytes(filepath.Join(tree, "sub"), filepath.Join(tree, "b"), filepath.Join(dir, "outside")); err != nil || got != 4040 {
		t.Errorf("a tree, a second name of a file in it and another file hold %d bytes (%v), want 4040", got, err)
	}
}
