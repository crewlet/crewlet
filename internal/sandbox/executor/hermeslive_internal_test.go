package executor

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/prereqtest"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// hermesSteeredRow is a message row of the steered fixture's session: its last
// row with id, a uid of its own and fields over it, as a dump line.
func hermesSteeredRow(t *testing.T, id int, fields map[string]any) []byte {
	t.Helper()
	var last map[string]any
	for line := range bytes.Lines(hermesFixture(t, "0.23.3", "session-steered.jsonl")) {
		var row hermesRow
		if json.Unmarshal(line, &row) == nil && row.T == "messages" {
			last = row.R
		}
	}
	r := maps.Clone(last)
	r["id"], r["message_uid"] = id, fmt.Sprintf("crewlet-case-%d", id)
	maps.Copy(r, fields)
	line, err := json.Marshal(hermesRow{T: "messages", R: r})
	if err != nil {
		t.Fatal(err)
	}
	return append(line, '\n')
}

// hermesSteeredWith is the steered fixture's dump with rows added to its
// session and the launch req kept for a box at home.
func hermesSteeredWith(t *testing.T, home string, req sandbox.RunRequest, rows ...[]byte) []byte {
	t.Helper()
	member := bytes.Clone(hermesFixture(t, "0.23.3", "session-steered.jsonl"))
	for _, r := range rows {
		member = append(member, r...)
	}
	policy, err := json.Marshal(map[string]string{"crewlet_policy": hermesPolicy(req) + home})
	if err != nil {
		t.Fatal(err)
	}
	return append(append(member, policy...), '\n')
}

// hermesSteeredTip is the physical transcript of the steered fixture's
// session: its one session's id.
func hermesSteeredTip(t *testing.T) string {
	t.Helper()
	for line := range bytes.Lines(hermesFixture(t, "0.23.3", "session-steered.jsonl")) {
		var row hermesRow
		if json.Unmarshal(line, &row) == nil && row.T == "sessions" {
			return row.R["id"].(string)
		}
	}
	t.Fatal("the steered fixture holds no session")
	return ""
}

// hermesLive is what the carry script's live answers of dump's session at
// limit, its store restored as a carried one is, under the standard library
// alone: Hermes's own functions are not there, so it counts the store's columns.
func hermesLive(t *testing.T, dump []byte, limit int64) string {
	t.Helper()
	python := prereqtest.OnPath(t, "python3", "the case runs the run's carry script", "install python3")
	p, title := hermesTrimBox(t, dump)
	out, err := exec.Command(python, "-I", p.HermesCarry(), "live", p.HermesStateDB(), title,
		strconv.FormatInt(limit, 10)).Output()
	if err != nil {
		t.Fatalf("live failed: %v: %s", err, out)
	}
	return strings.TrimSpace(string(out))
}

// liveSaid is whether a live answer said the history is over its limit, and
// the bytes it counted, failing t on any other answer.
func liveSaid(t *testing.T, answer string) (bool, int64) {
	t.Helper()
	verdict, n, ok := strings.Cut(strings.TrimPrefix(answer, "crewlet-carry "), " ")
	counted, err := strconv.ParseInt(n, 10, 64)
	if !ok || err != nil || (verdict != "ok" && verdict != "over") {
		t.Fatalf("live answered %q, want ok or over and the bytes", answer)
	}
	return verdict == "over", counted
}

// A HERMES HISTORY IS COUNTED AS ITS RESUME SENDS IT, NEVER LOW: its live rows
// whole, at their UTF-8 bytes (the frame is JSON with non-ASCII raw), and the
// compaction-archived rows only up to the archive's 3 MiB budget, which is all
// 0.23.3's local_history sends of them however many there are.
//
// Mutation: count with non-ASCII escaped, count every archived row, or drop
// the live rows from the count, and a case goes red.
func TestAHermesHistoryIsCountedAsItsResumeSendsIt(t *testing.T) {
	t.Parallel()
	const mib = 1 << 20
	archived := func(id int) []byte {
		return hermesSteeredRow(t, id, map[string]any{"active": 0, "content": strings.Repeat("a", 2*mib)})
	}
	for name, tc := range map[string]struct {
		rows [][]byte
		over bool
	}{
		"non-ASCII live rows, at their UTF-8 bytes": {[][]byte{hermesSteeredRow(t, 100,
			map[string]any{"content": strings.Repeat("é", 3*mib)})}, false},
		"archived rows past the budget, beside small live rows": {[][]byte{archived(100), archived(101),
			archived(102), hermesSteeredRow(t, 103, map[string]any{"content": strings.Repeat("x", 2*mib)})}, false},
		"live rows past the bound": {[][]byte{hermesSteeredRow(t, 100,
			map[string]any{"content": strings.Repeat("x", hermesResumeHistoryBytes)})}, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			over, n := liveSaid(t, hermesLive(t, hermesSteeredWith(t, "", sandbox.RunRequest{}, tc.rows...),
				hermesResumeHistoryBytes))
			if over != tc.over {
				t.Errorf("counted %d bytes, over %v; want over %v at %d", n, over, tc.over, hermesResumeHistoryBytes)
			}
		})
	}
}

