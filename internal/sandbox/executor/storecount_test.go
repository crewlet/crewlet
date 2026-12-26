package executor_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/prereqtest"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/shellword"
)

// storeBox is a box for a Hermes run whose store answers each count from
// answers in turn, the last again once they run out, counting the asks.
func storeBox(t *testing.T, runner *executor.Runner, answers ...int) (*sandbox.FakeSandbox, *int) {
	t.Helper()
	b := box(t, runner)
	asked := new(int)
	b.ExecFunc = func(_ context.Context, cmd string, _ sandbox.ExecOptions) (sandbox.ExecResult, error) {
		if !strings.Contains(cmd, "hcarry requests") {
			return sandbox.ExecResult{}, nil
		}
		n := answers[min(*asked, len(answers)-1)]
		*asked++
		return sandbox.ExecResult{Stdout: shellword.LoginAnswer(fmt.Sprintf("crewlet-carry ok %d\n", n))}, nil
	}
	return b, asked
}

// A HERMES RUN IS COUNTED OFF ITS SESSION STORE, live and at its collection:
// nothing is asked before the run records where it began in the store; each
// read asks the store again, the count never going down; and the collection
// asks it too, so a capped run whose summary the plugin's record leaves out
// collects as past its cap all the same.
//
// Mutation: count off the plugin's record, let a later answer lower the count,
// ask before the run's start is recorded, or collect off the stream's count,
// and a check goes red.
func TestAHermesRunIsCountedOffItsSessionStore(t *testing.T) {
	t.Parallel()
	runner := executor.New(executor.Hermes{})
	b, asked := storeBox(t, runner, 3, 5, 4)
	c := executor.Watch(runner, runner.Count(sandbox.RunHandle{TurnCap: 3}))
	if got, err := c.Read(t.Context(), b); err != nil || got.Requests != 0 || *asked != 0 {
		t.Fatalf("before the run's start is recorded: %+v (%v), %d asks; want nothing, none asked", got, err, *asked)
	}
	b.Put(executor.PathsFor(b).HermesRunStart(), fixtureSession+" 7\n")
	for i, want := range []int{3, 5, 5} {
		if got, err := c.Read(t.Context(), b); err != nil || got.Requests != want {
			t.Fatalf("read %d: %+v (%v), want %d requests", i+1, got, err, want)
		}
	}

	collected, _ := storeBox(t, runner, 4)
	p := executor.PathsFor(collected)
	collected.Put(p.HermesRunStart(), fixtureSession+" 0\n")
	collected.Put(executor.Hermes{}.Output(p).Stdout, streamOf(
		`{"type": "system", "subtype": "init", "model": "", "session_id": ""}`,
		`{"type": "result", "session_id": "local-1", "exit_code": 0, "text": "done"}`,
		each(3, `{"type":"crewlet.hermes_request","line":{"turn_id":"t_%d","finish_reason":"stop"}}`)))
	collected.Put(p.Findings(), "Outcome: succeeded")
	collected.Put(p.ExitCode(), "0")
	res, err := runner.Collect(t.Context(), collected, sandbox.RunHandle{TurnCap: 3}, queue.NewAnswerBudget(nil))
	if err != nil || res.Success || !res.TurnCapExceeded {
		t.Fatalf("3 recorded by the plugin and 4 by the store under a cap of 3: success %v, exceeded %v (%v); "+
			"want past the cap", res.Success, res.TurnCapExceeded, err)
	}
}

