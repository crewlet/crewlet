package executor

import (
	"bytes"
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
// store at db for title, and answers its answer and what it wrote of each
// archive.
func hermesSearch(t *testing.T, db, title, dir string) (answer, out string) {
	t.Helper()
	outPath := filepath.Join(t.TempDir(), "searched")
	answer = hermesCarry(t, "search", db, title, dir, outPath)
	raw, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	return answer, string(raw)
}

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
// words; one already there is named in_store; a copy an earlier run could not
// take out is gone; a fresh session's store holds the searched ones alone, or
// none; and the run's pack carries nothing of another's, not even a key.
//
// Mutation: skip the rebuild of a store holding a foreign session, number the
// messages from their archive's ids, keep the store of a fresh run, take or
// misname a member a session of which is there, or drop the dump's filter on
// keys naming another session, and a row goes red.
func TestAHermesStoreHoldsItsSessionAndTheSessionsItWasHandedAlone(t *testing.T) {
	t.Parallel()
	db := hermesRestored(t)
	// A SESSION THIS LAUNCH DOES NOT HAND, left in the store by an earlier run.
	if got, _ := hermesSearch(t, db, hermesFixtureTitle, hermesSearchDir(t, "session-failed.jsonl")); got != "crewlet-carry ok 1\n" {
		t.Fatalf("search answered %q, want the one archive taken", got)
	}
	got, out := hermesSearch(t, db, hermesFixtureTitle, hermesSearchDir(t, "session-compacted.jsonl", "session-steered.jsonl"))
	if got != "crewlet-carry ok 1\n" || out != "taken a0 "+hermesSearchedID+"\nskipped a1 in_store\n" {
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

// hermesDelegation is a row of the store's async_delegations, which no pack
// carries: one the store holds after a search is the store as the run left
// it, never one a search built again.
const hermesDelegation = `import sqlite3, sys
db = sqlite3.connect(sys.argv[1])
if sys.argv[2] == "add":
    db.execute("insert into async_delegations (delegation_id, origin_session, state, dispatched_at, updated_at) "
               "values ('d-1', ?, 'done', 1, 1)", (sys.argv[3],))
    db.commit()
print(db.execute("select count(*) from async_delegations").fetchone()[0])`

// A HERMES STORE IS LEFT AS ITS RUN FOUND IT: the sessions a search took in
// are deleted again (unsearch), their messages out of both full-text indexes
// and their system prompts gone, so the next run in the box searches the same
// store without building it again, and a row no pack carries survives both
// launches. A store whose earlier run could not take its searched sessions
// out is built again from the run's session, which keeps only what a dump
// carries.
//
// Mutation: skip unsearch's message deletes (the indexes still find the
// words), delete the sessions before their messages (the trigram trigger is
// refused), leave the system prompts, or rebuild a store holding the tree
// alone, and a row goes red.
func TestAHermesStoreIsLeftAsItsRunFoundIt(t *testing.T) {
	t.Parallel()
	python := prereqtest.OnPath(t, "python3", "the case reads the store", "install python3")
	delegations := func(t *testing.T, db, op string) string {
		t.Helper()
		out, err := exec.Command(python, "-I", "-c", hermesDelegation, db, op, hermesContinuedID).CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return strings.TrimSpace(string(out))
	}
	prompts := func(t *testing.T, db string) string {
		t.Helper()
		out, err := exec.Command(python, "-I", "-c", `import sqlite3, sys
db = sqlite3.connect(sys.argv[1])
print(db.execute("select count(*) from system_prompts").fetchone()[0])`, db).CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return strings.TrimSpace(string(out))
	}
	db := hermesRestored(t)
	before, ownPrompts := hermesStoreHolds(t, db), prompts(t, db)
	delegations(t, db, "add")
	for launch := range 2 {
		_, out := hermesSearch(t, db, hermesFixtureTitle, hermesSearchDir(t, "session-compacted.jsonl"))
		if held := strings.Fields(hermesStoreHolds(t, db)); len(held) != 5 || held[1] != hermesSearchedID {
			t.Fatalf("launch %d: the store holds %q, want the searched session beside the run's", launch, held)
		}
		if n := delegations(t, db, "count"); n != "1" {
			t.Errorf("launch %d: the store holds %s delegations, want the run's one: it was built again", launch, n)
		}
		outPath := filepath.Join(t.TempDir(), "searched")
		if err := os.WriteFile(outPath, []byte(out), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := hermesCarry(t, "unsearch", db, outPath); got != "crewlet-carry ok 1\n" {
			t.Fatalf("launch %d: unsearch answered %q, want the one session deleted", launch, got)
		}
		if after := hermesStoreHolds(t, db); after != before || prompts(t, db) != ownPrompts {
			t.Errorf("launch %d: the store holds %q and %s system prompts after its run, want %q and %s as it was found",
				launch, after, prompts(t, db), before, ownPrompts)
		}
	}

	// THE FALLBACK: a store whose searched sessions were not taken out.
	hermesSearch(t, db, hermesFixtureTitle, hermesSearchDir(t, "session-compacted.jsonl"))
	hermesSearch(t, db, hermesFixtureTitle, hermesSearchDir(t, "session-failed.jsonl"))
	if held := strings.Fields(hermesStoreHolds(t, db)); len(held) != 5 || held[0] != hermesContinuedID ||
		held[2] != "0" || held[4] == "0" {
		t.Errorf("the store left holding a searched session holds %q, want it built again with the run's and "+
			"the newly searched one", held)
	}
	if n := delegations(t, db, "count"); n != "0" {
		t.Errorf("the store built again holds %s delegations, want none: a dump carries none", n)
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

// A SEARCHED SESSION IS TAKEN IN ONLY UNDER THE PINNED RELEASE'S SCHEMA, AND
// ONLY ITS OWN ROWS: every 0.23.3 dump lists the statements the carry script
// names, read from the member a run packs; one whose statements differ is
// other_schema, none of them run; not taken are a session whose parent is
// elsewhere, a row of any taken table with a key that is no column of it, and
// a line or row that is no JSON object; nor is any bookkeeping row.
//
// Mutation: run an archive's statements whatever they are, take a session
// whose parent is elsewhere or the messages of one not taken, insert a row's
// keys unchecked, read a line that is no object, copy any table past
// SEARCHED_ROWS, or name another schema or member, and a row goes red.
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

	compacted := hermesFixture(t, "0.23.3", "session-compacted.jsonl")
	other := slices.Concat([]byte(`{"ddl": "CREATE TABLE crewlet_other (x TEXT)", "kind": "table"}`+"\n"), compacted)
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

// A HERMES RUN'S SCRIPT TAKES THE SEARCHED ARCHIVES INTO ITS STORE AND OUT
// AGAIN: after the session gate continues the carried session, each archive's
// session is beside it, one already there named in_store on the run's record,
// and the index names the continued one alone; the run's finish leaves the
// continued session alone. A fresh run's store holds the searched sessions; a
// box of another release takes none in and names each box_release.
//
// Mutation: drop [hermesSearched] from the script or move it before the
// session gate, take in a box of another release, unpack a member from
// another path, drop the skips from srch, keep another session's index line,
// or drop hunsearch from finish, and this goes red.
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
	if finish := strings.Index(script, "finish() {\nhunsearch\n"); finish < 0 ||
		!strings.Contains(script, "trap 'endgw; hput; hunsearch' EXIT") {
		t.Error("the run's script takes the searched sessions out neither before its pack nor on its way out")
	}
	archives := [][]byte{
		kimiArchive(t, map[string][]byte{hermesArchiveMember: hermesFixture(t, "0.23.3", "session-compacted.jsonl")}),
		kimiArchive(t, map[string][]byte{hermesArchiveMember: hermesFixture(t, "0.23.3", "session-steered.jsonl")})}
	run := func(t *testing.T, release string, member []byte) (paths Paths, srch, searchedStore string) {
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
		after := hermesSearched(paths, searched) + fmt.Sprintf("printf '%%s' \"$srch\" > %s\n", shellword.Quote(srchAt)) +
			fmt.Sprintf("[ ! -f %[1]s ] || cp %[1]s %[2]s\n", shellword.Quote(paths.HermesStateDB()), shellword.Quote(storeAt)) +
			hermesUnsearch(paths) + "hunsearch\n"
		hermesGateWith(t, home, release, hermesFixtureRoute, req, member, hermesCarryRun(paths), after)
		for i := range archives {
			if _, err := os.Stat(paths.SessionSearched(i)); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("searched archive %d was left in the box: %v", i, err)
			}
		}
		raw, err := os.ReadFile(srchAt)
		if err != nil {
			t.Fatal(err)
		}
		return paths, strings.TrimSpace(string(raw)), storeAt
	}
	t.Run("continued", func(t *testing.T) {
		paths, srch, store := run(t, hermesFloor(), nil)
		if held := strings.Fields(hermesStoreHolds(t, store)); len(held) != 5 || held[0] != hermesContinuedID ||
			held[1] != hermesSearchedID || held[2] == "0" {
			t.Errorf("the store holds %q, want the continued session and the searched one, its words found", held)
		}
		if srch != hermesContinuedID+":in_store" {
			t.Errorf("the run's record names %q not taken, want the continued session in_store", srch)
		}
		index, err := os.ReadFile(paths.HermesSessions())
		if err != nil || !strings.HasPrefix(string(index), hermesFixtureTitle+" local-") || strings.Count(string(index), "\n") != 1 {
			t.Errorf("index = %q (%v), want the continued session alone", index, err)
		}
		if held := strings.Fields(hermesStoreHolds(t, paths.HermesStateDB())); len(held) != 4 || held[0] != hermesContinuedID ||
			held[1] != "0" {
			t.Errorf("the store holds %q once the run finished, want the continued session alone", held)
		}
	})
	t.Run("fresh", func(t *testing.T) {
		paths, srch, store := run(t, hermesFloor(), []byte("not a dump\n"))
		if held := strings.Fields(hermesStoreHolds(t, store)); len(held) != 5 || held[0] != hermesContinuedID ||
			held[1] != hermesSearchedID {
			t.Errorf("the fresh run's store holds %q, want the searched sessions alone", held)
		}
		if srch != "" {
			t.Errorf("the run's record names %q not taken, want none", srch)
		}
		if index, err := os.ReadFile(paths.HermesSessions()); err != nil || len(index) != 0 {
			t.Errorf("index = %q (%v), want none", index, err)
		}
	})
	t.Run("another release", func(t *testing.T) {
		paths, srch, _ := run(t, "0.23.4", nil)
		if ids := hermesStoreIDs(t, paths.HermesStateDB()); strings.Contains(ids, hermesSearchedID) {
			t.Errorf("a box of another release took a searched session in: %q", ids)
		}
		if want := hermesContinuedID + ":box_release " + hermesSearchedID + ":box_release"; srch != want {
			t.Errorf("the run's record names %q not taken, want %q", srch, want)
		}
	})
}
