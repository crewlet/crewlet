package store

import (
	"database/sql"
	"path"
	"path/filepath"
	"slices"
	"testing"
)

// AN UPGRADED CHECKPOINT KEEPS WHAT ITS REANCHOR MADE VOID (replicated migration 0249). The
// file is built as 0248 left it, with a checkpoint an abandoned reanchor placed, one a
// restored one did and one no reanchor did. A rule lost here would apply records of a
// generation the rows never held. The same step brings along the rule of a snapshot an
// earlier build took, which is opened like any other file once it is installed.
//
// Mutations: insert nothing; swap the two generations; take the third row along as well.
func TestAnUpgradedCheckpointKeepsWhatItsReanchorMadeVoid(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, upgrade := builtBefore(t, "0249_a_reanchor_is_a_row_of_its_own.sql")
	for _, row := range [][]any{{"abandoned", 5, 10, 3, 5, 0}, {"restored", 2, 20, 1, 2, 21}, {"followed", 0, 30, 0, 0, 0}} {
		if _, err := pool.ExecContext(ctx, `INSERT INTO statelog_cursor (stream, generation, seq, void_after, void_before,
			stale_after, stream_created_at, updated_at, applied_version) VALUES (?, ?, ?, ?, ?, ?, 1, 1, 7)`, row...); err != nil {
			t.Fatalf("place the checkpoint %v: %v", row, err)
		}
	}
	upgrade()

	read := func(statement string, width int) [][]any {
		t.Helper()
		rows, err := pool.QueryContext(ctx, statement)
		if err != nil {
			t.Fatalf("%v\n%s", err, statement)
		}
		defer func() { _ = rows.Close() }()
		var out [][]any
		for rows.Next() {
			row, into := make([]any, width), make([]any, width)
			for i := range row {
				into[i] = &row[i]
			}
			if err := rows.Scan(into...); err != nil {
				t.Fatal(err)
			}
			out = append(out, row)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return out
	}
	same := func(a, b []any) bool { return slices.Equal(a, b) }
	want := [][]any{{"abandoned", int64(5), int64(3), int64(0), int64(0), int64(0)},
		{"restored", int64(2), int64(1), int64(21), int64(0), int64(0)}}
	if got := read(`SELECT stream, generation, from_generation, stale_after, opener_seq, opener_stored_at
		FROM statelog_reanchored ORDER BY stream`, 6); !slices.EqualFunc(got, want, same) {
		t.Errorf("the reanchors are %v, want %v", got, want)
	}
	want = [][]any{{"abandoned", int64(5), int64(10), int64(7)}, {"followed", int64(0), int64(30), int64(7)},
		{"restored", int64(2), int64(20), int64(7)}}
	if got := read(`SELECT stream, generation, seq, applied_version FROM statelog_cursor ORDER BY stream`, 4); !slices.EqualFunc(got, want, same) {
		t.Errorf("the checkpoints are %v, want each as it stood, %v", got, want)
	}
	for _, column := range []string{"void_after", "void_before", "stale_after"} {
		if _, err := pool.ExecContext(ctx, `SELECT `+column+` FROM statelog_cursor`); err == nil {
			t.Errorf("the checkpoint row still says %s, which nothing keeps up", column)
		}
	}
}

// AN UPGRADED CHECKPOINT NAMES NO FIELD ITS ROWS NEEDED (replicated migration 0253), whatever
// version they were applied at: every build that reads a checkpoint's names reads every field
// from before there were names. A checkpoint that said nothing would stop its log at the first
// record needing a field, and have every snapshot of the file refused.
//
// Mutation: add the column with no default.
func TestAnUpgradedCheckpointNamesNoFieldItsRowsNeeded(t *testing.T) {
	t.Parallel()
	pool, upgrade := builtBefore(t, "0253_a_record_names_the_fields_it_needs.sql")
	if _, err := pool.ExecContext(t.Context(), `INSERT INTO statelog_cursor (stream, generation, seq,
		stream_created_at, updated_at, applied_version) VALUES ('followed', 0, 30, 1, 1, 7)`); err != nil {
		t.Fatalf("place the checkpoint: %v", err)
	}
	upgrade()
	var fields sql.NullString
	if err := pool.QueryRowContext(t.Context(),
		`SELECT applied_fields FROM statelog_cursor`).Scan(&fields); err != nil {
		t.Fatal(err)
	}
	if fields.String != "[]" {
		t.Errorf("the upgraded checkpoint's fields are %+v, want an empty list", fields)
	}
}

// builtBefore is a replicated file as the build before migration version left it, and the step
// that applies that migration alone.
func builtBefore(t *testing.T, version string) (*sql.DB, func()) {
	t.Helper()
	ctx := t.Context()
	pool, err := openPrepared(ctx, filepath.Join(t.TempDir(), "replicated.db"), Options{})
	if err != nil {
		t.Fatalf("openPrepared: %v", err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	db := &DB{sql: pool, estate: EstateReplicated}
	if err := db.createMigrationLedger(ctx); err != nil {
		t.Fatal(err)
	}
	files, err := schemaVersions(EstateReplicated)
	if err != nil {
		t.Fatal(err)
	}
	at := slices.Index(files, version)
	if at < 0 {
		t.Fatalf("this build carries no %s", version)
	}
	apply := func(names []string) {
		t.Helper()
		for _, name := range names {
			body, err := schemaFS.ReadFile(path.Join("schema", string(EstateReplicated), name))
			if err != nil {
				t.Fatal(err)
			}
			if err := db.applyOne(ctx, name, string(body)); err != nil {
				t.Fatalf("apply %s: %v", name, err)
			}
		}
	}
	apply(files[:at])
	return pool, func() { t.Helper(); apply(files[at : at+1]) }
}
