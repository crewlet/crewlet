package store

import (
	"database/sql"
	"path/filepath"
	"slices"
	"testing"
)

// AN EVENT NAMES NO HOST PHASE: no phase nests under another, so the event
// log keeps no column for one. The case runs the real migrator over a fresh
// node estate, which is what proves the driver takes the drop.
//
// Mutation: leave the column in place (drop the migration), and this fails.
func TestAnEventNamesNoHostPhase(t *testing.T) {
	t.Parallel()
	db, err := OpenEstate(t.Context(), EstateNode,
		filepath.Join(t.TempDir(), "node.db"), Options{})
	if err != nil {
		t.Fatalf("open a node estate: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.Tx(t.Context(), func(tx *sql.Tx) error {
		if columns := columnsOf(t, tx, "crewlet_events"); slices.Contains(columns, "host_phase") {
			t.Errorf("crewlet_events still has a host_phase column: %v", columns)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
