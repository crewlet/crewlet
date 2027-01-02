package store_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/store"
)

// NOTHING IS LEFT WHERE A NODE'S DATABASE WAS, neither beside the file nor of its starts, and what lies beside it under another name stays.
// What is gone already is no error: whoever removes it may have been stopped in the middle.
//
// Mutations: leave the proof of its last start; remove by the path's beginning.
func TestNothingIsLeftOfADatabaseThatANodeKept(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "node.db")
	db, err := store.OpenNode(t.Context(), path, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(path); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"node.db.start", "node.db-of-another"} {
		if err = os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if err = store.RemoveNodes(path); err != nil {
			t.Fatal(err)
		}
	}
	left, err := filepath.Glob(filepath.Join(dir, "*"))
	if err != nil || len(left) != 1 || !strings.HasSuffix(left[0], "node.db-of-another") {
		t.Errorf("there is left %q (%v)", left, err)
	}
}
