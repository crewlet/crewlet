package executor

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/crewlet/crewlet/internal/store"
)

// jobsHeld is the holds of Codex's memory pipeline (0.171.0's
// memory_migrations/0001_memories.sql): a claimed row is `running`, and
// nobody else's until its lease_until has passed.
var jobsHeld = storeRelease{Table: "jobs", KindColumn: "kind",
	Kinds: []string{"memory_stage1", "memory_consolidate_global"}, StateIn: "status", State: "running",
	Since: "started_at", Until: "lease_until"}

const jobsTable = `CREATE TABLE jobs (kind TEXT NOT NULL, job_key TEXT NOT NULL, status TEXT NOT NULL,
	started_at INTEGER, lease_until INTEGER, last_error TEXT, PRIMARY KEY (kind, job_key))`

// madeStore is a store's bytes, made by stmts.
func madeStore(t *testing.T, stmts ...string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "made")
	db, err := store.CreateForeign(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range stmts {
		if _, err = db.ExecContext(t.Context(), s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
	if err = store.Checkpoint(t.Context(), db, p); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// releasedBy is the store a take of body keeps, its row ending jobsHeld.
func releasedBy(t *testing.T, body string) []byte {
	t.Helper()
	r, box, _ := memoryBox(t)
	restoreStored(t, r, box)
	put(t, PathsFor(box).Home, declaredAt, body)
	row := databaseRow
	row.Releases = []storeRelease{jobsHeld}
	take, err := r.takeRow(t.Context(), box, nil, (&storeRoom{}).memoryRoom(t.TempDir()), true, row, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if take.Stores[declaredAt] == nil {
		t.Fatalf("the take kept no store: %+v", take)
	}
	return storeContent(t, take.Stores[declaredAt])
}

// A WORKER'S HOLD ENDS WITH ITS RUN: a take ends each hold its row declares at
// the time it began, so the seat's next run takes that work up at once; a row
// in another state, of another kind, or whose hold already ended is carried as
// it was, and the store's own trigger never fires for it.
//
// Mutations, each red: end no hold, end one of any state, end one of any kind,
// end it at zero, or make the triggers first.
func TestATakeEndsTheHoldsOfAWorkerThatEndedWithItsRun(t *testing.T) {
	t.Parallel()
	db := openStore(t, releasedBy(t, madeStore(t, jobsTable, `CREATE TABLE seen (n INTEGER)`,
		`INSERT INTO jobs VALUES ('memory_stage1', 'cut', 'running', 1000, 4600, NULL),
			('memory_consolidate_global', 'global', 'running', 2000, 5600, NULL),
			('memory_stage1', 'failed', 'error', 1000, 4600, 'why'),
			('memory_stage1', 'unknown', 'waiting', 1000, 4600, NULL),
			('another_kind', 'other', 'running', 1000, 4600, NULL),
			('memory_stage1', 'lapsed', 'running', 1000, 900, NULL),
			('memory_stage1', 'unheld', 'running', 1000, NULL, NULL)`,
		`CREATE TRIGGER told AFTER UPDATE ON jobs BEGIN INSERT INTO seen VALUES (1); END`)))
	want := map[string]any{"cut": int64(1000), "global": int64(2000), "failed": int64(4600), "unknown": int64(4600),
		"other": int64(4600), "lapsed": int64(900), "unheld": nil}
	rows := rowsOf(t, db, "jobs")
	if len(rows) != len(want) {
		t.Fatalf("the copy holds %d jobs, want %d", len(rows), len(want))
	}
	for _, row := range rows { // rowid, kind, job_key, status, started_at, lease_until, last_error
		key, _ := row[2].(string)
		if until, known := want[key]; !known || row[5] != until {
			t.Errorf("job %q is held until %v, want %v", key, row[5], until)
		}
	}
	if fired := rowsOf(t, db, "seen"); len(fired) != 0 {
		t.Errorf("the store's trigger fired %d times", len(fired))
	}
}

// A STORE OF ANOTHER SHAPE IS CARRIED AS IT IS: one without the table a
// release names, or whose table lacks one of its columns, is kept whole.
//
// Mutation, red: refuse a store the release does not fit.
func TestAStoreOfAnotherShapeIsCarriedWithItsHolds(t *testing.T) {
	t.Parallel()
	for name, made := range map[string][]string{
		"no such table": {`CREATE TABLE work (status TEXT, lease_until INTEGER)`,
			`INSERT INTO work VALUES ('running', 4600)`},
		"no such column": {`CREATE TABLE jobs (kind TEXT, status TEXT, lease_until INTEGER)`,
			`INSERT INTO jobs VALUES ('memory_stage1', 'running', 4600)`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			table := "jobs"
			if name == "no such table" {
				table = "work"
			}
			rows := rowsOf(t, openStore(t, releasedBy(t, madeStore(t, made...))), table)
			if len(rows) != 1 || rows[0][len(rows[0])-1] != int64(4600) {
				t.Errorf("the copy holds %v, want the row as it was", rows)
			}
		})
	}
}
