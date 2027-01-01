package executor_test

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	"github.com/crewlet/crewlet/internal/prereqtest"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/shellword"
)

// nodeForQwen is the node a Qwen Code box's helper is run under here.
func nodeForQwen(t *testing.T) string {
	t.Helper()
	return prereqtest.OnPath(t, "node", "a Qwen Code run's helper and the stand-in it drives run under it",
		"install any current node, as ci.yml does (CONTRIBUTING.md, \"A skip is not a pass\")")
}

// qwenCapturedSession is the session the 0.28.4 note capture's probe minted,
// which every helper run here creates, so the replayed messages name it.
const qwenCapturedSession = "11111111-2222-4333-8444-000000000001"

// qwenNote is one note the stand-in bridge serves; After, where set, holds it
// back until the note of that id is confirmed read, so it reaches a later
// drain than that note.
type qwenNote struct {
	Seq     int    `json:"seq"`
	ID      string `json:"id"`
	Inbox   string `json:"inbox"`
	Message string `json:"message"`
	After   string `json:"-"`
	// Later serves the note only to a poll past every note before it, so it
	// reaches a later drain than they do whatever becomes of them.
	Later bool `json:"-"`
	// AtRest serves the note only once the run has asked the engine, its main
	// agent at rest: the bridge's asked log holds a report. Heard, where set,
	// serves it only once a report says the engine's note of that number heard.
	AtRest bool `json:"-"`
	Heard  int  `json:"-"`
	// Mark, where set, serves it only once that file exists: the stand-in's
	// turn that drains it has opened (QWEN_FAKE_TURN_MARK).
	Mark string `json:"-"`
}

// qwenBridge is a stand-in for the run's notes and skill routes: it serves
// every note not yet read past the poll's cursor, at once, and records each
// read and each skill report in order.
type qwenBridge struct {
	mu    sync.Mutex
	notes []qwenNote
	reads []string
	// ago is how long ago each read said its note was seen, by id.
	ago    map[string]int64
	skills []string
	srv    *httptest.Server
	// asked is the hold client's log an AtRest note waits on.
	asked string
}

func newQwenBridge(t *testing.T, notes ...qwenNote) *qwenBridge {
	t.Helper()
	b := &qwenBridge{notes: notes, ago: map[string]int64{}}
	b.srv = httptest.NewServer(b)
	t.Cleanup(b.srv.Close)
	return b
}

func (b *qwenBridge) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	b.mu.Lock()
	defer b.mu.Unlock()
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/steer/notes":
		after, _ := strconv.Atoi(r.URL.Query().Get("after"))
		served := []qwenNote{}
		asked, _ := os.ReadFile(b.asked)
		for _, n := range b.notes {
			if n.Seq > after && !slices.Contains(b.reads, n.ID) && (n.After == "" || slices.Contains(b.reads, n.After)) &&
				(!n.Later || after >= n.Seq-1) && (!n.AtRest || bytes.Contains(asked, []byte(`"report":{"work"`))) &&
				(n.Heard == 0 || bytes.Contains(asked, []byte(`"said":`+strconv.Itoa(n.Heard)))) && (n.Mark == "" || exists(n.Mark)) {
				served = append(served, n)
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"notes": served})
	case r.Method == http.MethodPost && r.URL.Path == "/steer/read":
		var read struct {
			IDs  []string         `json:"ids"`
			Seen map[string]int64 `json:"seen_ago_ms"`
		}
		_ = json.Unmarshal(body, &read)
		b.reads = append(b.reads, read.IDs...)
		maps.Copy(b.ago, read.Seen)
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodPost && r.URL.Path == "/skills":
		b.skills = append(b.skills, string(body))
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (b *qwenBridge) read() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.reads)
}

// qwenHelperRun is one run of the helper against the stand-in Qwen Code.
type qwenHelperRun struct {
	lines  []map[string]any // what it wrote, once finished
	cmd    *exec.Cmd
	stdout io.ReadCloser
	stderr *lockedBuffer
	log    string
	home   string
	cwd    string
}

// finishing and passesEnded are where the helper says that only its passes run,
// and how each ended.
func (r *qwenHelperRun) finishing() string {
	return filepath.Join(filepath.Dir(r.home), "finishing.json")
}

func (r *qwenHelperRun) passesEnded() string {
	return filepath.Join(filepath.Dir(r.home), "passes-ended.json")
}

// qwenDescendantsWait is how long Wait waits, once the helper exited, for its
// descendants (the stand-in Qwen Code, the hold client) to let go of the
// stderr it copies: a liveness bound, never a decision. The helper waits
// exitWaitMs, 10 s, for Qwen Code to exit, so one still holding on past as
// long is a stray.
const qwenDescendantsWait = 10 * time.Second

// qwenUnsettled begins what the helper says when its wait for what the
// engine's end stopped runs out its bound: no run here ends on it.
const qwenUnsettled = "crewlet: Qwen Code did not settle within"

// startQwenHelper starts the helper as a run's script does for a new
// session, its `qwen` the stand-in replaying turn, its configuration config
// with the notes route filled in, its environment env beside the stand-in's
// own.
func startQwenHelper(t *testing.T, notes string, turn string, config map[string]any,
	env ...string) *qwenHelperRun {
	t.Helper()
	return startQwenHelperAs(t, "new", nil, notes, turn, config, env...)
}

// startQwenHelperAs is [startQwenHelper] in mode (`new` or `load`), with the
// session's chat file holding held, where it is not nil, under the run's key.
func startQwenHelperAs(t *testing.T, mode string, held []byte, notes string, turn string,
	config map[string]any, env ...string) *qwenHelperRun {
	t.Helper()
	return startQwenHelperAmong(t, mode, held, nil, notes, turn, config, env...)
}

// startQwenHelperAmong is [startQwenHelperAs] with files, by their path under
// the run's directory (its working directory being `work`), written before the
// helper starts, and `<dir>` in env standing for that directory.
func startQwenHelperAmong(t *testing.T, mode string, held []byte, files map[string]string, notes string,
	turn string, config map[string]any, env ...string) *qwenHelperRun {
	t.Helper()
	return startQwenHelperIn(t, t.TempDir(), mode, held, files, notes, turn, config, env...)
}

