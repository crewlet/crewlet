package executor

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/prereqtest"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// The fixtures this file's cases search: the compacted session stands for a
// session of the seat's the launch hands, the failed one for a copy an earlier
// run left in the store that this launch does not.
const (
	hermesContinuedID = "local-5ce85016f900d581d907a3b31188a495db138d524f1f8fe72a0a6b1324fa4b55"
	hermesSearchedID  = "local-ea1f3946d3520be16f611ee7367518e570e846c06e424cd32a9a70382b40fccb"
	hermesForeignID   = "local-787296bfc9ca5a4e71a50693dc3b27a5aa76a9575c4188e0cca1d792da08da29"
)

// hermesSearchedProbe answers, for the store at argv[1], its sessions' ids
// and how many rows each full-text index finds for the words the two
// searched fixtures hold: lorem3 (the handed session) and processed (the
// stale copy).
const hermesSearchedProbe = `import sqlite3, sys
db = sqlite3.connect(sys.argv[1])
ids = sorted(r[0] for r in db.execute("select id from sessions"))
fts = lambda t, w: db.execute("select count(*) from %s where %s match ?" % (t, t), (w,)).fetchone()[0]
print(" ".join(ids), fts("messages_fts", "lorem3"), fts("messages_fts_trigram", "orem3"),
      fts("messages_fts", "processed"))`

// hermesStoreHolds runs [hermesSearchedProbe] over the store at db.
func hermesStoreHolds(t *testing.T, db string) string {
	t.Helper()
	python := prereqtest.OnPath(t, "python3", "the case reads the store", "install python3")
	out, err := exec.Command(python, "-I", "-c", hermesSearchedProbe, db).CombinedOutput()
	if err != nil {
		t.Fatalf("probing the store: %v: %s", err, out)
	}
	return strings.TrimSpace(string(out))
}

// hermesStoreIDs answers the ids of the sessions the store at db holds, ""
// where there is no store.
func hermesStoreIDs(t *testing.T, db string) string {
	t.Helper()
	if _, err := os.Stat(db); errors.Is(err, fs.ErrNotExist) {
		return ""
	}
	held := strings.Fields(hermesStoreHolds(t, db))
	return strings.Join(held[:len(held)-3], " ")
}

// hermesSearchDir writes each named 0.23.3 fixture into a directory of its own
// as the script hands the carry script's search its archives, each a run's
// archive named by its place, and returns it.
func hermesSearchDir(t *testing.T, fixtures ...string) string {
	t.Helper()
	members := make([][]byte, len(fixtures))
	for i, f := range fixtures {
		members[i] = hermesFixture(t, "0.23.3", f)
	}
	return hermesArchiveDir(t, members...)
}

