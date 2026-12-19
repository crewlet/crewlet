package executor

import (
	"bufio"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/prereqtest"
)

// hermesHold opens the store at argv[1] as another process of the box would
// and keeps it open until its input ends: idle, so the store's write-ahead log
// outlives every other connection's close, or, with argv[2] "reads", inside a
// read transaction, so no checkpoint can empty the log past what it reads.
const hermesHold = `import sqlite3, sys
db = sqlite3.connect(sys.argv[1], isolation_level=None)
db.execute("select count(*) from sessions").fetchone()
if sys.argv[2] == "reads":
    db.execute("begin")
    db.execute("select count(*) from sessions").fetchone()
print("ready", flush=True)
sys.stdin.read()`

// hermesLogged puts the store at argv[1] in write-ahead mode, as Hermes keeps
// it, and, with argv[2], commits a row no store built again holds: with
// another process holding the store, the commit stays in the log.
const hermesLogged = `import sqlite3, sys
db = sqlite3.connect(sys.argv[1])
db.execute("pragma journal_mode = wal")
if len(sys.argv) > 2:
    db.execute("insert into state_meta (key, value) values ('case.marked', '1')")
db.commit()
db.close()`

// hermesCarryStopped is the carry script's exit status where a case stopped
// it (STOPPED).
const hermesCarryStopped = 86

// hermesIntact answers the store at argv[1]'s integrity check.
const hermesIntact = `import sqlite3, sys
print(sqlite3.connect(sys.argv[1]).execute("pragma integrity_check").fetchone()[0])`

