package store

import (
	"path"
	"path/filepath"
	"slices"
	"testing"
)

// A SEAT'S OWN MEMORY LEAVES THE NODE FILE WHOLE (node migration 0082). The
// file is built as 0081 left it, holding a row in each memory table and the
// memory changelog's stream identity beside another stream's; after 0082 no
// table, index or trigger of the four is left, the changelog's identity is
// gone, and every other stream's identity is where it was.
//
// Mutation: leave a table out of the drops, or widen the delete past the
// memory stream's row, and this goes red.
func TestASeatsOwnMemoryLeavesTheNodeFileWhole(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, err := openPrepared(ctx, filepath.Join(t.TempDir(), "node.db"), Options{})
	if err != nil {
		t.Fatalf("openPrepared: %v", err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	db := &DB{sql: pool, estate: EstateNode}
	if err := db.createMigrationLedger(ctx); err != nil {
		t.Fatal(err)
	}
	const version = "0082_a_seat_keeps_no_memory_of_its_own.sql"
	files, err := schemaVersions(EstateNode)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range files {
		if migrationNumber(name) >= migrationNumber(version) {
			break
		}
		body, err := schemaFS.ReadFile(path.Join("schema", string(EstateNode), name))
		if err != nil {
			t.Fatal(err)
		}
		if err := db.applyOne(ctx, name, string(body)); err != nil {
			t.Fatalf("build the file as 0081 left it: %v", err)
		}
	}
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := pool.ExecContext(ctx, statement, args...); err != nil {
			t.Fatalf("%v\n%s", err, statement)
		}
	}
	exec(`INSERT INTO episodes (id, agent_handle, agent_role, turn_id, started_at,
		ended_at, plan_summary, task_summary, review_outcome, duration_ms)
		VALUES ('e1', 'eng', 'Engineer', 't-e1', 0, 0, 'did', 'woken', 'done', 1)`)
	exec(`INSERT INTO agent_diary (id, agent_id, kind, content, created_at)
		VALUES ('d1', 'a1', 'diary_long', 'seen', 0)`)
	exec(`INSERT INTO agent_onboarding_markers (agent_id, chain_hash, created_at,
		updated_at) VALUES ('a1', 'h', 0, 0)`)
	for _, stream := range []string{"CREWLET_MEMORY", "CREWLET_EVENTS"} {
		exec(`INSERT INTO stream_identity (stream, created_at, seen_at) VALUES (?, 1, 1)`, stream)
	}

	body, err := schemaFS.ReadFile(path.Join("schema", string(EstateNode), version))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.applyOne(ctx, version, string(body)); err != nil {
		t.Fatalf("apply 0082: %v", err)
	}

	for _, table := range []string{"episodes", "agent_diary", "agent_onboarding_markers",
		"memory_change_sequence"} {
		var n int
		if err := pool.QueryRowContext(ctx,
			`SELECT count(*) FROM sqlite_schema WHERE name = ? OR tbl_name = ?`,
			table, table).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Errorf("%s, or an index or trigger on it, survived the migration", table)
		}
	}
	var kept []string
	rows, err := pool.QueryContext(ctx, `SELECT stream FROM stream_identity ORDER BY stream`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var stream string
		if err := rows.Scan(&stream); err != nil {
			t.Fatal(err)
		}
		kept = append(kept, stream)
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(kept, []string{"CREWLET_EVENTS"}) {
		t.Fatalf("stream identities after 0082 = %v, want the events stream's alone", kept)
	}
}
