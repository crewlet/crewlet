package store

import (
	"database/sql"
	"path"
	"path/filepath"
	"testing"
)

// AN UPGRADED ESTATE'S ADVISOR ROWS CARRY THE LOG'S STAMPS (replicated
// migration 0227). The file is built as 0226 left it, so 0227 backfills rows
// a data node already held: after it, no row has a zero stamp but an episode
// still standing, whose clear nobody took, and a run no record answered yet;
// a line keeps no fleet start, which it never carried; each cleared episode
// keeps the span between its instants, none where that span is not positive.
// The retention and the alarm window cut on these stamps, and a zero one never
// cuts, so a row left at zero would outlive every retention. Mutation: drop
// any backfill, or its condition, and a case goes red.
func TestAnUpgradedEstatesAdvisorRowsCarryTheLogsStamps(t *testing.T) {
	t.Parallel()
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
	const version = "0227_the_advisor_cuts_on_the_logs_own_stamps.sql"
	files, err := schemaVersions(EstateReplicated)
	if err != nil {
		t.Fatal(err)
	}
	apply := func(name string) {
		t.Helper()
		body, err := schemaFS.ReadFile(path.Join("schema", string(EstateReplicated), name))
		if err != nil {
			t.Fatal(err)
		}
		if err := db.applyOne(ctx, name, string(body)); err != nil {
			t.Fatalf("apply %s: %v", name, err)
		}
	}
	for _, name := range files {
		if migrationNumber(name) >= migrationNumber(version) {
			break
		}
		apply(name)
	}
	exec := func(statement string) {
		t.Helper()
		if _, err := pool.ExecContext(ctx, statement); err != nil {
			t.Fatalf("%v\n%s", err, statement)
		}
	}
	exec(`INSERT INTO advisor_alarm_episodes (series_id, raised_position, node, kind, raised_at, cleared_at,
		cleared_position) VALUES ('cleared', 1, 'data-1', 'pool_starved', 1000, 61000, 2)`)
	exec(`INSERT INTO advisor_alarm_episodes (series_id, raised_position, node, kind, raised_at, cleared_at,
		cleared_position) VALUES ('stepped', 1, 'data-1', 'pool_starved', 5000, 4000, 2)`)
	exec(`INSERT INTO advisor_alarm_episodes (series_id, raised_position, node, kind, raised_at)
		VALUES ('standing', 1, 'data-1', 'pool_starved', 7000)`)
	exec(`INSERT INTO advisor_runs (run_id, status, started_at, ended_at, position) VALUES ('done', 'done', 10, 20, 1)`)
	exec(`INSERT INTO advisor_runs (run_id, requested_at, position) VALUES ('asked', 30, 2)`)
	exec(`INSERT INTO advisor_run_progress (run_id, at, text, position) VALUES ('deep', 40, 'x', 3)`)
	exec(`INSERT INTO advisor_run_checkpoint (run_id, at, body, position) VALUES ('deep', 50, '{}', 4)`)
	apply(version)

	for _, c := range []struct {
		label, statement string
		want             int
	}{
		{"every raise stamped at its instant", `SELECT COUNT(*) FROM advisor_alarm_episodes
			WHERE raised_logged_at = raised_at AND raised_logged_at != 0`, 3},
		{"every clear stamped at its instant", `SELECT COUNT(*) FROM advisor_alarm_episodes
			WHERE cleared_position IS NOT NULL AND cleared_logged_at = cleared_at`, 2},
		{"no stamp on the standing episode's clear", `SELECT COUNT(*) FROM advisor_alarm_episodes
			WHERE series_id = 'standing' AND cleared_logged_at = 0 AND stood_for_micros IS NULL`, 1},
		{"the cleared episode's span", `SELECT COUNT(*) FROM advisor_alarm_episodes
			WHERE series_id = 'cleared' AND stood_for_micros = 60000`, 1},
		{"no span where the clear came first", `SELECT COUNT(*) FROM advisor_alarm_episodes
			WHERE series_id = 'stepped' AND stood_for_micros IS NULL`, 1},
		{"the ended run stamped at its end", `SELECT COUNT(*) FROM advisor_runs
			WHERE run_id = 'done' AND recorded_at = 20`, 1},
		{"no stamp on the run no record answered", `SELECT COUNT(*) FROM advisor_runs
			WHERE run_id = 'asked' AND recorded_at = 0`, 1},
		{"the line stamped at its instant", `SELECT COUNT(*) FROM advisor_run_progress WHERE logged_at = 40`, 1},
		{"no fleet start on a line that carried none", `SELECT COUNT(*) FROM advisor_run_progress
			WHERE run_started = 0`, 1},
		{"the checkpoint stamped at its instant", `SELECT COUNT(*) FROM advisor_run_checkpoint
			WHERE logged_at = 50`, 1},
		{"no other zero stamp", `SELECT
			(SELECT COUNT(*) FROM advisor_alarm_episodes WHERE raised_logged_at = 0
				OR (cleared_position IS NOT NULL AND cleared_logged_at = 0)) +
			(SELECT COUNT(*) FROM advisor_runs WHERE status != '' AND recorded_at = 0) +
			(SELECT COUNT(*) FROM advisor_run_progress WHERE logged_at = 0) +
			(SELECT COUNT(*) FROM advisor_run_checkpoint WHERE logged_at = 0)`, 0},
	} {
		var got sql.NullInt64
		if err := pool.QueryRowContext(ctx, c.statement).Scan(&got); err != nil {
			t.Fatalf("%s: %v", c.label, err)
		}
		if int(got.Int64) != c.want {
			t.Errorf("%s: %d rows, want %d", c.label, got.Int64, c.want)
		}
	}
}