// A CAPPED HERMES RUN IS LEFT TO ITS OWN STOP FOR ITS SUMMARY AND NO FURTHER:
// the one request past its cap is the summary Hermes asks for once its own
// --max-turns stops its loop, which its store records, so neither the watch
// nor the collection ends or fails a run its store shows at its cap and one,
// and both do at its cap and two.
//
// Mutation: declare Hermes's allowance as 0, and the run at its cap and one is
// ended and failed; as 2, and the run at its cap and two is neither.
func TestACappedHermesRunIsLeftToItsSummaryAndNoFurther(t *testing.T) {
	t.Parallel()
	const turnCap = 3
	runner := executor.New(executor.Hermes{})
	for _, c := range []struct {
		store int
		past  bool
	}{{turnCap + 1, false}, {turnCap + 2, true}} {
		b, _ := storeBox(t, runner, c.store)
		p := executor.PathsFor(b)
		b.Put(p.HermesRunStart(), fixtureSession+" 0\n")
		got, err := executor.Watch(runner, runner.Count(sandbox.RunHandle{TurnCap: turnCap})).Read(t.Context(), b)
		if err != nil || got.PastCap(turnCap) != c.past {
			t.Errorf("%d in the store under a cap of %d: live %+v (%v), past the cap %v; want %v", c.store, turnCap,
				got, err, got.PastCap(turnCap), c.past)
		}
		b.Put(executor.Hermes{}.Output(p).Stdout, hermesStopped(turnCap))
		b.Put(p.Findings(), "Outcome: succeeded")
		b.Put(p.ExitCode(), "0")
		res, err := runner.Collect(t.Context(), b, sandbox.RunHandle{TurnCap: turnCap}, queue.NewAnswerBudget(nil))
		if err != nil || res.Success || res.TurnCapExceeded != c.past || res.RoundCapped == c.past {
			t.Errorf("%d in the store under a cap of %d: success %v, exceeded %v, capped %v (%v); want exceeded %v",
				c.store, turnCap, res.Success, res.TurnCapExceeded, res.RoundCapped, err, c.past)
		}
	}
}

// hermesStopped is the stream of a Hermes run its own --max-turns stopped at
// turnCap: the plugin's record of the cap's tool rounds and the cap's line.
func hermesStopped(turnCap int) string { return capStops[executor.HermesName].stopped(turnCap + 1) }

// A HERMES COUNT THE BOX COULD NOT TAKE IS NEVER NONE: an exec that failed,
// and one whose answer is no count, fail the live read. A collection retries
// the first, the box having said nothing; the second is a store no retry
// reads, so the run is collected and its cap not held, never within it.
//
// Mutation: read a failed exec, or an answer that is no count, as 0, or fail
// the collection over an answer, and a check goes red.
func TestAHermesCountTheBoxCouldNotTakeIsNeverNone(t *testing.T) {
	t.Parallel()
	runner := executor.New(executor.Hermes{})
	for _, c := range []struct {
		name string
		res  sandbox.ExecResult
		err  error
	}{
		{"exec failed", sandbox.ExecResult{}, errors.New("the box went away")},
		{"no count", sandbox.ExecResult{ExitCode: 1, Stderr: "Traceback (most recent call last):"}, nil},
	} {
		b := box(t, runner)
		p := executor.PathsFor(b)
		b.Put(p.HermesRunStart(), fixtureSession+" 0\n")
		b.ExecFunc = func(_ context.Context, cmd string, _ sandbox.ExecOptions) (sandbox.ExecResult, error) {
			if strings.Contains(cmd, "hcarry requests") {
				return c.res, c.err
			}
			return sandbox.ExecResult{}, nil
		}
		if got, err := executor.Watch(runner, runner.Count(sandbox.RunHandle{TurnCap: 3})).Read(t.Context(), b); err == nil {
			t.Errorf("%s: the live read is %+v with no error", c.name, got)
		}
		b.Put(executor.Hermes{}.Output(p).Stdout, requestStreams[executor.HermesName](1))
		b.Put(p.Findings(), "Outcome: succeeded")
		b.Put(p.ExitCode(), "0")
		res, err := runner.Collect(t.Context(), b, sandbox.RunHandle{TurnCap: 3}, queue.NewAnswerBudget(nil))
		switch {
		case c.err != nil && err == nil:
			t.Errorf("%s: the collection is success %v, exceeded %v, with no error", c.name, res.Success,
				res.TurnCapExceeded)
		case c.err == nil && (err != nil || res.Success || !strings.Contains(res.Error, "its steps were not counted")):
			t.Errorf("%s: the collection is success %v, %q (%v); want it collected, its cap not held", c.name,
				res.Success, res.Error, err)
		}
	}
}

