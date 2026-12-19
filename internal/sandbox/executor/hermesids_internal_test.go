package executor

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/prereqtest"
)

// hermesTurn adds a message to session argv[2] of the store at argv[1], as a
// run's turn adds one, numbered by the store, and answers the store's highest
// message id and every message whose display order names no message of its
// own session.
const hermesTurn = `import sqlite3, sys
db = sqlite3.connect(sys.argv[1])
db.execute("insert into messages (session_id, role, content, timestamp) values (?, 'user', 'next', 0)", (sys.argv[2],))
db.commit()
print(db.execute("select max(id) from messages").fetchone()[0])
for (i,) in db.execute("select m.id from messages m where m.display_order is not null and not exists "
                       "(select 1 from messages p where p.id = m.display_order and p.session_id = m.session_id)"):
    print(i)`

// hermesDumpMessages answers how many messages a dump holds and the highest
// id among them.
func hermesDumpMessages(t *testing.T, dump string) (n, high int) {
	t.Helper()
	for _, raw := range strings.Split(dump, "\n") {
		var line struct {
			T string `json:"t"`
			R struct {
				ID json.RawMessage `json:"id"` // a session's is a string
			} `json:"r"`
		}
		if raw == "" {
			continue
		}
		if err := json.Unmarshal([]byte(raw), &line); err != nil {
			t.Fatal(err)
		}
		if line.T == "messages" {
			id, err := strconv.Atoi(string(line.R.ID))
			if err != nil {
				t.Fatal(err)
			}
			n, high = n+1, max(high, id)
		}
	}
	return n, high
}

// A HERMES STORE'S MESSAGE IDS GROW BY THE MESSAGES TAKEN IN: two
// conversations that search each other, launch after launch, in fresh boxes
// or in one box beside a third session searched throughout, never take a
// launch's highest id past the highest any store or dump held before it by
// more than the messages taken in or moved and the turn's own; and every
// message's display order still names a message of its own session.
//
// Mutation: number a taken or moved session's messages on by the ids they had
// (each id plus the highest used), or leave their display order, and a launch
// goes red.
func TestAHermesStoresMessageIdsGrowByTheMessagesTakenIn(t *testing.T) {
	t.Parallel()
	python := prereqtest.OnPath(t, "python3", "the case reads the store", "install python3")
	// launches alternates the two conversations this many times over: the
	// geometric growth of ids numbered on by their ids passes any linear bound
	// by the second launch, so six shows the growth stays linear, not lucky.
	const launches = 6
	type conversation struct{ title, dump string }
	fixtures := func(t *testing.T) []*conversation {
		return []*conversation{
			{hermesFixtureTitle, string(hermesFixture(t, "0.23.3", "session-steered.jsonl"))},
			{hermesOtherTitle, string(hermesFixture(t, "0.23.3", "session-compacted-twice.jsonl"))},
		}
	}
	// turn runs x's turn in the store at db, its session sid, and answers the
	// store's highest message id once x's dump is taken.
	turn := func(t *testing.T, db, sid string, x *conversation) int {
		t.Helper()
		out, err := exec.Command(python, "-I", "-c", hermesTurn, db, sid).CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		lines := strings.Fields(string(out))
		if len(lines) != 1 {
			t.Fatalf("messages whose display order names none of their session's: %v", lines[1:])
		}
		x.dump = hermesCarry(t, "dump", db, x.title, filepath.Join(filepath.Dir(db), "policy"))
		high, err := strconv.Atoi(lines[0])
		if err != nil {
			t.Fatal(err)
		}
		return high
	}
	member := func(t *testing.T, x *conversation) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), "session.jsonl")
		if err := os.WriteFile(path, []byte(x.dump), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	stored := func(t *testing.T, answer string) string {
		t.Helper()
		f := strings.Fields(answer)
		if len(f) != 3 || f[1] != "ok" {
			t.Fatalf("the carry answered %q, want the session stored", answer)
		}
		return f[2]
	}

	t.Run("in fresh boxes, each searching the other", func(t *testing.T) {
		t.Parallel()
		c := fixtures(t)
		_, high := hermesDumpMessages(t, c[0].dump)
		_, other := hermesDumpMessages(t, c[1].dump)
		high = max(high, other)
		for launch := range launches {
			x, y := c[launch%2], c[1-launch%2]
			db := filepath.Join(t.TempDir(), "state.db")
			sid := stored(t, hermesCarry(t, "restore", member(t, x), db, filepath.Join(filepath.Dir(db), "policy"), x.title))
			if _, out := hermesSearch(t, db, x.title, hermesArchiveDir(t, []byte(y.dump))); !strings.HasPrefix(out, "taken a0 ") {
				t.Fatalf("launch %d's search wrote %q, want the other conversation taken in", launch, out)
			}
			taken, _ := hermesDumpMessages(t, y.dump)
			got := turn(t, db, sid, x)
			if got > high+taken+1 {
				t.Fatalf("launch %d's store reached message id %d, past the %d before it by more than the %d messages taken in and its turn's", launch, got, high, taken)
			}
			high = max(high, got)
		}
	})

	t.Run("in one box, beside a session searched throughout", func(t *testing.T) {
		t.Parallel()
		c := fixtures(t)
		searched := hermesFixture(t, "0.23.3", "session-compacted.jsonl")
		moved, _ := hermesDumpMessages(t, string(searched))
		db := filepath.Join(t.TempDir(), "state.db")
		policy := filepath.Join(filepath.Dir(db), "policy")
		high := 0
		for launch := range launches {
			x := c[launch%2]
			_, carried := hermesDumpMessages(t, x.dump)
			high = max(high, carried)
			var sid, want string
			if launch == 0 {
				sid, want = stored(t, hermesCarry(t, "restore", member(t, x), db, policy, x.title)), "taken a0 "
			} else {
				sid, want = stored(t, hermesCarry(t, "reseat", member(t, x), db, policy, x.title, hermesHeld(db))), "kept a0 "
			}
			if _, out := hermesSearch(t, db, x.title, hermesArchiveDir(t, searched)); !strings.HasPrefix(out, want) {
				t.Fatalf("launch %d's search wrote %q, want %q", launch, out, want)
			}
			got := turn(t, db, sid, x)
			if got > high+moved+1 {
				t.Fatalf("launch %d's store reached message id %d, past the %d before it by more than the %d messages moved and its turn's", launch, got, high, moved)
			}
			high = max(high, got)
		}
	})
}
