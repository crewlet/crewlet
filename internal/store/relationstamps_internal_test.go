package store

import (
	"database/sql"
	"path"
	"path/filepath"
	"strings"
	"testing"
)

// relationStampsVersion is the replicated migration that stamps each
// dependency edge with the tracker log's instant.
const relationStampsVersion = "0228_a_dependency_edge_ages_on_the_trackers_log.sql"

// estateBefore is an estate migrated to the file before version, with apply to
// run that file on it.
func estateBefore(t *testing.T, estate Estate, version string) (*sql.DB, func() error) {
	t.Helper()
	ctx := t.Context()
	pool, err := openPrepared(ctx, filepath.Join(t.TempDir(), "estate.db"), Options{})
	if err != nil {
		t.Fatalf("openPrepared: %v", err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	db := &DB{sql: pool, estate: estate}
	if err := db.createMigrationLedger(ctx); err != nil {
		t.Fatal(err)
	}
	files, err := schemaVersions(estate)
	if err != nil {
		t.Fatal(err)
	}
	apply := func(name string) error {
		body, err := schemaFS.ReadFile(path.Join("schema", string(estate), name))
		if err != nil {
			t.Fatal(err)
		}
		return db.applyOne(ctx, name, string(body))
	}
	for _, name := range files {
		if migrationNumber(name) >= migrationNumber(version) {
			break
		}
		if err := apply(name); err != nil {
			t.Fatalf("apply %s: %v", name, err)
		}
	}
	return pool, func() error { return apply(version) }
}

// AN UPGRADED ESTATE'S EDGES CARRY THE TRACKER LOG'S INSTANTS (replicated
// migration 0228): each takes the newest broker instant of its dependent's
// history, which is at or after the instant of the record that wrote it, so
// the one-sided repair judges an edge kept before the upgrade late, never
// early; none is left at zero, which every cutoff would take at once; and the
// authored instant, which only the repair read, is gone. Mutation: drop the
// backfill, take the authored instant or the oldest history row's, or keep
// the column, and a case goes red.
func TestAnUpgradedEstatesEdgesCarryTheTrackerLogsInstants(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, migrate := estateBefore(t, EstateReplicated, relationStampsVersion)
	exec := func(statement string) {
		t.Helper()
		if _, err := pool.ExecContext(ctx, statement); err != nil {
			t.Fatalf("%v\n%s", err, statement)
		}
	}
	// The dependent's two records: the one that wrote the edge at 2000, and a
	// later touch at 3000. The edge was authored at 9000 on a writer ahead.
	exec(`INSERT INTO tracker_history (id, subject_kind, subject_id, kind, log_seq, log_stream,
		created_at, broker_at, document) VALUES ('h-1', 'task', 'dep', 'relations', 1, 's', 9000, 2000, x'')`)
	exec(`INSERT INTO tracker_history (id, subject_kind, subject_id, kind, log_seq, log_stream,
		created_at, broker_at, document) VALUES ('h-2', 'task', 'dep', 'fields', 2, 's', 9100, 3000, x'')`)
	exec(`INSERT INTO tracker_history (id, subject_kind, subject_id, kind, log_seq, log_stream,
		created_at, broker_at, document) VALUES ('h-3', 'task', 'other', 'fields', 3, 's', 9200, 5000, x'')`)
	exec(`INSERT INTO tracker_relations (task_id, other_id, kind, one_sided, created_at)
		VALUES ('dep', 'blk', 'waiting_on', 1, 9000)`)
	exec(`INSERT INTO tracker_relations (task_id, other_id, kind, created_at)
		VALUES ('dep', 'doc', 'page', 9000)`)
	if err := migrate(); err != nil {
		t.Fatalf("apply %s: %v", relationStampsVersion, err)
	}

	for _, c := range []struct {
		label, statement string
		want             int
	}{
		{"every edge at its dependent's newest broker instant", `SELECT COUNT(*) FROM tracker_relations
			WHERE task_id = 'dep' AND broker_at = 3000`, 2},
		{"no edge left at zero", `SELECT COUNT(*) FROM tracker_relations WHERE broker_at = 0`, 0},
	} {
		var got int
		if err := pool.QueryRowContext(ctx, c.statement).Scan(&got); err != nil {
			t.Fatalf("%s: %v", c.label, err)
		}
		if got != c.want {
			t.Errorf("%s: %d rows, want %d", c.label, got, c.want)
		}
	}
	// AND THE AUTHORED INSTANT IS GONE: the repair was its one reader.
	if _, err := pool.ExecContext(ctx, `SELECT created_at FROM tracker_relations`); err == nil {
		t.Error("tracker_relations still has created_at, which nothing reads")
	}
}

// AN EDGE WITH NO HISTORY STOPS THE UPGRADE, loudly, rather than taking an
// instant nobody can vouch for: history has no retention sweep and every task
// apply writes its row, so such an edge is a broken estate, and a guess would
// repair a live gesture's edge early. The file rolls back whole, so the
// estate stays at the file before. Mutation: fall back to the authored instant
// or to zero, and this goes red.
func TestAnEdgeWithNoHistoryStopsTheUpgrade(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, migrate := estateBefore(t, EstateReplicated, relationStampsVersion)
	if _, err := pool.ExecContext(ctx, `INSERT INTO tracker_relations (task_id, other_id, kind, created_at)
		VALUES ('orphan', 'blk', 'waiting_on', 9000)`); err != nil {
		t.Fatal(err)
	}
	err := migrate()
	if err == nil || !strings.Contains(err.Error(), relationStampsVersion) ||
		!strings.Contains(err.Error(), "broker_at") {
		t.Fatalf("applying %s over an edge with no history = %v, want it refused naming the column",
			relationStampsVersion, err)
	}
	var recorded int
	if err := pool.QueryRowContext(ctx, `SELECT COUNT(*) FROM schema_migrations WHERE version = ?`,
		relationStampsVersion).Scan(&recorded); err != nil {
		t.Fatal(err)
	}
	if recorded != 0 {
		t.Errorf("%s is recorded applied after it failed", relationStampsVersion)
	}
	if _, err := pool.ExecContext(ctx, `SELECT broker_at FROM tracker_relations`); err == nil {
		t.Error("tracker_relations has broker_at after the file failed: it did not roll back whole")
	}
}
