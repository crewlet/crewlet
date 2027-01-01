package store_test

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"testing"

	turso "turso.tech/database/tursogo"

	"github.com/crewlet/crewlet/internal/store"
)

// A VALUE THAT CAN'T BE DECODED IS AN ANSWER ABOUT THE FILE, and a store that is closed, busy or out of time gave none: only
// for the first is anybody told to put another file in its place.
func TestADamagedValueIsNotAStoreThatGaveNoAnswer(t *testing.T) {
	t.Parallel()
	db, err := store.OpenEstate(t.Context(), store.EstateReplicated, filepath.Join(t.TempDir(), "r.db"), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	read := func(ctx context.Context, query string) error {
		return db.Read(ctx, func(tx *sql.Tx) error {
			var n int64
			return tx.QueryRowContext(ctx, query).Scan(&n)
		})
	}
	if err := read(t.Context(), `SELECT 'g0'`); err == nil || store.Unanswered(fmt.Errorf("read it: %w", err)) || store.Broken(err) {
		t.Errorf("a wrong value (%v) reads as a store that gave no answer, or as a broken file", err)
	}
	for _, broken := range []error{turso.ErrTursoCorrupt, turso.ErrTursoNotADb} {
		if err := fmt.Errorf("read it: %w: database is locked", broken); store.Unanswered(err) || !store.Broken(err) {
			t.Errorf("%v reads as a file that may be whole", err)
		}
	}
	over, cancel := context.WithCancel(t.Context())
	cancel()
	silent := map[string]error{"busy": store.ErrBusy, "its lock": fmt.Errorf("database is locked"),
		"a full disk": turso.ErrTursoDatabaseFull, "no kind of its own": read(t.Context(), `SELECT n FROM no_such_table`), "out of time": read(over, `SELECT 1`)}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	silent["closed"] = read(t.Context(), `SELECT 1`)
	for what, err := range silent {
		if err == nil || !store.Unanswered(fmt.Errorf("read it: %w", err)) || store.Broken(err) {
			t.Errorf("%s: %v reads as an answer about the file", what, err)
		}
	}
	if store.Unanswered(nil) || store.Broken(nil) {
		t.Error("a read that succeeded gave no answer")
	}
}
