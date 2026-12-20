package executor

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/nativelib"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// A SCHEMA ROW RUNS ONLY AS ONE STATEMENT MAKING AN OBJECT OF ITS KIND, read
// as SQLite reads where a statement ends: a `;` in a string, a quoted name, a
// comment or a trigger's body ends none, and anything past the statement, a
// statement of another kind, a TEMP object, a table made AS SELECT (a form
// SQLite never stores), an unclosed quote or comment and a trigger left open
// are refused.
//
// Mutations, each red: let a statement end mid-text; skip the check that the
// text is whole; skip the kind; read through brackets, quotes or comments as
// bare text; take an unclosed one as closed; take a table's AS for its `(`.
func TestASchemaRowRunsOnlyAsOneStatementOfItsKind(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		kind, text string
		want       bool
	}{
		{"table", "CREATE TABLE t(a)", true},
		{"table", "CREATE TABLE IF NOT EXISTS main.\"t\" (a)", true},
		{"table", "CREATE TABLE if(a)", true},
		{"table", "create table \"x;y\"(a DEFAULT ';', `b;` /* ; */ -- ;\n)", true},
		{"table", "CREATE TABLE [a;b](c)", true},
		{"table", "CREATE TABLE t(a) -- the end", true},
		{"index", "CREATE INDEX i ON t(a)", true},
		{"index", "CREATE UNIQUE INDEX i ON t(a)", true},
		{"view", "CREATE VIEW v AS SELECT ';' FROM t", true},
		{"trigger", "CREATE TRIGGER g AFTER INSERT ON t BEGIN SELECT CASE WHEN 1 THEN 2 END; DELETE FROM t; END", true},
		{"table", "CREATE TABLE t(a); VACUUM INTO '/elsewhere'", false},
		{"table", "CREATE TABLE t(a);", false},
		{"table", ";CREATE TABLE t(a)", false},
		{"trigger", "CREATE TRIGGER g AFTER INSERT ON t BEGIN SELECT 1; END; ATTACH '/elsewhere' AS y", false},
		{"trigger", "CREATE TRIGGER g AFTER INSERT ON t BEGIN SELECT 1;", false},
		{"table", "VACUUM INTO '/elsewhere'", false},
		{"table", "CREATE INDEX i ON t(a)", false},
		{"index", "CREATE TABLE t(a)", false},
		{"table", "CREATE TEMP TABLE t(a)", false},
		{"table", "EXPLAIN CREATE TABLE t(a)", false},
		{"view", "CREATE VIEW v AS SELECT 'a", false},
		{"table", "CREATE TABLE t(a) /* ;", false},
		{"table", "CREATE TABLE [t(a)", false},
		{"sequence", "CREATE TABLE t(a)", false},
		{"table", "CREATE TABLE t AS SELECT 1", false},
		{"table", "CREATE TABLE \"a(\" AS SELECT 1", false},
		{"table", "CREATE TABLE main.t AS SELECT 1", false},
		{"table", "CREATE TABLE IF NOT EXISTS t AS SELECT 1", false},
		{"table", "CREATE TABLE", false},
	} {
		if got := oneStatementOf(c.kind, c.text); got != c.want {
			t.Errorf("%q as a %s: one statement of its kind %v, want %v", c.text, c.kind, got, c.want)
		}
	}
}

// forgedStore is the fixture name with its placeholder path (gen.py's PATH)
// put to out, at the same length, so its record still reads.
func forgedStore(t *testing.T, name, out string) string {
	t.Helper()
	const placeholder = 200
	if len(out) > placeholder {
		t.Fatalf("a path of %d bytes does not fit the fixture's %d", len(out), placeholder)
	}
	padded := strings.Repeat("/", placeholder-len(out)) + out
	return strings.ReplaceAll(storeFixture(t, name), strings.Repeat("P", placeholder), padded)
}

// A STORE'S SCHEMA REACHES NO OTHER FILE: a row carrying a second statement
// (a VACUUM INTO, an ATTACH), a row that is no CREATE, a table made AS SELECT
// (which the pinned driver will not open, and the kind check refuses should
// one do so) and a CHECK loading an extension each refuse the store, and
// nothing is written where they name.
//
// Mutation, red: run a schema row without its one-statement check.
func TestAStoreWhoseSchemaReachesAnotherFileIsRefused(t *testing.T) {
	t.Parallel()
	for fixture, says := range map[string]string{
		"tail-vacuum.store":     "is not one statement making a table",
		"tail-attach.store":     "is not one statement making a table",
		"kind-vacuum.store":     "is not kept",
		"table-as-select.store": "is not kept",
		"check-extension.store": "extension",
	} {
		out := filepath.Join(t.TempDir(), "elsewhere.db")
		_, _, err := scrubbedStores(t, []tarMember{storeFile("x.db", forgedStore(t, fixture, out))},
			[]string{storeValue}, &storeRoom{}, nil)
		if err == nil || !errors.Is(err, errRedaction) || !strings.Contains(err.Error(), says) {
			t.Errorf("%s: the scrub ended %v, want a refusal saying %q", fixture, err, says)
		}
		if _, statErr := os.Stat(out); statErr == nil {
			t.Errorf("%s: its schema wrote %s", fixture, out)
		}
	}
}

