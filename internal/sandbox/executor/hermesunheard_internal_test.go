package executor

import (
	"bytes"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/prereqtest"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// A RESPONSE NO HOOK WAS CALLED FOR IS CHARGED ONCE, off what Hermes's store
// booked during the run, and what the plugin heard is never charged again. A
// store that holds less, or that did not read, changes no figure and marks it
// short.
//
// Mutations, each red: add the store's figures to the record's; take the
// store's whole count, with what an earlier run booked; let a store that holds
// less lower the figure; leave a store that did not read unmarked; take the
// store's tokens where it counts no response more.
func TestAHermesResponseNoHookHeardIsChargedOnce(t *testing.T) {
	t.Parallel()
	const heard = `{"type":"crewlet.hermes_request","line":{"turn_id":"s:t:1","tool_calls":1,"usage":` +
		`{"input_tokens":100,"output_tokens":10,"cache_read_tokens":40,"cache_write_tokens":5}}}`
	whole := runSpend{input: 100, output: 10, cacheRead: 40, cacheWrite: 5}
	for name, c := range map[string]struct {
		store  string
		spent  runSpend
		turns  int
		behind bool
	}{
		"all heard":               {`"before":[7,900,90,9,9],"after":[8,1000,100,49,14]`, whole, 1, false},
		"all heard, more counted": {`"before":[7,900,90,9,9],"after":[8,1500,190,99,94]`, whole, 1, false},
		"one unheard": {`"before":[7,900,90,9,9],"after":[9,1300,120,89,14]`,
			runSpend{input: 400, output: 30, cacheRead: 80, cacheWrite: 5}, 2, false},
		"the store lost one": {`"before":[7,900,90,9,9],"after":[7,900,90,9,9]`, whole, 1, true},
		"the store unread":   {`"error":""`, whole, 1, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dec := &hermesEvents{}
			for _, line := range []string{`{"type":"system"}`, heard, `{"type":"` + hermesSpentEvent + `",` + c.store + `}`} {
				dec.Line([]byte(line))
			}
			spent, _ := dec.runSpend()
			if _, _, behind := dec.unheardSpend(); spent != c.spent || dec.Requests() != c.turns || behind != c.behind {
				t.Errorf("charged %+v in %d, the store behind: %v; want %+v in %d, %v", spent, dec.Requests(), behind,
					c.spent, c.turns, c.behind)
			}
		})
	}
}

// A STORE BEHIND WHAT WAS HEARD IS THE LAST REASON A RUN IS SHORT FOR: alone it
// marks the run, and beside a request unanswered as the run ended, one lost or
// the step limit's summary, which a kill or Hermes itself explains, it does not.
//
// Mutations, each red: leave the store's word out; say it over another reason.
func TestAHermesStoreBehindItsRunIsTheLastReason(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		beside, store string
		gap           types.SpendGap
		why           types.SpendGapWhy
	}{
		"as heard":               {"", `"before":[0,0,0,0,0],"after":[1,100,10,40,5]`, "", ""},
		"behind":                 {"", `"before":[0,0,0,0,0],"after":[0,0,0,0,0]`, types.SpendCut, types.SpendWhyUsageTotalUnread},
		"unread":                 {"", `"error":""`, types.SpendCut, types.SpendWhyUsageTotalUnread},
		"behind, one unanswered": {unansweredMark, `"before":[0,0,0,0,0],"after":[0,0,0,0,0]`, types.SpendCut, types.SpendWhyInterrupted},
		"unread, one unanswered": {unansweredMark, `"error":""`, types.SpendCut, types.SpendWhyInterrupted},
		"behind, one lost":       {lostRequestMark, `"before":[0,0,0,0,0],"after":[0,0,0,0,0]`, types.SpendCut, types.SpendWhyRequestLost},
	} {
		runner, box := New(Hermes{}), sandbox.NewFakeSandbox("b")
		p := PathsFor(box)
		box.Put(p.Result(), `{"type":"crewlet.hermes_request","line":{"turn_id":"s:t:1","usage":{"input_tokens":100,`+
			`"output_tokens":10,"cache_read_tokens":40,"cache_write_tokens":5}}}`+"\n"+c.beside+"\n"+
			`{"type":"`+hermesSpentEvent+`",`+c.store+"}\n")
		box.Put(p.ExitCode(), "0")
		res, err := runner.Collect(t.Context(), box, sandbox.RunHandle{}, queue.NewAnswerBudget(nil))
		if err != nil {
			t.Fatal(err)
		}
		if res.SpendGap != c.gap || res.SpendGapWhy != c.why {
			t.Errorf("%s: marked %q (%q), want %q (%q)", name, res.SpendGap, res.SpendGapWhy, c.gap, c.why)
		}
	}
}