// WHERE HERMES'S OWN FUNCTIONS CANNOT BE HAD, A ROW IS COUNTED BY EVERY COLUMN
// IT HOLDS: each column an answer's row is built from (content, the reasoning
// sidecars, api_content, the display metadata, tool calls) counts, so a
// history the count calls under its bound is under it whichever column grew.
//
// Mutation: count the content alone, or any one column less, and its case goes
// red.
func TestAHermesHistoryCountsEveryColumnOfItsRows(t *testing.T) {
	t.Parallel()
	for _, column := range []string{"content", "reasoning", "reasoning_content", "reasoning_details", "api_content",
		"display_metadata", "codex_reasoning_items", "codex_message_items", "tool_calls"} {
		t.Run(column, func(t *testing.T) {
			t.Parallel()
			row := hermesSteeredRow(t, 100, map[string]any{column: strings.Repeat("x", hermesResumeHistoryBytes)})
			if over, n := liveSaid(t, hermesLive(t, hermesSteeredWith(t, "", sandbox.RunRequest{}, row),
				hermesResumeHistoryBytes)); !over {
				t.Errorf("a row holding %d bytes of %s counted %d, under the bound", hermesResumeHistoryBytes, column, n)
			}
		})
	}
}

// hermesRecoveryStandIn is Hermes's own reader and local_history functions as
// the carry script calls them: one live row of CREWLET_CASE_CHARS "é"s, its
// store refusing to open under CREWLET_CASE_NO_STORE, and every read refusing
// a transcript other than CREWLET_CASE_TIP.
var hermesRecoveryStandIn = map[string]string{
	"persistence_assembly.py": `import contextlib, os
class _Store:
    def ready(self):
        pass
@contextlib.contextmanager
def open_persistence_reader(path):
    if os.environ.get("CREWLET_CASE_NO_STORE"):
        raise RuntimeError("the store would not open")
    yield _Store()
`,
	"gateway/session_local_recovery.py": `import os
RESUME_HISTORY_BYTES = 3 * 1024 * 1024
def _rows(target):
    assert target == os.environ["CREWLET_CASE_TIP"], target
    return [{"role": "user", "content": "é" * int(os.environ["CREWLET_CASE_CHARS"]), "_row_id": 1}]
def _live_rows(store, target):
    return _rows(target)
def display_rows(store, target):
    return {1}, _rows(target), False
def _merge_live_in_stored_order(display, live):
    return live
`,
}

// WHERE HERMES'S OWN FUNCTIONS CAN BE HAD, THE HISTORY IS THEIRS: the rows
// local_history builds for the session's newest transcript, counted at their
// UTF-8 bytes; the store's columns only where Hermes's reader will not open.
//
// Mutation: count the store's columns whatever Hermes holds, count with
// non-ASCII escaped, read another transcript, or fail where the reader will
// not open, and a case goes red.
func TestAHermesHistoryIsCountedByHermesOwnFunctionsWhereItCanBe(t *testing.T) {
	t.Parallel()
	sh := prereqtest.OnPath(t, "sh", "the case runs the box's script", "install a POSIX shell")
	const limit = 1 << 20
	for name, tc := range map[string]struct {
		chars   int
		noStore bool
		over    bool
	}{
		"Hermes's rows, at their UTF-8 bytes":          {chars: 400_000},
		"Hermes's rows, past the limit":                {chars: 600_000, over: true},
		"a store Hermes will not open, by its columns": {chars: 600_000, noStore: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			bin := hermesLauncherStandIn(t)
			for module, src := range hermesRecoveryStandIn {
				if err := os.WriteFile(filepath.Join(bin, "py", module), []byte(src), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			p, title := hermesTrimBox(t, hermesSteeredWith(t, "", sandbox.RunRequest{}))
			cmd := exec.Command(sh, "-c", hermesCarryRun(p)+fmt.Sprintf("hcarry live %s %s %d",
				shellword.Quote(p.HermesStateDB()), shellword.Quote(title), limit))
			cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"),
				"CREWLET_CASE_TIP="+hermesSteeredTip(t), "CREWLET_CASE_CHARS="+strconv.Itoa(tc.chars))
			if tc.noStore {
				cmd.Env = append(cmd.Env, "CREWLET_CASE_NO_STORE=1")
			}
			out, err := cmd.Output()
			if err != nil {
				t.Fatalf("live failed: %v: %s", err, out)
			}
			over, n := liveSaid(t, strings.TrimSpace(string(out)))
			if over != tc.over || (!tc.noStore && n < 2*int64(tc.chars)) {
				t.Errorf("counted %d bytes, over %v; want over %v at %d, and %d bytes of UTF-8 at least", n, over,
					tc.over, limit, 2*tc.chars)
			}
		})
	}
}