// childRebuilt is the fixture name rebuilt by the child under l, and the
// largest file it left.
func childRebuilt(t *testing.T, name string, l storeRebuildLimits) (largest int64, err error) {
	t.Helper()
	e := &asideStore{name: "x.db", dir: t.TempDir()}
	if err := os.WriteFile(e.storePath(), []byte(storeFixture(t, name)), 0o600); err != nil {
		t.Fatal(err)
	}
	err = rebuildInChild(t.Context(), e, l, newScrubber([]string{storeValue}))
	return max(fileBytes(e.copyPath()), fileBytes(e.copyPath()+storeLogSuffix)), err
}

// A BOMB IN A STORE'S SCHEMA ENDS THE CHILD, NEVER THE ENGINE: a CHECK taking
// half a gigabyte ends the child on its own allocation's failure once it
// passes the child's data ([holdData]), the store refused by its name and
// size, and is kept where that data holds it; a CHECK taking CPU time row by
// row is refused at the child's CPU time, and at its life where its CPU time
// is longer; a copy past its room is refused, no file of it written past it,
// by the copy's count between rows, and by the child's file-size limit within
// a row whose one statement passes the room before the count.
//
// Mutations, each red: set no data limit; set no CPU limit; give the child no
// life; set no file-size limit.
func TestABombInAStoresSchemaEndsTheChildNotTheEngine(t *testing.T) {
	t.Parallel()
	limits := func(room int64, data uint64, cpu, life time.Duration) storeRebuildLimits {
		return storeRebuildLimits{room: room, dataBytes: data, cpu: cpu, life: life}
	}
	pastData := fmt.Sprintf("x.db is not kept: its rebuild, of %d bytes with its log, ended without an answer",
		len(storeFixture(t, "check-memory.store")))
	for _, c := range []struct {
		name, fixture string
		l             storeRebuildLimits
		says          string
	}{
		{"half a gigabyte past the data", "check-memory.store",
			limits(8<<20, 256<<20, time.Minute, time.Minute), pastData},
		{"rows past the CPU time", "check-cpu.store", limits(8<<20, 1<<30, 2*time.Second, time.Hour),
			"ran past the 2s of CPU time"},
		{"rows past its life", "check-cpu.store", limits(8<<20, 1<<30, time.Hour, 2*time.Second),
			"ran past the 2s"},
		{"a copy past its room", "agy-1.5.30.store", limits(16<<10, 1<<30, time.Minute, time.Minute),
			"its rebuild holds for them"},
		{"a row past its room", "big-row.store", limits(16<<10, 1<<30, time.Minute, time.Minute),
			"its copy or the copy's log would pass the 16384 bytes its rebuild holds for them"},
	} {
		largest, err := childRebuilt(t, c.fixture, c.l)
		if err == nil || !errors.Is(err, errRedaction) || !strings.Contains(err.Error(), c.says) {
			t.Errorf("%s: the child ended %v, want a refusal saying %q", c.name, err, c.says)
		}
		if largest > c.l.room {
			t.Errorf("%s: the child wrote a file of %d bytes, past its room of %d", c.name, largest, c.l.room)
		}
	}
	if _, err := childRebuilt(t, "check-memory.store", limits(8<<20, 1<<30, time.Minute, time.Minute)); err != nil {
		t.Errorf("half a gigabyte within the data: %v, want the store kept", err)
	}
}

// THE CHILD IS THIS VERY BINARY, HANDED NOTHING OF THE ENGINE'S ENVIRONMENT
// but its mark, its GOMAXPROCS and where the driver's library is cached, and
// runs in the store's own directory: an upgrade that replaced the binary's
// file runs no other version as its child, and a value the scrub takes out
// rides only its request, never its environment or arguments.
//
// Mutations, each red: start os.Executable; leave GOMAXPROCS unpinned.
func TestAStoresRebuildIsHandedNoEnvironmentOfTheEngines(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cmd := storeRebuildCmd(t.Context(), dir)
	if cmd.Path != sandbox.SelfExe() {
		t.Errorf("the child is %s, want this binary as %s", cmd.Path, sandbox.SelfExe())
	}
	want := []string{storeRebuildMarker + "=1", "GOMAXPROCS=2", nativelib.CacheEnv + "=" + nativelib.CacheRoot()}
	if !slices.Equal(cmd.Env, want) {
		t.Errorf("the child's environment is %q, want %q", cmd.Env, want)
	}
	if cmd.Dir != dir || !slices.Equal(cmd.Args[1:], []string{storeRebuildCommand}) {
		t.Errorf("the child runs %q in %s, want %q in %s", cmd.Args[1:], cmd.Dir, storeRebuildCommand, dir)
	}
	var out bytes.Buffer
	if err := runStoreRebuild([]string{"x"}, strings.NewReader("{}"), &out); err == nil || out.Len() != 0 {
		t.Errorf("a child given an argument ran: %v, %q", err, out.String())
	}
}