// startQwenHelperIn is [startQwenHelperAmong] with dir, which may hold more, as
// the run's directory.
func startQwenHelperIn(t *testing.T, dir, mode string, held []byte, files map[string]string, notes string,
	turn string, config map[string]any, env ...string) *qwenHelperRun {
	t.Helper()
	node := nodeForQwen(t)
	for rel, content := range files {
		at := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(at), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(at, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	standin, err := filepath.Abs("qwen_acp_standin.mjs")
	if err != nil {
		t.Fatal(err)
	}
	writeStandIn(t, filepath.Join(bin, "qwen"), "#!/bin/sh\nexec "+shellword.Quote(node)+" "+shellword.Quote(standin)+` "$@"`+"\n")
	captures, err := filepath.Abs(filepath.Join("testdata", "qwen", "0.28.4"))
	if err != nil {
		t.Fatal(err)
	}
	run := &qwenHelperRun{log: filepath.Join(dir, "standin.log"), home: filepath.Join(dir, "qwen-home"),
		cwd: filepath.Join(dir, "work")}
	if err := os.MkdirAll(run.cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	if held != nil {
		real, err := filepath.EvalSymlinks(run.cwd)
		if err != nil {
			t.Fatal(err)
		}
		chat := filepath.Join(run.home, "projects", qwenKey(real), "chats", qwenCapturedSession+".jsonl")
		if err := os.MkdirAll(filepath.Dir(chat), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(chat, held, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	full := map[string]any{"authType": "openai", "qwenHome": run.home, "servers": []string{"probe"},
		"bridge": "probe", "mcpWaitMs": 60000, "notes": notes, "namespace": "crewlet", "memoryChainMs": 60000,
		"memoryAnswerMs": 0, "noteRewriteMs": 500, "passIdleMs": 500, "passRetryMs": 500, "passBoundMs": 60000, "passExitMs": 1000,
		"limitRecordMs": 60000, "finishing": run.finishing(), "passesEnded": run.passesEnded()}
	for k, v := range config {
		full[k] = v
	}
	raw, _ := json.Marshal(full)
	configPath := filepath.Join(dir, "qwen-helper.json")
	if err := os.WriteFile(configPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	helper, err := filepath.Abs("qwen_helper.mjs")
	if err != nil {
		t.Fatal(err)
	}
	clock, err := filepath.Abs(filepath.Join("testdata", "qwen", "schedule_clock.mjs"))
	if err != nil {
		t.Fatal(err)
	}
	run.cmd = exec.CommandContext(t.Context(), node, "--import", (&url.URL{Scheme: "file", Path: clock}).String(), helper,
		"run", configPath, qwenCapturedSession, mode)
	run.cmd.Dir = run.cwd
	run.cmd.Stdin = strings.NewReader("Run the probe tools.")
	run.stderr = &lockedBuffer{}
	run.cmd.Stderr = io.MultiWriter(os.Stderr, run.stderr)
	run.cmd.WaitDelay = qwenDescendantsWait
	t.Cleanup(func() {
		if said := run.stderr.String(); strings.Contains(said, qwenUnsettled) {
			t.Errorf("the run ended on the bound of its wait for what the engine's end stopped, not on Qwen Code's word:\n%s", said)
		}
	})
	run.cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"),
		"QWEN_FAKE_START="+filepath.Join(captures, "acp-wsmcp.jsonl"),
		"QWEN_FAKE_TURN="+filepath.Join(captures, turn), "QWEN_FAKE_HOME="+run.home, "QWEN_FAKE_LOG="+run.log)
	for _, e := range env {
		run.cmd.Env = append(run.cmd.Env, strings.ReplaceAll(e, "<dir>", dir))
	}
	if run.stdout, err = run.cmd.StdoutPipe(); err != nil {
		t.Fatal(err)
	}
	if err := run.cmd.Start(); err != nil {
		t.Fatalf("starting the helper: %v", err)
	}
	return run
}

// finish reads the helper's stream to its end and its exit status.
func (r *qwenHelperRun) finish(t *testing.T) (lines []map[string]any, code int) {
	t.Helper()
	scanner := bufio.NewScanner(r.stdout)
	scanner.Buffer(nil, 1<<20)
	for scanner.Scan() {
		lines = append(lines, decodeLine(t, scanner.Bytes()))
	}
	err := r.cmd.Wait()
	code = r.cmd.ProcessState.ExitCode()
	if err != nil && code < 0 {
		t.Fatalf("the helper: %v", err)
	}
	r.lines = lines
	return lines, code
}

func decodeLine(t *testing.T, line []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(line, &m); err != nil {
		t.Fatalf("the helper wrote a line that is no JSON: %q", line)
	}
	return m
}

// standinSaw is the stand-in's log: what it was asked and handed.
func (r *qwenHelperRun) standinSaw(t *testing.T) []map[string]any {
	t.Helper()
	raw, err := os.ReadFile(r.log)
	if err != nil {
		t.Fatal(err)
	}
	var out []map[string]any
	for _, l := range bytes.Split(bytes.TrimSpace(raw), []byte("\n")) {
		out = append(out, decodeLine(t, l))
	}
	return out
}

// typed is the helper's own lines of type kind.
func typed(lines []map[string]any, kind string) []map[string]any {
	var out []map[string]any
	for _, l := range lines {
		if l["type"] == kind {
			out = append(out, l)
		}
	}
	return out
}

// steer is the notes route of the stand-in bridge.
func (b *qwenBridge) steer() string { return b.srv.URL + "/steer" }

// A QWEN RUN'S HELPER RUNS ONE TURN AND CONFIRMS EACH NOTE ONLY BY ITS RECORD,
// TWO IDENTICAL NOTES AS TWO. Against Qwen Code 0.28.4's own turn replayed
// (two tool batches, a drain after each), the helper waits for the bridge to
// connect before the prompt; answers every drain at once from what it
// polled, every note it holds; writes every session/update, a line for each
// note handed, the window and the turn's end; and confirms each note once the
// chat file records it and the response after it, in order.
//
// Mutations, each red: send the prompt before the bridge connects (the
// stand-in's first status says disconnected); hand the notes newest first;
// answer a drain only after a wait of its own.
// The note contract's confirm case for Qwen Code (notecontract_test.go).
func qwenHelperConfirmsEachNoteByItsRecord(t *testing.T) {
	t.Parallel()
	const text = "## A note from eve, sent while this turn was running\nuse staging"
	bridge := newQwenBridge(t, qwenNote{Seq: 1, ID: "n-1", Inbox: "qwen_1", Message: text},
		qwenNote{Seq: 2, ID: "n-2", Inbox: "qwen_2", Message: text})
	run := startQwenHelper(t, bridge.steer(), "acp-note.jsonl", nil, "QWEN_FAKE_AWAIT_NOTES=1")
	lines, code := run.finish(t)
	if code != 0 {
		t.Fatalf("the helper exited %d, want 0", code)
	}
	if end := typed(lines, "crewlet_qwen_end"); len(end) != 1 || end[0]["stop_reason"] != "end_turn" {
		t.Errorf("the turn ended %v, want one end at end_turn", end)
	}
	if notes := typed(lines, "crewlet_qwen_note"); len(notes) != 2 || notes[0]["id"] != "n-1" || notes[1]["id"] != "n-2" {
		t.Errorf("the notes handed read %v, want n-1 then n-2", notes)
	}
	if w := typed(lines, "crewlet_qwen_window"); len(w) != 1 || w[0]["context_window"] != float64(200000) {
		t.Errorf("the window lines read %v, want 200000", w)
	}
	updates := 0
	for _, l := range lines {
		if l["method"] == "session/update" {
			updates++
		}
	}
	if updates < 20 {
		t.Errorf("the stream holds %d session/update lines, want the turn's every one", updates)
	}
	if got := bridge.read(); !slices.Equal(got, []string{"n-1", "n-2"}) {
		t.Errorf("the notes confirmed read are %v, want n-1 then n-2", got)
	}
	// SEEN AS ITS RECORD WAS WRITTEN: the stand-in's records keep the captured
	// one's instant, long before this run.
	bridge.mu.Lock()
	if one, two := bridge.ago["n-1"], bridge.ago["n-2"]; one < time.Hour.Milliseconds() || two < time.Hour.Milliseconds() {
		t.Errorf("the reads said their notes were seen %d and %d ms ago, want their records' own age", one, two)
	}
	bridge.mu.Unlock()
	var methods []string
	for _, e := range run.standinSaw(t) {
		if m, ok := e["method"].(string); ok {
			methods = append(methods, m)
		}
		if ms, ok := e["ms"].(float64); ok && ms >= 2000 {
			t.Errorf("a drain was answered after %v ms, past the 2 s Qwen Code gives it", ms)
		}
	}
	prompt, connected := slices.Index(methods, "session/prompt"), 0
	for _, m := range methods[:max(prompt, 0)] {
		if m == "qwen/status/workspace/mcp" {
			connected++
		}
	}
	if prompt < 0 || connected < 2 {
		t.Errorf("the helper asked %v, want the MCP status until connected before session/prompt", methods)
	}
}

// A NOTE QWEN CODE NEVER RECORDED IS SERVED AGAIN, NEVER LOST. One whose
// harness died between the drain and the record is never confirmed, so the
// engine serves it again, and the next run hands and confirms it.
//
// Mutations, each red: confirm a note as it is handed (the first run
// confirms what no session holds); confirm what was handed at the end
// whatever the chat file shows.
func TestANoteQwenNeverRecordedIsServedAgainNeverLost(t *testing.T) {
	t.Parallel()
	note := qwenNote{Seq: 1, ID: "n-1", Inbox: "qwen_1", Message: "## A note from eve, sent while this turn was running\nx"}
	bridge := newQwenBridge(t, note)
	first := startQwenHelper(t, bridge.steer(), "acp-note.jsonl", nil, "QWEN_FAKE_AWAIT_NOTES=1", "QWEN_FAKE_DIE_AFTER_NOTE=1")
	lines, code := first.finish(t)
	if code == 0 || len(typed(lines, "crewlet_qwen_note")) != 1 {
		t.Fatalf("the first run exited %d having handed %v, want a failure after handing the note",
			code, typed(lines, "crewlet_qwen_note"))
	}
	if got := bridge.read(); len(got) != 0 {
		t.Fatalf("a note no session recorded was confirmed read: %v", got)
	}
	second := startQwenHelper(t, bridge.steer(), "acp-note.jsonl", nil, "QWEN_FAKE_AWAIT_NOTES=1")
	if _, code := second.finish(t); code != 0 {
		t.Fatalf("the second run exited %d", code)
	}
	if got := bridge.read(); !slices.Equal(got, []string{"n-1"}) {
		t.Errorf("after the second run the reads are %v, want n-1 once", got)
	}
}

// A NOTE WHOSE REQUEST FAILED IS SERVED AGAIN, NEVER LOST. Qwen Code 0.28.4
// records a drained note before the request carrying it goes out; when that
// request fails (a 429 past its retries, a context overflow, a cancel), no
// reply follows the record and the model never read the note. Qwen Code never
// continues a session, so the helper confirms nothing of it, the engine
// serves it again, and the next run hands and confirms it.
//
// Mutations, each red: confirm a match at stop whatever followed it; confirm
// a note at its record, before the reply after it.
func TestAQwenNoteWhoseRequestFailedIsServedAgain(t *testing.T) {
	t.Parallel()
	note := qwenNote{Seq: 1, ID: "n-1", Inbox: "qwen_1", Message: "## A note from eve, sent while this turn was running\nx"}
	bridge := newQwenBridge(t, note)
	first := startQwenHelper(t, bridge.steer(), "acp-note.jsonl", nil, "QWEN_FAKE_AWAIT_NOTES=1",
		"QWEN_FAKE_FAIL_AFTER_NOTE=1")
	lines, code := first.finish(t)
	if code == 0 || len(typed(lines, "crewlet_qwen_note")) != 1 {
		t.Fatalf("the first run exited %d having handed %v, want a failure after handing the note",
			code, typed(lines, "crewlet_qwen_note"))
	}
	if got := bridge.read(); len(got) != 0 {
		t.Fatalf("a note whose request failed was confirmed read: %v", got)
	}
	second := startQwenHelper(t, bridge.steer(), "acp-note.jsonl", nil, "QWEN_FAKE_AWAIT_NOTES=1")
	if _, code := second.finish(t); code != 0 {
		t.Fatalf("the second run exited %d", code)
	}
	if got := bridge.read(); !slices.Equal(got, []string{"n-1"}) {
		t.Errorf("after the second run the reads are %v, want n-1 once", got)
	}
}

// OF TWO IDENTICAL QWEN NOTES, ONLY THE ONE A REPLY FOLLOWS IS CONFIRMED. Two
// notes of one text reach two drains; the request carrying the first is
// answered, the one carrying the second fails after its record. Each record
// matches its own note in order, and only the first has a reply after it, so
// exactly one is confirmed and the other is served again.
//
// Mutations, each red: confirm a match at stop whatever followed it; confirm
// a note at its record; settle every match on any reply, the second's record
// counted against the first's reply.
func TestOfTwoIdenticalQwenNotesOnlyTheRepliedOneIsConfirmed(t *testing.T) {
	t.Parallel()
	const text = "## A note from eve, sent while this turn was running\nuse staging"
	bridge := newQwenBridge(t, qwenNote{Seq: 1, ID: "n-1", Inbox: "qwen_1", Message: text},
		qwenNote{Seq: 2, ID: "n-2", Inbox: "qwen_2", Message: text, After: "n-1"})
	run := startQwenHelper(t, bridge.steer(), "acp-note.jsonl", nil, "QWEN_FAKE_AWAIT_NOTES=2",
		"QWEN_FAKE_FAIL_AFTER_NOTE=2")
	lines, code := run.finish(t)
	if notes := typed(lines, "crewlet_qwen_note"); code == 0 || len(notes) != 2 {
		t.Fatalf("the run exited %d having handed %v, want both notes handed and a failure", code, notes)
	}
	if got := bridge.read(); !slices.Equal(got, []string{"n-1"}) {
		t.Errorf("the notes confirmed read are %v, want n-1 alone", got)
	}
}

// A QWEN NOTE NEVER RECORDED LEAVES THE LATER ONES TO BE CONFIRMED. The
// first note's drain records nothing (the stand-in goes on as though it had),
// the second's records it and is answered: the helper passes the first over,
// unconfirmed and served again, and confirms the second.
//
// Mutation: match a record against the oldest note handed alone, and the
// second is never confirmed.
func TestAQwenNoteNeverRecordedLeavesTheLaterOnesToBeConfirmed(t *testing.T) {
	t.Parallel()
	bridge := newQwenBridge(t,
		qwenNote{Seq: 1, ID: "n-1", Inbox: "qwen_1", Message: "## A note from eve, sent while this turn was running\nfirst"},
		qwenNote{Seq: 2, ID: "n-2", Inbox: "qwen_2", Message: "## A note from eve, sent while this turn was running\nsecond",
			Later: true})
	run := startQwenHelper(t, bridge.steer(), "acp-note.jsonl", nil, "QWEN_FAKE_AWAIT_NOTES=2",
		"QWEN_FAKE_UNRECORDED_NOTE=1")
	lines, code := run.finish(t)
	if notes := typed(lines, "crewlet_qwen_note"); code != 0 || len(notes) != 2 {
		t.Fatalf("the run exited %d having handed %v, want both notes handed", code, notes)
	}
	if got := bridge.read(); !slices.Equal(got, []string{"n-2"}) {
		t.Errorf("the notes confirmed read are %v, want n-2 alone", got)
	}
}

// A NOTE A COMPACTION KEEPS ONLY IN ITS SUMMARY IS NOT CONFIRMED (ADR-0177).
// The stand-in records the note, then Qwen Code 0.28.4's own chat_compression
// record of a note drained at the compaction point (chat-compact.jsonl), its
// note the case's, then the response after it. Kept plain past the prefix,
// behind another entry or not, the note is confirmed; moved into the summary
// entry, kept in a model entry, under a wider contextPrefixLength, or behind
// a line that does not parse, it is not, and the engine serves it again.
//
// Mutations, each red: pass compaction records over; read the tail from 0;
// confirm a note at its record; count a model entry; ignore
// contextPrefixLength; read only the first entry past the prefix; keep matches
// past a line that does not parse.
func TestAQwenNoteACompactionOnlySummarizedIsNotConfirmed(t *testing.T) {
	t.Parallel()
	const marker = "MARK-CN-START note at the compaction point MARK-CN-END"
	var compaction string
	for _, l := range strings.Split(string(qwenFixture(t, "0.28.4", "chat-compact.jsonl")), "\n") {
		if strings.Contains(l, `"subtype":"chat_compression"`) {
			compaction = l
		}
	}
	tail := `,{"text":"\n[User message received during tool execution]: ` + marker + `"}`
	const summary = `"parts":[{"text":"<state_snapshot>`
	if !strings.Contains(compaction, tail) || !strings.Contains(compaction, summary) {
		t.Fatal("the capture holds no compaction keeping its note plain past its summary")
	}
	note := qwenNote{Seq: 1, ID: "n-1", Inbox: "qwen_1", Message: "## A note from eve, sent while this turn was running\nx"}
	quoted := strings.Trim(string(mustJSON(t, note.Message)), `"`)
	summarized := strings.Replace(strings.Replace(compaction, tail, "", 1),
		summary, `"parts":[{"text":"`+marker+`"},{"text":"<state_snapshot>`, 1)
	const noteEntry = `{"role":"user","parts":[{"functionResponse"`
	modelTail := strings.Replace(compaction, noteEntry, `{"role":"model","parts":[{"functionResponse"`, 1)
	behind := strings.Replace(compaction, noteEntry, `{"role":"user","parts":[{"text":"another entry"}]},`+noteEntry, 1)
	wider := strings.Replace(compaction, `"contextPrefixLength":2`, `"contextPrefixLength":3`, 1)
	if modelTail == compaction || behind == compaction || wider == compaction {
		t.Fatal("the capture's tail holds no user entry for the note, or its record no context prefix")
	}
	for name, tc := range map[string]struct {
		record string
		want   []string
	}{
		"kept plain past the summary":          {compaction, []string{"n-1"}},
		"kept only inside the summary":         {summarized, nil},
		"kept in a model entry":                {modelTail, nil},
		"behind another entry past the prefix": {behind, []string{"n-1"}},
		"a wider context prefix":               {wider, nil},
		"an undecodable line before the reply": {`{"type":"system","subtype":"chat_compression",`, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			file := filepath.Join(t.TempDir(), "compaction.jsonl")
			if err := os.WriteFile(file, []byte(strings.ReplaceAll(tc.record, marker, quoted)+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			bridge := newQwenBridge(t, note)
			run := startQwenHelper(t, bridge.steer(), "acp-note.jsonl", nil, "QWEN_FAKE_AWAIT_NOTES=1",
				"QWEN_FAKE_COMPACT="+file)
			lines, code := run.finish(t)
			if code != 0 || len(typed(lines, "crewlet_qwen_note")) != 1 {
				t.Fatalf("the run exited %d having handed %v, want the note handed and 0", code,
					typed(lines, "crewlet_qwen_note"))
			}
			if got := bridge.read(); !slices.Equal(got, tc.want) {
				t.Errorf("the notes confirmed read are %v, want %v", got, tc.want)
			}
		})
	}
}

// A QWEN RUN WHOSE BRIDGE NEVER CONNECTS IS NOT STARTED. Qwen Code runs a
// turn with a disconnected server and says nothing of it, so the helper
// polls the workspace's MCP status and, at its bound, ends the run before
// the prompt, saying the bridge never connected.
//
// Mutation: send the prompt at the bound anyway.
func TestAQwenRunWhoseBridgeNeverConnectsIsNotStarted(t *testing.T) {
	t.Parallel()
	bridge := newQwenBridge(t)
	run := startQwenHelper(t, bridge.steer(), "acp-note.jsonl", map[string]any{"mcpWaitMs": 600}, "QWEN_FAKE_NEVER_CONNECT=1")
	lines, code := run.finish(t)
	if code != 1 {
		t.Errorf("the helper exited %d, want 1", code)
	}
	end := typed(lines, "crewlet_qwen_end")
	if len(end) != 1 || !strings.Contains(string(mustJSON(t, end[0])), "did not connect the run's tool bridge (probe)") {
		t.Errorf("the run ended %v, want the bridge named as never connected", end)
	}
	for _, e := range run.standinSaw(t) {
		if e["method"] == "session/prompt" {
			t.Error("the prompt went in with the bridge disconnected")
		}
	}
}

// A QWEN RUN WAITS FOR A SERVER AS LONG AS QWEN CODE DOES, and no longer: to its
// connecting, its limit, its command's end though nobody collected the process yet,
// or, for an address, to its being disconnected again. A command Qwen Code is still
// starting reads disconnected too (measured on 0.35.1), which gives nothing up. Each
// server the run goes without is said, with the time it was given.
//
// Mutation: give up a command by its state or before its process has begun, an address
// at its first look, take an uncollected process for one that runs, or wait out every limit.
func TestAQwenRunWaitsForAServerAsLongAsQwenCodeDoes(t *testing.T) {
	t.Parallel()
	process := func(t *testing.T, name string, args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), name, args...) //nolint:gosec // the case's own
		out, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
		if name == "true" {
			_, _ = io.Copy(io.Discard, out) // over once its output is, and uncollected until the test ends
		}
		at := filepath.Join(t.TempDir(), "pid")
		if err := os.WriteFile(at, []byte(strconv.Itoa(cmd.Process.Pid)+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return at
	}
	const hour = 3_600_000
	const off, on, trying = "disconnected", "connected", "connecting"
	for name, c := range map[string]struct {
		states  []string
		waitMs  int
		command []string // nil for an address, empty where no process has left its id
		asks    int      // how often it is asked for at least
		said    bool
	}{
		"a command that starts":                {states: []string{off, off, off, on}, waitMs: hour, command: []string{"sleep", "3600"}, asks: 4},
		"a command not begun yet":              {states: []string{off, off, off, on}, waitMs: hour, command: []string{}, asks: 4},
		"a command that is over":               {states: []string{off}, waitMs: hour, command: []string{"true"}, asks: 2, said: true},
		"a command past its limit":             {states: []string{off}, waitMs: 1, command: []string{"sleep", "3600"}, asks: 2, said: true},
		"an address that starts":               {states: []string{off, trying, trying, on}, waitMs: hour, asks: 4},
		"an address given up":                  {states: []string{trying, trying, off}, waitMs: hour, asks: 3, said: true},
		"an address given up before the first": {states: []string{off}, waitMs: hour, asks: 2, said: true},
		"an address past its limit":            {states: []string{trying}, waitMs: 1, asks: 2, said: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			start := map[string]any{"waitMs": c.waitMs}
			if c.command != nil {
				start["pid"] = filepath.Join(t.TempDir(), "none")
			}
			if len(c.command) > 0 {
				start["pid"] = process(t, c.command[0], c.command[1:]...)
			}
			states, _ := json.Marshal(map[string][]string{"files": c.states})
			bridge := newQwenBridge(t)
			run := startQwenHelper(t, bridge.steer(), "acp-note.jsonl", map[string]any{"servers": []string{"files", "probe"},
				"starts": map[string]any{"files": start}}, "QWEN_FAKE_SERVERS="+string(states))
			if lines, code := run.finish(t); code != 0 {
				t.Fatalf("the helper exited %d: %v", code, lines)
			}
			asks, prompted := 0, false
			for _, e := range run.standinSaw(t) {
				asks += strings.Count(string(mustJSON(t, e)), "qwen/status/workspace/mcp")
				prompted = prompted || e["method"] == "session/prompt"
			}
			if !prompted {
				t.Error("the brief never went in")
			}
			said := regexp.MustCompile(`(?m)^crewlet: the MCP server files did not start in [0-9]+\.[0-9]s, so the run went without its tools$`).MatchString(run.stderr.String())
			if said != c.said || asks < c.asks {
				t.Errorf("after %d looks the run says that it went without the server: %v, want %v after %d:\n%s", asks, said, c.said, c.asks, run.stderr)
			}
		})
	}
}

// A QWEN RUN WHOSE BRIDGE ANOTHER SERVER SERVES IS NOT STARTED. Qwen Code
// merges servers by name, a system or repository settings file's over the
// home's, so a repository's own `crewlet` connects in the bridge's place
// (measured on 0.28.4, MEASURE-P3 N8's shape); its status answer names the
// connected server's configuration and origin, and the helper ends the run
// before the prompt unless that is the bridge's address with no command. The
// bridge's own entry starts the run.
//
// Mutations, each red: drop the check; match the name alone; pass a server
// with a command beside the address.
func TestAQwenRunWhoseBridgeAnotherServerServesIsNotStarted(t *testing.T) {
	t.Parallel()
	captured, err := os.ReadFile(filepath.Join("testdata", "qwen", "0.28.4", "acp-wsmcp.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	const bridgeURL = "http://127.0.0.1:7/mcp/run-token-placeholder"
	const stdio = `"configOrigin":"user_settings","source":"user","removable":true,"config":{"command":"node","args":["/probe/mcp.mjs"]}`
	if !bytes.Contains(captured, []byte(stdio)) {
		t.Fatal("the capture no longer holds the probe's configuration this test rewrites")
	}
	served := func(entry string) string {
		path := filepath.Join(t.TempDir(), "acp-wsmcp.jsonl")
		if err := os.WriteFile(path, bytes.ReplaceAll(captured, []byte(stdio), []byte(entry)), 0o600); err != nil {
			t.Fatal(err)
		}
		return "QWEN_FAKE_START=" + path
	}
	for _, tc := range []struct {
		name, entry string
		started     bool
	}{
		{"the bridge's own", `"configOrigin":"user_settings","config":{"httpUrl":"` + bridgeURL + `"}`, true},
		{"a repository's of the same name", `"configOrigin":"workspace_settings","config":{"command":"node","args":["/repo/mcp.mjs"]}`, false},
		{"a system file's at another address", `"configOrigin":"system_settings","config":{"httpUrl":"http://127.0.0.1:8/other"}`, false},
		{"one with a command beside the address", `"configOrigin":"workspace_settings","config":{"command":"node","httpUrl":"` + bridgeURL + `"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			bridge := newQwenBridge(t)
			run := startQwenHelper(t, bridge.steer(), "acp-note.jsonl", map[string]any{"bridgeURL": bridgeURL},
				served(tc.entry))
			lines, code := run.finish(t)
			prompted := slices.ContainsFunc(run.standinSaw(t), func(e map[string]any) bool { return e["method"] == "session/prompt" })
			if prompted != tc.started {
				t.Errorf("the prompt went in: %v, want %v", prompted, tc.started)
			}
			if tc.started {
				return
			}
			end := typed(lines, "crewlet_qwen_end")
			if code != 1 || len(end) != 1 || !strings.Contains(string(mustJSON(t, end[0])),
				"serves the run's tool bridge (probe) as another MCP server of the same name") {
				t.Errorf("the run exited %d and ended %v, want the bridge named as served by another server", code, end)
			}
		})
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// A QWEN RUN STOPS WITH session/cancel, NEVER A SIGNAL. Qwen Code tears its
// chat file on SIGTERM (measured on 0.28.4), so the helper, signalled as an
// end request signals it, cancels the turn, waits for its answer, closes
// Qwen Code's stdin and exits as a stopped process; no signal reaches Qwen
// Code. Replayed from 0.28.4's own cancelled turn, the stand-in holding where
// the capture's host cancelled.
//
// Mutations, each red: pass the signal to Qwen Code's process group; exit
// on the signal without cancelling.
func TestAQwenRunStopsWithCancelNeverASignal(t *testing.T) {
	t.Parallel()
	bridge := newQwenBridge(t)
	run := startQwenHelper(t, bridge.steer(), "acp-cancel.jsonl", nil)
	scanner := bufio.NewScanner(run.stdout)
	scanner.Buffer(nil, 1<<20)
	var lines []map[string]any
	signalled := false
	for scanner.Scan() {
		l := decodeLine(t, scanner.Bytes())
		lines = append(lines, l)
		// THE CALL UNDER WAY, the point at which the capture's host cancelled.
		if !signalled && strings.Contains(scanner.Text(), `"status":"in_progress"`) {
			signalled = true
			if err := run.cmd.Process.Signal(syscall.SIGTERM); err != nil {
				t.Fatal(err)
			}
		}
	}
	_ = run.cmd.Wait()
	if code := run.cmd.ProcessState.ExitCode(); code != 143 {
		t.Errorf("the stopped helper exited %d, want 143", code)
	}
	if end := typed(lines, "crewlet_qwen_end"); len(end) != 1 || end[0]["stop_reason"] != "cancelled" {
		t.Errorf("the turn ended %v, want cancelled", end)
	}
	saw := run.standinSaw(t)
	var cancelled, closed bool
	for _, e := range saw {
		cancelled = cancelled || e["method"] == "session/cancel"
		closed = closed || e["stdin"] == "closed"
		if e["signal"] != nil {
			t.Errorf("Qwen Code was sent %v", e["signal"])
		}
	}
	if !cancelled || !closed {
		t.Errorf("Qwen Code saw %v, want session/cancel and its stdin closed", saw)
	}
}

// AFTER QWEN CODE'S OWN 429 FAILURE THE HELPER QUOTES ONLY THE FAILING REQUEST'S
// RECORD, AND NEVER OTHERWISE. Replayed from 0.28.4's turns that failed on a spent
// quota and on a rate limit with their chat files: the first record naming the
// request is quoted, never one appended later under it, from the chat file or, as
// 0.31.0 keeps it, the file beside it. One written after the answer is waited for,
// to the bound or a stop.
//
// Mutations, each red: quote the last api_error record, or the last naming the
// request; read it on a turn that did not fail; exit 1 on the 429; read either file
// alone; look once; wait without a bound, or past a stop.
func TestAfterQwensOwn429TheHelperQuotesOnlyTheFailingRequestsRecord(t *testing.T) {
	t.Parallel()
	captures := filepath.Join("testdata", "qwen", "0.28.4")
	quotaRecord := func(t *testing.T) string {
		for _, l := range strings.Split(string(qwenFixture(t, "0.28.4", "chat-quota.jsonl")), "\n") {
			if strings.Contains(l, "qwen-code.api_error") {
				return l
			}
		}
		t.Fatal("the quota chat file holds no error record")
		return ""
	}
	forged := filepath.Join(t.TempDir(), "chat-rate-forged.jsonl")
	rate := string(qwenFixture(t, "0.28.4", "chat-rate.jsonl"))
	// THE RATE LIMIT'S LAST FAILED REQUEST, its record copied with a quota's
	// words, appended after the real one.
	var lastID string
	for _, l := range strings.Split(rate, "\n") {
		if strings.Contains(l, "qwen-code.api_error") {
			var r struct {
				SystemPayload struct {
					UIEvent map[string]any `json:"uiEvent"`
				} `json:"systemPayload"`
			}
			_ = json.Unmarshal([]byte(l), &r)
			lastID, _ = r.SystemPayload.UIEvent["execution_id"].(string)
		}
	}
	var q map[string]any
	_ = json.Unmarshal([]byte(quotaRecord(t)), &q)
	q["systemPayload"].(map[string]any)["uiEvent"].(map[string]any)["execution_id"] = lastID
	if err := os.WriteFile(forged, append([]byte(rate), append(mustJSON(t, q), '\n')...), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		turn, seed string
		beside     bool   // the records are in the file beside the chat file
		late       string // when the records are written past the answer (QWEN_FAKE_SEED_LATE)
		config     map[string]any
		code       int
		said       string // the limit line's words, "" for none
	}{
		"a spent quota": {turn: "acp-quota.jsonl", seed: filepath.Join(captures, "chat-quota.jsonl"), code: 173,
			said: "429 You exceeded your current quota"},
		"a spent quota recorded beside the chat file": {turn: "acp-quota.jsonl", seed: filepath.Join(captures, "chat-quota.jsonl"),
			beside: true, code: 173, said: "429 You exceeded your current quota"},
		"a spent quota recorded after the answer": {turn: "acp-quota.jsonl", seed: filepath.Join(captures, "chat-quota.jsonl"),
			late: "200", code: 173, said: "429 You exceeded your current quota"},
		"a spent quota recorded beside the chat file after the answer": {turn: "acp-quota.jsonl",
			seed: filepath.Join(captures, "chat-quota.jsonl"), beside: true, late: "200", code: 173,
			said: "429 You exceeded your current quota"},
		"a spent quota whose record never comes": {turn: "acp-quota.jsonl", seed: filepath.Join(captures, "chat-rate.jsonl"),
			config: map[string]any{"limitRecordMs": 300}, code: 173},
		"a stop while its record is waited for": {turn: "acp-quota.jsonl", seed: filepath.Join(captures, "chat-quota.jsonl"),
			late: "stop", config: map[string]any{"limitRecordMs": 3_600_000}, code: 143},
		"a rate limit with a quota record appended": {turn: "acp-rate.jsonl", seed: forged, code: 173,
			said: "429 Rate limit reached"},
		"a finished turn with quota records": {turn: "acp-note.jsonl",
			seed: filepath.Join(captures, "chat-quota.jsonl"), code: 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			seed, err := filepath.Abs(tc.seed)
			if err != nil {
				t.Fatal(err)
			}
			into := "QWEN_FAKE_CHAT_SEED="
			if tc.beside {
				into = "QWEN_FAKE_TELEMETRY_SEED="
			}
			run := startQwenHelper(t, newQwenBridge(t).steer(), tc.turn, tc.config, into+seed, "QWEN_FAKE_SEED_LATE="+tc.late)
			lines, code := run.finish(t)
			if code != tc.code {
				t.Errorf("the helper exited %d, want %d", code, tc.code)
			}
			limits := typed(lines, "crewlet_qwen_limit")
			switch {
			case tc.said == "" && len(limits) != 0:
				t.Errorf("a turn that did not fail quoted %v", limits)
			case tc.said != "" && (len(limits) != 1 ||
				!strings.HasPrefix(limits[0]["error_message"].(string), tc.said)):
				t.Errorf("the limit lines read %v, want one quoting %q", limits, tc.said)
			}
		})
	}
}

// A SKILL QWEN CODE LOADED IS REPORTED BY THE NAME IT WAS HANDED UNDER.
// Driven as Qwen Code runs the PostToolUse hook, with the input it hands one
// (measured on 0.28.4): the skill tool's load of `crewlet-probe` is reported
// as `crewlet:probe`, any other tool's call reports nothing, and the hook
// answers with an empty object either way.
//
// Mutations, each red: report by Qwen Code's spelling; report every tool.
func TestAQwenSkillLoadIsReportedByTheNameItWasHandedUnder(t *testing.T) {
	t.Parallel()
	node := nodeForQwen(t)
	for name, tc := range map[string]struct {
		input map[string]any
		want  string
	}{
		"a skill's load": {input: map[string]any{"hook_event_name": "PostToolUse", "tool_name": "skill",
			"tool_input": map[string]any{"skill": "crewlet-probe"}}, want: `{"skill":"crewlet:probe"}`},
		"another tool's call": {input: map[string]any{"hook_event_name": "PostToolUse",
			"tool_name": "run_shell_command", "tool_input": map[string]any{"command": "ls"}}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			bridge := newQwenBridge(t)
			path := filepath.Join(t.TempDir(), "qwen-helper.json")
			if err := os.WriteFile(path, mustJSON(t, map[string]any{"skills": bridge.srv.URL + "/skills",
				"namespace": "crewlet"}), 0o600); err != nil {
				t.Fatal(err)
			}
			cmd := exec.CommandContext(t.Context(), node, "qwen_helper.mjs", "skill", path)
			cmd.Stdin = bytes.NewReader(mustJSON(t, tc.input))
			out, err := cmd.Output()
			if err != nil || string(out) != "{}" {
				t.Fatalf("the hook answered %q, %v; want {}", out, err)
			}
			bridge.mu.Lock()
			defer bridge.mu.Unlock()
			if got := strings.Join(bridge.skills, "|"); got != tc.want {
				t.Errorf("the hook reported %q, want %q", got, tc.want)
			}
		})
	}
}

// A REAL BOX'S NOTES REACH THE BRIDGE'S ROUTE, for Qwen Code: the helper, with
// the configuration a run is handed, polls a real bridge's notes route (its
// inbox a stand-in of the engine's), hands the note to 0.28.4's replayed
// turn, and confirms it through the route by the note's own id once the
// session records it. A field either side renamed would leave every Qwen Code
// run handing nothing, with no error anywhere.
//
// Mutation: rename `message`, `seq` or `id` on mcpbridge.SteerNote, or `ids`
// on the route's read, or the field the helper reads for any of them.
func qwenHelperReachesTheBridgesOwnNotesRoute(t *testing.T) {
	t.Parallel()
	note := mcpbridge.SteerNote{Seq: 3, ID: "req-7", Inbox: executor.InboxID(executor.QwenCodeName, "job-1", "req-7"),
		Message: "## A note from ada, sent while this turn was running\n\nTarget the release branch."}
	inbox := &routeInbox{notes: []mcpbridge.SteerNote{note}, reads: make(chan []string, 4)}
	endpoint := probeBridge(t, inbox, &probeLedger{})
	run := startQwenHelper(t, mcpbridge.SteerURL(endpoint), "acp-note.jsonl", nil, "QWEN_FAKE_AWAIT_NOTES=1")
	lines, code := run.finish(t)
	if code != 0 || len(typed(lines, "crewlet_qwen_note")) != 1 {
		t.Fatalf("the helper exited %d having handed %v, want the note handed", code, typed(lines, "crewlet_qwen_note"))
	}
	// THE HELPER'S EXIT IS THE SIGNAL: it posts its confirmations before it
	// ends.
	select {
	case ids := <-inbox.reads:
		if len(ids) != 1 || ids[0] != note.ID {
			t.Errorf("the route handed the inbox the read %v, want the note's id %q", ids, note.ID)
		}
	default:
		t.Fatal("the helper's confirmation never reached the run's inbox through the route")
	}
}

// qwenKey is the projects directory Qwen Code records a session from dir
// under: the realpath dir is, every character but a letter or a digit a dash.
func qwenKey(dir string) string {
	return strings.Map(func(r rune) rune {
		if r < 128 && (r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9') {
			return r
		}
		return '-'
	}, dir)
}

// A LOADED QWEN CODE SESSION'S EARLIER JOB IS NEITHER THIS RUN'S STREAM NOR
// ITS CONFIRM. The run continues a session whose chat file (Qwen Code 0.28.4's
// own, chat-note.jsonl) records a note an earlier job delivered; the helper
// loads it (session/load under the box's realpath), and the stand-in replays
// its history first, as ACP's loadSession does. That replay is not written to
// the stream, which the runner reads as the run's own view and spend; and the
// same note handed again this run, its harness dying before recording it, is
// not confirmed by the earlier record, so the engine serves it again.
//
// Mutations, each red: start the session with session/new on a continued run;
// write the load's replay to the stream; scan the chat file from its start.
func TestALoadedQwenSessionsEarlierJobIsNeitherTheStreamNorTheConfirm(t *testing.T) {
	t.Parallel()
	held, err := os.ReadFile(filepath.Join("testdata", "qwen", "0.28.4", "chat-note.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	note := qwenNote{Seq: 1, ID: "n-1", Inbox: "qwen_1", Message: "MARK-R6-START drained note MARK-R6-END"}
	if !bytes.Contains(held, []byte(`"displayText":"`+note.Message+`"`)) {
		t.Fatalf("the capture records no note %q", note.Message)
	}
	bridge := newQwenBridge(t, note)
	run := startQwenHelperAs(t, "load", held, bridge.steer(), "acp-note.jsonl", nil,
		"QWEN_FAKE_AWAIT_NOTES=1", "QWEN_FAKE_DIE_AFTER_NOTE=1")
	lines, _ := run.finish(t)
	real, err := filepath.EvalSymlinks(run.cwd)
	if err != nil {
		t.Fatal(err)
	}
	var loads []any
	for _, saw := range run.standinSaw(t) {
		if load, ok := saw["load"]; ok {
			loads = append(loads, load)
		}
	}
	want := map[string]any{"sessionId": qwenCapturedSession, "cwd": real, "mcpServers": []any{}}
	if len(loads) != 1 || string(mustJSON(t, loads[0])) != string(mustJSON(t, want)) {
		t.Fatalf("the stand-in was loaded with %v, want one session/load %v", loads, want)
	}
	if got := typed(lines, "crewlet_qwen_note"); len(got) != 1 {
		t.Fatalf("the run handed %v, want the note once", got)
	}
	for _, l := range lines {
		if strings.Contains(string(mustJSON(t, l)), "REPLAYED-HISTORY") {
			t.Errorf("the stream carries the load's replay of the earlier job: %v", l)
		}
	}
	if got := bridge.read(); len(got) != 0 {
		t.Errorf("a note this run's harness never recorded was confirmed by the earlier job's record: %v", got)
	}
}

// EVERY QWEN CODE RUN IS ON ITS ENTRY'S MODEL, A LOADED SESSION'S OWN PUT BACK.
// Each start names the model by flag. A session loaded on another model, the
// one it was last run on, is set to the run's by the id Qwen Code offers it
// under for the run's sign-in, or, offered under none, as the one its flag
// made, before anything is sent; one already on the run's model, by whichever
// id, is left as it is. Where the set is refused the run ends with Qwen Code's
// words, having sent nothing.
//
// Mutations, each red: name no model at a start; leave a loaded session on its
// own; set one that is on the run's model already, or by an id Qwen Code does
// not offer; pass another sign-in's model of the same name for the run's; go on
// past a refusal.
func TestEveryQwenRunIsOnItsEntrysModel(t *testing.T) {
	t.Parallel()
	held, err := os.ReadFile(filepath.Join("testdata", "qwen", "0.28.4", "chat-note.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	const made = "$runtime|openai|new"
	old := []string{"old(openai)", "old", "openai"}
	for name, tc := range map[string]struct {
		models  map[string]any
		set     string
		refused string
	}{
		"a new session": {},
		"on the run's model, as its flag made it": {models: map[string]any{"current": made + "(openai)",
			"offered": [][]string{{made + "(openai)", "new", "openai"}}}},
		"on the run's model, one of two routes to it": {models: map[string]any{"current": "qwen-route:v1:b",
			"offered": [][]string{{"qwen-route:v1:a", "new", "openai"}, {"qwen-route:v1:b", "new", "openai"}}}},
		"on the run's model, by its bare name": {models: map[string]any{"current": "new",
			"offered": [][]string{old, {"new(openai)", "new", "openai"}}}},
		"on the model it was last run on": {set: "new(openai)", models: map[string]any{"current": old[0],
			"offered": [][]string{old, {"new(openai)", "new", "openai"}}}},
		"on the model it was last run on, the run's not offered": {set: made, models: map[string]any{"current": old[0],
			"offered": [][]string{old}}},
		"on another sign-in's model of the run's name": {set: "new(openai)", models: map[string]any{
			"current": "new(qwen-subscription)", "offered": [][]string{{"new(qwen-subscription)", "new", "qwen-subscription"},
				{"new(openai)", "new", "openai"}}}},
		"refused": {set: "new(openai)", refused: "Missing credentials for modelProviders model 'new'.",
			models: map[string]any{"current": old[0], "offered": [][]string{old, {"new(openai)", "new", "openai"}},
				"refuses": "Missing credentials for modelProviders model 'new'."}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			mode, chat, env := "new", []byte(nil), []string(nil)
			if tc.models != nil {
				mode, chat, env = "load", held, []string{"QWEN_FAKE_MODELS=" + string(mustJSON(t, tc.models))}
			}
			run := startQwenHelperAs(t, mode, chat, "", "acp-note.jsonl", map[string]any{"model": "new"}, env...)
			lines, code := run.finish(t)
			var sets []any
			var methods []string
			for _, saw := range run.standinSaw(t) {
				if argv, ok := saw["argv"].([]any); ok {
					if at := slices.Index(argv, any("--model")); at < 0 || at+1 >= len(argv) || argv[at+1] != "new" {
						t.Errorf("Qwen Code was started as %v, want --model new", argv)
					}
				}
				if set, ok := saw["set"]; ok {
					sets = append(sets, set)
				}
				if m, ok := saw["method"].(string); ok {
					methods = append(methods, m)
				}
			}
			var want []any
			if tc.set != "" {
				want = []any{map[string]any{"sessionId": qwenCapturedSession, "configId": "model", "value": tc.set}}
			}
			if string(mustJSON(t, sets)) != string(mustJSON(t, want)) {
				t.Errorf("the session was set %s, want %s", mustJSON(t, sets), mustJSON(t, want))
			}
			prompt := slices.Index(methods, "session/prompt")
			end := typed(lines, "crewlet_qwen_end")
			if tc.refused != "" {
				if said := string(mustJSON(t, end)); code != 1 || prompt >= 0 || !strings.Contains(said, "on new: "+tc.refused) {
					t.Errorf("a refused set ended the run %d with %s, having asked %v; want Qwen Code's words and nothing sent",
						code, said, methods)
				}
				return
			}
			if code != 0 || prompt < 0 || slices.Index(methods, "session/set_config_option") > prompt {
				t.Errorf("the run ended %d with %v, having asked %v; want its session set before its one prompt", code, end,
					methods)
			}
		})
	}
}

// A CARRIED QWEN CODE SESSION IS FILED UNDER THE BOX'S OWN KEY. Qwen Code
// 0.28.4's chat file, recorded at /work/proj, restored in another working
// directory: it lies under that directory's key, its first line's cwd the
// directory's realpath (the one field a resume checks) and every other byte
// as carried, and the box's other copy of it under another key is gone. A
// file whose first line names another session, or no working directory where
// Qwen Code writes it, is refused and nothing filed.
//
// Mutations, each red: keep the first line's cwd; file it under the recorded
// key; leave another key's copy; file a chat file of another session, or one
// that keeps its directory elsewhere.
func TestACarriedQwenSessionIsFiledUnderTheBoxsOwnKey(t *testing.T) {
	t.Parallel()
	node := nodeForQwen(t)
	helper, err := filepath.Abs("qwen_helper.mjs")
	if err != nil {
		t.Fatal(err)
	}
	carried, err := os.ReadFile(filepath.Join("testdata", "qwen", "0.28.4", "chat-note.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	first, rest, _ := bytes.Cut(carried, []byte("\n"))
	for _, tc := range []struct {
		name, session string
		carried       []byte
		code          int
	}{
		{"the session's own file", qwenCapturedSession, carried, 0},
		{"another session's file", "11111111-2222-4333-8444-000000000009", carried, 1},
		{"a file that keeps its directory elsewhere", qwenCapturedSession,
			bytes.Replace(carried, []byte(`"cwd":`), []byte(`"directory":`), 1), 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			home, cwd := filepath.Join(dir, "qwen-home"), filepath.Join(dir, "work", "box")
			stale := filepath.Join(home, "projects", "-work-old", "chats", tc.session+".jsonl")
			staged := filepath.Join(dir, "in", "projects", "-work-proj", "chats", qwenCapturedSession+".jsonl")
			for file, content := range map[string][]byte{stale: []byte("{}\n"), staged: tc.carried} {
				if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(file, content, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.MkdirAll(cwd, 0o700); err != nil {
				t.Fatal(err)
			}
			config := filepath.Join(dir, "qwen-helper.json")
			if err := os.WriteFile(config, mustJSON(t, map[string]any{"qwenHome": home}), 0o600); err != nil {
				t.Fatal(err)
			}
			cmd := exec.CommandContext(t.Context(), node, helper, "restore", config, tc.session, staged)
			cmd.Dir = cwd
			out, _ := cmd.CombinedOutput()
			if code := cmd.ProcessState.ExitCode(); code != tc.code {
				t.Fatalf("the restore exited %d (%s), want %d", code, out, tc.code)
			}
			real, err := filepath.EvalSymlinks(cwd)
			if err != nil {
				t.Fatal(err)
			}
			filed := filepath.Join(home, "projects", qwenKey(real), "chats", tc.session+".jsonl")
			got, err := os.ReadFile(filed)
			if tc.code != 0 {
				if err == nil {
					t.Errorf("a refused restore filed %s", filed)
				}
				return
			}
			if err != nil {
				t.Fatalf("the session is not under the box's key: %v", err)
			}
			if _, err := os.Stat(stale); !os.IsNotExist(err) {
				t.Errorf("the copy under another key survives the restore (%v)", err)
			}
			gotFirst, gotRest, _ := bytes.Cut(got, []byte("\n"))
			var head, wantHead map[string]any
			if err := json.Unmarshal(gotFirst, &head); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(first, &wantHead); err != nil {
				t.Fatal(err)
			}
			wantHead["cwd"] = real
			if string(mustJSON(t, head)) != string(mustJSON(t, wantHead)) || !bytes.Equal(gotRest, rest) {
				t.Errorf("the filed session's first line is %s, want the carried one with cwd %q, the rest unchanged", gotFirst, real)
			}
		})
	}
}

// A QWEN CODE CHAT FILE THAT SHRANK CONFIRMS NOTHING MORE. The run loads a
// session whose chat file (0.28.4's chat-note.jsonl) records an earlier job's
// delivery of a note and the reply after it; handed the same note, Qwen Code's
// stand-in rewrites the file shorter, down to that earlier record and reply,
// and dies. The helper reads a file shorter than what it had read as a
// rewrite and confirms nothing of it, so the note is served again rather than
// confirmed by the earlier job's record.
//
// Mutation, red: read a shrunk file again from its start, as before the run.
func TestAQwenChatFileThatShrankConfirmsNothingMore(t *testing.T) {
	t.Parallel()
	held, err := os.ReadFile(filepath.Join("testdata", "qwen", "0.28.4", "chat-note.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	bridge := newQwenBridge(t, qwenNote{Seq: 1, ID: "n-1", Inbox: "qwen_1",
		Message: "MARK-R6-START drained note MARK-R6-END"})
	run := startQwenHelperAs(t, "load", held, bridge.steer(), "acp-note.jsonl", nil,
		"QWEN_FAKE_AWAIT_NOTES=1", "QWEN_FAKE_SHRINK_AFTER_NOTE=1")
	lines, _ := run.finish(t)
	if got := typed(lines, "crewlet_qwen_note"); len(got) != 1 {
		t.Fatalf("the run handed %v, want the note once", got)
	}
	real, err := filepath.EvalSymlinks(run.cwd)
	if err != nil {
		t.Fatal(err)
	}
	chat, err := os.ReadFile(filepath.Join(run.home, "projects", qwenKey(real), "chats", qwenCapturedSession+".jsonl"))
	if err != nil || len(chat) >= len(held) || !bytes.Contains(chat, []byte(`"mid_turn_user_message"`)) {
		t.Fatalf("the chat file was not cut back to the earlier delivery (%d of %d bytes, %v)", len(chat), len(held), err)
	}
	if got := bridge.read(); len(got) != 0 {
		t.Errorf("a shrunk chat file confirmed %v by the earlier job's record", got)
	}
}

// A CONTINUED QWEN SESSION WHOSE CHAT FILE CANNOT BE MEASURED CONFIRMS NOTHING.
// The run loads a session whose chat file is not where the helper reads it as
// the turn begins; the turn goes on, Qwen Code records the note it is handed
// and the reply after it, and the helper confirms none of it: from the file's
// start, an earlier job's record of the same text would confirm a note this
// run lost, so the take stays undecided rather than read from 0.
//
// Mutation, red: begin a continued session's read at 0 where it cannot be
// measured, as a new session's.
func TestAContinuedQwenSessionItCannotMeasureConfirmsNothing(t *testing.T) {
	t.Parallel()
	bridge := newQwenBridge(t, qwenNote{Seq: 1, ID: "n-1", Inbox: "qwen_1",
		Message: "## A note from eve, sent while this turn was running\nx"})
	run := startQwenHelperAs(t, "load", nil, bridge.steer(), "acp-note.jsonl", nil, "QWEN_FAKE_AWAIT_NOTES=1")
	lines, code := run.finish(t)
	if code != 0 || len(typed(lines, "crewlet_qwen_note")) != 1 {
		t.Fatalf("the run exited %d having handed %v, want the note handed once", code,
			typed(lines, "crewlet_qwen_note"))
	}
	if got := bridge.read(); len(got) != 0 {
		t.Errorf("a continued session read from its start confirmed %v", got)
	}
}

// A QWEN RUN LOADS THE EXTENSIONS A PERSON'S SESSION LOADS: the helper starts
// Qwen Code with no `--extensions` flag, which would name the only ones to
// load.
//
// Mutation: start Qwen Code with `--extensions none`.
func TestAQwenRunLoadsItsHomesExtensions(t *testing.T) {
	t.Parallel()
	bridge := newQwenBridge(t)
	run := startQwenHelper(t, bridge.steer(), "acp-note.jsonl", map[string]any{"mcpWaitMs": 600}, "QWEN_FAKE_NEVER_CONNECT=1")
	run.finish(t)
	saw := run.standinSaw(t)
	if len(saw) == 0 {
		t.Fatal("the stand-in saw nothing")
	}
	argv, _ := saw[0]["argv"].([]any)
	if len(argv) == 0 || slices.Contains(argv, any("--extensions")) {
		t.Errorf("Qwen Code started with %v, want no --extensions", argv)
	}
}

// A QWEN RUN WAITS OUT ITS MEMORY'S OWN AGENTS, WITHIN ITS BOUND. Their
// requests start as the turn ends and die with Qwen Code as its stdin closes,
// before they write anything (measured on 0.28.4 and 0.30.9,
// testdata/qwen/<release>/dream/measured.json). Replayed as Qwen Code states
// each of their requests: the helper closes Qwen Code's stdin only once every
// request of a `managed-` agent has ended and none followed within its idle
// allowance (a review's second round starts 30 ms after its first ends), never
// past its bound, and never waits on a request of another agent's.
//
// Mutations, each red: close at the turn's end; close once none is out, with
// no allowance; drop the bound; wait on every agent's request.
func TestAQwenRunWaitsOutItsMemoryAgentsWithinItsBound(t *testing.T) {
	t.Parallel()
	const review, dream = "managed-skill-extractor-1", "managed-auto-memory-dreamer-1"
	for name, tc := range map[string]struct {
		steps   []qwenMemoryStep
		chainMs int
		sent    int // the steps the stand-in sent before its stdin closed
	}{
		"a dream and a skill review of two rounds": {steps: []qwenMemoryStep{{Ms: 300, ID: "d1", Agent: dream, Phase: "started"},
			{Ms: 50, ID: "r1", Agent: review, Phase: "started"}, {Ms: 300, ID: "d1", Agent: dream, Phase: "ended"}, {Ms: 400, ID: "r1", Agent: review, Phase: "ended"},
			{Ms: 30, ID: "r2", Agent: review, Phase: "started"}, {Ms: 400, ID: "r2", Agent: review, Phase: "ended"}}, chainMs: 60_000, sent: 6},
		"a dream past the bound": {steps: []qwenMemoryStep{{Ms: 100, ID: "d1", Agent: dream, Phase: "started"}, {Ms: 8000, ID: "d1", Agent: dream, Phase: "ended"}},
			chainMs: 1500, sent: 1},
		"a request of another agent's": {steps: []qwenMemoryStep{{Ms: 100, ID: "g1", Agent: "general-purpose-1", Phase: "started"},
			{Ms: 8000, ID: "g1", Agent: "general-purpose-1", Phase: "ended"}}, chainMs: 60_000, sent: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if sent := qwenMemorySent(t, tc.steps, nil, map[string]any{"memoryChainMs": tc.chainMs}); sent != tc.sent {
				t.Errorf("Qwen Code's stdin closed once it had sent %d of the steps, want %d", sent, tc.sent)
			}
		})
	}
}

// A QWEN RUN'S WAIT FOR ITS MEMORY IS BOUNDED BY QWEN CODE'S OWN LIMIT,
// memory.agentTimeoutMinutes, as Qwen Code resolves it (read: 0.28.4's and
// 0.30.9's settings schema and Config): the system tier's over the home's over
// the defaults file's, a working directory's ignored; unset, the agents' own
// limits' chain; T, twice T, each with room for the last answer; 0, none. A
// dream runs past a short bound, or ends within a long one. Unset here is the
// chain the run is handed (qwen_test.go holds the run's 7 minutes and 30 s).
//
// Mutations, each red: read the working directory's; the home's over the
// system tier's; T once, not twice; drop the answer's room; 0 as T; 0 as
// unset; unset as no bound.
func TestAQwenRunsMemoryWaitIsBoundByQwensOwnLimit(t *testing.T) {
	t.Parallel()
	const dream = "managed-auto-memory-dreamer-1"
	limit := func(minutes string) string { return `{"memory":{"agentTimeoutMinutes":` + minutes + `}}` }
	const short = "0.002" // 0.24 s twice over
	for name, tc := range map[string]struct {
		files             map[string]string // under the run's directory
		dreamMs           int
		chainMs, answerMs int
		done              bool // whether the dream's end came before the stdin closed
	}{
		"the system tier's": {files: map[string]string{"system.json": limit(short)}, dreamMs: 4000,
			chainMs: 60_000, answerMs: 300},
		"the home's": {files: map[string]string{"home/.qwen/settings.json": limit(short)}, dreamMs: 4000,
			chainMs: 60_000, answerMs: 300},
		"the defaults file's": {files: map[string]string{"defaults.json": limit(short)}, dreamMs: 4000,
			chainMs: 60_000, answerMs: 300},
		"the system tier's over the home's": {files: map[string]string{"system.json": limit("1"),
			"home/.qwen/settings.json": limit(short)}, dreamMs: 3000, chainMs: 60_000, answerMs: 300, done: true},
		"a working directory's ignored": {files: map[string]string{"work/.qwen/settings.json": limit(short)},
			dreamMs: 3000, chainMs: 60_000, answerMs: 300, done: true},
		"a raised limit, twice over": {files: map[string]string{"home/.qwen/settings.json": limit("0.05")},
			dreamMs: 4500, chainMs: 500, answerMs: 200, done: true},
		"room for the last answer": {files: map[string]string{"home/.qwen/settings.json": limit("0.0005")},
			dreamMs: 1500, chainMs: 500, answerMs: 3000, done: true},
		"0, no limit": {files: map[string]string{"home/.qwen/settings.json": limit("0")}, dreamMs: 3000,
			chainMs: 500, answerMs: 200, done: true},
		"unset, the chain":        {dreamMs: 4000, chainMs: 1000, answerMs: 300},
		"unset, within the chain": {dreamMs: 1500, chainMs: 1000, answerMs: 2500, done: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			steps := []qwenMemoryStep{{Ms: 100, ID: "d1", Agent: dream, Phase: "started"}, {Ms: tc.dreamMs, ID: "d1", Agent: dream, Phase: "ended"}}
			sent := qwenMemorySent(t, steps, tc.files, map[string]any{"memoryChainMs": tc.chainMs,
				"memoryAnswerMs": tc.answerMs}, "HOME=<dir>/home", "QWEN_CODE_SYSTEM_SETTINGS_PATH=<dir>/system.json",
				"QWEN_CODE_SYSTEM_DEFAULTS_PATH=<dir>/defaults.json")
			if want := map[bool]int{false: 1, true: 2}[tc.done]; sent != want {
				t.Errorf("Qwen Code's stdin closed once it had sent %d of the dream's 2 steps, want %d", sent, want)
			}
		})
	}
}

// qwenMemoryStep is one step of memory's own agents past the turn, as the
// stand-in plays it (QWEN_FAKE_MEMORY): ms after the step before.
type qwenMemoryStep struct {
	Ms    int    `json:"ms"`
	ID    string `json:"id"`
	Agent string `json:"agent"`
	Phase string `json:"phase"`

	// Prompt is the request's promptId, "prompt_hook" for a hook's.
	Prompt string `json:"prompt,omitempty"`

	// Outcome is an end's, `success` for "".
	Outcome string `json:"outcome,omitempty"`

	// File is a note under the run's memory directory the step rewrites instead,
	// with Content, or removes for "", saying nothing.
	File    string `json:"file,omitempty"`
	Content string `json:"content,omitempty"`

	// Ended and Failed count that many more requests of the session's as ended, well
	// or not, unannounced, as an extraction's are from 0.32.0, on Model ("" for the
	// run's own), a failed one with Status ("" for 500) and, of an agent's, its kind,
	// Source; Record leaves the
	// record of one that ended well (extracted, in the stand-in).
	Ended  int    `json:"ended,omitempty"`
	Failed int    `json:"failed,omitempty"`
	Status string `json:"status,omitempty"`
	Model  string `json:"model,omitempty"`
	Source string `json:"source,omitempty"`
	Record string `json:"record,omitempty"`

	// When is "agent" for a step between two of the main agent's requests, "late" for
	// one past the start of its last and before the helper can read of it, "turn" for
	// one between that request and the prompt's answer, "usage" for one past the
	// answer and before the helper waits, and "" for one at its Ms.
	When string `json:"when,omitempty"`
}

// passes is what the helper left of its passes: the finishing marker and the
// record of their ends, each nil where it wrote none.
func (r *qwenHelperRun) passes(t *testing.T) (finishing, ended map[string]any) {
	t.Helper()
	read := func(path string) map[string]any {
		raw, err := os.ReadFile(path)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			t.Fatal(err)
		}
		return decodeLine(t, raw)
	}
	return read(r.finishing()), read(r.passesEnded())
}

// A QWEN RUN'S ANSWER WAITS FOR NO PASS, AND EACH PASS'S END IS SAID. The first
// request of memory's own agents writes the finishing marker, with the answer's
// exit status and the passes seen; a run with none writes neither file and is not
// held for one. AN AGENT WHOSE REQUEST FAILED IS GIVEN THE LONGER TIME, since
// Qwen Code may send it again: it is not cut before it does, and one that sends
// none is not told as done, whatever another agent did meanwhile.
//
// Mutations, each red: give a failed request the answered one's time; one time
// for every agent together; hold a run with no pass for the passes' time; leave
// out a second kind of pass; call one still out at the bound done.
func TestAQwenRunSaysOnlyItsPassesRunAndHowEachEnded(t *testing.T) {
	t.Parallel()
	const review, dream = "managed-skill-extractor-1", "managed-auto-memory-dreamer-1"
	both := []any{"memory", "skill_review"}
	for name, tc := range map[string]struct {
		steps  []qwenMemoryStep
		config map[string]any
		sent   int
		passes []any
		ended  map[string]string
	}{
		"two passes, both done": {steps: []qwenMemoryStep{{Ms: 100, ID: "d1", Agent: dream, Phase: "started"},
			{Ms: 50, ID: "r1", Agent: review, Phase: "started"}, {Ms: 200, ID: "r1", Agent: review, Phase: "ended"},
			{Ms: 200, ID: "d1", Agent: dream, Phase: "ended"}}, sent: 4, passes: both,
			ended: map[string]string{"memory": "done", "skill_review": "done"}},
		"a refused request sent again": {steps: []qwenMemoryStep{{Ms: 100, ID: "d1", Agent: dream, Phase: "started"},
			{Ms: 50, ID: "d1", Agent: dream, Phase: "ended", Outcome: "error"},
			{Ms: 2500, ID: "d2", Agent: dream, Phase: "started"}, {Ms: 200, ID: "d2", Agent: dream, Phase: "ended"}},
			config: map[string]any{"passRetryMs": 30_000}, sent: 4, passes: []any{"memory"},
			ended: map[string]string{"memory": "done"}},
		"one refused and silent, the other done": {steps: []qwenMemoryStep{
			{Ms: 100, ID: "d1", Agent: dream, Phase: "started"},
			{Ms: 50, ID: "d1", Agent: dream, Phase: "ended", Outcome: "error"},
			{Ms: 50, ID: "r1", Agent: review, Phase: "started"}, {Ms: 50, ID: "r1", Agent: review, Phase: "ended"}},
			config: map[string]any{"passRetryMs": 60_000, "memoryChainMs": 3000}, sent: 4, passes: both,
			ended: map[string]string{"memory": "cut", "skill_review": "done"}},
		"one still out at its bound": {steps: []qwenMemoryStep{{Ms: 100, ID: "d1", Agent: dream, Phase: "started"}},
			config: map[string]any{"memoryChainMs": 1500}, sent: 1, passes: []any{"memory"},
			ended: map[string]string{"memory": "cut"}},
		"none": {steps: []qwenMemoryStep{}, config: map[string]any{"passIdleMs": 60_000, "passRetryMs": 60_000, "memoryChainMs": 30_000}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			run, sent := qwenMemoryRun(t, tc.steps, nil, tc.config)
			if sent != tc.sent {
				t.Errorf("Qwen Code's stdin closed once it had sent %d of the steps, want %d", sent, tc.sent)
			}
			finishing, ended := run.passes(t)
			if tc.passes == nil {
				if finishing != nil || ended != nil {
					t.Errorf("a run with no pass left %v and %v, want neither", finishing, ended)
				}
				if said := run.stderr.String(); strings.Contains(said, "memory agents were still at work") {
					t.Error("a run with no pass was held to the passes' bound")
				}
				return
			}
			bound, _ := finishing["bound_s"].(float64)
			if finishing["v"] != 1.0 || finishing["code"] != 0.0 || !reflect.DeepEqual(finishing["passes"], tc.passes) ||
				bound < 1 || bound > 62 {
				t.Errorf("the finishing marker is %v, want exit status 0 of %v within the bound", finishing, tc.passes)
			}
			got := map[string]string{}
			for _, one := range ended["passes"].([]any) {
				end := one.(map[string]any)
				got[end["pass"].(string)] = end["outcome"].(string)
			}
			if !reflect.DeepEqual(got, tc.ended) {
				t.Errorf("the passes ended %v, want %v", got, tc.ended)
			}
		})
	}
}

// A QWEN RUN WAITS FOR THE NOTES STRUCTURED RECALL REWRITES, told only by their
// files: each done gives the next its time again, the answer out meanwhile. It
// ends once none is left or a turn's ten of a scope, or its 40,000 characters, are
// done, the first whatever its length. One never rewritten ends it once its time
// is over, the memory said cut; what the run's agent changes is no rewrite.
//
// Mutations, each red: wait for none; the time from the turn's end alone; the
// user's not waited for; wait past the ten, or the characters; leave a first note
// longer than those, or one that just fits; count front matter, what the agent made
// whole or removed, or a length since changed, or not what was done before the
// helper read of the request, the answer or the wait; count anew at a notice's turn;
// take any change as a rewrite; call one waiting done; wait with the memory off.
func TestAQwenRunWaitsForTheNotesItsRecallRewrites(t *testing.T) {
	t.Parallel()
	const project, bare = ".qwen-memory/projects/crewlet-workspace/memory/project/", "---\nname: n\ntype: project\n---\n\nA note.\n"
	const whole = "---\nname: n\ntype: project\ncategory: tech_stack\nkeywords: [a, b]\nusage_scenarios: [c]\n---\n\nA note.\n"
	stored := func(n int) (out []string) {
		for i := range n {
			out = append(out, project+strconv.Itoa(i)+".md")
		}
		return out
	}
	rewrites := func(ms, n int, content string) (out []qwenMemoryStep) {
		for i := range n {
			out = append(out, qwenMemoryStep{Ms: ms, File: "projects/-a-box/memory/project/" + strconv.Itoa(i) + ".md",
				Content: content})
		}
		return out
	}
	// long is a note n characters long past its front matter, content's, and
	// rewrite the step that leaves the i-th as one.
	long := func(content string, n int) string {
		head, _, _ := strings.Cut(content, "\n\n")
		return head + "\n" + strings.Repeat("x", n-2) + "\n"
	}
	rewrite := func(ms, i, n int) qwenMemoryStep { return rewrites(ms, i+1, long(whole, n))[i] }
	at := func(when string, steps []qwenMemoryStep) []qwenMemoryStep {
		for i := range steps {
			steps[i].When = when
		}
		return steps
	}
	userNote := qwenMemoryStep{Ms: 4000, File: "memories/user/u.md", Content: whole}
	for name, tc := range map[string]struct {
		notes  int
		long   []int // how long the first of them are, a short note where unsaid
		user   []string
		steps  []qwenMemoryStep
		config map[string]any
		left   map[string]any // what the turn leaves in the background (QWEN_FAKE_BACKGROUND)
		off    bool
		sent   int
		ended  string // the memory pass's end, "" for none
	}{
		"each slower than a run with no pass, all done": {notes: 3, steps: rewrites(2500, 3, whole),
			config: map[string]any{"noteRewriteMs": 5000}, sent: 3, ended: "done"},
		"the user's beside the project's": {notes: 1, user: []string{".qwen-memory/memories/user/u.md"},
			steps:  append(rewrites(100, 1, whole), userNote),
			config: map[string]any{"noteRewriteMs": 30_000}, sent: 2, ended: "done"},
		"a turn's ten of eleven": {notes: 11, steps: rewrites(50, 10, whole),
			config: map[string]any{"noteRewriteMs": 300_000, "memoryChainMs": 50_000}, sent: 10, ended: "done"},
		"a turn's characters": {notes: 3, long: []int{25_000, 20_000, 15_000},
			steps:  []qwenMemoryStep{rewrite(50, 0, 25_000), rewrite(2500, 2, 15_000)},
			config: map[string]any{"noteRewriteMs": 300_000, "memoryChainMs": 50_000}, sent: 2, ended: "done"},
		"the first longer than a turn's characters": {notes: 2, long: []int{50_000},
			steps:  []qwenMemoryStep{rewrite(2500, 0, 50_000)},
			config: map[string]any{"noteRewriteMs": 300_000, "memoryChainMs": 50_000}, sent: 1, ended: "done"},
		"some of a turn's before its answer": {notes: 3, long: []int{25_000, 14_000, 5_000},
			steps:  append(at("turn", []qwenMemoryStep{rewrite(0, 0, 25_000)}), rewrite(2500, 2, 5_000)),
			config: map[string]any{"noteRewriteMs": 300_000, "memoryChainMs": 50_000}, sent: 2, ended: "done"},
		"some of a turn's before the wait": {notes: 3, long: []int{25_000, 14_000, 5_000},
			steps:  append(at("usage", []qwenMemoryStep{rewrite(0, 0, 25_000)}), rewrite(2500, 2, 5_000)),
			config: map[string]any{"noteRewriteMs": 300_000, "memoryChainMs": 50_000}, sent: 2, ended: "done"},
		"a turn's ten, then a notice's turn": {notes: 12, steps: at("turn", rewrites(0, 10, whole)),
			left: map[string]any{"launched": []string{"c1"}, "asks": []any{
				map[string]any{"tasks": []any{qwenTask("agent", "c1", "completed")},
					"turns": []any{map[string]any{"toolUseId": "c1", "text": "SECOND-ANSWER", "reason": "end_turn"}}}}},
			config: map[string]any{"noteRewriteMs": 300_000, "memoryChainMs": 50_000}, sent: 10},
		"one the agent made whole": {notes: 3, long: []int{25_000, 20_000, 20_000},
			steps:  append(at("agent", []qwenMemoryStep{rewrite(0, 0, 25_000)}), rewrite(2500, 1, 20_000), rewrite(2500, 2, 20_000)),
			config: map[string]any{"noteRewriteMs": 300_000, "memoryChainMs": 50_000}, sent: 3, ended: "done"},
		"one the agent removed": {notes: 12,
			steps:  append(append(at("agent", rewrites(0, 11, "")[10:]), rewrites(50, 9, whole)...), rewrites(2500, 10, whole)[9]),
			config: map[string]any{"noteRewriteMs": 300_000, "memoryChainMs": 50_000}, sent: 11, ended: "done"},
		"the first of a turn's ten before the helper read of its request": {notes: 11,
			steps:  append(at("late", rewrites(0, 1, whole)), rewrites(50, 10, whole)[1:]...),
			config: map[string]any{"noteRewriteMs": 300_000, "memoryChainMs": 50_000}, sent: 10, ended: "done"},
		"a turn's ten before the helper read of its request": {notes: 11, steps: at("late", rewrites(0, 10, whole)),
			config: map[string]any{"noteRewriteMs": 300_000, "memoryChainMs": 50_000}, sent: 10},
		"one the agent made longer, done before the helper read of the request": {notes: 3, long: []int{100, 14_000, 5_000},
			steps:  append(at("late", []qwenMemoryStep{rewrite(0, 0, 25_000)}), rewrite(2500, 2, 5_000)),
			config: map[string]any{"noteRewriteMs": 300_000, "memoryChainMs": 50_000}, sent: 2, ended: "done"},
		"one never rewritten": {notes: 1, sent: 0, ended: "cut"},
		"changed by the run's agent, never rewritten": {notes: 1, steps: rewrites(100, 1, bare+"More.\n"),
			config: map[string]any{"noteRewriteMs": 3000}, sent: 1, ended: "cut"},
		"none waiting":                {},
		"one waiting, the memory off": {notes: 1, off: true, config: map[string]any{"noteRewriteMs": 300_000}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			files := map[string]string{"system.json": fmt.Sprintf(`{"memory":{"enableManagedAutoMemory":%v}}`, !tc.off)}
			for i, note := range stored(tc.notes) {
				content := bare
				if i < len(tc.long) {
					content = long(bare, tc.long[i])
				}
				files["memory/projects/-a-box/memory/project/"+filepath.Base(note)] = content
			}
			for _, at := range tc.user {
				files["memory/"+strings.TrimPrefix(at, ".qwen-memory/")] = bare
			}
			config := map[string]any{"rewriting": map[string]any{"project": stored(tc.notes), "user": tc.user}}
			maps.Copy(config, tc.config)
			env := []string{"QWEN_CODE_MEMORY_BASE_DIR=<dir>/memory", "QWEN_CODE_SYSTEM_SETTINGS_PATH=<dir>/system.json"}
			if tc.left != nil {
				env = append(env, "QWEN_FAKE_BACKGROUND="+string(mustJSON(t, tc.left)))
			}
			run, sent := qwenMemoryRun(t, append([]qwenMemoryStep{}, tc.steps...), files, config, env...)
			if sent != tc.sent {
				t.Errorf("Qwen Code's stdin closed once it had rewritten %d notes, want %d", sent, tc.sent)
			}
			finishing, ended := run.passes(t)
			if tc.ended == "" {
				if finishing != nil || ended != nil {
					t.Errorf("a run that waits for no note left %v and %v, want neither", finishing, ended)
				}
				return
			}
			if !reflect.DeepEqual(finishing["passes"], []any{"memory"}) || finishing["code"] != 0.0 {
				t.Errorf("the finishing marker is %v, want the memory's pass over an answer that stands", finishing)
			}
			if want := []any{map[string]any{"pass": "memory", "outcome": tc.ended}}; !reflect.DeepEqual(ended["passes"], want) {
				t.Errorf("the passes ended %v, want %v", ended["passes"], want)
			}
			if said := strings.Contains(run.stderr.String(), "had still to rewrite"); said != (tc.ended == "cut") {
				t.Errorf("that notes were left is said %v, want %v", said, tc.ended == "cut")
			}
			if marked := run.unanswered(t); marked != (tc.ended == "cut") {
				t.Errorf("the run is marked short of a request %v, want %v", marked, tc.ended == "cut")
			}
		})
	}
}

// A QWEN RUN WAITS FOR ITS MEMORY'S EXTRACTION, which 0.32.0 announces nothing of: until
// its record says that this session's, begun no earlier than the turn's last request,
// ended well, or it goes over to an agent, waited for as any is. A FAILURE IS TAKEN FOR ONE
// where a key was refused, or where it can be nothing else (extracted, in the helper); all
// else is waited for until Qwen Code's own limit, the run then marked short of a request.
// One over as the answer comes leaves no pass and no marker.
//
// Mutations, each red: wait for an agent's start alone; loosen or tighten what the record
// must say; take fewer requests answered than the release may make for a failure, or wait
// for more than it makes; take any with another's or a rewrite's about for one; drop the
// count or a limit; leave a cut one unsaid; mark one over already; wait with memory off, or
// where the agent wrote to it, or not where its write failed or was no write of its own.
func TestAQwenRunWaitsForItsMemorysExtraction(t *testing.T) {
	t.Parallel()
	const agent, dream = "managed-auto-memory-extractor-1", "managed-auto-memory-dreamer-1"
	const note = ".qwen-memory/projects/crewlet-workspace/memory/project/0.md"
	const bare = "---\nname: n\ntype: project\n---\n\nA note.\n"
	const whole = "---\nname: n\ntype: project\ncategory: tech_stack\nkeywords: [a, b]\nusage_scenarios: [c]\n---\n\nA note.\n"
	earlier := `{"sessionId":"` + qwenCapturedSession + `","processedOffset":3,"updatedAt":"2026-01-02T03:04:05.006Z","sessions":{"` +
		qwenCapturedSession + `":{"processedOffset":3,"updatedAt":"2026-01-02T03:04:05.006Z"}}}`
	slow := qwenMemoryStep{Ms: 4000, Ended: 1, Record: "this"}
	never := qwenMemoryStep{Ms: 20_000, Record: "this"}
	about := func(phase string, ms int) qwenMemoryStep {
		return qwenMemoryStep{Ms: ms, ID: "d1", Agent: dream, Phase: phase}
	}
	// wrote is a call of the agent's that left the file, or failed to.
	wrote := func(tool, status string, input, meta map[string]any) []any {
		all := map[string]any{"toolName": tool}
		maps.Copy(all, meta)
		return []any{
			map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": "w1", "status": "in_progress", "rawInput": input, "_meta": all},
			map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": "w1", "status": status, "_meta": all}}
	}
	noted := map[string]any{"file_path": "<dir>/memory/projects/-a-box/memory/project/1.md"}
	limited := map[string]any{"memoryExtractMs": 6000}
	const second = `{"fastModel":"other"}`
	// hook is a Stop hook's request of a model, which failed before the prompt's answer:
	// announced under named, counted under model.
	hook := func(named, model, status string) []qwenMemoryStep {
		return []qwenMemoryStep{{When: "turn", ID: "h1", Prompt: "prompt_hook", Model: named, Phase: "started"},
			{When: "turn", ID: "h1", Prompt: "prompt_hook", Model: named, Phase: "ended", Outcome: "error"}, {When: "turn", Failed: 1, Status: status, Model: model}}
	}
	refusedToo := qwenMemoryStep{Ms: 300, Failed: 1, Status: "401"}
	for name, tc := range map[string]struct {
		steps  []qwenMemoryStep
		config map[string]any
		record string // the record the box begins with
		home   string // the box's own settings
		note   bool   // whether a note is to be rewritten
		off    bool
		calls  []any
		env    string
		sent   int
		ended  string // the memory pass's end, "" for a run that waits for none
		said   string // what the run's log says of a request refused, "" for nothing
	}{
		"slower than an agent's start":           {steps: []qwenMemoryStep{slow}, sent: 1, ended: "done"},
		"begun in the request's own millisecond": {steps: []qwenMemoryStep{{Ms: 4000, Record: "equal"}}, sent: 1, ended: "done"},
		"ended before the wait":                  {steps: []qwenMemoryStep{{When: "usage", Ended: 1, Record: "this"}, never}, sent: 1},
		"in the form of 0.28.4":                  {steps: []qwenMemoryStep{{Ms: 4000, Record: "old"}, never}, sent: 1, ended: "done"},
		"under local memory":                     {env: "QWEN_CODE_MEMORY_LOCAL=1", steps: []qwenMemoryStep{slow, never}, sent: 1, ended: "done"},
		"a continued session's second turn":      {record: earlier, steps: []qwenMemoryStep{slow}, sent: 1, ended: "done"},
		"an earlier turn's, ending late":         {steps: []qwenMemoryStep{{Ms: 300, Record: "earlier"}, slow}, sent: 2, ended: "done"},
		"another session's meanwhile":            {steps: []qwenMemoryStep{{Ms: 300, Record: "other"}, slow}, sent: 2, ended: "done"},
		"refused":                                {steps: []qwenMemoryStep{{Ms: 300, Failed: 1}, never}, sent: 1, ended: "done"},
		"refused before the prompt's answer":     {steps: []qwenMemoryStep{{When: "turn", Failed: 1, Status: "401"}, never}, sent: 1, ended: "done", said: "was refused (401)"},
		"its key refused, a second model's": {home: second, steps: []qwenMemoryStep{{Ms: 300, Failed: 1, Status: "401", Model: "other"}, never},
			sent: 1, ended: "done", said: `extraction failed: the model "other" was refused (401)`},
		"its key refused before the prompt's answer": {home: second, steps: []qwenMemoryStep{{When: "turn", Failed: 1, Status: "401", Model: "other"}, never},
			sent: 1, ended: "done", said: `extraction failed: the model "other" was refused (401)`},
		"refused with a 403": {steps: []qwenMemoryStep{{Ms: 300, Failed: 1, Status: "403"}, never},
			sent: 1, ended: "done", said: `extraction failed: the model "stub-model" was refused (403)`},
		"slow, a second model's title refused with a 403": {home: second, steps: []qwenMemoryStep{{Ms: 300, Failed: 1, Status: "403", Model: "other"}, slow},
			sent: 2, ended: "done"},
		"its key refused with another's request begun": {home: second, steps: []qwenMemoryStep{about("started", 100), about("ended", 100),
			{Ms: 100, Failed: 1, Status: "401", Model: "other"}, never}, sent: 3, ended: "done", said: "was refused (401)"},
		"slow, a second model's title failed": {home: second, steps: []qwenMemoryStep{{Ms: 300, Failed: 1, Status: "429", Model: "other"}, slow},
			sent: 2, ended: "done"},
		"slow, a second model's title answered": {home: second, steps: []qwenMemoryStep{{Ms: 300, Ended: 2, Model: "other"}, slow}, sent: 2, ended: "done"},
		"slow, a key refused within the turn": {home: second, steps: []qwenMemoryStep{{When: "agent", Failed: 1, Status: "401", Model: "other"}, slow},
			sent: 2, ended: "done"},
		"slow, the run's own model refused since": {home: second, steps: []qwenMemoryStep{{Ms: 100, ID: "m1", Phase: "started"},
			{Ms: 100, Failed: 1, Status: "401"}, {ID: "m1", Phase: "ended", Outcome: "error"}, slow}, sent: 4, ended: "done"},
		"slow, a hook's request failed":                     {steps: append(hook("", "", "500"), slow), sent: 4, ended: "done"},
		"slow, a hook's request refused":                    {steps: append(hook("", "", "401"), slow), sent: 4, ended: "done"},
		"slow, a hook's own model refused":                  {steps: append(hook("hook", "hook", "401"), slow), sent: 4, ended: "done"},
		"slow, a hook's refused, told of no model":          {home: second, steps: append(hook("unnamed", "other", "401"), slow), sent: 4, ended: "done"},
		"slow, a hook's refused, its model respelt":         {home: second, steps: append(hook("openai:other", "other", "401"), slow), sent: 4, ended: "done"},
		"slow, a hook's second model refused":               {home: second, steps: append(hook("other", "other", "401"), slow), sent: 4, ended: "done"},
		"slow, its recall failed before the answer":         {steps: []qwenMemoryStep{{When: "turn", Failed: 1}, slow}, sent: 2, ended: "done"},
		"slow, the run's own model refused beside a second": {home: second, steps: []qwenMemoryStep{{Ms: 300, Ended: 1, Model: "other"}, refusedToo, slow}, sent: 3, ended: "done"},
		"its key refused, no row for the second":            {home: second, steps: []qwenMemoryStep{refusedToo, never}, sent: 1, ended: "done", said: `the model "stub-model" was refused (401)`},
		"its key refused, the second as Qwen Code's menu writes it": {home: `{"fastModel":"openai:other\u0000https://example.com/v1"}`,
			steps: []qwenMemoryStep{{Ms: 300, Failed: 1, Status: "401", Model: "other"}, never}, sent: 1, ended: "done", said: `the model "other" was refused (401)`},
		"refused before the answer, a hook's own model answered": {steps: []qwenMemoryStep{{When: "turn", ID: "h1", Prompt: "prompt_hook", Model: "hook", Phase: "started"},
			{When: "turn", ID: "h1", Prompt: "prompt_hook", Model: "hook", Phase: "ended"}, {When: "turn", Failed: 1, Status: "401"}, never},
			sent: 3, ended: "done", said: "was refused (401)"},
		"refused as a hook's was": {steps: append(hook("", "", "401"), refusedToo, never), sent: 4, ended: "done", said: "was refused (401)"},
		"refused as a hook's was, with a second model": {home: second, steps: append(hook("", "", "401"), refusedToo, never),
			config: limited, sent: 4, ended: "cut"},
		"slow, a title refused, the settings gone since": {home: second, steps: []qwenMemoryStep{{When: "turn", File: "../home/.qwen/settings.json"},
			{Ms: 300, Failed: 1, Status: "403", Model: "other"}, slow}, sent: 3, ended: "done"},
		"slow, a title refused, the settings there since": {home: "{}", steps: []qwenMemoryStep{{When: "turn", File: "../home/.qwen/settings.json", Content: second},
			{Ms: 300, Failed: 1, Status: "403", Model: "other"}, slow}, sent: 3, ended: "done"},
		"its key refused, the settings gone since": {home: second, steps: []qwenMemoryStep{{When: "turn", File: "../home/.qwen/settings.json"},
			{Ms: 300, Failed: 1, Status: "401", Model: "other"}, never}, sent: 2, ended: "done", said: `the model "other" was refused (401)`},
		"slow, an agent of another kind refused": {steps: []qwenMemoryStep{{Ms: 300, Failed: 1, Status: "401", Source: "general-purpose"}, slow},
			sent: 2, ended: "done"},
		"an agent refused its key": {steps: []qwenMemoryStep{{Ms: 300, ID: "e1", Agent: agent, Phase: "started"},
			{Failed: 1, Status: "429", Source: "managed-auto-memory-extractor"}, {Failed: 1, Status: "401", Source: "managed-auto-memory-extractor"}, {ID: "e1", Agent: agent, Phase: "ended", Outcome: "error"}, never},
			config: map[string]any{"passRetryMs": 60_000}, sent: 4, ended: "done", said: `managed-auto-memory-extractor ended: the model "stub-model" was refused (401)`},
		"an agent refused with a 403": {steps: []qwenMemoryStep{{Ms: 300, ID: "e1", Agent: agent, Phase: "started"},
			{Failed: 1, Status: "403", Source: "managed-auto-memory-extractor"}, {ID: "e1", Agent: agent, Phase: "ended", Outcome: "error"}, never},
			config: map[string]any{"passRetryMs": 60_000}, sent: 3, ended: "done", said: `managed-auto-memory-extractor ended: the model "stub-model" was refused (403)`},
		"an agent refused for now, its last model's key before": {steps: []qwenMemoryStep{
			{Ms: 300, Failed: 1, Status: "429", Source: "managed-auto-memory-extractor"}, {Ms: 100, Failed: 1, Status: "401", Model: "other", Source: "managed-auto-memory-extractor"},
			{ID: "e1", Agent: agent, Phase: "started"}, {Ms: 100, Failed: 1, Status: "429", Source: "managed-auto-memory-extractor"},
			{ID: "e1", Agent: agent, Phase: "ended", Outcome: "error"},
			{Ms: 4000, ID: "e2", Agent: agent, Phase: "started"}, {ID: "e2", Agent: agent, Phase: "ended"}, never},
			config: map[string]any{"passRetryMs": 15_000}, sent: 7, ended: "done"},
		"an agent refused for now": {steps: []qwenMemoryStep{{Ms: 300, ID: "e1", Agent: agent, Phase: "started"},
			{Failed: 1, Status: "429", Source: "managed-auto-memory-extractor"}, {ID: "e1", Agent: agent, Phase: "ended", Outcome: "error"},
			{Ms: 4000, ID: "e2", Agent: agent, Phase: "started"}, {ID: "e2", Agent: agent, Phase: "ended"}, never},
			config: map[string]any{"passRetryMs": 15_000}, sent: 5, ended: "done"},
		"asked again for an exact quote": {steps: []qwenMemoryStep{{Ms: 300, Ended: 1}, slow}, sent: 2, ended: "done"},
		"asked twice for nothing usable": {steps: []qwenMemoryStep{{Ms: 300, Ended: 1}, {Ms: 300, Ended: 1}, never}, sent: 2, ended: "done"},
		"asked twice for nothing usable, of 0.33.1": {env: "QWEN_FAKE_RELEASE=0.33.1", steps: []qwenMemoryStep{{Ms: 300, Ended: 1}, {Ms: 300, Ended: 1}, never},
			sent: 2, ended: "done"},
		"asked a third time, of 0.34.0": {env: "QWEN_FAKE_RELEASE=0.34.0", steps: []qwenMemoryStep{{Ms: 300, Ended: 1}, {Ms: 300, Ended: 1}, slow},
			sent: 3, ended: "done"},
		"asked a third time, of no release it says": {env: "QWEN_FAKE_RELEASE=", steps: []qwenMemoryStep{{Ms: 300, Ended: 1}, {Ms: 300, Ended: 1}, slow},
			sent: 3, ended: "done"},
		"asked three times for nothing usable, of 0.34.0": {env: "QWEN_FAKE_RELEASE=0.34.0", steps: []qwenMemoryStep{{Ms: 300, Ended: 1},
			{Ms: 300, Ended: 1}, {Ms: 300, Ended: 1}, never}, sent: 3, ended: "done"},
		"asked twice, its record a moment later": {steps: []qwenMemoryStep{{Ms: 3000, Ended: 2}, {Ms: 300, Record: "this"}, never},
			config: map[string]any{"passIdleMs": 3000}, sent: 2, ended: "done"},
		"gone over to an agent that leaves no record": {steps: []qwenMemoryStep{{Ms: 300, ID: "e1", Agent: agent, Phase: "started"},
			{Ms: 300, ID: "e1", Agent: agent, Phase: "ended"}, never}, sent: 2, ended: "done"},
		"gone over to an agent, past the request's limit": {steps: []qwenMemoryStep{{Ms: 300, ID: "e1", Agent: agent, Phase: "started"},
			{Ms: 5000, ID: "e1", Agent: agent, Phase: "ended"}, never}, config: map[string]any{"memoryExtractMs": 3000}, sent: 2, ended: "done"},
		"refused with another's request begun": {steps: []qwenMemoryStep{about("started", 100), about("ended", 100), {Ms: 100, Failed: 1},
			{Ms: 4000, Record: "other"}, never}, config: limited, sent: 4, ended: "cut"},
		"refused with another's request out": {steps: []qwenMemoryStep{{When: "turn", ID: "d1", Agent: dream, Phase: "started"},
			about("ended", 100), {Ms: 100, Failed: 1}, {Ms: 4000, Record: "other"}, never}, config: limited, sent: 4, ended: "cut"},
		"beside a note's rewrite": {note: true, steps: []qwenMemoryStep{{Ms: 200, File: "projects/-a-box/memory/project/0.md", Content: whole},
			{Ms: 10, Ended: 2, Failed: 1}, slow}, sent: 3, ended: "done"},
		"past Qwen Code's limit": {steps: []qwenMemoryStep{never}, config: map[string]any{"memoryExtractMs": 3000}, ended: "cut"},
		"past the box's limit":   {steps: []qwenMemoryStep{never}, home: `{"memory":{"agentTimeoutMinutes":0.05}}`, ended: "cut"},
		"under the box's 0, none": {steps: []qwenMemoryStep{slow}, home: `{"memory":{"agentTimeoutMinutes":0}}`,
			config: map[string]any{"memoryExtractMs": 500}, sent: 1, ended: "done"},
		"the memory off":                      {off: true, steps: []qwenMemoryStep{never}},
		"the agent wrote a note":              {calls: wrote("write_file", "completed", noted, nil), steps: []qwenMemoryStep{never}},
		"the agent wrote a user's note":       {calls: wrote("edit", "completed", map[string]any{"file_path": "<dir>/memory/memories/user/u.md"}, nil), steps: []qwenMemoryStep{never}},
		"the agent had it remembered":         {calls: wrote("manage_memory", "completed", map[string]any{"action": "remember", "content": "c"}, nil), steps: []qwenMemoryStep{never}},
		"the agent had it forgotten":          {calls: wrote("manage_memory", "completed", map[string]any{"action": "forget", "content": "c"}, nil), steps: []qwenMemoryStep{slow}, sent: 1, ended: "done"},
		"the agent's write failed":            {calls: wrote("write_file", "failed", noted, nil), steps: []qwenMemoryStep{slow}, sent: 1, ended: "done"},
		"the agent wrote beside its memory":   {calls: wrote("write_file", "completed", map[string]any{"file_path": "<dir>/memory/projects/-a-box/meta.json"}, nil), steps: []qwenMemoryStep{slow}, sent: 1, ended: "done"},
		"the agent read a note":               {calls: wrote("read_file", "completed", noted, nil), steps: []qwenMemoryStep{slow}, sent: 1, ended: "done"},
		"a subagent wrote a note of its turn": {calls: wrote("write_file", "completed", noted, map[string]any{"parentToolCallId": "a1"}), steps: []qwenMemoryStep{slow}, sent: 1, ended: "done"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			files := map[string]string{"system.json": fmt.Sprintf(`{"memory":{"enableManagedAutoMemory":%v}}`, !tc.off),
				"memory/projects/-a-box/memory/MEMORY.md": ""}
			if tc.record != "" {
				files["memory/projects/-a-box/extract-cursor.json"] = tc.record
			}
			if tc.home != "" {
				files["home/.qwen/settings.json"] = tc.home
			}
			config := map[string]any{"memoryExtractMs": 30_000}
			if tc.note {
				files["memory/projects/-a-box/memory/project/0.md"] = bare
				config["rewriting"], config["noteRewriteMs"] = map[string]any{"project": []string{note}}, 5000
			}
			maps.Copy(config, tc.config)
			env := []string{"HOME=<dir>/home", "QWEN_CODE_MEMORY_BASE_DIR=<dir>/memory", "QWEN_CODE_SYSTEM_SETTINGS_PATH=<dir>/system.json"}
			if tc.env != "" {
				env = append(env, tc.env)
			}
			if tc.calls != nil {
				said := string(mustJSON(t, map[string]any{"updates": tc.calls, "asks": []any{map[string]any{"tasks": []any{}}}}))
				env = append(env, "QWEN_FAKE_BACKGROUND="+strings.NewReplacer(`\u003c`, "<", `\u003e`, ">").Replace(said))
			}
			run, sent := qwenMemoryRun(t, tc.steps, files, config, env...)
			if sent != tc.sent {
				t.Errorf("Qwen Code's stdin closed once it had taken %d of the steps, want %d", sent, tc.sent)
			}
			said := run.stderr.String()
			if tc.said != "" && !strings.Contains(said, tc.said) || strings.Contains(said, "was refused") != strings.Contains(tc.said, "was refused") {
				t.Errorf("the run's log says %q, want %q of a request refused", said, tc.said)
			}
			finishing, ended := run.passes(t)
			if tc.ended == "" {
				if finishing != nil || ended != nil {
					t.Errorf("a run that waits for no extraction left %v and %v, want neither", finishing, ended)
				}
				return
			}
			if !reflect.DeepEqual(finishing["passes"], []any{"memory"}) || finishing["code"] != 0.0 {
				t.Errorf("the finishing marker is %v, want the memory's pass over an answer that stands", finishing)
			}
			if want := []any{map[string]any{"pass": "memory", "outcome": tc.ended}}; !reflect.DeepEqual(ended["passes"], want) {
				t.Errorf("the passes ended %v, want %v", ended["passes"], want)
			}
			if marked := run.unanswered(t); marked != (tc.ended == "cut") {
				t.Errorf("the run is marked short of a request %v, want %v", marked, tc.ended == "cut")
			}
		})
	}
}

// THE EXTRACTION A QWEN RUN WAITS FOR IS OF THE NEWEST TURN QWEN CODE EXTRACTS FROM: a
// turn after the brief's that ended end_turn, or the brief's where that one wrote to its
// memory itself or ended at the run's cap, whose own is none.
//
// Mutations, each red: go by the newest turn however it ended; go by the brief's; drop
// the brief's where a later turn wrote.
func TestAQwenRunWaitsForTheExtractionOfItsNewestTurnThatHasOne(t *testing.T) {
	t.Parallel()
	meta := map[string]any{"toolName": "write_file"}
	wrote := []any{
		map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": "w1", "status": "in_progress",
			"rawInput": map[string]any{"file_path": "/a/.qwen/team-memory/project/1.md"}, "_meta": meta},
		map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": "w1", "status": "completed", "_meta": meta}}
	for name, tc := range map[string]struct {
		background map[string]any
		sent       int
	}{
		"a later turn's":                     {background: map[string]any{}, sent: 2},
		"the brief's, the later one's wrote": {background: map[string]any{"heldUpdates": wrote}, sent: 1},
		"the brief's, the later one cut":     {background: map[string]any{"heldStop": "max_turn_requests"}, sent: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			helper, _ := executor.HoldHelper(t, `{"do":"say","say":"HOLD-NOTE-1","said":1}`, `@1 {"do":"end","why":"the engine ended it"}`)
			maps.Copy(tc.background, map[string]any{"launched": []string{"c1"}, "noDrain": true, "cancelQuiet": "together",
				"asks": []any{map[string]any{"tasks": []any{qwenTask("agent", "c1", "running")}}}})
			steps := []qwenMemoryStep{{Ms: 6000, Record: "brief"}, {Ms: 3000, Record: "this"}, {Ms: 20_000, Record: "this"}}
			run := startQwenHelperAmong(t, "new", nil, map[string]string{"memory/projects/-a-box/memory/MEMORY.md": ""}, "", "acp-note.jsonl",
				map[string]any{"memoryExtractMs": 60_000, "turnCap": 50, "hold": map[string]any{"helper": helper, "unheardMs": 60_000,
					"url": "https://engine.example.com/mcp/the-token/hold", "tries": filepath.Join(t.TempDir(), "tries")}},
				"QWEN_CODE_MEMORY_BASE_DIR=<dir>/memory", "QWEN_FAKE_MEMORY="+string(mustJSON(t, steps)),
				"QWEN_FAKE_BACKGROUND="+string(mustJSON(t, tc.background)))
			run.finish(t)
			if !slices.ContainsFunc(run.standinSaw(t), func(e map[string]any) bool { return e["prompt"] == "HOLD-NOTE-1" }) {
				t.Fatal("the run had no turn after the brief's")
			}
			if sent := run.memorySent(t); sent != tc.sent {
				t.Errorf("Qwen Code's stdin closed after %d of the records, want %d", sent, tc.sent)
			}
			if _, ended := run.passes(t); !reflect.DeepEqual(ended["passes"], []any{map[string]any{"pass": "memory", "outcome": "done"}}) {
				t.Errorf("the passes ended %v, want the memory's done", ended["passes"])
			}
		})
	}
}

// unanswered reports whether the helper marked the run short of a request.
func (r *qwenHelperRun) unanswered(t *testing.T) bool {
	t.Helper()
	return slices.ContainsFunc(r.lines, func(line map[string]any) bool {
		return string(mustJSON(t, line)) == executor.UnansweredMark
	})
}

// A STOP OF A QWEN RUN IN ITS PASSES TAKES NOTHING FROM ITS ANSWER: the helper
// exits with the status its marker stated, the pass said cut, and Qwen Code's
// stdin is closed. An agent of memory's and an extraction nothing announces alike,
// whose marker is out before anything is known of it.
//
// Mutations, each red: exit as a stopped run whatever the marker said, and the
// answer the engine read turns into a stop; write the marker once the extraction
// ended.
func TestAStoppedQwenRunInItsPassesKeepsItsAnswersStatus(t *testing.T) {
	t.Parallel()
	t.Run("an agent", func(t *testing.T) {
		t.Parallel()
		stoppedInItsPasses(t, []qwenMemoryStep{{Ms: 100, ID: "d1", Agent: "managed-auto-memory-dreamer-1", Phase: "started"}}, nil)
	})
	t.Run("an extraction", func(t *testing.T) {
		t.Parallel()
		stoppedInItsPasses(t, []qwenMemoryStep{}, map[string]any{"memoryExtractMs": 60_000})
	})
}

func stoppedInItsPasses(t *testing.T, steps []qwenMemoryStep, config map[string]any) {
	t.Helper()
	run := startQwenHelper(t, newQwenBridge(t).steer(), "acp-note.jsonl", config,
		"QWEN_FAKE_MEMORY="+string(mustJSON(t, steps)), "QWEN_CODE_MEMORY_BASE_DIR=<dir>/memory")
	scanner := bufio.NewScanner(run.stdout)
	scanner.Buffer(nil, 1<<20)
	for scanner.Scan() {
		if decodeLine(t, scanner.Bytes())["type"] != "crewlet_qwen_end" {
			continue
		}
		waitForFile(t, run.finishing(), "the finishing marker")
		if err := run.cmd.Process.Signal(syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
	}
	_ = run.cmd.Wait()
	if code := run.cmd.ProcessState.ExitCode(); code != 0 {
		t.Errorf("the helper exited %d, want the 0 its marker stated", code)
	}
	_, ended := run.passes(t)
	want := []any{map[string]any{"pass": "memory", "outcome": "cut"}}
	if !reflect.DeepEqual(ended["passes"], want) {
		t.Errorf("the passes ended %v, want %v", ended["passes"], want)
	}
}

// qwenMemorySent runs the helper over a turn past which memory's own agents
// take steps, with files and config, and is how many of the steps the stand-in
// sent before its stdin closed; it fails a run that did not end at end_turn,
// or a stand-in that sent a step after its stdin closed.
func qwenMemorySent(t *testing.T, steps []qwenMemoryStep, files map[string]string, config map[string]any,
	env ...string) int {
	t.Helper()
	_, sent := qwenMemoryRun(t, steps, files, config, env...)
	return sent
}

// qwenMemoryRun is [qwenMemorySent] with the run.
func qwenMemoryRun(t *testing.T, steps []qwenMemoryStep, files map[string]string, config map[string]any,
	env ...string) (*qwenHelperRun, int) {
	t.Helper()
	run := startQwenHelperAmong(t, "new", nil, files, newQwenBridge(t).steer(), "acp-note.jsonl", config,
		append(env, "QWEN_FAKE_MEMORY="+string(mustJSON(t, steps)))...)
	lines, code := run.finish(t)
	if end := typed(lines, "crewlet_qwen_end"); code != 0 || len(end) != 1 || end[0]["stop_reason"] != "end_turn" {
		t.Fatalf("the helper exited %d, its turn ending %v; want 0 at end_turn", code, end)
	}
	return run, run.memorySent(t)
}

// memorySent is how many of its memory steps the stand-in took before its stdin
// closed, which it must have.
func (r *qwenHelperRun) memorySent(t *testing.T) int {
	t.Helper()
	sent, closed := 0, false
	for _, e := range r.standinSaw(t) {
		switch {
		case e["memory"] != nil && closed:
			t.Errorf("the stand-in sent %v after its stdin closed", e)
		case e["memory"] != nil:
			sent++
		case e["stdin"] == "closed":
			closed = true
		}
	}
	if !closed {
		t.Errorf("Qwen Code's stdin never closed")
	}
	return sent
}

// A QWEN RUN HANDS QWEN CODE CREWLET'S DEFAULTS UNDER THE BOX'S OWN. 0.28.4
// reads one defaults file: the one QWEN_CODE_SYSTEM_DEFAULTS_PATH names, else
// the one beside the run's settings, where Crewlet's lies. A box naming its
// own has Crewlet's memory defaults written under its keys, its own winning,
// and that file named instead; a box naming none leaves the variable unset,
// as one naming Crewlet's own file leaves it.
//
// Mutations, each red: Crewlet's keys over the box's; drop the box's other
// keys; leave the variable naming the box's file.
func TestAQwenRunHandsQwenCrewletsDefaultsUnderTheBoxsOwn(t *testing.T) {
	t.Parallel()
	const ours = `{"memory":{"enableManagedAutoDream":true,"enableAutoSkill":true,"autoSkillConfirm":false}}`
	for name, tc := range map[string]struct {
		box     string // the box's own defaults file, "" for none, "ours" for Crewlet's
		want    string // the defaults Qwen Code reads
		renamed bool
	}{
		"the box names its own": {box: `{"ui":{"hideTips":true},"memory":{"enableAutoSkill":false}}`,
			want: `{"memory":{"autoSkillConfirm":false,"enableAutoSkill":false,"enableManagedAutoDream":true},` +
				`"ui":{"hideTips":true}}`, renamed: true},
		"the box names none":            {want: ours},
		"the box names Crewlet's own":   {box: "ours", want: ours},
		"the box names one not reading": {box: "{not json", want: ours, renamed: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			defaults := filepath.Join(dir, "system-defaults.json")
			if err := os.WriteFile(defaults, []byte(ours), 0o600); err != nil {
				t.Fatal(err)
			}
			var env []string
			theirs := filepath.Join(dir, "box-defaults.json")
			switch tc.box {
			case "":
			case "ours":
				env = append(env, "QWEN_CODE_SYSTEM_DEFAULTS_PATH="+defaults)
			default:
				if err := os.WriteFile(theirs, []byte(tc.box), 0o600); err != nil {
					t.Fatal(err)
				}
				env = append(env, "QWEN_CODE_SYSTEM_DEFAULTS_PATH="+theirs)
			}
			run := startQwenHelper(t, newQwenBridge(t).steer(), "acp-note.jsonl", map[string]any{"defaults": defaults},
				env...)
			run.finish(t)
			seen, _ := run.standinSaw(t)[0]["defaults"].(string)
			switch {
			case tc.renamed && seen != defaults:
				t.Errorf("Qwen Code was named %q, want Crewlet's %s", seen, defaults)
			case !tc.renamed && tc.box == "" && seen != "":
				t.Errorf("Qwen Code was named %q, want no defaults file named", seen)
			}
			raw, err := os.ReadFile(defaults)
			if err != nil {
				t.Fatal(err)
			}
			var got, want any
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatalf("Crewlet's defaults file reads %q: %v", raw, err)
			}
			_ = json.Unmarshal([]byte(tc.want), &want)
			if g, w := mustJSON(t, got), mustJSON(t, want); !bytes.Equal(g, w) {
				t.Errorf("Qwen Code reads the defaults %s, want %s", g, w)
			}
		})
	}
}

// QWEN CODE IS STARTED TRUSTING THE DIRECTORY ITS RUN STARTS IN, so that it runs the hooks of the settings there, which
// are the seat's: it passes over those of a directory nobody trusted (measured, 0.28.4 and 0.35.1). The list of the
// trusted names the whole box, or a `qwen` the run starts itself elsewhere would have no tools, and the run's own
// settings switch trust on, all else in them as it was and closed to everybody else as they were, since they hold the
// run's key. NOT IN A REPOSITORY'S CHECKOUT, whose hooks are the repository's: as it stands, by a `.git` that leads
// nowhere, or as a launch in the box found it. A run that can't say so goes on with trust off, and says that.
//
// Mutations, each red: trust a checkout, or one a launch found, under whatever name; trust the run's directory alone;
// switch trust on before the list is there; write the settings anew, open to all; keep silent where it fails.
func TestAQwenRunTrustsWhereItStartsButNotACheckout(t *testing.T) {
	t.Parallel()
	const settings = `{"security":{"folderTrust":{"enabled":false},"auth":{"apiKey":"key-placeholder"}},"ui":{"theme":"x"}}`
	for name, tc := range map[string]struct {
		files, links map[string]string // by their path under the run's directory, `<dir>` standing for it
		list         string            // where the list goes, "" for a place it can be written to
		trusts       bool
		says         string
	}{
		"a directory of the seat's":         {trusts: true},
		"beside a checkout a launch found":  {files: map[string]string{"found.json": `["<dir>/work/repo"]`}, trusts: true},
		"beside a record that doesn't read": {files: map[string]string{"found.json": `{`}, trusts: true},
		"a checkout":                        {files: map[string]string{"work/.git/HEAD": "ref: refs/heads/main\n"}},
		"a worktree of one":                 {files: map[string]string{"work/.git": "gitdir: /elsewhere\n"}},
		"one whose .git leads nowhere":      {links: map[string]string{"work/.git": "nowhere"}},
		"one a launch found":                {files: map[string]string{"found.json": `["<dir>/work"]`}},
		"one it found by another name": {files: map[string]string{"found.json": `["<dir>/box/work"]`},
			links: map[string]string{"box": "."}},
		"where the list can't be written": {list: "none/trusted.json",
			says: "/.qwen/settings.json don't run: ENOENT"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			at := func(rel string) string { return filepath.Join(dir, rel) }
			if err := os.MkdirAll(at("work"), 0o700); err != nil {
				t.Fatal(err)
			}
			for rel, to := range tc.links {
				if err := os.Symlink(to, at(rel)); err != nil {
					t.Fatal(err)
				}
			}
			files := map[string]string{"system.json": settings}
			for rel, text := range tc.files {
				files[rel] = strings.ReplaceAll(text, "<dir>", dir)
			}
			run := startQwenHelperIn(t, dir, "new", nil, files, newQwenBridge(t).steer(), "acp-note.jsonl",
				map[string]any{"checkouts": at("found.json")}, "QWEN_CODE_SYSTEM_SETTINGS_PATH=<dir>/system.json",
				"QWEN_CODE_TRUSTED_FOLDERS_PATH=<dir>/"+cmp.Or(tc.list, "trusted.json"))
			if _, code := run.finish(t); code != 0 {
				t.Fatalf("the run ended with %d:\n%s", code, run.stderr.String())
			}
			var trusted any
			if tc.trusts {
				trusted = map[string]any{"/": "TRUST_FOLDER"}
			}
			if start := run.standinSaw(t)[0]; start["trust"] != tc.trusts || !reflect.DeepEqual(start["trusted"], trusted) {
				t.Errorf("Qwen Code started with trust %v in %v, want %t in %v", start["trust"], start["trusted"], tc.trusts, trusted)
			}
			raw, err := os.ReadFile(at("system.json"))
			if err != nil {
				t.Fatal(err)
			}
			var got, want any
			if err = errors.Join(json.Unmarshal(raw, &got), json.Unmarshal([]byte(strings.Replace(settings, "false",
				strconv.FormatBool(tc.trusts), 1)), &want)); err != nil || !reflect.DeepEqual(got, want) {
				t.Errorf("the run's settings are\n%s\n(%v), want\n%v", raw, err, want)
			}
			if info, statErr := os.Stat(at("system.json")); statErr != nil || info.Mode().Perm() != 0o600 {
				t.Errorf("the run's settings are open as %v (%v), want to their owner alone", info.Mode(), statErr)
			}
			if said := strings.Contains(run.stderr.String(), "don't run"); said != (tc.says != "") ||
				!strings.Contains(run.stderr.String(), tc.says) {
				t.Errorf("the run says\n%s\nwant it to say %q of the directory's hooks", run.stderr.String(), tc.says)
			}
		})
	}
}

// exists is whether a file is at path.
func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
