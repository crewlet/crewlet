package storetest

import (
	"context"
	"database/sql"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/crewlet/crewlet/internal/store"
)

// Tables is every table one estate's embedded schema LEAVES BEHIND, read
// from a database that schema has just been applied to.
//
// FROM THE DATABASE, NOT FROM THE DDL'S TEXT. The derivation was a regular
// expression over the migrations, and it read a COMMENT as a table:
// replicated/0014 explains itself with "a CREATE TABLE plus an applier", and
// every gate built on this saw a replicated table called `plus`. A phantom
// table is a boundary a statement can cross by naming a word, and a missing
// one — a table built by a statement the pattern did not anticipate — is a
// write no gate watches. sqlite_master is what the migrations actually built,
// after every drop and every rebuild, which is also why no ordering rule over
// creates and drops has to be restated here.
func Tables(t testing.TB, estate store.Estate) map[string]bool {
	t.Helper()
	tables, err := estateTables(estate)
	if err != nil {
		t.Fatalf("derive the %s estate's tables: %v", estate, err)
	}
	return maps.Clone(tables)
}

// estateTables applies each estate's schema ONCE per test binary: several
// tests of one binary ask, some in parallel, and the answer is a property of
// the binary.
var estateTables = func() func(store.Estate) (map[string]bool, error) {
	var mu sync.Mutex
	done := map[store.Estate]map[string]bool{}
	return func(estate store.Estate) (map[string]bool, error) {
		mu.Lock()
		defer mu.Unlock()
		if tables, ok := done[estate]; ok {
			return tables, nil
		}
		dir, err := os.MkdirTemp("", "estate-tables-*")
		if err != nil {
			return nil, err
		}
		defer func() { _ = os.RemoveAll(dir) }()
		db, err := store.OpenEstate(context.Background(), estate,
			filepath.Join(dir, string(estate)+".db"), store.Options{})
		if err != nil {
			return nil, err
		}
		defer func() { _ = db.Close() }()
		tables := map[string]bool{}
		err = db.Read(context.Background(), func(tx *sql.Tx) error {
			rows, queryErr := tx.Query(`SELECT name FROM sqlite_master WHERE type = 'table'`)
			if queryErr != nil {
				return queryErr
			}
			defer func() { _ = rows.Close() }()
			for rows.Next() {
				var name string
				if scanErr := rows.Scan(&name); scanErr != nil {
					return scanErr
				}
				tables[strings.ToLower(name)] = true
			}
			return rows.Err()
		})
		if err != nil {
			return nil, err
		}
		// schema_migrations is created by the migrator rather than by a
		// file, and exists in BOTH estates — so it is neither estate's and
		// naming it is never a crossing. The database engine's own
		// bookkeeping is nobody's either: SQLite's `sqlite_` tables, and
		// the sequence table Turso keeps behind an AUTOINCREMENT column,
		// which no statement of ours names.
		for name := range tables {
			if name == "schema_migrations" || strings.HasPrefix(name, "sqlite_") ||
				strings.HasPrefix(name, "__turso_internal_") {
				delete(tables, name)
			}
		}
		done[estate] = tables
		return tables, nil
	}
}()