// A COLLECTION WITH NO PLACE IT BEGAN COUNTS NO FEWER THAN THE STREAM: where the
// run recorded none, or one that does not read, its capped run is collected
// with its cap not held, never as a run of no requests, nor as one past its cap
// by the requests of its stream.
//
// Mutations: take a count that never began for none, and the first row collects
// as a success; judge the cap by the stream's requests, and a row reads as past
// it.
func TestAStoreCountWithNoPlaceItBeganHoldsNoCap(t *testing.T) {
	t.Parallel()
	for name, start := range map[string]string{"none recorded": "", "one that does not read": "nonsense"} {
		for _, made := range []int{1, 4} {
			runner, b := reportedRun(t, executor.Hermes{}, requestStreams[executor.HermesName](made))
			b.Put(paths(b).HermesRunStart(), start)
			res, err := runner.Collect(t.Context(), b, sandbox.RunHandle{TurnCap: 3}, queue.NewAnswerBudget(nil))
			if err != nil || res.Success || res.TurnCapExceeded || !strings.Contains(res.Error, "its steps were not counted") {
				t.Errorf("%s, %d requests streamed: success %v, exceeded %v, %q (%v); want it collected, its cap not held",
					name, made, res.Success, res.TurnCapExceeded, res.Error, err)
			}
		}
	}
}

// unreadableBy is each way a record is there and cannot be read, as a shell
// command on the word $1.
var unreadableBy = map[string]string{
	"a pipe":      `rm -rf "$1" && mkfifo "$1"`,
	"a directory": `rm -rf "$1" && mkdir "$1"`,
	"a link":      `mv "$1" "$2" && ln -s "$2" "$1"`,
	"closed":      `chmod 000 "$1"`,
}

// lateBox is a box whose every command runs out of its time, as each cell
// answers one: no error, exit 124 and what was printed.
type lateBox struct {
	homeBox
	asked *float64
}

func (b lateBox) Exec(_ context.Context, _ string, opts sandbox.ExecOptions) (sandbox.ExecResult, error) {
	*b.asked = opts.TimeoutSec
	return sandbox.ExecResult{ExitCode: 124, Stderr: "timed out"}, nil
}

// A COUNT THAT RUNS OUT OF ITS TIME IS NO COUNT: each harness counted in its box
// is asked within the collection's bound on a read of the box's own length, and
// one past it is an error, never a run that has not begun.
//
// Mutation: ask with no bound of its own, or read an empty answer as no start
// whatever the command's exit, and a check goes red.
func TestAStoreCountPastItsTimeIsNoCount(t *testing.T) {
	t.Parallel()
	for _, h := range []executor.Harness{executor.Grok{}, executor.Hermes{}} {
		fake := sandbox.NewFakeSandbox("b")
		fake.Put(executor.PathsFor(fake).HermesRunStart(), fixtureSession+" 0\n")
		asked := 0.0
		runner := executor.New(h)
		got, err := executor.Watch(runner, runner.Count(sandbox.RunHandle{TurnCap: 3})).Read(t.Context(), lateBox{asHomeBox(fake), &asked})
		if err == nil || asked != sandbox.FailureReadWait.Seconds() {
			t.Errorf("%s: read %+v (%v), asked within %v s; want an error, asked within %v", h.Name(), got, err, asked,
				sandbox.FailureReadWait)
		}
	}
}

// A HERMES RECORD THAT IS THERE AND CANNOT BE READ IS NO COUNT: a pipe, which an
// open would wait on, a directory, a link or a closed file, for the store or the
// log SQLite opens beside it, is answered unread and why,
// never as no requests, and a launch begins nowhere in such a store.
//
// Mutation: count either as none, or open one unjudged, and its rows go red.
func TestAHermesRecordThatCannotBeReadIsNoCount(t *testing.T) {
	t.Parallel()
	python := prereqtest.OnPath(t, "python3", "the case runs Hermes's store count", "install python3")
	sh := prereqtest.OnPath(t, "sh", "the case stands a pipe for a record", "install a POSIX shell")
	for _, what := range []string{"state.db", "state.db-wal"} {
		for how, command := range unreadableBy {
			t.Run(what+"/"+how, func(t *testing.T) {
				t.Parallel()
				ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
				defer cancel()
				dir := t.TempDir()
				if out, err := exec.CommandContext(ctx, python, "-I", "-c", hermesStore, dir+"/state.db").CombinedOutput(); err != nil {
					t.Fatalf("writing the store: %v: %s", err, out)
				}
				if what == "state.db-wal" {
					if err := os.WriteFile(dir+"/"+what, nil, 0o600); err != nil {
						t.Fatal(err)
					}
				}
				if out, err := exec.CommandContext(ctx, sh, "-c", command, "sh", dir+"/"+what, dir+"/aside").CombinedOutput(); err != nil {
					t.Fatalf("%v: %s", err, out)
				}
				out, err := exec.CommandContext(ctx, python, "-I", "hermes_carry.py", "requests", dir+"/state.db", "t",
					"1").CombinedOutput()
				got := strings.TrimSpace(string(out))
				if how == "closed" && os.Geteuid() == 0 {
					if err != nil || got != "crewlet-carry ok 4" { // permissions close nothing to root.
						t.Errorf("answered %q (%v), want the store's 4", got, err)
					}
				} else if err != nil || !strings.HasPrefix(got, "crewlet-carry unread ") {
					t.Errorf("answered %q (%v), want it unread and why", got, err)
				}
				// WHERE A LAUNCH BEGINS IN SUCH A STORE IS NO PLACE, never its start.
				if how == "closed" && os.Geteuid() == 0 {
					return
				}
				if out, err := exec.CommandContext(ctx, python, "-I", "hermes_carry.py", "top", dir+"/state.db").Output(); err == nil ||
					len(out) > 0 {
					t.Errorf("top answered %q (%v), want no place and a failure", out, err)
				}
			})
		}
	}
}