// ONE UNHEARD ROUND DOES NOT HIDE A ROUND CAP: Hermes said the cap ended the
// run, and the round the plugin missed is one of the cap's.
//
// Mutation: hold the recorded rounds alone against the cap.
func TestAHermesRunsRoundCapCountsAnUnheardRound(t *testing.T) {
	t.Parallel()
	for after, capped := range map[string]bool{"[2,200,20,0,0]": true, "[1,100,10,0,0]": false} {
		dec := &hermesEvents{}
		for _, line := range []string{
			`{"type":"crewlet.hermes_request","line":{"turn_id":"s:t:1","tool_calls":1,"usage":{"input_tokens":100,"output_tokens":10}}}`,
			`{"type":"` + hermesSpentEvent + `","before":[0,0,0,0,0],"after":` + after + `}`,
			`{"type":"` + hermesCappedEvent + `","rounds":2}`,
		} {
			dec.Line([]byte(line))
		}
		if dec.roundCapped() != capped {
			t.Errorf("a store at %s: capped %v, want %v", after, !capped, capped)
		}
	}
}

// WHAT HERMES BOOKED FOR A SESSION IS ITS RESPONSES AND ITS SIDE CALLS, as
// 0.23.3 wrote both (testdata/hermes/0.23.3): a compacted session's nine and
// its compression's two. A subagent's are the run's too, another session's are
// not, a store not there holds none, and one without the table is unread,
// never nothing spent.
//
// Mutations, each red: leave out the side calls; read the run's own session
// alone; read every session; answer none for a store without the table.
func TestWhatHermesBookedForARunIsReadWhole(t *testing.T) {
	t.Parallel()
	python := prereqtest.OnPath(t, "python3", "the case edits a Hermes store", "install python3")
	dir := t.TempDir()
	member, db := filepath.Join(dir, "member"), filepath.Join(dir, "state.db")
	if err := os.WriteFile(member, hermesFixture(t, "0.23.3", "session-compacted.jsonl"), 0o600); err != nil {
		t.Fatal(err)
	}
	const title = "dddddddd-1111-4222-8333-444455556666"
	hermesCarry(t, "restore", member, db, filepath.Join(dir, "policy"), title)
	edit := func(sql string) {
		t.Helper()
		const run = "import sqlite3, sys; db = sqlite3.connect(sys.argv[1]); db.executescript(sys.argv[2]); db.commit()"
		if out, err := exec.CommandContext(t.Context(), python, "-I", "-c", run, db, sql).CombinedOutput(); err != nil {
			t.Fatalf("%s: %v: %s", sql, err, out)
		}
	}
	reads := func(what, db, want string) {
		t.Helper()
		if got := strings.TrimSpace(hermesCarry(t, "spent", db, title)); !strings.HasPrefix(got, "crewlet-carry "+want) {
			t.Errorf("%s reads %q, want %q", what, got, want)
		}
	}
	reads("a compacted session", db, "ok 11,660000,220,0,0")
	edit(`insert into sessions (id, source, started_at, parent_session_id) select 'sub', 'subagent', started_at + 1, id
		from sessions where title = '` + title + `';
		insert into sessions (id, source, started_at) values ('other', 'cli', 1);
		insert into session_model_usage (session_id, model, api_call_count, input_tokens, output_tokens,
		cache_read_tokens, cache_write_tokens, first_seen, last_seen)
		values ('sub', 'm', 1, 7, 6, 5, 4, 1, 1), ('other', 'm', 9, 9, 9, 9, 9, 1, 1);`)
	reads("one beside a subagent's and another's", db, "ok 12,660007,226,5,4")
	// ONE IN THE TREE BEFORE A LAUNCH counts with what it gains: both reads hold it.
	edit("update session_model_usage set api_call_count = 2, input_tokens = 17 where session_id = 'sub'")
	reads("one whose earlier subagent worked again", db, "ok 13,660017,226,5,4")
	edit("drop table session_model_usage")
	carry := filepath.Join(dir, "carry.py")
	if err := os.WriteFile(carry, hermesCarryScript, 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.CommandContext(t.Context(), python, "-I", carry, "spent", db, title).CombinedOutput()
	if got := strings.TrimSpace(string(out)); err != nil || !strings.HasPrefix(got, "crewlet-carry unread ") {
		t.Errorf("a store without the table reads %q (%v), want it unread and why", got, err)
	}
	reads("no store", filepath.Join(dir, "none.db"), "ok 0,0,0,0,0")
}

// A RUN'S SCRIPT READS WHAT THE STORE HELD BEFORE ITS LAUNCH AND AFTER ITS
// GATEWAY WENT, the first again before the relaunch that follows a discard,
// and says neither where either could not be read.
//
// Mutations, each red: read the first after the launch; leave the relaunch the
// refused launch's; read the second while the gateway runs; print an answer
// that is no figure.
func TestAHermesScriptReadsItsSpendAroundTheRun(t *testing.T) {
	t.Parallel()
	paths := PathsFor(sandbox.NewFakeSandbox("b"))
	script := hermesScript(sandbox.RunRequest{}, Session{ID: "s"}, paths, hermesRunTimes())
	rest := script
	for _, step := range []string{" k=no w=", "sb=$(hcarry spent ", "hermes chat", "hermes sessions discard \"$st\"",
		"endgw\n", "sb=$(hcarry spent ", "hermes chat", "endgw; hput\n", "sa=$(hcarry spent "} {
		_, after, found := strings.Cut(rest, step)
		if !found {
			t.Fatalf("the script has no %q where it belongs", step)
		}
		rest = after
	}
	sh := prereqtest.OnPath(t, "sh", "the case runs a run's script lines", "install a POSIX shell")
	for answers, want := range map[string]string{
		"ok 1,2,3,4,5/ok 2,3,4,5,6":    `{"type":"crewlet.hermes_spent","before":[1,2,3,4,5],"after":[2,3,4,5,6]}`,
		`unread a "word"/ok 1,2,3,4,5`: `{"type":"crewlet.hermes_spent"}`,
		`ok 1,2,3,4,5/unread a "word"`: `{"type":"crewlet.hermes_spent"}`,
		"/":                            `{"type":"crewlet.hermes_spent"}`,
	} {
		before, after, _ := strings.Cut(answers, "/")
		lines := "sid=s; said=$1; hcarry() { [ -z \"$said\" ] || echo \"crewlet-carry $said\"; }\n" + hermesSpentBefore(paths) +
			"said=$2\n" + hermesSpentLine(paths)
		out, err := exec.CommandContext(t.Context(), sh, "-c", lines, "sh", before, after).CombinedOutput()
		if got := strings.TrimSpace(string(out)); err != nil || got != want {
			t.Errorf("%s: the script says %q (%v), want %q", answers, got, err, want)
		}
	}
}

// WHAT ONLY THE STORE HELD IS SAID, once a run and with its size, so a release
// that stops telling the plugin of its responses is seen; a run whose every
// response was heard says nothing.
//
// NOT PARALLEL: it reads the process's log.
//
// Mutations, each red: say it for every run; say the run's whole spend.
func TestAHermesRunsUnheardSpendIsLogged(t *testing.T) {
	var logs bytes.Buffer
	logging.Configure(slog.LevelInfo, logging.FormatJSON, &logs)
	t.Cleanup(func() { logging.Configure(slog.LevelError, logging.FormatText, io.Discard) })
	for after, want := range map[string]string{
		"[1,100,10,40,5]": "",
		"[3,450,30,40,5]": `"requests":2,"input_tokens":350,"output_tokens":20,"cache_read_tokens":0,"cache_write_tokens":0`,
	} {
		logs.Reset()
		runner, box := New(Hermes{}), sandbox.NewFakeSandbox("b")
		p := PathsFor(box)
		box.Put(p.Result(), `{"type":"crewlet.hermes_request","line":{"turn_id":"s:t:1","usage":{"input_tokens":100,`+
			`"output_tokens":10,"cache_read_tokens":40,"cache_write_tokens":5}}}`+"\n"+
			`{"type":"`+hermesSpentEvent+`","before":[0,0,0,0,0],"after":`+after+`}`+"\n")
		box.Put(p.ExitCode(), "0")
		if _, err := runner.Collect(t.Context(), box, sandbox.RunHandle{}, queue.NewAnswerBudget(nil)); err != nil {
			t.Fatal(err)
		}
		said := logs.String()
		if n := strings.Count(said, "harness_spend_unheard"); n > 1 || (n == 1) != (want != "") || !strings.Contains(said, want) {
			t.Errorf("a store at %s: the collection logged %s, want %q", after, said, want)
		}
	}
}
