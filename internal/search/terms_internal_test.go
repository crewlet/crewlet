package search

import (
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
)

// EVERY TERM NO DOCUMENT HOLDS ANY MORE IS FORGOTTEN, however many one batch lets
// go of: long pages rewritten together can drop more than a statement may name,
// and nothing later takes out a count left at nought. One that another document
// holds keeps its count.
//
// Mutation: forget what the first statement names alone.
func TestEveryTermNoDocumentHoldsIsForgotten(t *testing.T) {
	t.Parallel()
	db := storetest.OpenNode(t, filepath.Join(t.TempDir(), "node.db"), store.Options{})
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close the store: %v", err)
		}
	})
	move := func(by int, terms ...string) {
		t.Helper()
		var m corpusMove
		for _, term := range terms {
			m.term(term, by)
		}
		if err := db.Tx(t.Context(), func(tx *sql.Tx) error { return m.record(t.Context(), tx, 2) }); err != nil {
			t.Fatal(err)
		}
	}
	move(1, "deploy", "migration", "queue", "rollback", "worker")
	move(1, "queue")
	move(-1, "deploy", "migration", "queue", "rollback", "worker")
	var kept sql.NullString
	if err := db.SQL().QueryRowContext(t.Context(),
		`SELECT group_concat(term || ' ' || docs, ', ') FROM kb_terms`).Scan(&kept); err != nil {
		t.Fatal(err)
	}
	if kept.String != "queue 1" {
		t.Errorf("the index keeps %q, want the one term another document holds", kept.String)
	}
}