// A STOP AT ANY STEP OF A HERMES STORE SWAP LEAVES ONE WHOLE STORE: a store
// copied after a delete, and one built anew for a carried session, take the
// store's place in the order swapped names, so a run stopped after any step,
// or inside a build, with another process holding the store and its log a
// commit, leaves a store that passes its integrity check and holds the old
// rows or the new, never a mix nor the old short of a commit. A store whose
// log a reader keeps is never copied, and is built again on every path.
//
// Mutation: remove the log before it is checkpointed, skip the checkpoint,
// copy where it reports frames it could not move, refuse a rebuild there, let
// reseat's refused copy escape, or build over a stopped build's file, and a
// row goes red.
func TestAStopAtAnyStepOfAHermesStoreSwapLeavesOneWholeStore(t *testing.T) {
	t.Parallel()
	python := prereqtest.OnPath(t, "python3", "the case runs the carry script", "install python3")
	py := func(t *testing.T, script string, args ...string) string {
		t.Helper()
		out, err := exec.Command(python, append([]string{"-I", "-c", script}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return strings.TrimSpace(string(out))
	}
	carry := filepath.Join(t.TempDir(), "carry.py")
	if err := os.WriteFile(carry, hermesCarryScript, 0o600); err != nil {
		t.Fatal(err)
	}
	// run runs a carry command stopped after step, or not at all where step is
	// empty, and answers its exit status and answer.
	run := func(t *testing.T, step string, args ...string) (int, string) {
		t.Helper()
		cmd := exec.Command(python, append([]string{"-I", "-c", hermesBoxSQLite, carry}, args...)...)
		cmd.Env = append(os.Environ(), "HCARRY_STOP_AFTER="+step)
		out, err := cmd.Output()
		var exit *exec.ExitError
		switch {
		case err == nil:
			return 0, string(out)
		case errors.As(err, &exit):
			return exit.ExitCode(), string(out)
		}
		t.Fatalf("%v: %s", err, out)
		return 0, ""
	}
	// hold keeps the store at db open in another process until the case ends.
	hold := func(t *testing.T, db, mode string) {
		t.Helper()
		cmd := exec.Command(python, "-I", "-c", hermesHold, db, mode)
		in, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		out, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = in.Close()
			_ = cmd.Wait()
		})
		if line, err := bufio.NewReader(out).ReadString('\n'); err != nil || line != "ready\n" {
			t.Fatalf("the holder answered %q (%v), want ready", line, err)
		}
	}
	compacted := hermesFixture(t, "0.23.3", "session-compacted.jsonl")
	member := filepath.Join(t.TempDir(), "session.jsonl")
	if err := os.WriteFile(member, hermesFixture(t, "0.23.3", "session-compacted-twice.jsonl"), 0o600); err != nil {
		t.Fatal(err)
	}
	// ran is a store an earlier run left: its own session beside the one it
	// searched, in write-ahead mode.
	ran := func(t *testing.T) string {
		t.Helper()
		db := hermesRestored(t)
		hermesSearch(t, db, hermesFixtureTitle, hermesArchiveDir(t, compacted))
		py(t, hermesLogged, db)
		return db
	}
	// The two swaps: a fresh run's, whose search commits the delete of the
	// earlier run's session and copies the store, so the old store and the new
	// hold the same rows; and a carried session's, its record of searched
	// sessions gone, restored into a new store that holds no row of the old,
	// whose last commit (marked) is in the log.
	fresh := func(t *testing.T, db, step string) (int, string) {
		out := filepath.Join(filepath.Dir(db), "searched")
		return run(t, step, "search", db, "", hermesArchiveDir(t, compacted), hermesHeld(db), out)
	}
	reseat := func(t *testing.T, db, step string) (int, string) {
		if err := os.Remove(hermesHeld(db)); err != nil {
			t.Fatal(err)
		}
		return run(t, step, "reseat", member, db, filepath.Join(filepath.Dir(db), "policy-other"), hermesOtherTitle, hermesHeld(db))
	}
	for _, c := range []struct {
		name   string
		marked bool // whether the new store holds other rows than the old
		swap   func(*testing.T, string, string) (int, string)
	}{
		{"a store copied after a delete", false, fresh},
		{"a store built anew for a carried session", true, reseat},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			whole := ran(t)
			if c.marked {
				py(t, hermesLogged, whole, "marked")
			}
			if code, answer := c.swap(t, whole, ""); code != 0 || !strings.HasPrefix(answer, "crewlet-carry ok") {
				t.Fatalf("the swap run whole exited %d answering %q, want ok", code, answer)
			}
			swappedRows := py(t, hermesCensus, whole)
			for _, step := range []string{"checkpointed", "built", "unlogged", "renamed"} {
				t.Run("stopped once "+step, func(t *testing.T) {
					db := ran(t)
					hold(t, db, "idle")
					if c.marked {
						py(t, hermesLogged, db, "marked")
					}
					old := py(t, hermesCensus, db)
					if c.marked {
						if info, err := os.Stat(db + "-wal"); err != nil || info.Size() == 0 {
							t.Fatalf("the store's log holds no commit (%v), so the case shows nothing", err)
						}
					} else {
						old = swappedRows
					}
					if code, answer := c.swap(t, db, step); code != hermesCarryStopped {
						t.Fatalf("the swap exited %d answering %q, want it stopped once %s", code, answer, step)
					}
					if got := py(t, hermesIntact, db); got != "ok" {
						t.Fatalf("the store left fails its integrity check: %s", got)
					}
					got, wantRows := py(t, hermesCensus, db), old
					if step == "renamed" && c.marked {
						wantRows = swappedRows
					}
					if got != wantRows {
						t.Errorf("the store left holds\n%s\nwant\n%s", got, wantRows)
					}
				})
			}
		})
	}
	// restored is what a store built anew from the carried session holds.
	restored := func(t *testing.T) string {
		t.Helper()
		db := filepath.Join(t.TempDir(), "state.db")
		hermesCarry(t, "restore", member, db, filepath.Join(filepath.Dir(db), "policy"), hermesOtherTitle)
		return py(t, hermesCensus, db)
	}
	t.Run("a store whose log a reader keeps", func(t *testing.T) {
		t.Parallel()
		for _, c := range []struct {
			name string
			swap func(t *testing.T, db string) (int, string)
			said string // what the search wrote, where it searched
			ids  string // the sessions the store holds once built again, else none
		}{
			{"a fresh run's search, which removes it", func(t *testing.T, db string) (int, string) {
				return fresh(t, db, "unlogged")
			}, "unremoved the store's write-ahead log could not be emptied into it", hermesSearchedID},
			{"a continued run's search, which builds it again", func(t *testing.T, db string) (int, string) {
				out := filepath.Join(filepath.Dir(db), "searched")
				return run(t, "", "search", db, hermesFixtureTitle, hermesArchiveDir(t), hermesHeld(db), out)
			}, "removed a0\nunremoved the store's write-ahead log could not be emptied into it", hermesContinuedID},
			{"a reseat, which builds it again", func(t *testing.T, db string) (int, string) {
				return run(t, "", "reseat", member, db, filepath.Join(filepath.Dir(db), "policy-other"), hermesOtherTitle, hermesHeld(db))
			}, "", ""},
		} {
			t.Run(c.name, func(t *testing.T) {
				t.Parallel()
				db := ran(t)
				hold(t, db, "reads")
				if code, answer := c.swap(t, db); code != 0 || !strings.HasPrefix(answer, "crewlet-carry ok") {
					t.Fatalf("the carry exited %d answering %q, want ok", code, answer)
				}
				if got := py(t, hermesIntact, db); got != "ok" {
					t.Errorf("the store fails its integrity check: %s", got)
				}
				if c.said == "" {
					if got, want := py(t, hermesCensus, db), restored(t); got != want {
						t.Errorf("the store holds\n%s\nwant, as one built anew from the carried session,\n%s", got, want)
					}
					return
				}
				out, err := os.ReadFile(filepath.Join(filepath.Dir(db), "searched"))
				if err != nil {
					t.Fatal(err)
				}
				if !strings.HasPrefix(string(out), c.said) {
					t.Errorf("the search wrote %q, want it to start %q", out, c.said)
				}
				if got := hermesStoreIDs(t, db); got != c.ids {
					t.Errorf("the store holds %q, want %q", got, c.ids)
				}
			})
		}
	})
	t.Run("a store whose build was stopped inside", func(t *testing.T) {
		t.Parallel()
		db := ran(t)
		if code, answer := reseat(t, db, "restoring"); code != hermesCarryStopped {
			t.Fatalf("the reseat exited %d answering %q, want it stopped inside its build", code, answer)
		}
		if _, err := os.Stat(db + ".restored-journal"); err != nil {
			t.Fatalf("the stopped build left no journal (%v), so the case shows nothing", err)
		}
		policy := filepath.Join(filepath.Dir(db), "policy-other")
		if code, answer := run(t, "", "reseat", member, db, policy, hermesOtherTitle, hermesHeld(db)); code != 0 ||
			answer != "crewlet-carry ok "+hermesOtherID+"\n" {
			t.Fatalf("the next reseat exited %d answering %q, want the carried session stored", code, answer)
		}
		if got := py(t, hermesIntact, db); got != "ok" {
			t.Errorf("the store fails its integrity check: %s", got)
		}
		if got, want := py(t, hermesCensus, db), restored(t); got != want {
			t.Errorf("the store holds\n%s\nwant, as one built anew from the carried session,\n%s", got, want)
		}
		if left, err := filepath.Glob(db + ".restored*"); err != nil || len(left) != 0 {
			t.Errorf("the build left %v (%v) beside the store, want nothing", left, err)
		}
	})
}