// hermesArchiveDir writes each member into a directory of its own as a run's
// archive, named by its place, and returns it.
func hermesArchiveDir(t *testing.T, members ...[]byte) string {
	t.Helper()
	dir := t.TempDir()
	for i, member := range members {
		archive := kimiArchive(t, map[string][]byte{hermesArchiveMember: member})
		if err := os.WriteFile(filepath.Join(dir, "a"+strconv.Itoa(i)), archive, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// hermesSearch runs the carry script's search of the archives in dir into the
// store at db for title, what it holds of earlier searches named beside it
// ([hermesHeld]), and answers its answer and what it wrote of each archive.
func hermesSearch(t *testing.T, db, title, dir string) (answer, out string) {
	t.Helper()
	outPath := filepath.Join(t.TempDir(), "searched")
	answer = hermesCarry(t, "search", db, title, dir, hermesHeld(db), outPath)
	raw, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	return answer, string(raw)
}

// hermesHeld is where a case's search names what the store at db holds of the
// seat's other sessions, beside it as a box keeps it beside its store.
func hermesHeld(db string) string { return db + ".held" }

// hermesRestored is a store holding the steered fixture's session alone, as a
// restore builds it, at db in a directory of its own.
func hermesRestored(t *testing.T) (db string) {
	t.Helper()
	dir := t.TempDir()
	db = filepath.Join(dir, "state.db")
	continued := filepath.Join(dir, "session.jsonl")
	if err := os.WriteFile(continued, hermesFixture(t, "0.23.3", "session-steered.jsonl"), 0o600); err != nil {
		t.Fatal(err)
	}
	hermesCarry(t, "restore", continued, db, filepath.Join(dir, "policy"), hermesFixtureTitle)
	return db
}

// A HERMES STORE HOLDS THE RUN'S SESSION AND THE SESSIONS ITS LAUNCH HANDED,
// AND NO OTHER: a searched session is taken in beside the continued one, its
// messages numbered past the store's, so both full-text indexes find its
// words; one already there is named in_store; one an earlier run took in that
// this launch does not hand is gone; a session no record names is deleted;
// a fresh session's store holds the searched ones alone, or none; and the
// run's pack carries nothing of another's, not even a key.
//
// Mutation: keep a session nothing names, or delete one of the run's tree
// beside it, number the messages from their archive's ids, keep the store of
// a fresh run, take or misname a member a session of which is there, or drop
// the dump's filter on keys naming another session, and a row goes red.
func TestAHermesStoreHoldsItsSessionAndTheSessionsItWasHandedAlone(t *testing.T) {
	t.Parallel()
	db := hermesRestored(t)
	// A SESSION THIS LAUNCH DOES NOT HAND, left in the store by an earlier run.
	if got, _ := hermesSearch(t, db, hermesFixtureTitle, hermesSearchDir(t, "session-failed.jsonl")); got != "crewlet-carry ok 1\n" {
		t.Fatalf("search answered %q, want the one archive taken", got)
	}
	got, out := hermesSearch(t, db, hermesFixtureTitle, hermesSearchDir(t, "session-compacted.jsonl", "session-steered.jsonl"))
	if got != "crewlet-carry ok 1\n" || out != "removed a0\ntaken a0 "+hermesSearchedID+"\nskipped a1 in_store\n" {
		t.Fatalf("search answered %q and wrote %q, want the searched session taken and the continued one not again",
			got, out)
	}
	held := strings.Fields(hermesStoreHolds(t, db))
	if len(held) != 5 || held[0] != hermesContinuedID || held[1] != hermesSearchedID {
		t.Fatalf("the store holds %q, want the continued session and the searched one alone", held)
	}
	if held[2] == "0" || held[3] == "0" {
		t.Errorf("the full-text indexes find the searched session's words %s and %s times, want them found", held[2], held[3])
	}
	if held[4] != "0" {
		t.Errorf("a session the launch did not hand is still found in the store (%s rows)", held[4])
	}
	python := prereqtest.OnPath(t, "python3", "the case writes a bookkeeping key", "install python3")
	key := `import sqlite3, sys
db = sqlite3.connect(sys.argv[1])
db.execute("insert into state_meta (key, value) values (?, 'seen')", ("search.cache." + sys.argv[2],))
db.commit()`
	if out, err := exec.Command(python, "-I", "-c", key, db, hermesSearchedID).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	dump := hermesCarry(t, "dump", db, hermesFixtureTitle, "/dev/null")
	if strings.Contains(dump, "lorem3") || strings.Contains(dump, hermesSearchedID) || strings.Contains(dump, hermesForeignID) {
		t.Error("the pack of the run's session carries another session's rows or a key naming one")
	}
	if !strings.Contains(dump, "steer me") {
		t.Error("the pack of the run's session lost its own rows")
	}
	// A SESSION NO RECORD NAMES, such as one an older run left: deleted, and the run's own kept.
	if err := os.Remove(hermesHeld(db)); err != nil {
		t.Fatal(err)
	}
	if got, out := hermesSearch(t, db, hermesFixtureTitle, t.TempDir()); got != "crewlet-carry ok 0\n" || out != "" ||
		hermesStoreIDs(t, db) != hermesContinuedID {
		t.Fatalf("search answered %q and wrote %q, and the store holds %q: want the run's session alone", got, out,
			hermesStoreIDs(t, db))
	}

	t.Run("a session of its own", func(t *testing.T) {
		if got, _ := hermesSearch(t, db, "", hermesSearchDir(t, "session-compacted.jsonl")); got != "crewlet-carry ok 1\n" {
			t.Fatalf("search answered %q, want the searched session taken", got)
		}
		if held := strings.Fields(hermesStoreHolds(t, db)); len(held) != 4 || held[0] != hermesSearchedID || held[1] == "0" {
			t.Errorf("the fresh run's store holds %q, want the searched session alone, found", held)
		}
		if got, _ := hermesSearch(t, db, "", t.TempDir()); got != "crewlet-carry ok 0\n" {
			t.Fatalf("search answered %q, want none taken", got)
		}
		if _, err := os.Stat(db); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("a fresh run searching nothing kept a store (%v), want none", err)
		}
	})
}

// hermesDelegation is a row of the store's async_delegations from the session
// argv[3], of the one argv[4] names where it is given, which no pack carries
// and a search keeps as the run's own: one the store holds after a search is
// the store as the run left it, never one a search built again, and one
// naming a session to delete refuses its delete.
const hermesDelegation = `import sqlite3, sys
db = sqlite3.connect(sys.argv[1])
if sys.argv[2] == "add":
    parent = sys.argv[4] if len(sys.argv) > 4 else None
    db.execute("insert into async_delegations (delegation_id, origin_session, parent_session_id, state, dispatched_at, "
               "updated_at) values (?, ?, ?, 'done', 1, 1)", ("d-" + sys.argv[3][-12:] + (parent or "")[-6:], sys.argv[3], parent))
    db.commit()
print(db.execute("select count(*) from async_delegations").fetchone()[0])`

// A HERMES STORE KEEPS THE SESSIONS IT TOOK IN, RECONCILED IN PLACE: a launch
// handing the same archive keeps its session unread, one handing it changed
// takes the new one in its place, and one handing none deletes it, messages,
// index entries and system prompts with it, in place (a row no pack carries
// survives). No session of the run's own tree is deleted, whatever the record
// says; a delete the store refuses, or a record this build does not write, is
// said, and the store built again.
//
// Mutation: read an archive held unchanged again, keep one changed, skip the
// delete's message deletes, delete the sessions before their messages, leave
// the system prompts, delete an id of the run's tree, say nothing of a refused
// delete, or keep a store whose record names no version or another: red.
func TestAHermesStoreKeepsTheSessionsItTookInReconciledInPlace(t *testing.T) {
	t.Parallel()
	python := prereqtest.OnPath(t, "python3", "the case reads the store", "install python3")
	py := func(t *testing.T, script string, args ...string) string {
		t.Helper()
		out, err := exec.Command(python, append([]string{"-I", "-c", script}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return strings.TrimSpace(string(out))
	}
	prompts := `import sqlite3, sys
db = sqlite3.connect(sys.argv[1])
print(db.execute("select count(*) from system_prompts").fetchone()[0])`
	db := hermesRestored(t)
	before, ownPrompts := hermesStoreHolds(t, db), py(t, prompts, db)
	py(t, hermesDelegation, db, "add", hermesContinuedID)
	compacted := hermesFixture(t, "0.23.3", "session-compacted.jsonl")
	for _, step := range []struct {
		name   string
		member []byte
		out    string
	}{
		{"taken", compacted, "taken a0 " + hermesSearchedID + "\n"},
		{"held unchanged", compacted, "kept a0 " + hermesSearchedID + "\n"},
		{"changed", append(bytes.Clone(compacted), '\n'), "removed a0\ntaken a0 " + hermesSearchedID + "\n"},
	} {
		dir := hermesArchiveDir(t, step.member)
		if got, out := hermesSearch(t, db, hermesFixtureTitle, dir); got != "crewlet-carry ok 1\n" || out != step.out {
			t.Fatalf("%s: search answered %q and wrote %q, want %q", step.name, got, out, step.out)
		}
		if held := strings.Fields(hermesStoreHolds(t, db)); len(held) != 5 || held[1] != hermesSearchedID || held[2] == "0" {
			t.Fatalf("%s: the store holds %q, want the searched session beside the run's, found", step.name, held)
		}
		if n := py(t, hermesDelegation, db, "count"); n != "1" {
			t.Errorf("%s: the store holds %s delegations, want the run's one: it was built again", step.name, n)
		}
	}
	if got, out := hermesSearch(t, db, hermesFixtureTitle, t.TempDir()); got != "crewlet-carry ok 0\n" || out != "removed a0\n" {
		t.Fatalf("handing none: search answered %q and wrote %q, want the one held removed", got, out)
	}
	if after := hermesStoreHolds(t, db); after != before || py(t, prompts, db) != ownPrompts ||
		py(t, hermesDelegation, db, "count") != "1" {
		t.Errorf("the store holds %q and %s system prompts once none is handed, want %q and %s as it was, in place",
			after, py(t, prompts, db), before, ownPrompts)
	}

	t.Run("an id of the run's own tree", func(t *testing.T) {
		db := hermesRestored(t)
		record := fmt.Sprintf(`{"version": 1, "archives": [{"name": "a0", "digest": "d", "ids": [%q]}]}`, hermesContinuedID)
		if err := os.WriteFile(hermesHeld(db), []byte(record), 0o600); err != nil {
			t.Fatal(err)
		}
		// Nothing is deleted or rebuilt: a rebuild brings the session back and hides the attempt.
		if got, out := hermesSearch(t, db, hermesFixtureTitle, t.TempDir()); got != "crewlet-carry ok 0\n" || out != "" ||
			hermesStoreIDs(t, db) != hermesContinuedID {
			t.Errorf("search answered %q, wrote %q and the store holds %q, want the run's own session kept untouched",
				got, out, hermesStoreIDs(t, db))
		}
		if held, err := os.ReadFile(hermesHeld(db)); err != nil || string(held) != `{"version": 1, "archives": []}` {
			t.Errorf("the record holds %q (%v), want nothing: the session is the run's own now", held, err)
		}
	})
	t.Run("a record this build cannot verify", func(t *testing.T) {
		for _, record := range []string{
			`{"archives": [{"name": "a0", "digest": "%s", "ids": [%q]}]}`,
			`{"version": 2, "archives": [{"name": "a0", "digest": "%s", "ids": [%q]}]}`,
		} {
			db := hermesRestored(t)
			py(t, hermesDelegation, db, "add", hermesContinuedID)
			dir := hermesArchiveDir(t, compacted)
			archive, err := os.ReadFile(filepath.Join(dir, "a0"))
			if err != nil {
				t.Fatal(err)
			}
			// The record as this build writes it but for its version: the archive is held unchanged.
			digest := sha256.Sum256(archive)
			hermesSearch(t, db, hermesFixtureTitle, hermesArchiveDir(t, compacted))
			if err := os.WriteFile(hermesHeld(db), fmt.Appendf(nil, record, hex.EncodeToString(digest[:]), hermesSearchedID), 0o600); err != nil {
				t.Fatal(err)
			}
			want := "unremoved the record of what the store took in is not one this build reads\ntaken a0 " + hermesSearchedID + "\n"
			if got, out := hermesSearch(t, db, hermesFixtureTitle, dir); got != "crewlet-carry ok 1\n" || out != want {
				t.Errorf("record %s: search answered %q and wrote %q, want the store built again and the session taken anew", record, got, out)
			}
			if n := py(t, hermesDelegation, db, "count"); n != "0" {
				t.Errorf("record %s: the store keeps the run's %s delegations, want it built again", record, n)
			}
		}
	})
	t.Run("a delete the store refuses", func(t *testing.T) {
		db := hermesRestored(t)
		py(t, hermesDelegation, db, "add", hermesContinuedID)
		hermesSearch(t, db, hermesFixtureTitle, hermesSearchDir(t, "session-compacted.jsonl"))
		py(t, hermesDelegation, db, "add", hermesContinuedID, hermesSearchedID)
		got, out := hermesSearch(t, db, hermesFixtureTitle, t.TempDir())
		if got != "crewlet-carry ok 0\n" ||
			!strings.HasPrefix(out, "removed a0\nunremoved async_delegations.parent_session_id still names "+hermesSearchedID) {
			t.Errorf("search answered %q and wrote %q, want the refused delete said", got, out)
		}
		if ids := hermesStoreIDs(t, db); ids != hermesContinuedID || py(t, hermesDelegation, db, "count") != "0" {
			t.Errorf("the store holds %q, want it built again from the run's session alone", ids)
		}
	})
}

// hermesLiveRows adds to the store at argv[1] the rows a run writes beside
// what its pack carries (measured.txt): a route and, delegating, a worker with
// its receipt and key, each naming the session argv[2], and the gateway's
// heartbeat, naming none; and prints its admissions, which name it.
const hermesLiveRows = `import json, sqlite3, sys
db, sid = sqlite3.connect(sys.argv[1]), sys.argv[2]
db.execute("insert into gateway_heartbeats (backend_id, pid, started_at, last_heartbeat) values ('b', 1, 1, 1)")
db.execute("insert into gateway_routing (scope, session_key, entry_json, updated_at) values ('', ?, ?, 1)",
           ("agent:main:local:dm:" + sid, json.dumps({"session_id": sid})))
db.execute("insert into worker_executions values ('x-5ce85016f900', ?, 'child', 1, 1, 'terminal', 'd', 1)", (sid,))
db.execute("insert into worker_receipts values ('x-5ce85016f900', 1, 'd', '{}')")
db.execute("insert into state_meta (key, value) values ('gateway.worker.v1.x-5ce85016f900', '{}')")
db.commit()
print(" ".join(r[0] for r in db.execute("select admission_id from session_admissions where target_session_id = ?", (sid,))))`

// hermesNaming answers the tables of the store at argv[1] a row of which
// holds any of argv[2:] in any column.
const hermesNaming = `import sqlite3, sys
db = sqlite3.connect(sys.argv[1])
left = set()
for (table,) in db.execute("select name from sqlite_master where type = 'table'").fetchall():
    try:
        rows = db.execute('select * from "%s"' % table).fetchall()
    except sqlite3.Error:
        continue
    left.update(table for r in rows for v in r if isinstance(v, str) and any(i in v for i in sys.argv[2:]))
print(" ".join(sorted(left)))`

// hermesBookkeeping answers each table of the store at argv[1] holding rows,
// with how many, but for the ones a searched session brings and the
// full-text indexes'.
const hermesBookkeeping = `import sqlite3, sys
db = sqlite3.connect(sys.argv[1])
virtual = {r[0] for r in db.execute("select name from sqlite_master where sql like 'CREATE VIRTUAL TABLE%'")}
left = []
for (t,) in db.execute("select name from sqlite_master where type = 'table' and name not like 'sqlite_%'").fetchall():
    if t in ("sessions", "messages", "system_prompts") or any(t == v or t.startswith(v + "_") for v in virtual):
        continue
    n = db.execute('select count(*) from "%s"' % t).fetchone()[0]
    if n:
        left.append("%s:%d" % (t, n))
print(" ".join(left))`

// hermesHeartbeatKept adds to the store at argv[1] a trigger writing a
// gateway heartbeat as one is deleted: beside the one an earlier run left
// (hermesLiveRows), a row the deletes leave.
const hermesHeartbeatKept = `import sqlite3, sys
db = sqlite3.connect(sys.argv[1])
db.execute("create trigger case_kept after delete on gateway_heartbeats begin insert into gateway_heartbeats "
           "(backend_id, pid, started_at, last_heartbeat) values (old.backend_id || '+', 1, 1, 1); end")
db.commit()`

// A FRESH RUN IN A BOX THAT RAN BEFORE PAYS ONLY THE DELTA, AND NOTHING OF
// THE EARLIER RUN STAYS: its session, live with its admission, route, worker
// and keys, is deleted in place with every row naming it, the store's
// bookkeeping with them, as a store built again holds none; the searched
// session held unchanged is kept, unread. A row the deletes leave is found by
// count, and the store built again, so none is left either way.
//
// Mutation: build the store again instead, leave any of the earlier run's
// admissions, workers, receipts, keys or routes, or the store's bookkeeping,
// or drop the count of what the deletes left, and a row goes red.
func TestAFreshRunInABoxThatRanBeforePaysOnlyTheDelta(t *testing.T) {
	t.Parallel()
	python := prereqtest.OnPath(t, "python3", "the case reads the store", "install python3")
	py := func(t *testing.T, script string, args ...string) string {
		t.Helper()
		out, err := exec.Command(python, append([]string{"-I", "-c", script}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return strings.TrimSpace(string(out))
	}
	compacted := hermesFixture(t, "0.23.3", "session-compacted.jsonl")
	// The store the earlier run left: its own session, live, and the session it was handed.
	ran := func(t *testing.T) (db string, earlier []string) {
		db = hermesRestored(t)
		got, out := hermesSearch(t, db, hermesFixtureTitle, hermesArchiveDir(t, compacted))
		if out != "taken a0 "+hermesSearchedID+"\n" {
			t.Fatalf("the earlier run's search answered %q and wrote %q, want the searched session taken", got, out)
		}
		admissions := strings.Fields(py(t, hermesLiveRows, db, hermesContinuedID))
		if len(admissions) == 0 {
			t.Fatal("the earlier run's session holds no admission, want the live session a run leaves")
		}
		return db, append([]string{hermesContinuedID, "x-5ce85016f900"}, admissions...)
	}
	db, earlier := ran(t)
	if got, out := hermesSearch(t, db, "", hermesArchiveDir(t, compacted)); got != "crewlet-carry ok 1\n" ||
		out != "kept a0 "+hermesSearchedID+"\n" {
		t.Fatalf("the fresh run's search answered %q and wrote %q, want the searched session kept as it is", got, out)
	}
	if left := py(t, hermesNaming, append([]string{db}, earlier...)...); left != "" {
		t.Errorf("the earlier run's session is still named in %s, want no row of it", left)
	}
	if held := strings.Fields(hermesStoreHolds(t, db)); len(held) != 4 || held[0] != hermesSearchedID || held[1] == "0" {
		t.Errorf("the fresh run's store holds %q, want the searched session alone, found", held)
	}
	if left := py(t, hermesBookkeeping, db); left != "" {
		t.Errorf("the fresh run's store keeps %s, want no row but the searched session's", left)
	}

	t.Run("a row the deletes leave", func(t *testing.T) {
		db, earlier := ran(t)
		py(t, hermesHeartbeatKept, db)
		got, out := hermesSearch(t, db, "", hermesArchiveDir(t, compacted))
		want := "unremoved gateway_heartbeats keeps 1 rows a store built again holds none of"
		if got != "crewlet-carry ok 1\n" || !strings.HasPrefix(out, want) ||
			!strings.HasSuffix(out, "\ntaken a0 "+hermesSearchedID+"\n") {
			t.Fatalf("search answered %q and wrote %q, want the row left said and the store built again", got, out)
		}
		if left := py(t, hermesNaming, append([]string{db}, earlier...)...); left != "" {
			t.Errorf("the earlier run's session is still named in %s, want no row of it", left)
		}
		if left := py(t, hermesBookkeeping, db); left != "" {
			t.Errorf("the rebuilt store keeps %s, want no row but the searched session's", left)
		}
	})
}

// hermesMergedUnscrubbed merges each full-text index of the store at argv[1]
// into one segment, as Hermes's own merges do, and where argv[2] names a
// session, adds it a message of 1 MiB and rewrites its messages, as Hermes
// rewrites a row, all under the default of the SQLite the box's Hermes runs
// (secure_delete off, measured.txt): the space it frees keeps its words.
const hermesMergedUnscrubbed = `import sqlite3, sys
db = sqlite3.connect(sys.argv[1])
db.execute("pragma secure_delete = off")
db.execute("pragma journal_mode = wal")
for index in ("messages_fts", "messages_fts_trigram"):
    db.execute("insert into %s(%s) values ('optimize')" % (index, index))
if len(sys.argv) > 2:
    db.execute("insert into messages (session_id, role, content, timestamp) values (?, 'user', ?, 1)",
               (sys.argv[2], "replayed " * (1 << 17)))
    db.execute("update messages set content = content || ' (edited)' where session_id = ?", (sys.argv[2],))
db.commit()`

// hermesStoreBytes counts word in the bytes of the store at db and of its
// write-ahead log.
func hermesStoreBytes(t *testing.T, db, word string) int {
	t.Helper()
	n := 0
	for _, path := range []string{db, db + "-wal"} {
		raw, err := os.ReadFile(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		n += bytes.Count(raw, []byte(word))
	}
	return n
}

// A SESSION DELETED FROM A HERMES STORE LEAVES NO BYTE OF ITS WORDS IN IT:
// not in a full-text segment that holds them beside a tombstone, nor in a page
// Hermes freed without overwriting, nor in the write-ahead log, so a run's box
// cannot read a session it is no longer handed from the store's file.
//
// Mutation: delete without merging the indexes, or keep the store's file
// instead of its copy, and the word is found.
func TestASessionDeletedFromAHermesStoreLeavesNoByteOfItsWords(t *testing.T) {
	t.Parallel()
	python := prereqtest.OnPath(t, "python3", "the case writes the store", "install python3")
	db := hermesRestored(t)
	if _, out := hermesSearch(t, db, hermesFixtureTitle, hermesSearchDir(t, "session-compacted.jsonl")); out != "taken a0 "+hermesSearchedID+"\n" {
		t.Fatalf("the earlier search wrote %q, want the searched session taken", out)
	}
	if out, err := exec.Command(python, "-I", "-c", hermesMergedUnscrubbed, db).CombinedOutput(); err != nil {
		t.Fatalf("merging the indexes: %v: %s", err, out)
	}
	if n := hermesStoreBytes(t, db, "lorem3"); n == 0 {
		t.Fatal("the store holds no byte of the searched session's words before its delete, so the case shows nothing")
	}
	if got, out := hermesSearch(t, db, hermesFixtureTitle, hermesArchiveDir(t)); got != "crewlet-carry ok 0\n" || out != "removed a0\n" {
		t.Fatalf("search answered %q and wrote %q, want the session no longer handed removed", got, out)
	}
	if n := hermesStoreBytes(t, db, "lorem3"); n != 0 {
		t.Errorf("the store's file and log hold the deleted session's word %d times, want none", n)
	}
	if ids := hermesStoreIDs(t, db); ids != hermesContinuedID {
		t.Errorf("the store holds %q, want the run's own session alone", ids)
	}
	if _, err := os.Lstat(db + ".scrubbed"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the store's copy is still beside it (%v), want it in the store's place", err)
	}
}

// The compacted-twice fixture's session, which a box running the steered one
// is carried to continue, and its title.
const (
	hermesOtherID    = "local-04d91ea4252bab4f1ecf79dd3acee04ecea3c499618babffa524e713a7fe9ad1"
	hermesOtherTitle = "5b5b5b5b-2222-4222-8333-444455556666"
)

// hermesCensus answers, for the store at argv[1], each table but the
// full-text indexes' with its count and a digest of its rows, a message's
// without its id and display order, which a search numbers past the store's:
// two stores holding the same sessions with the same rows answer the same.
const hermesCensus = `import hashlib, sqlite3, sys
db = sqlite3.connect(sys.argv[1])
virtual = {r[0] for r in db.execute("select name from sqlite_master where sql like 'CREATE VIRTUAL TABLE%'")}
for (t,) in db.execute("select name from sqlite_master where type = 'table' and name not like 'sqlite_%' order by name").fetchall():
    if any(t == v or t.startswith(v + "_") for v in virtual):
        continue
    cursor = db.execute('select * from "%s"' % t)
    names = [d[0] for d in cursor.description]
    rows = sorted(repr([v for n, v in zip(names, r) if not (t == "messages" and n in ("id", "display_order"))]) for r in cursor)
    print(t, len(rows), hashlib.sha256("\n".join(rows).encode()).hexdigest()[:16])`

// A HERMES BOX CONTINUING ANOTHER CONVERSATION KEEPS ITS SEARCHED SESSIONS IN
// PLACE: the carried session replaces the one the box ran, deleted with every
// row naming it and the store's bookkeeping, and the searched session stays,
// its messages moved past the carried session's ids where they meet, so the
// search after it reads none again. The store then holds, table by table,
// what one built from the carried session and the searched one holds, and no
// byte of the old conversation's words; a store keeping none is built anew.
//
// Mutation: build a new store instead, keep the searched messages' ids where
// the carried ones meet them, or keep the store's file, and a row goes red.
func TestAHermesBoxContinuingAnotherConversationKeepsItsSearchedSessionsInPlace(t *testing.T) {
	t.Parallel()
	python := prereqtest.OnPath(t, "python3", "the case reads the store", "install python3")
	py := func(t *testing.T, script string, args ...string) string {
		t.Helper()
		out, err := exec.Command(python, append([]string{"-I", "-c", script}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return strings.TrimSpace(string(out))
	}
	compacted := hermesFixture(t, "0.23.3", "session-compacted.jsonl")
	member := filepath.Join(t.TempDir(), "session.jsonl")
	if err := os.WriteFile(member, hermesFixture(t, "0.23.3", "session-compacted-twice.jsonl"), 0o600); err != nil {
		t.Fatal(err)
	}
	// What a store built from the carried session and the searched one holds.
	built := filepath.Join(t.TempDir(), "state.db")
	hermesCarry(t, "restore", member, built, filepath.Join(filepath.Dir(built), "policy"), hermesOtherTitle)
	hermesSearch(t, built, hermesOtherTitle, hermesArchiveDir(t, compacted))
	want := py(t, hermesCensus, built)

	ran := func(t *testing.T) (db string, earlier []string) {
		db = hermesRestored(t)
		if _, out := hermesSearch(t, db, hermesFixtureTitle, hermesArchiveDir(t, compacted)); out != "taken a0 "+hermesSearchedID+"\n" {
			t.Fatalf("the earlier run's search wrote %q, want the searched session taken", out)
		}
		admissions := strings.Fields(py(t, hermesLiveRows, db, hermesContinuedID))
		py(t, hermesMergedUnscrubbed, db, hermesContinuedID)
		return db, append([]string{hermesContinuedID, "x-5ce85016f900"}, admissions...)
	}
	for _, c := range []struct {
		name, searched string
		keep           bool
	}{
		{"a store holding a searched session", "kept a0 " + hermesSearchedID + "\n", true},
		{"a store keeping none", "taken a0 " + hermesSearchedID + "\n", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			db, earlier := ran(t)
			if !c.keep {
				if err := os.Remove(hermesHeld(db)); err != nil {
					t.Fatal(err)
				}
			}
			if n := hermesStoreBytes(t, db, "replayed"); n == 0 {
				t.Fatal("the store holds no byte of the old conversation's words before the reseat, so the case shows nothing")
			}
			policy := filepath.Join(filepath.Dir(db), "policy-other")
			if got := hermesCarry(t, "reseat", member, db, policy, hermesOtherTitle, hermesHeld(db)); got != "crewlet-carry ok "+hermesOtherID+"\n" {
				t.Fatalf("reseat answered %q, want the carried session stored", got)
			}
			if _, out := hermesSearch(t, db, hermesOtherTitle, hermesArchiveDir(t, compacted)); out != c.searched {
				t.Errorf("the search after the reseat wrote %q, want %q", out, c.searched)
			}
			if got := py(t, hermesCensus, db); got != want {
				t.Errorf("the reseated store holds\n%s\nwant, as one built from the carried session and the searched one,\n%s", got, want)
			}
			if left := py(t, hermesNaming, append([]string{db}, earlier...)...); left != "" {
				t.Errorf("the old conversation is still named in %s, want no row of it", left)
			}
			if n := hermesStoreBytes(t, db, "replayed"); n != 0 {
				t.Errorf("the store's file and log hold the old conversation's word %d times, want none", n)
			}
		})
	}
}

// hermesSchemaProbe answers, for the carry script at argv[1], whether each
// dump at argv[2:] lists the statements SEARCHED_SCHEMA names, and the
// member its archive is read from.
const hermesSchemaProbe = `import json, runpy, sys
carry = runpy.run_path(sys.argv[1])
for path in sys.argv[2:]:
    with open(path, encoding="utf-8") as f:
        ddl = [[l.get("kind"), l["ddl"]] for l in map(json.loads, f) if "ddl" in l]
    print(carry["schema_digest"](ddl) == carry["SEARCHED_SCHEMA"])
print(carry["ARCHIVE_MEMBER"])`

// hermesRebuiltSchemaProbe answers, for the carry script at argv[1], working
// in argv[2], whether a dump of a store it built from each dump at argv[3::2]
// lists the statements SEARCHED_SCHEMA names: one restored from it, then one
// taken in from its archive at argv[4::2] into no store.
const hermesRebuiltSchemaProbe = `import json, os, runpy, sys
carry = runpy.run_path(sys.argv[1])
work = sys.argv[2]
for n, (member, archive) in enumerate(zip(sys.argv[3::2], sys.argv[4::2])):
    with open(member, encoding="utf-8") as f:
        title = next(l["r"]["title"] for l in map(json.loads, f) if l.get("t") == "sessions" and l["r"].get("title"))
    for how in ("restored", "taken"):
        db, out = os.path.join(work, "%d-%s.db" % (n, how)), os.path.join(work, "%d-%s.jsonl" % (n, how))
        if how == "restored":
            carry["restore"](member, db, os.path.join(work, "policy"), title)
        else:
            carry["adopt"](archive, db, lambda ids: None)
        carry["dump"](db, title, os.path.join(work, "policy"), out)
        with open(out, encoding="utf-8") as f:
            ddl = [[l.get("kind"), l["ddl"]] for l in map(json.loads, f) if "ddl" in l]
        print(how, carry["schema_digest"](ddl) == carry["SEARCHED_SCHEMA"])`

// A SEARCHED SESSION IS TAKEN IN ONLY UNDER THE PINNED RELEASE'S SCHEMA, AND
// ONLY ITS OWN ROWS: every 0.23.3 dump, and a dump of a store the carry script
// built from one, lists the statements it names, read from the member a run
// packs; one whose statements differ or whose triggers fire in another order
// is other_schema, none of them run; not taken are a session whose parent is
// elsewhere, a row with a key that is no column, a line or row that is no
// JSON object, and any bookkeeping row.
//
// Mutation: run an archive's statements whatever they are, digest triggers in
// any order, take a session whose parent is elsewhere or the messages of one
// not taken, insert a row's keys unchecked, read a line that is no object,
// copy past SEARCHED_ROWS, or name another schema or member: a row goes red.
func TestASearchedSessionIsTakenInOnlyUnderThePinnedSchemaAndOnlyItsOwnRows(t *testing.T) {
	t.Parallel()
	python := prereqtest.OnPath(t, "python3", "the case reads the carry script", "install python3")
	dir := t.TempDir()
	carry := filepath.Join(dir, "carry.py")
	if err := os.WriteFile(carry, hermesCarryScript, 0o600); err != nil {
		t.Fatal(err)
	}
	fixtures, err := filepath.Glob(filepath.Join("testdata", "hermes", "0.23.3", "session-*.jsonl"))
	if err != nil || len(fixtures) == 0 {
		t.Fatalf("no 0.23.3 dump recorded (%v)", err)
	}
	out, err := exec.Command(python, append([]string{"-I", "-c", hermesSchemaProbe, carry}, fixtures...)...).CombinedOutput()
	if want := strings.Repeat("True\n", len(fixtures)) + hermesArchiveMember + "\n"; err != nil || string(out) != want {
		t.Errorf("the carry script reads %q (%v) of the recorded dumps, want each its schema and %s", out, err,
			hermesArchiveMember)
	}
	rebuilt := []string{"-I", "-c", hermesRebuiltSchemaProbe, carry, t.TempDir()}
	for _, fixture := range fixtures {
		raw, err := os.ReadFile(fixture)
		if err != nil {
			t.Fatal(err)
		}
		rebuilt = append(rebuilt, fixture, filepath.Join(hermesArchiveDir(t, raw), "a0"))
	}
	out, err = exec.Command(python, rebuilt...).CombinedOutput()
	if want := strings.Repeat("restored True\ntaken True\n", len(fixtures)); err != nil || string(out) != want {
		t.Errorf("dumps of the stores the carry script built from the recorded dumps read %q (%v), want each its schema", out, err)
	}

	compacted := hermesFixture(t, "0.23.3", "session-compacted.jsonl")
	other := slices.Concat([]byte(`{"ddl": "CREATE TABLE crewlet_other (x TEXT)", "kind": "table"}`+"\n"), compacted)
	// swapped is compacted with two triggers that both fire on one UPDATE of a
	// message, and set its display_order differently, made the other way round.
	swapped := slices.Clone(compacted)
	{
		visibility := []byte(`"CREATE TRIGGER messages_display_visibility_update\n`)
		identity := []byte(`"CREATE TRIGGER messages_display_identity_update\n`)
		lines := bytes.SplitAfter(swapped, []byte("\n"))
		i := slices.IndexFunc(lines, func(l []byte) bool { return bytes.Contains(l, visibility) })
		j := slices.IndexFunc(lines, func(l []byte) bool { return bytes.Contains(l, identity) })
		if i < 0 || j < 0 {
			t.Fatal("the compacted dump lists no display triggers to swap, so the case shows nothing")
		}
		lines[i], lines[j] = lines[j], lines[i]
		swapped = bytes.Join(lines, nil)
	}
	// rowsAs is compacted with its rows of table edited by edit.
	rowsAs := func(table string, edit func(map[string]json.RawMessage)) (member []byte) {
		for line := range bytes.Lines(compacted) {
			var row struct {
				T string                     `json:"t"`
				R map[string]json.RawMessage `json:"r"`
			}
			if json.Unmarshal(line, &row) == nil && row.T == table {
				edit(row.R)
				raw, err := json.Marshal(row)
				if err != nil {
					t.Fatal(err)
				}
				line = append(raw, '\n')
			}
			member = append(member, line...)
		}
		return member
	}
	sessionsAs := func(edit func(map[string]json.RawMessage)) []byte { return rowsAs("sessions", edit) }
	orphan := sessionsAs(func(r map[string]json.RawMessage) {
		r["parent_session_id"] = json.RawMessage(strconv.Quote(hermesForeignID))
	})
	// A key that closes its quoted name and selects the row's own values: an
	// insert naming it compiles and takes the row. user_id sorts last, so the
	// key ends the encoded row's column list.
	asSQL := sessionsAs(func(r map[string]json.RawMessage) {
		value := r["user_id"]
		delete(r, "user_id")
		key := `user_id") select ` + strings.Repeat("?,", len(r)) + "? --"
		r[key] = value
	})

	// The same key on a message's and a system prompt's rows, made of the key
	// that sorts last in each.
	asSQLIn := func(table string) []byte {
		return rowsAs(table, func(r map[string]json.RawMessage) {
			last := slices.Max(slices.Collect(maps.Keys(r)))
			value := r[last]
			delete(r, last)
			r[last+`") select `+strings.Repeat("?,", len(r))+"? --"] = value
		})
	}
	// beforeRows is compacted with line put before its first row.
	beforeRows := func(line string) []byte {
		at := bytes.Index(compacted, []byte(`{"t"`))
		return slices.Concat(compacted[:at], []byte(line+"\n"), compacted[at:])
	}
	for name, tc := range map[string]struct {
		member []byte
		why    string
	}{
		"another schema":                          {other, "other_schema"},
		"its triggers in another order":           {swapped, "other_schema"},
		"a parent held elsewhere":                 {orphan, "not_taken"},
		"a key that is no column":                 {asSQL, "not_taken"},
		"a message's key that is no column":       {asSQLIn("messages"), "not_taken"},
		"a system prompt's key that is no column": {asSQLIn("system_prompts"), "not_taken"},
		"a line that is no object":                {slices.Concat([]byte(`"ddl"`+"\n"), compacted), "not_taken"},
		"a row that is no object":                 {beforeRows(`{"t": "sessions", "r": []}`), "not_taken"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for _, title := range []string{hermesFixtureTitle, ""} {
				db := filepath.Join(t.TempDir(), "state.db")
				if title != "" {
					db = hermesRestored(t)
				}
				before := hermesStoreIDs(t, db)
				got, out := hermesSearch(t, db, title, hermesArchiveDir(t, tc.member))
				if got != "crewlet-carry ok 0\n" || out != "skipped a0 "+tc.why+"\n" {
					t.Errorf("%q: search answered %q and wrote %q, want the archive skipped %s", title, got, out, tc.why)
				}
				if after := hermesStoreIDs(t, db); after != before {
					t.Errorf("%q: the store holds %q, want %q as it was", title, after, before)
				}
			}
		})
	}

	db := filepath.Join(t.TempDir(), "state.db")
	hermesSearch(t, db, "", hermesSearchDir(t, "session-compacted.jsonl"))
	rows, err := exec.Command(python, "-I", "-c", `import sqlite3, sys
db = sqlite3.connect(sys.argv[1])
print(sum(db.execute('select count(*) from "%s"' % t).fetchone()[0] for t in ("schema_version", "state_meta",
      "runtime_epoch", "session_model_usage", "session_admissions")))`, db).CombinedOutput()
	if err != nil || strings.TrimSpace(string(rows)) != "0" {
		t.Errorf("a store built for searched sessions holds %s bookkeeping or usage rows (%v), want none", rows, err)
	}
}

// A HERMES RUN'S SCRIPT TAKES THE SEARCHED ARCHIVES INTO ITS STORE, AND KEEPS
// THEM: after the session gate continues the carried session, each archive's
// is beside it (one there already named in_store), the index names the
// continued one alone, and the record of what the store holds, kept between
// runs, names the searched one; no step deletes them. A refused delete is on
// the run's record. A fresh run's store holds the searched ones; a box of
// another release takes none in and names each box_release.
//
// Mutation: drop [hermesSearched] or move it before the session gate, take in
// another release's box, unpack another member, drop the skips or a refused
// delete from the record, keep another session's index line, or clear the
// held record between runs, and this goes red.
func TestAHermesRunsScriptTakesItsSearchedSessionsIn(t *testing.T) {
	t.Parallel()
	searched := []sandbox.SearchedSession{{Archive: sandbox.SessionArchive{SessionID: hermesSearchedID}},
		{Archive: sandbox.SessionArchive{SessionID: hermesContinuedID}}}
	req := sandbox.RunRequest{Model: "stub-model", Searched: searched}
	p := PathsFor(sandbox.NewFakeSandbox("b"))
	script := hermesScript(req, Session{ID: "s"}, p, hermesRunTimes())
	gate := strings.Index(script, hermesSessionGate(req, Session{ID: "s"}, p, false))
	taken, guard := strings.Index(script, hermesSearched(p, searched)), strings.Index(script, hermesGuard(req))
	if gate < 0 || taken <= gate || guard <= taken {
		t.Errorf("the run's script takes its searched sessions in at %d, want after its session gate (%d) "+
			"and before its guard (%d)", taken, gate, guard)
	}
	if strings.Contains(script, "unsearch") || !strings.Contains(script, "trap 'endgw; hput; htidy' EXIT") {
		t.Error("the run's script deletes the searched sessions on its way out, want them kept for the next run")
	}
	if slices.Contains(Hermes{}.artifactFiles(p), p.HermesSearchedHeld()) {
		t.Error("the record of what the store holds is cleared between runs")
	}
	archives := [][]byte{
		kimiArchive(t, map[string][]byte{hermesArchiveMember: hermesFixture(t, "0.23.3", "session-compacted.jsonl")}),
		kimiArchive(t, map[string][]byte{hermesArchiveMember: hermesFixture(t, "0.23.3", "session-steered.jsonl")})}
	run := func(t *testing.T, release string, member []byte, refused bool) (paths Paths, srch, searchedStore string) {
		t.Helper()
		home := t.TempDir()
		paths = Paths{Home: home}
		if err := os.MkdirAll(paths.WorkDir(), 0o700); err != nil {
			t.Fatal(err)
		}
		files := map[string][]byte{paths.HermesSessions(): []byte("cccccccc-0000-4000-8000-000000000003 local-gone\n")}
		for i, archive := range archives {
			files[paths.SessionSearched(i)] = archive
		}
		for path, body := range files {
			if err := os.WriteFile(path, body, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if member == nil {
			policy, _ := json.Marshal(map[string]string{"crewlet_policy": hermesPolicy(req) + home})
			member = append(bytes.Clone(hermesFixture(t, "0.23.3", "session-steered.jsonl")), append(policy, '\n')...)
		}
		srchAt, storeAt := filepath.Join(home, "srch"), filepath.Join(home, "searched.db")
		after := hermesSearched(paths, searched) +
			fmt.Sprintf("printf '%%s' \"$srch\" > %s; printf '%%s' \"$srchun\" > %s.un\n", shellword.Quote(srchAt),
				shellword.Quote(srchAt)) +
			fmt.Sprintf("[ ! -f %[1]s ] || cp %[1]s %[2]s\n", shellword.Quote(paths.HermesStateDB()), shellword.Quote(storeAt))
		carry := hermesCarryRun(paths)
		if refused {
			// The carry script's search as one whose delete the store refused.
			carry = strings.Replace(carry, "hcarry()", "hcarryreal()", 1) + `hcarry() { r=$(hcarryreal "$@"); ` +
				`[ "$1" != search ] || echo 'unremoved the store refused it' >> "$6"; printf '%s\n' "$r"; }` + "\n"
		}
		hermesGateWith(t, home, release, hermesFixtureRoute, req, member, carry, after)
		for i := range archives {
			if _, err := os.Stat(paths.SessionSearched(i)); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("searched archive %d was left in the box: %v", i, err)
			}
		}
		raw, err := os.ReadFile(srchAt)
		if err != nil {
			t.Fatal(err)
		}
		unremoved, err := os.ReadFile(srchAt + ".un")
		if err != nil {
			t.Fatal(err)
		}
		return paths, strings.TrimSpace(string(raw)) + "|" + string(unremoved), storeAt
	}
	t.Run("continued", func(t *testing.T) {
		paths, srch, store := run(t, hermesFloor(), nil, false)
		if held := strings.Fields(hermesStoreHolds(t, store)); len(held) != 5 || held[0] != hermesContinuedID ||
			held[1] != hermesSearchedID || held[2] == "0" {
			t.Errorf("the store holds %q, want the continued session and the searched one, its words found", held)
		}
		if srch != hermesContinuedID+":in_store|" {
			t.Errorf("the run's record names %q not taken, want the continued session in_store", srch)
		}
		index, err := os.ReadFile(paths.HermesSessions())
		if err != nil || !strings.HasPrefix(string(index), hermesFixtureTitle+" local-") || strings.Count(string(index), "\n") != 1 {
			t.Errorf("index = %q (%v), want the continued session alone", index, err)
		}
		if held, err := os.ReadFile(paths.HermesSearchedHeld()); err != nil || !strings.Contains(string(held), hermesSearchedID) ||
			strings.Contains(string(held), hermesContinuedID) {
			t.Errorf("the record of what the store holds is %q (%v), want the searched session alone", held, err)
		}
	})
	t.Run("a refused delete", func(t *testing.T) {
		if _, srch, _ := run(t, hermesFloor(), nil, true); srch != hermesContinuedID+":in_store|the store refused it" {
			t.Errorf("the run's record names %q, want the refused delete beside what it did not take", srch)
		}
	})
	t.Run("fresh", func(t *testing.T) {
		paths, srch, store := run(t, hermesFloor(), []byte("not a dump\n"), false)
		if held := strings.Fields(hermesStoreHolds(t, store)); len(held) != 5 || held[0] != hermesContinuedID ||
			held[1] != hermesSearchedID {
			t.Errorf("the fresh run's store holds %q, want the searched sessions alone", held)
		}
		if srch != "|" {
			t.Errorf("the run's record names %q not taken, want none", srch)
		}
		if index, err := os.ReadFile(paths.HermesSessions()); err != nil || len(index) != 0 {
			t.Errorf("index = %q (%v), want none", index, err)
		}
	})
	t.Run("another release", func(t *testing.T) {
		paths, srch, _ := run(t, "0.23.4", nil, false)
		if ids := hermesStoreIDs(t, paths.HermesStateDB()); strings.Contains(ids, hermesSearchedID) {
			t.Errorf("a box of another release took a searched session in: %q", ids)
		}
		if want := hermesContinuedID + ":box_release " + hermesSearchedID + ":box_release|"; srch != want {
			t.Errorf("the run's record names %q not taken, want %q", srch, want)
		}
	})
}

// A DUMP OF A COPIED HERMES STORE IS TAKEN IN: a search that deletes a session
// copies the store, and the copy lists its full-text tables after every other
// table, yet a dump of the run's session from it is taken into a new store as
// one of 0.23.3's: its tables in another order, its triggers in theirs.
//
// Mutation: digest every statement in the order a dump lists them, and the
// copied store's dump is other_schema.
func TestADumpOfACopiedHermesStoreIsTakenIn(t *testing.T) {
	t.Parallel()
	statements := func(dump []byte) (ddl []string) {
		for line := range bytes.Lines(dump) {
			var row struct{ DDL string }
			if json.Unmarshal(line, &row) == nil && row.DDL != "" {
				ddl = append(ddl, row.DDL)
			}
		}
		return ddl
	}
	db := hermesRestored(t)
	compacted := hermesFixture(t, "0.23.3", "session-compacted.jsonl")
	if _, out := hermesSearch(t, db, hermesFixtureTitle, hermesArchiveDir(t, compacted)); out != "taken a0 "+hermesSearchedID+"\n" {
		t.Fatalf("the first search wrote %q, want the searched session taken", out)
	}
	if _, out := hermesSearch(t, db, hermesFixtureTitle, hermesArchiveDir(t)); out != "removed a0\n" {
		t.Fatalf("the second search wrote %q, want the searched session deleted in place, the store copied", out)
	}
	dump := []byte(hermesCarry(t, "dump", db, hermesFixtureTitle, filepath.Join(filepath.Dir(db), "policy")))
	if slices.Equal(statements(dump), statements(hermesFixture(t, "0.23.3", "session-steered.jsonl"))) {
		t.Fatal("the copied store lists its statements in the order its dump did, so the case shows nothing")
	}
	fresh := filepath.Join(t.TempDir(), "state.db")
	if _, out := hermesSearch(t, fresh, "", hermesArchiveDir(t, dump)); out != "taken a0 "+hermesContinuedID+"\n" {
		t.Errorf("the copied store's dump was taken in as %q, want its session taken", out)
	}
}