// hermesRecordLine is the line of a Hermes run's script that records its
// session ([Paths.SessionRecord]), for a box at home.
func hermesRecordLine(t *testing.T, home string) string {
	t.Helper()
	session := Session{ID: hermesFixtureTitle, Continues: true, Fresh: "22222222-0000-4000-8000-000000000002"}.by(hermesFloor())
	for line := range strings.Lines(hermesScript(sandbox.RunRequest{}, session, Paths{Home: home}, hermesRunTimes())) {
		if strings.HasPrefix(line, "printf 'id %s\\ncontinued") {
			return line
		}
	}
	t.Fatal("the script records no session")
	return ""
}

// A HERMES SESSION WHOSE HISTORY ITS CLIENT CANNOT LOAD STARTS FRESH, SAYING
// SO: past the declared bound the gate starts the run's own session, says why
// and records `refused history_too_large`, the box's word for that loss; under it, or
// where the history cannot be counted at all, the session is continued (a
// resume Hermes then refuses is the backstop's, #2396).
//
// Mutation: never refuse, refuse whatever the count, refuse where the count
// failed, or record nothing, and a case goes red.
func TestAHermesSessionWhoseHistoryItsClientCannotLoadStartsFresh(t *testing.T) {
	t.Parallel()
	req := sandbox.RunRequest{Model: "stub-model"}
	failing := func(home string) string {
		return strings.Replace(hermesCarryRun(Paths{Home: home}), "hcarry() {", "hcarried() {", 1) +
			"hcarry() { if [ \"$1\" = live ]; then echo 'Traceback (most recent call last):'; return 0; fi; hcarried \"$@\"; }\n"
	}
	for name, tc := range map[string]struct {
		content int
		carry   func(home string) string
		fresh   bool
	}{
		"past the bound":  {content: hermesResumeHistoryBytes, fresh: true},
		"under the bound": {content: 6 << 20},
		"no count of it":  {content: hermesResumeHistoryBytes, carry: failing},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			home := t.TempDir()
			carry := hermesCarryRun(Paths{Home: home})
			if tc.carry != nil {
				carry = tc.carry(home)
			}
			row := hermesSteeredRow(t, 100, map[string]any{"content": strings.Repeat("x", tc.content)})
			got := hermesGateWith(t, home, hermesFloor(), hermesFixtureRoute, req,
				hermesSteeredWith(t, home, req, row), carry, hermesRecordLine(t, home))
			raw, err := os.ReadFile(Paths{Home: home}.SessionRecord())
			if err != nil {
				t.Fatal(err)
			}
			rec := parseSessionRecord(string(raw))
			bound := strconv.FormatInt(hermesResumeHistoryBytes, 10)
			switch {
			case tc.fresh && (got[1] != "no" || got[3] != string(executorkeep.LossHistoryTooLarge) ||
				rec.refused != string(executorkeep.LossHistoryTooLarge) ||
				!strings.Contains(got[2], "bytes as Hermes resumes it, past the "+bound)):
				t.Errorf("gate = %q, record refused %q; want a session of its own, saying why, history_too_large",
					got, rec.refused)
			case !tc.fresh && (got[1] != "yes" || got[2] != "" || got[3] != "" || rec.refused != ""):
				t.Errorf("gate = %q, record refused %q; want the session continued", got, rec.refused)
			}
		})
	}
}