// hermesStore is a Python script that writes a Hermes 0.23.3 session store at
// argv[1]: the sessions and messages columns the count reads, the run's session
// titled "t", rotated once by a compaction into a child, a subagent it
// delegated to (rotated once too), another session beside it, and the rows its
// count is held to, among them an in-place compaction's copies (rows 11 and
// 12), each under its response's message_uid.
const hermesStore = `
import sqlite3, sys
db = sqlite3.connect(sys.argv[1])
db.execute("create table sessions (id text, title text, started_at real, parent_session_id text, source text, " +
           "model_config text, end_reason text)")
db.execute("create table messages (id integer primary key, session_id text, role text, content text, " +
           "display_kind text, display_metadata text, message_uid text)")
db.executemany("insert into sessions values (?, ?, ?, ?, ?, ?, ?)", [
    ("root", None, 1, None, "cli", None, "compression"), ("child", "t", 2, "root", "cli", None, None),
    ("other", "u", 3, None, "cli", None, None),
    ("sub", None, 4, "child", "subagent", '{"_delegate_from": "child"}', "compression"),
    ("subnext", None, 5, "sub", "subagent", '{"_delegate_from": "child"}', None)])
db.executemany("insert into messages (id, session_id, role, content, display_kind, display_metadata) " +
               "values (?, ?, ?, ?, ?, ?)", [
    (1, "root", "assistant", "an earlier launch's answer", None, None),
    (2, "root", "user", "go", None, None),
    (3, "root", "assistant", "", None, None),
    (4, "child", "assistant", "a summary", None, None),
    (5, "child", "assistant", "Operation interrupted: waiting", None, '{"interrupted": true}'),
    (6, "child", "assistant", "Gateway shutting down", "failed_turn", None),
    (7, "other", "assistant", "another session's", None, None),
    (8, "child", "tool", "{}", None, None),
    (9, "sub", "assistant", "a delegate's answer", None, None),
    (10, "subnext", "assistant", "its answer past a compaction", None, None),
    (11, "child", "assistant", "", None, None),
    (12, "child", "assistant", "an earlier launch's answer", None, None)])
db.execute("update messages set message_uid = 'uid-' || id")
db.execute("update messages set message_uid = 'uid-3' where id = 11")
db.execute("update messages set message_uid = 'uid-1' where id = 12")
db.commit()
`

