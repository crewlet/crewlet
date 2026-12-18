package executor

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/prereqtest"
	"github.com/crewlet/crewlet/internal/sandbox"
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

// hermesSearchDir writes each named 0.23.3 fixture into a directory of its own
// as the script hands the carry script's search its members, and returns it.
func hermesSearchDir(t *testing.T, fixtures ...string) string {
	t.Helper()
	dir := t.TempDir()
	for i, f := range fixtures {
		if err := os.WriteFile(filepath.Join(dir, strconv.Itoa(i)+".jsonl"), hermesFixture(t, "0.23.3", f), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// A HERMES STORE HOLDS THE RUN'S SESSION AND THE SESSIONS ITS LAUNCH HANDED,
// AND NO OTHER: the carry script's search takes a searched session into the
// store beside the continued one, its messages numbered past the store's, so
// the full-text indexes session_search reads find its words; one already there
// is never taken again; a copy an earlier run left and this launch did not hand
// is gone; a fresh session's store holds the searched sessions alone, or none;
// and the run's pack carries nothing of another's, not even a key naming one.
//
// Mutation: skip the rebuild of a store holding a foreign session, number the
// messages from their archive's ids, keep the store of a fresh run, take a
// member a session of which is there, or drop the dump's filter on keys
// naming another session, and a row goes red.
func TestAHermesStoreHoldsItsSessionAndTheSessionsItWasHandedAlone(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	db := filepath.Join(dir, "state.db")
	continued := filepath.Join(dir, "session.jsonl")
	if err := os.WriteFile(continued, hermesFixture(t, "0.23.3", "session-steered.jsonl"), 0o600); err != nil {
		t.Fatal(err)
	}
	hermesCarry(t, "restore", continued, db, filepath.Join(dir, "policy"), hermesFixtureTitle)
	// A SESSION THIS LAUNCH DOES NOT HAND, left in the store by an earlier run.
	if got := hermesCarry(t, "search", db, hermesFixtureTitle, hermesSearchDir(t, "session-failed.jsonl")); got != "crewlet-carry ok 1\n" {
		t.Fatalf("search answered %q, want the one member taken", got)
	}
	if got := hermesCarry(t, "search", db, hermesFixtureTitle, hermesSearchDir(t, "session-compacted.jsonl",
		"session-steered.jsonl")); got != "crewlet-carry ok 1\n" {
		t.Fatalf("search answered %q, want the searched session taken and the continued one not again", got)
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
		if got := hermesCarry(t, "search", db, "", hermesSearchDir(t, "session-compacted.jsonl")); got != "crewlet-carry ok 1\n" {
			t.Fatalf("search answered %q, want the searched session taken", got)
		}
		if held := strings.Fields(hermesStoreHolds(t, db)); len(held) != 4 || held[0] != hermesSearchedID || held[1] == "0" {
			t.Errorf("the fresh run's store holds %q, want the searched session alone, found", held)
		}
		if got := hermesCarry(t, "search", db, "", t.TempDir()); got != "crewlet-carry ok 0\n" {
			t.Fatalf("search answered %q, want none taken", got)
		}
		if _, err := os.Stat(db); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("a fresh run searching nothing kept a store (%v), want none", err)
		}
	})
}

// A HERMES RUN'S SCRIPT TAKES THE SEARCHED ARCHIVES INTO ITS STORE: after the
// session gate continues the carried session, the searched archive's session
// is in the store beside it and the index names the continued one alone; a
// run the gate starts fresh searches the searched session alone.
//
// Mutation: drop [hermesSearched] from the script or move it before the
// session gate, unpack a member from another path, or keep another session's
// index line, and this goes red.
func TestAHermesRunsScriptTakesItsSearchedSessionsIn(t *testing.T) {
	t.Parallel()
	req := sandbox.RunRequest{Model: "stub-model"}
	p := PathsFor(sandbox.NewFakeSandbox("b"))
	script := hermesScript(req, Session{ID: "s"}, p, hermesRunTimes())
	gate := strings.Index(script, hermesSessionGate(req, Session{ID: "s"}, p, false))
	taken, guard := strings.Index(script, hermesSearched(p)), strings.Index(script, hermesGuard(req))
	if gate < 0 || taken <= gate || guard <= taken {
		t.Errorf("the run's script takes its searched sessions in at %d, want after its session gate (%d) "+
			"and before its guard (%d)", taken, gate, guard)
	}
	searched := kimiArchive(t, map[string][]byte{hermesArchiveMember: hermesFixture(t, "0.23.3", "session-compacted.jsonl")})
	run := func(t *testing.T, release string) Paths {
		t.Helper()
		home := t.TempDir()
		paths := Paths{Home: home}
		if err := os.MkdirAll(paths.WorkDir(), 0o700); err != nil {
			t.Fatal(err)
		}
		for path, body := range map[string][]byte{paths.SessionSearched(0): searched,
			paths.HermesSessions(): []byte("cccccccc-0000-4000-8000-000000000003 local-gone\n")} {
			if err := os.WriteFile(path, body, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		policy, _ := json.Marshal(map[string]string{"crewlet_policy": hermesPolicy(req) + home})
		member := append(bytes.Clone(hermesFixture(t, "0.23.3", "session-steered.jsonl")), append(policy, '\n')...)
		hermesGateWith(t, home, release, hermesFixtureRoute, req, member, hermesCarryRun(paths), hermesSearched(paths))
		if _, err := os.Stat(paths.SessionSearched(0)); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("the searched archive was left in the box: %v", err)
		}
		return paths
	}
	t.Run("continued", func(t *testing.T) {
		paths := run(t, hermesFloor())
		if held := strings.Fields(hermesStoreHolds(t, paths.HermesStateDB())); len(held) != 5 || held[0] != hermesContinuedID ||
			held[1] != hermesSearchedID || held[2] == "0" {
			t.Errorf("the store holds %q, want the continued session and the searched one, its words found", held)
		}
		index, err := os.ReadFile(paths.HermesSessions())
		if err != nil || !strings.HasPrefix(string(index), hermesFixtureTitle+" local-") || strings.Count(string(index), "\n") != 1 {
			t.Errorf("index = %q (%v), want the continued session alone", index, err)
		}
	})
	t.Run("fresh", func(t *testing.T) {
		paths := run(t, "0.23.4")
		if held := strings.Fields(hermesStoreHolds(t, paths.HermesStateDB())); len(held) != 4 || held[0] != hermesSearchedID {
			t.Errorf("the fresh run's store holds %q, want the searched session alone", held)
		}
		if index, err := os.ReadFile(paths.HermesSessions()); err != nil || len(index) != 0 {
			t.Errorf("index = %q (%v), want none", index, err)
		}
	})
}