// A RUNNER THAT DECLARES THE MOST HISTORY IT RESUMES HOLDS ITS RUNS TO IT:
// its continued run's script checks the session against that very bound,
// which the engine weighs its runs at. Grok Build resumed every size measured
// on 2.0.15, so it declares none and its script checks nothing.
//
// Mutation: hold Hermes's runs to another figure (its frame), or declare a
// bound on Grok, whose script holds none, and it goes red.
func TestARunnerDeclaringTheMostHistoryItResumesHoldsItsRunsToIt(t *testing.T) {
	t.Parallel()
	session := Session{ID: hermesFixtureTitle, Continues: true, Fresh: "22222222-0000-4000-8000-000000000002"}.by(hermesFloor())
	paths := PathsFor(sandbox.NewFakeSandbox("b"))
	for _, name := range Names() {
		h := harnessNamed(name)
		bound := New(h).ResidentPeak().ResumesUpTo
		script := h.Script(sandbox.RunRequest{Model: "m"}, session, paths, "")
		if bound > 0 && !strings.Contains(script, strconv.FormatInt(bound, 10)) {
			t.Errorf("%s declares it resumes up to %d bytes, and its script holds no run to it", name, bound)
		}
	}
	hermes := hermesScript(sandbox.RunRequest{Model: "m"}, session, paths, hermesRunTimes())
	if want := fmt.Sprintf(`hcarry live %s "$sid" %d)`, shellword.Quote(paths.HermesStateDB()),
		New(Hermes{}).ResidentPeak().ResumesUpTo); !strings.Contains(hermes, want) {
		t.Errorf("Hermes's script does not count its history against its declaration: no %q", want)
	}
	grok := New(Grok{}).ResidentPeak().ResumesUpTo
	if script := (Grok{}).Script(sandbox.RunRequest{Model: "m"}, session, paths, ""); grok != 0 ||
		strings.Contains(script, "crewlet-carry over") {
		t.Errorf("Grok Build declares it resumes up to %d bytes and checks its history: it resumed every size "+
			"measured, so it declares none and checks nothing", grok)
	}
}

// A HERMES RUN THAT STARTS FRESH READS THE BRIEF TOLD UNDER ITS OWN VERDICT:
// the fresh brief told under history_too_large where its gate refused the session
// its client cannot load, and the one told under restore_failed where the
// session's archive did not restore, each beside the other; a run handed no
// refused telling reads the fresh brief either way, and one that continues
// its session reads neither.
//
// Mutation: hand the refused brief whatever the verdict, or the fresh brief
// whatever it, and a case goes red.
func TestAFreshHermesRunReadsTheBriefToldUnderItsOwnVerdict(t *testing.T) {
	t.Parallel()
	req := sandbox.RunRequest{Model: "stub-model"}
	const fresh, refused = "TOLD UNDER restore_failed", "TOLD UNDER history_too_large"
	unrestorable := func(home string) string {
		return fmt.Sprintf("printf 'not an archive' > %s\n", shellword.Quote(Paths{Home: home}.SessionCarried())) +
			hermesCarryRun(Paths{Home: home})
	}
	for name, tc := range map[string]struct {
		content     int
		carry       func(home string) string
		withRefused bool
		reads       string
	}{
		"refused, both told":         {content: hermesResumeHistoryBytes, withRefused: true, reads: refused},
		"refused, none told refused": {content: hermesResumeHistoryBytes, reads: fresh},
		"its archive not restored":   {content: 6 << 20, carry: unrestorable, withRefused: true, reads: fresh},
		"continued":                  {content: 6 << 20, withRefused: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			home := t.TempDir()
			p := Paths{Home: home}
			if err := os.MkdirAll(p.WorkDir(), 0o700); err != nil {
				t.Fatal(err)
			}
			briefs := map[string]string{p.FreshBrief(): fresh}
			if tc.withRefused {
				briefs[p.RefusedBrief()] = refused
			}
			for at, text := range briefs {
				if err := os.WriteFile(at, []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			carry := hermesCarryRun(p)
			if tc.carry != nil {
				carry = tc.carry(home)
			}
			read := filepath.Join(home, "read-brief")
			row := hermesSteeredRow(t, 100, map[string]any{"content": strings.Repeat("x", tc.content)})
			got := hermesGateWith(t, home, hermesFloor(), hermesFixtureRoute, req,
				hermesSteeredWith(t, home, req, row), carry, "cat > "+shellword.Quote(read)+"\n")
			raw, err := os.ReadFile(read)
			if err != nil {
				t.Fatal(err)
			}
			if string(raw) != tc.reads {
				t.Errorf("the run read %q (gate %q), want %q", raw, got, tc.reads)
			}
		})
	}
}