// HERMES'S STORE COUNTS A RUN'S ANSWERS, NOT ITS NOTES (hermes_carry.py's
// requests): the assistant rows of the run's session tree, the sessions a
// compaction rotated it through and those of the subagents it delegated to,
// past where the run began, but the notes Hermes writes as one, an
// interrupt's and a failed turn's, which no answer carries the marks of
// (measured on 0.23.3), each response once however many copies a compaction
// wrote of it; never another session's rows, a copy of an earlier launch's
// response, nor a store holding no messages.
//
// Mutation: count every assistant row, every row rather than every response,
// the newest session alone, the compaction lineage alone, or from the store's
// first row: the count is not 4.
func TestHermesStoreCountsARunsAnswersNotItsNotes(t *testing.T) {
	t.Parallel()
	python := prereqtest.OnPath(t, "python3", "the case runs Hermes's store count", "install python3")
	db := filepath.Join(t.TempDir(), "state.db")
	if out, err := exec.CommandContext(t.Context(), python, "-I", "-c", hermesStore, db).CombinedOutput(); err != nil {
		t.Fatalf("writing the store: %v: %s", err, out)
	}
	count := func(dbPath, after string) string {
		t.Helper()
		out, err := exec.CommandContext(t.Context(), python, "-I", "hermes_carry.py", "requests", dbPath, "t",
			after).CombinedOutput()
		if err != nil {
			t.Fatalf("hermes_carry.py requests: %v: %s", err, out)
		}
		return strings.TrimSpace(string(out))
	}
	if got := count(db, "1"); got != "crewlet-carry ok 4" {
		t.Errorf("the run's answers past row 1 read %q, want its 4", got)
	}
	if got := count(filepath.Join(t.TempDir(), "none.db"), "0"); got != "crewlet-carry ok 0" {
		t.Errorf("a store not there reads %q, want none", got)
	}
}

// A HERMES RUN'S STEPS ARE ITS RESPONSES, NOT A COMPACTION'S COPIES OF THEM:
// in 0.23.3's own stores (testdata/hermes/0.23.3), an in-place compaction
// writes the messages it keeps again under new ids with each one's
// message_uid, and hermes_carry.py's requests counts each response once, as
// many as the session's session_model_usage calls (9 and 21), never the
// compression's two. A run continuing the session past row 6 counts the
// responses past it, a copy of one at or before it none at all: 8's, and the
// five after the compaction.
//
// Mutation: count every assistant row past the run's start (12, 31, 9), or a
// copy of an earlier launch's response, and a case goes red.
func TestAHermesRunsStepsAreItsResponsesNotACompactionsCopies(t *testing.T) {
	t.Parallel()
	python := prereqtest.OnPath(t, "python3", "the case runs Hermes's store count", "install python3")
	for _, c := range []struct {
		fixture, title, after, want string
	}{
		{"session-compacted.jsonl", "dddddddd-1111-4222-8333-444455556666", "0", "9"},
		{"session-compacted.jsonl", "dddddddd-1111-4222-8333-444455556666", "6", "6"},
		{"session-compacted-twice.jsonl", "5b5b5b5b-2222-4222-8333-444455556666", "0", "21"},
	} {
		t.Run(c.fixture+" past "+c.after, func(t *testing.T) {
			t.Parallel()
			db := filepath.Join(t.TempDir(), "state.db")
			fixture := filepath.Join("testdata", "hermes", "0.23.3", c.fixture)
			if out, err := exec.CommandContext(t.Context(), python, "-I", "-c", hermesFixtureStore, fixture,
				db).CombinedOutput(); err != nil {
				t.Fatalf("writing the store: %v: %s", err, out)
			}
			out, err := exec.CommandContext(t.Context(), python, "-I", "hermes_carry.py", "requests", db, c.title,
				c.after).CombinedOutput()
			if got := strings.TrimSpace(string(out)); err != nil || got != "crewlet-carry ok "+c.want {
				t.Errorf("the run's steps past row %s read %q (%v), want %s", c.after, got, err, c.want)
			}
		})
	}
}

// hermesFixtureStore is a Python script that writes the sessions and messages
// of the dumped Hermes store at argv[1] (a testdata/hermes fixture) to a
// store at argv[2], under the dump's own definitions of the two tables: each
// row's text and numbers, a blob (dumped as an object) left out.
const hermesFixtureStore = `
import json, sqlite3, sys
db = sqlite3.connect(sys.argv[2])
rows = [json.loads(line) for line in open(sys.argv[1])]
for r in rows:
    if r.get("kind") == "table" and r["ddl"].split("(")[0].split()[-1] in ("sessions", "messages"):
        db.execute(r["ddl"])
for r in rows:
    if r.get("t") in ("sessions", "messages"):
        cols = [k for k in r["r"] if not isinstance(r["r"][k], dict)]
        db.execute("insert into %s (%s) values (%s)" % (r["t"], ",".join(cols), ",".join("?" * len(cols))),
                   [r["r"][k] for k in cols])
db.commit()
`
