package executor

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/browser/boxhelper"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/prereqtest"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
	"github.com/crewlet/crewlet/internal/sourcetree"
)

// museFixture is testdata/muse/1.4.25/<name>: a real Muse Code 1.4.25 run's
// stream (`*.stream.jsonl`), the file a run of this runner's own script left
// (`*.result.jsonl`), or a session's record (`*.session.jsonl`,
// `*.child.jsonl`), against a stand-in model and a stand-in bridge. A record
// keeps every line under 4 KiB and every line a reader here reads, whole; the
// lines carrying the vendor's system prompt and request traces are dropped.
func museFixture(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "muse", "1.4.25", name))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// museTraceLines is n lines a run's script appends of its session's traces, one a
// model request ([museTraceEvent]).
func museTraceLines(n int) []byte {
	var b bytes.Buffer
	for i := range n {
		fmt.Fprintf(&b, `{"payload_type":"%s","line":{"schema_version":1,"id":"e%d","stream":{"kind":"session","id":"s"},`+
			`"payload_type":"runtime.session","payload":{"event":{"base_instructions":"b","kind":"%s"},"kind":"run"}}}`+"\n",
			museTraceEvent, i, museTraceKind)
	}
	return b.Bytes()
}

// museDecoded is the decoder fed stream.
func museDecoded(t *testing.T, stream []byte) *museEvents {
	t.Helper()
	dec := &museEvents{}
	if err := eachLine(bytes.NewReader(stream), dec, maxLineBytes); err != nil {
		t.Fatal(err)
	}
	return dec
}

// A RUN THIS RUNNER LAUNCHED (the engine's own script, settings and brief, in
// a box against the stand-ins: a bridge call, a subagent, a shell call) reads
// as its last answer, its session, and its WHOLE spend: every `run.usage` of
// the exec and the subagent's requests its script added after the mark.
//
// Mutation: drop the records after the mark, or keep only the last
// `run.usage`, and the spend comes out short.
func TestALaunchedMuseRunReadsAsItsAnswerAndItsWholeSpend(t *testing.T) {
	res := (Muse{}).Parse(append(museFixture(t, "launched.result.jsonl"), museTraceLines(4)...))
	if !res.Success || res.Text != "ANSWER launched run." || res.SessionID != "0b5e0000-0000-4000-8000-0000000000e1" {
		t.Fatalf("result = %+v, want the answer of session ...e1", res)
	}
	// The main thread: 4137 input (1600 cached), 200 output over 4 requests;
	// the subagent: 2070 (800 cached), 100 output.
	if res.InputTokens != 6207 || res.CacheReadTokens != 2400 || res.OutputTokens != 300 || res.Turns != 4 {
		t.Errorf("charged in %d (cache %d), out %d, turns %d; want 6207 (2400), 300, 4", res.InputTokens,
			res.CacheReadTokens, res.OutputTokens, res.Turns)
	}
	if !strings.Contains(res.Transcript, "mcp__crewlet__echo") || !strings.Contains(res.Transcript, "subagent_spawn") {
		t.Errorf("the transcript names the run's calls:\n%s", res.Transcript)
	}
}

// A SUBAGENT'S RECORD IS CHARGED ONLY AFTER THE SCRIPT'S MARK: the stream
// itself prints no session record, so one before the mark is not the
// script's, and a stream with no run.usage states no spend.
//
// Mutation: count a `model_completed` record whatever came before it.
func TestAMuseSubagentRecordBeforeTheMarkIsNotCharged(t *testing.T) {
	child := museFixture(t, "subagent.child.jsonl")
	stream := museFixture(t, "subagent.stream.jsonl")
	spent, stated := museDecoded(t, append(slices.Clone(child), stream...)).runSpend()
	if !stated || spent != (runSpend{input: 3048 - 1200, cacheRead: 1200, output: 150}) {
		t.Fatalf("spend %+v (stated %v), want the main thread's alone", spent, stated)
	}
	marked := append(slices.Clone(stream), []byte(`{"payload_type":"`+museChildMark+`"}`+"\n")...)
	spent, _ = museDecoded(t, append(marked, child...)).runSpend()
	if spent != (runSpend{input: 3048 + 2032 - 2000, cacheRead: 2000, output: 250}) {
		t.Fatalf("spend %+v, want the main thread's and the subagent's two requests", spent)
	}
	if _, stated := museDecoded(t, child).runSpend(); stated {
		t.Error("a stream with no run.usage stated a spend")
	}
}

// A COMMAND OF MUSE CODE'S IS NAMED WITH ITS RESULT, the first its stream says
// of it: a transcript named the tool alone for every command a run made.
//
// Mutation: leave the result's command out.
func TestAMuseCommandIsNamedWithItsResult(t *testing.T) {
	got := (Muse{}).Parse(museFixture(t, "capped.stream.jsonl")).Transcript
	for _, want := range []string{"[tool 1] bash\n[input 1] echo one\n[ok 1]", "[tool 2] bash\n[input 2] echo two\n[ok 2]"} {
		if !strings.Contains(got, want) {
			t.Errorf("the transcript holds no %q:\n%s", want, got)
		}
	}
}

// A RATE LIMIT OR A SPENT BALANCE IS A LIMIT ONLY ON MUSE'S OWN FAILED
// TERMINAL: the run fails, and its terminal line is the limit report; a run
// that completed reports none.
//
// Mutation: drop the limit from the failed terminal, or read it off any line.
func TestAMuseRateLimitIsReportedAsALimit(t *testing.T) {
	for _, name := range []string{"ratelimit.stream.jsonl", "billing.stream.jsonl"} {
		res := (Muse{}).Parse(museFixture(t, name))
		if res.Success || res.Limits == "" || !strings.Contains(res.Limits, `"run.terminal.failed"`) {
			t.Errorf("%s: result %+v, want a failure whose terminal is the limit report", name, res)
		}
	}
	if res := (Muse{}).Parse(museFixture(t, "tools.stream.jsonl")); !res.Success || res.Limits != "" {
		t.Errorf("a completed run reads as %+v, want success and no limit", res)
	}
}

// A RUN ITS CAP STOPPED READS AS CAPPED, even where Muse woke on a subagent's
// result and ran on to an answer after it (measured: a capped run, then a
// completed one, in one exec).
//
// Mutation: read the last terminal alone, and the woken exec reads as a success.
func TestAMuseRunItsCapStoppedReadsAsCapped(t *testing.T) {
	for _, name := range []string{"capped.stream.jsonl", "capped-then-woken.result.jsonl"} {
		res := (Muse{}).Parse(museFixture(t, name))
		if res.Success || !res.StoppedAtCap || !strings.HasPrefix(res.Error, museCapped) {
			t.Errorf("%s: result %+v, want the round capped", name, res)
		}
	}
}

// A MUSE RUN STARTED AFTER AN EARLIER ONE REPORTED ENDS ON ITS OWN REPORT:
// one exec may hold several runs, so a later run that never reports reads as
// a run that stopped before it said how it ended, never as the earlier run's
// answer; and one that reports reads as its own.
//
// Mutation: keep the earlier run's ending past a run's start, and the later
// run reads as a success with the earlier run's answer.
func TestAMuseRunStartedAfterAnEarlierOneEndsOnItsOwnReport(t *testing.T) {
	first := museFixture(t, "plain.stream.jsonl")
	earlier := (Muse{}).Parse(first)
	if !earlier.Success || earlier.Text == "" {
		t.Fatalf("the earlier run reads as %+v, want its answer", earlier)
	}
	// THE WOKEN RUN ALONE: every line past the capped run's terminal.
	woken := museFixture(t, "capped-then-woken.result.jsonl")
	later := woken[bytes.Index(woken, []byte(`"payload_type":"run.terminal.failed"`)):]
	later = later[bytes.IndexByte(later, '\n')+1:]
	if !bytes.Contains(later, []byte(`"payload_type":"run.lifecycle.started"`)) {
		t.Fatal("capped-then-woken.result.jsonl holds no second run's start")
	}
	cut := bytes.Index(later, []byte(`"payload_type":"run.output.delta"`))
	unreported := bytes.Join([][]byte{first, later[:bytes.LastIndexByte(later[:cut], '\n')+1]}, nil)
	dec := museDecoded(t, unreported)
	if res := dec.Result(); dec.Ended() || res.Success || res.Text != "" {
		t.Errorf("a later run that never reported reads as ended %v, %+v; want unended, no answer", dec.Ended(), res)
	}
	if res := (Muse{}).Parse(append(slices.Clone(first), later...)); !res.Success || res.Text == earlier.Text {
		t.Errorf("a later run that reported reads as %+v, want its own answer, not %q", res, earlier.Text)
	}
}

// AN EXEC THE ENGINE ENDED ENDS ON THE ENDED RUN'S REPORT: the Stop hook is
// handed Muse's stdout, whose size its end's mark records, and the script adds
// the first report past that size to the stream, so a run Muse started of its
// own after the ended run reported, reported or not, never replaces the ended
// run's answer, while an earlier run's report, before the size, is never read
// as the ended run's, nor a later run's answer beside the ended run's failure.
//
// Mutations: the report read from the stream's start (the earlier run's answer
// read as the ended run's); the last report past the size (the later run's
// answer); the script's line ignored (the ended run's answer dropped); the
// later run's answer kept on the ended run's failure.
func TestAMuseExecTheEngineEndedEndsOnTheEndedRunsReport(t *testing.T) {
	t.Parallel()
	asks := museAsks(sandbox.RunRequest{Hold: "https://engine.example.com/hold"}, Paths{Home: "/box"})
	if i := slices.Index(asks, "-report"); i < 0 || i+1 == len(asks) || asks[i+1] != (Paths{Home: "/box"}).Result() {
		t.Fatalf("the Stop hook's flags %q hand it no -report of Muse's stdout", asks)
	}
	first := museFixture(t, "plain.stream.jsonl")
	ended := (Muse{}).Parse(first)
	woken := museFixture(t, "capped-then-woken.result.jsonl")
	later := woken[bytes.Index(woken, []byte(`"payload_type":"run.terminal.failed"`)):]
	later = later[bytes.IndexByte(later, '\n')+1 : bytes.Index(later, []byte(`{"payload_type":"`+museChildMark))]
	own := (Muse{}).Parse(append(slices.Clone(first), later...))
	if ended.Text == "" || own.Text == "" || ended.Text == own.Text {
		t.Fatalf("the two runs answer %q and %q, want two answers apart", ended.Text, own.Text)
	}
	// A failure that is no cap's, so that only the ended run's ending is read.
	failed := woken[:bytes.Index(woken, []byte(`"payload_type":"run.terminal.failed"`))]
	failed = woken[:len(failed)+bytes.IndexByte(woken[len(failed):], '\n')+1]
	failed = bytes.Replace(failed, []byte(museCapped+"2 step(s)"), []byte("the provider closed the stream"), 1)
	if bytes.Contains(failed, []byte(museCapped)) {
		t.Fatal("the ended run's failure still reads as its cap's")
	}
	cut := bytes.Index(later, []byte(`"payload_type":"run.output.delta"`))
	unreported := later[:bytes.LastIndexByte(later[:cut], '\n')+1]
	// THE MARK AS THE HOOK WRITES IT, its agent resting: past the run's start,
	// before its usage and report.
	before := func(stream []byte, from int) int {
		at := from + bytes.Index(stream[from:], []byte(`"payload_type":"run.usage"`))
		return bytes.LastIndexByte(stream[:at], '\n') + 1
	}
	for name, c := range map[string]struct {
		stream []byte
		mark   int
		want   string
		fails  bool
	}{
		"a later run that never reported": {stream: append(slices.Clone(first), unreported...), mark: before(first, 0),
			want: ended.Text},
		"a later run that reported": {stream: append(slices.Clone(first), later...), mark: before(first, 0),
			want: ended.Text},
		"the ended run after an earlier one": {stream: append(slices.Clone(first), later...),
			mark: before(append(slices.Clone(first), later...), len(first)), want: own.Text},
		"an ended run that failed before a later one completed": {stream: append(slices.Clone(failed), later...),
			mark: before(failed, 0), fails: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := museScriptHome(t, nil)
			if err := os.WriteFile(p.Result(), c.stream, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p.HoldEnded(), []byte(fmt.Sprintf("%d\nchosen\n", c.mark)), 0o600); err != nil {
				t.Fatal(err)
			}
			added := runSh(t, museHeldOpen(p)+museEndedReport())
			res := (Muse{}).Parse(append(slices.Clone(c.stream), added...))
			if c.fails && (res.Success || res.Text != "") {
				t.Errorf("the exec reads as %+v, want the ended run's failure with no answer", res)
			}
			if !c.fails && (!res.Success || res.Text != c.want) {
				t.Errorf("the exec reads as %+v, want a success with the ended run's answer %q", res, c.want)
			}
		})
	}
}

// AN EXEC'S REQUESTS ARE ITS SESSION'S TRACES, every one of its runs':
// `--max-model-steps` caps each run apart, so the collection holds the exec's
// whole count to the cap ([Decoder.Requests]), read off the main thread's
// session, never off a run.usage, which a run its end cut off never prints.
// tools made five, each run's run.usage stating its own.
//
// Mutation: count the run.usages' calls, or one run's traces, and the count is
// not five.
func TestAMuseExecsRequestsAreItsSessionsTraces(t *testing.T) {
	if dec := museDecoded(t, museFixture(t, "tools.stream.jsonl")); dec.Requests() != 0 {
		t.Fatalf("the exec's stream alone counts %d requests, want none: run.usage is its spend's", dec.Requests())
	}
	dec := museDecoded(t, append(museFixture(t, "tools.stream.jsonl"), museTraceLines(5)...))
	if dec.Requests() != 5 {
		t.Fatalf("the exec counts %d requests, want its five traces", dec.Requests())
	}
}

// museScriptHome is a box home under a temporary directory holding files, by
// path below it.
func museScriptHome(t *testing.T, files map[string]string) Paths {
	t.Helper()
	p := Paths{Home: t.TempDir()}
	for name, body := range files {
		full := filepath.Join(p.Home, name)
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(p.WorkDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	return p
}

// runSh runs script under sh, failing the case on an error.
func runSh(t *testing.T, script string) []byte {
	t.Helper()
	for _, tool := range []string{"find", "wc", "sed", "tail", "grep", "head", "tar", "gzip", "cksum"} {
		prereqtest.OnPath(t, tool, "the case runs the box's script", "install "+tool)
	}
	sh := prereqtest.OnPath(t, "sh", "the case runs the box's script", "install a POSIX shell")
	out, err := exec.Command(sh, "-c", script).Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			t.Fatalf("the script failed: %v\n%s", err, exit.Stderr)
		}
		t.Fatalf("the script failed: %v", err)
	}
	return out
}

// recordsAdded is what the part of a script that reads the run's records added,
// out, up to its saying that it has read them, which ends it and which no
// decoder is handed ([recordMarks]).
func recordsAdded(t *testing.T, out []byte) []byte {
	t.Helper()
	added, said := bytes.CutSuffix(out, []byte("\n"+recordsReadMark+"\n"))
	if !said {
		t.Fatalf("the script added %q, want it to end saying it read the run's records", out)
	}
	return added
}

// THE SCRIPT ADDS ONLY THIS RUN'S SUBAGENT REQUESTS: lines a subagent's record
// held before the harness started are an earlier run's, and only the records
// after them follow the mark, whatever characters the record's path holds.
//
// Mutation: drop the count kept before the launch, or look a record up in it by
// a pattern of its path, and the earlier run's request is charged again.
func TestTheMuseScriptAddsOnlyThisRunsSubagentRequests(t *testing.T) {
	for _, agent := range []string{"t1", `t*[1]\| $x`} {
		t.Run(agent, func(t *testing.T) { museAddsOnlyThisRunsRequests(t, agent) })
	}
}

func museAddsOnlyThisRunsRequests(t *testing.T, agent string) {
	const session = "0b5e0000-0000-4000-8000-000000000005"
	child := "/.local/share/muse/sessions/2026/11/22/" + session + "/subagent/" + agent + "/session.jsonl"
	lines := bytes.SplitAfter(museFixture(t, "subagent.child.jsonl"), []byte("\n"))
	first := slices.IndexFunc(lines, func(l []byte) bool { return bytes.Contains(l, []byte(`"kind":"model_completed"`)) })
	if first < 0 {
		t.Fatal("the fixture holds no request")
	}
	p := museScriptHome(t, map[string]string{
		"/.local/share/muse/sessions/2026/11/22/" + session + "/session.jsonl": "{}\n",
		child: string(bytes.Join(lines[:first+1], nil)),
	})
	before, after := museChildUsage(p)
	runSh(t, "s="+session+"\n"+before)
	f, err := os.OpenFile(p.Home+child, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.Write(bytes.Join(lines[first+1:], nil))
	_ = f.Close()
	out := runSh(t, "s="+session+"\n"+after)
	got := bytes.Split(bytes.TrimSpace(out), []byte("\n"))
	if !bytes.Contains(got[0], []byte(museChildMark)) || !bytes.Contains(out, []byte(`"input_tokens":1017`)) ||
		bytes.Contains(out, bytes.TrimSpace(lines[first])) || string(got[len(got)-1]) != recordsReadMark {
		t.Fatalf("the script added %q, want the mark, the second request alone and that it read them", out)
	}
}

// A MUSE RUN STARTS ON ITS POSTURE: exec in JSON, every approval and the
// sandbox off with the workspace trusted for this run, its own session id, no
// reminder agents, no ask-the-user tool, its settings' layer, the brief from
// its file, the cap as Muse's own; and nothing secret on its command line,
// nor its standing instructions.
//
// Mutation: drop --yolo (an untrusted workspace loads no bridge), or put the
// bridge's header or the standing instructions on the command line.
func TestAMuseRunIsStartedOnItsPosture(t *testing.T) {
	p := Paths{Home: "/home/user"}
	req := sandbox.RunRequest{Model: "muse-1", Effort: "high", Limits: sandbox.Limits{MaxTurns: 7}, System: "SEAT-TEXT",
		MCPServers: map[string]sandbox.MCPServer{"crewlet": {Transport: sandbox.TransportHTTP, URL: "http://e/mcp",
			Headers: map[string]string{"Authorization": "Bearer sekret-token"}}}}
	cmd := (Muse{}).Script(req, Session{ID: "0b5e0000-0000-4000-8000-0000000000a1"}, p, p.MuseSettings())
	for _, want := range []string{"muse exec --json --yolo", `--session-id "$s"`, "--disable-reminders",
		"--disable-request-user-input", "--allow-workspace-switch",
		"--model 'muse-1'", "--reasoning-effort 'high'", "--max-model-steps 7",
		museLayer + ` --prompt-file "$p"`, "at 1 4 25"} {
		if !strings.Contains(cmd, want) {
			t.Errorf("the script lacks %q:\n%s", want, cmd)
		}
	}
	if strings.Contains(cmd, "sekret-token") || strings.Contains(cmd, "SEAT-TEXT") {
		t.Errorf("the script carries the bridge's header or the standing instructions:\n%s", cmd)
	}
	if strings.Contains((Muse{}).Script(sandbox.RunRequest{}, Session{ID: "x"}, p, ""), "--max-model-steps") {
		t.Error("a run with no cap is capped")
	}
}

// MUSE'S SETTINGS KEEP THE HOME'S: the standing instructions are set as the
// home's `run.system_prompt_append` after the home's own, beside its other
// `run` keys, settings and MCP servers, and a home with no settings gets them
// alone; a run handed no system text leaves the file untouched; a file that
// is no JSON object, or an append that is no string, is refused. EACH SERVER IS WRITTEN APART, for the script to add
// after the notes plugin's approval: every one required with the engine's
// call wait in whole seconds rounded up, a command server as `stdio`.
//
// Mutation: write the settings whole, drop `required`, round the wait down,
// or write the servers into the settings, whose approval drops both.
func TestMuseWriteConfigWritesItsSettingsAndServers(t *testing.T) {
	nonce := sessionNonce("s")
	box := sandbox.NewFakeSandbox("b")
	p := PathsFor(box)
	home := `{"schema_version":1,"run":{"toolset":["shell"],"system_prompt_append":"HOME"},` +
		`"mcpServers":{"home":{"type":"stdio","command":"h"}}}`
	if err := box.WriteFile(t.Context(), p.MuseSettings(), []byte(home)); err != nil {
		t.Fatal(err)
	}
	req := sandbox.RunRequest{Brief: "fix it", System: "SEAT <a & b>", MCPServers: map[string]sandbox.MCPServer{
		"crewlet": {Transport: sandbox.TransportHTTP, URL: "http://e/mcp", Headers: map[string]string{"Authorization": "Bearer t"},
			CallTimeout: 6*time.Minute + 500*time.Millisecond},
		"local": {Command: "srv", Args: []string{"-x"}, Env: map[string]string{"K": "v"}},
	}}
	config, err := (Muse{}).WriteConfig(t.Context(), box, req, Session{ID: "s"}, p)
	if err != nil || config != p.MuseSettings() {
		t.Fatalf("WriteConfig = %q, %v", config, err)
	}
	read := func(b sandbox.Sandbox, path string) map[string]any {
		raw, _ := b.ReadFile(t.Context(), path)
		var got map[string]any
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatalf("%s: %v\n%s", path, err, raw)
		}
		return got
	}
	if got := read(box, p.MuseSettings()); !jsonEqual(got, map[string]any{"schema_version": 1.0,
		"run":        map[string]any{"toolset": []any{"shell"}, "system_prompt_append": "HOME\n\nSEAT <a & b>"},
		"mcpServers": map[string]any{"home": map[string]any{"type": "stdio", "command": "h"}}}) {
		t.Errorf("settings = %v", got)
	}
	if got := read(box, p.MuseServers()+"/crewlet-"+nonce+".json"); !jsonEqual(got, map[string]any{"url": "http://e/mcp",
		"headers": map[string]any{"Authorization": "Bearer t"}, "required": true, "tool_timeout_sec": 361.0}) {
		t.Errorf("crewlet = %v", got)
	}
	if got := read(box, p.MuseServers()+"/local-"+nonce+".json"); !jsonEqual(got, map[string]any{"type": "stdio",
		"command": "srv", "args": []any{"-x"}, "env": map[string]any{"K": "v"}, "required": true}) {
		t.Errorf("local = %v", got)
	}
	if brief, _ := box.ReadFile(t.Context(), p.Brief()); string(brief) != "fix it" {
		t.Errorf("the brief file holds %q", brief)
	}
	bare := sandbox.NewFakeSandbox("c")
	if _, err := (Muse{}).WriteConfig(t.Context(), bare, sandbox.RunRequest{System: "SEAT"}, Session{ID: "s"}, p); err != nil {
		t.Fatal(err)
	}
	if got := read(bare, p.MuseSettings()); !jsonEqual(got, map[string]any{"schema_version": 1.0,
		"run": map[string]any{"system_prompt_append": "SEAT"}}) {
		t.Errorf("a home with no settings got %v", got)
	}
	untouched := sandbox.NewFakeSandbox("d")
	if err := untouched.WriteFile(t.Context(), p.MuseSettings(), []byte(home)); err != nil {
		t.Fatal(err)
	}
	if _, err := (Muse{}).WriteConfig(t.Context(), untouched, sandbox.RunRequest{}, Session{ID: "s"}, p); err != nil {
		t.Fatal(err)
	}
	if raw, _ := untouched.ReadFile(t.Context(), p.MuseSettings()); string(raw) != home {
		t.Errorf("a run with no system text wrote %s", raw)
	}
	for _, broken := range []string{"[1]", "null", `{"run":"x"}`, "{", `{"run":{"system_prompt_append":1}}`} {
		if err := untouched.WriteFile(t.Context(), p.MuseSettings(), []byte(broken)); err != nil {
			t.Fatal(err)
		}
		if _, err := (Muse{}).WriteConfig(t.Context(), untouched, sandbox.RunRequest{System: "S"},
			Session{ID: "s"}, p); err == nil || !strings.Contains(err.Error(), p.MuseSettings()) {
			t.Errorf("settings %s: err = %v, want them refused by name", broken, err)
		}
	}
	if _, err := (Muse{}).WriteConfig(t.Context(), box, sandbox.RunRequest{MCPServers: map[string]sandbox.MCPServer{
		"a b": {Transport: sandbox.TransportHTTP, URL: "http://e"}}}, Session{ID: "s"}, p); err == nil {
		t.Error("a server name no file and shell word carries was taken")
	}
}

// jsonEqual reports whether a and b marshal to the same JSON.
func jsonEqual(a, b any) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return bytes.Equal(x, y)
}

// A MUSE RUN PAST ITS STANDING-INSTRUCTION LIMIT IS REFUSED AT LAUNCH, naming
// the setting, rather than started to fail in its box: 1.4.25 refuses more than
// 65,536 bytes of `run.system_prompt_append` (measured).
//
// Mutation: raise or drop museSystemMax; leave the home's append out of the
// count.
func TestAMuseRunPastItsSystemLimitIsRefused(t *testing.T) {
	box := sandbox.NewFakeSandbox("b")
	p := PathsFor(box)
	if _, err := (Muse{}).WriteConfig(t.Context(), box, sandbox.RunRequest{System: strings.Repeat("x", 65536)}, Session{ID: "s"}, p); err != nil {
		t.Fatalf("65,536 bytes refused: %v", err)
	}
	_, err := (Muse{}).WriteConfig(t.Context(), box, sandbox.RunRequest{System: strings.Repeat("x", 65537)}, Session{ID: "s"}, p)
	if err == nil || !strings.Contains(err.Error(), "run.system_prompt_append") {
		t.Fatalf("65,537 bytes: %v, want the limit named", err)
	}
	// THE HOME'S OWN APPEND COUNTS: Muse reads the two as one setting.
	home := `{"run":{"system_prompt_append":"` + strings.Repeat("h", 65530) + `"}}`
	for system, refused := range map[string]bool{"xxxx": false, "xxxxx": true} {
		held := sandbox.NewFakeSandbox("h")
		if err := held.WriteFile(t.Context(), p.MuseSettings(), []byte(home)); err != nil {
			t.Fatal(err)
		}
		_, err = (Muse{}).WriteConfig(t.Context(), held, sandbox.RunRequest{System: system}, Session{ID: "s"}, p)
		if got := err != nil && strings.Contains(err.Error(), "the box home's run.system_prompt_append"); got != refused {
			t.Errorf("the home's 65,530 bytes and %d of the run's: %v, want refused %v", len(system), err, refused)
		}
	}
}

// A CONTINUING RUN NAMES ITS SERVERS AS ITS SESSION'S FIRST RUN DID, and
// writes a second wiring for the session its script may start instead, its
// servers wired to the job's other token under that session's own names, and
// the brief that session is handed. The record hands the model every earlier
// call under the name it was made by, and Muse refuses a call to a name the
// run no longer has (measured on 1.4.25). Where the run is handed no second
// wiring, the new session still names the run's servers for itself.
//
// Mutations, each red: draw the suffix per run; name the fresh servers for
// the continued session; write the fresh servers from the continued wiring;
// write no fresh wiring where the request hands none.
func TestAContinuingMuseRunNamesItsServersAsItsSessionDid(t *testing.T) {
	const session, freshID = "0b5e0000-0000-4000-8000-0000000000a1", "0b5e0000-0000-4000-8000-0000000000a2"
	server := func(token string) map[string]sandbox.MCPServer {
		return map[string]sandbox.MCPServer{"crewlet": {Transport: sandbox.TransportHTTP, URL: "http://e/mcp",
			Headers: map[string]string{"Authorization": "Bearer " + token}}}
	}
	first := sandbox.NewFakeSandbox("b")
	p := PathsFor(first)
	if _, err := (Muse{}).WriteConfig(t.Context(), first, sandbox.RunRequest{MCPServers: server("first")},
		Session{ID: session}, p); err != nil {
		t.Fatal(err)
	}
	named := p.MuseServers() + "/crewlet-" + sessionNonce(session) + ".json"
	if _, err := first.ReadFile(t.Context(), named); err != nil {
		t.Fatalf("the session's first run wrote no %s: %v", named, err)
	}
	box := sandbox.NewFakeSandbox("b")
	req := sandbox.RunRequest{Resume: session, FreshBrief: "start over",
		MCPServers: server("continued"), FreshWiring: &sandbox.Wiring{MCPServers: server("fresh")}}
	if _, err := (Muse{}).WriteConfig(t.Context(), box, req, Session{ID: session, Continues: true, Fresh: freshID},
		p); err != nil {
		t.Fatal(err)
	}
	continued, _ := box.ReadFile(t.Context(), named)
	fresh, _ := box.ReadFile(t.Context(), p.MuseServersFresh()+"/crewlet-"+sessionNonce(freshID)+".json")
	if !strings.Contains(string(fresh), "Bearer fresh") || !strings.Contains(string(continued), "Bearer continued") {
		t.Fatalf("servers %s, fresh %s", continued, fresh)
	}
	if brief, _ := box.ReadFile(t.Context(), p.FreshBrief()); string(brief) != "start over" {
		t.Errorf("the fresh brief holds %q", brief)
	}
	req.FreshWiring = nil
	unwired := sandbox.NewFakeSandbox("b")
	if _, err := (Muse{}).WriteConfig(t.Context(), unwired, req, Session{ID: session, Continues: true,
		Fresh: freshID}, p); err != nil {
		t.Fatal(err)
	}
	own, _ := unwired.ReadFile(t.Context(), p.MuseServersFresh()+"/crewlet-"+sessionNonce(freshID)+".json")
	if !strings.Contains(string(own), "Bearer continued") {
		t.Errorf("a run handed one wiring names no server for the session it may start: %q", own)
	}
	if !strings.Contains(museScript(req, Session{ID: session, Continues: true, Fresh: freshID}, p, time.Second),
		p.MuseServersFresh()) {
		t.Error("the script of a run handed one wiring installs no servers for the session it may start")
	}
	for _, s := range []Session{{}, {ID: session, Continues: true}} {
		if _, err := (Muse{}).WriteConfig(t.Context(), box, req, s, p); err == nil {
			t.Errorf("a run naming no session (%+v) was written", s)
		}
	}
}

// A MUSE SESSION PACKS ITS RECORD, ITS SUBAGENTS' AND ITS TOOL OUTPUTS UNDER
// ITS DAY, never cron.db (binary, which the text scrub would corrupt) nor the
// cli log; and restores in another home under the same day, every other copy
// of it there removed, its script continuing it.
//
// Mutation: pack the whole directory, or restore under another day.
func TestAMuseSessionPacksAndRestoresUnderItsDay(t *testing.T) {
	const id = "0b5e0000-0000-4000-8000-0000000000b1"
	day := "2026/11/22/" + id
	dir := "/.local/share/muse/sessions/" + day
	from := museScriptHome(t, map[string]string{
		dir + "/session.jsonl":             "{\"payload_type\":\"x\"}\n",
		dir + "/subagent/t1/session.jsonl": "{}\n",
		dir + "/tool-outputs/a/out.txt":    "output",
		dir + "/cron.db":                   "SQLite format 3\x00",
		dir + "/cli-1.log":                 "log",
		"/.config/muse/auth.json":          `{"providers":{}}`,
	})
	dest := from.WorkDir() + "/pack.tgz"
	runSh(t, (Muse{}).Pack(from, id, from.WorkDir()+"/staged", dest, false))
	raw, err := os.ReadFile(dest)
	if err != nil {
		t.Fatal(err)
	}
	members := tarFiles(t, raw)
	want := []string{day + "/session.jsonl", day + "/subagent/t1/session.jsonl", day + "/tool-outputs/a/out.txt"}
	if !slices.Equal(members, want) {
		t.Fatalf("members = %v, want %v", members, want)
	}

	stale := "/.local/share/muse/sessions/2026/11/01/" + id
	to := museScriptHome(t, map[string]string{stale + "/session.jsonl": "{}\n"})
	if err := os.WriteFile(to.SessionCarried(), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	gate := "v=" + shellword.Quote("Muse Code "+museSupported()) + "\n" +
		museSessionGate(Session{ID: id, Continues: true, Replaces: true, Fresh: "fresh"}, to, false) +
		`printf '%s\n' "$s" "$k" "$w"`
	if got := string(runSh(t, gate)); got != id+"\nyes\n\n" {
		t.Fatalf("the gate said %q, want the carried session continued", got)
	}
	if _, err := os.Stat(to.Home + dir + "/tool-outputs/a/out.txt"); err != nil {
		t.Errorf("the session is not restored under its day: %v", err)
	}
	if _, err := os.Stat(to.Home + stale); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the box's own copy under another day stayed: %v", err)
	}
}

// tarFiles is the regular files of a gzipped tar, in its order.
func tarFiles(t *testing.T, raw []byte) []string {
	t.Helper()
	zr, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	var files []string
	tr := tar.NewReader(zr)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return files
		}
		if err != nil {
			t.Fatal(err)
		}
		if h.Typeflag == tar.TypeReg {
			files = append(files, h.Name)
		}
	}
}

// A MUSE SESSION CONTINUES ONLY BETWEEN TWO BOXES ON EXACTLY 1.4.25, each
// release as `muse --version` prints it, read as the engine reads it
// ([releaseOf]): any other pair, a newer release or a pre-release included,
// starts a session of its own, naming the release it found.
//
// Mutation: compare by a floor, read a release from its first digit, or drop
// the writer's release.
func TestAMuseSessionContinuesOnlyBetweenBoxesOnTheSupportedRelease(t *testing.T) {
	const supported, newer, older, pre = "Muse Code 1.4.25 (1.4.25-R9361.1)", "Muse Code 1.4.30 (1.4.30-R1.1)",
		"Muse Code 1.4.13 (1.4.13-R6996.1)", "Muse Code 1.4.25-rc.1"
	cases := []struct {
		box, writer string
		ok          bool
		names       string
	}{
		{supported, supported, true, ""},
		{newer, supported, false, "1.4.30"},
		{supported, newer, false, "1.4.30"},
		{older, supported, false, "1.4.13"},
		{supported, older, false, "1.4.13"},
		{pre, supported, false, "a release it could not read"},
		{supported, pre, false, "named no release this build reads"},
		{supported, "", false, "named no release this build reads"},
	}
	for _, c := range cases {
		ok, why := (Muse{}).Continues(releaseOf(c.box), releaseOf(c.writer))
		if ok != c.ok || !strings.Contains(why, c.names) {
			t.Errorf("Continues(%q, %q) = %v (%q), want %v naming %q", c.box, c.writer, ok, why, c.ok, c.names)
		}
	}
}

// A BOX'S RELEASE DECIDES THE RUN: an older one is refused before anything
// runs, a newer one or a pre-release starts a session of its own where a
// session was to be continued, saying so in the engine's words
// ([Muse.continuesInPlace]), and only 1.4.25 continues it (the script as a box
// runs it, its `muse --version` a stand-in's).
//
// Mutation: let a newer release or a pre-release continue, or start an older
// one.
func TestAMuseBoxsReleaseDecidesTheRun(t *testing.T) {
	const id = "0b5e0000-0000-4000-8000-0000000000c9"
	for _, c := range []struct {
		version string
		refused bool
		k       string
	}{
		{"Muse Code 1.4.13 (1.4.13-R6996.1)", true, ""},
		{"Muse Code 1.4.30 (1.4.30-R1.1)", false, "no"},
		{"Muse Code 1.4.25-rc.1", false, "no"},
		{"Muse Code 1.4.25 (1.4.25-R9361.1)", false, "yes"},
	} {
		p := museScriptHome(t, map[string]string{
			"/.local/share/muse/sessions/2026/11/22/" + id + "/session.jsonl": "{}\n",
		})
		bin := t.TempDir()
		writeHostProgram(t, filepath.Join(bin, "muse"), []byte("#!/bin/sh\necho '"+c.version+"'\n"), 0o700)
		script := "PATH=" + bin + ":$PATH\n" + museRelease +
			fmt.Sprintf(`if ! at %s; then echo refused; exit 0; fi`+"\n", floorArgs(museSupported())) +
			museSessionGate(Session{ID: id, Continues: true, Fresh: "fresh-id"}, p, false) +
			`printf '%s %s\n' "$k" "$w"`
		out := strings.TrimSpace(string(runSh(t, script)))
		k, _, _ := strings.Cut(out, " ")
		switch {
		case c.refused && out != "refused":
			t.Errorf("%s: the script said %q, want it refused", c.version, out)
		case !c.refused && k != c.k:
			t.Errorf("%s: the script said %q, want continued %s", c.version, out, c.k)
		case c.k == "no" && !strings.Contains(out, inPlaceWhy(c.version)):
			t.Errorf("%s: the fresh start says %q, not as the engine's check says it", c.version, out)
		}
	}
}

// inPlaceWhy is why the engine's check refuses a box whose `muse --version`
// printed printed to continue a session in place.
func inPlaceWhy(printed string) string {
	_, why := (Muse{}).continuesInPlace(releaseOf(printed))
	return why
}

// museArchive is a gzipped tar holding files, by member name.
func museArchive(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var out bytes.Buffer
	zw := gzip.NewWriter(&out)
	tw := tar.NewWriter(zw)
	for _, name := range slices.Sorted(maps.Keys(files)) {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(files[name])),
			Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		_, _ = tw.Write(files[name])
	}
	_ = tw.Close()
	_ = zw.Close()
	return out.Bytes()
}

// museTranscriptOf is archive's transcript entries.
func museTranscriptOf(t *testing.T, archive []byte) []TranscriptEntry {
	t.Helper()
	got, err := newTranscriptBuilder(0, TranscriptReadBounds(), TranscriptFilter{}).decode(t.Context(), Muse{},
		bytes.NewReader(archive))
	if err != nil {
		t.Fatal(err)
	}
	return got.Entries
}

// A MUSE ARCHIVE READS AS ITS SESSION'S TRANSCRIPT: the brief, the model's
// calls and their results, its answer, and a subagent's lines under its
// thread; a compaction as its summary; a hook's context the engine wrote as
// the note it carries, and one it did not write not at all.
//
// Mutation: read the subagent's record as the main thread's, or file a hook's
// context as a brief.
func TestAMuseArchiveReadsAsTheSessionsTranscript(t *testing.T) {
	const day = "2026/11/22/0b5e0000-0000-4000-8000-000000000005"
	got := museTranscriptOf(t, museArchive(t, map[string][]byte{
		day + "/session.jsonl": museFixture(t, "subagent.session.jsonl"),
		day + "/subagent/01a20260-c393-79c2-8689-54b9168800ec/session.jsonl": museFixture(t, "subagent.child.jsonl"),
	}))
	has := func(kind EntryKind, thread, text string) bool {
		return slices.ContainsFunc(got, func(e TranscriptEntry) bool {
			return e.Kind == kind && e.Thread == thread && strings.Contains(e.Text, text)
		})
	}
	if !has(EntryBrief, "", "run it m5") || !has(EntryModel, "", "done m5.") ||
		!slices.ContainsFunc(got, func(e TranscriptEntry) bool { return e.Kind == EntryToolCall && e.Tool == "subagent_spawn" }) ||
		!has(EntryModel, "01a20260-c393-79c2-8689-54b9168800ec", "CHILD-FINAL") {
		t.Fatalf("entries = %+v", got)
	}

	note := "## A note from ada, sent while this turn was running\n\nTarget main."
	block, _ := json.Marshal(map[string]any{"payload_type": "runtime.session", "recorded_at": 1795336482096791,
		"payload": map[string]any{"event": map[string]any{"kind": "context_block_updated", "source": museHookSource,
			"text": note}}})
	compacted := append(slices.Clone(museFixture(t, "compacted.session.jsonl")), append(block, '\n')...)
	got = museTranscriptOf(t, museArchive(t, map[string][]byte{"2026/11/22/s/session.jsonl": compacted}))
	if !has(EntrySummary, "", "SUMMARY-M6") || !has(EntryNote, "", "Target main.") {
		t.Fatalf("entries = %+v, want the summary and the note", got)
	}
	if slices.ContainsFunc(got, func(e TranscriptEntry) bool { return strings.Contains(e.Text, "PERIWINKLE") }) {
		t.Error("a hook's context the engine did not write was read as an entry")
	}
}

// A MUSE RUN'S ARTEFACTS ARE ITS OWN FILES, never the home's settings,
// skills, instructions or plugins, its login, its sessions, or the record of
// the servers it added, which the next clear takes them out by.
//
// Mutation: list the settings, a skill directory, the plugins, the login, the
// sessions directory or the servers' record.
func TestAMuseRunsArtifactsAreItsOwnFiles(t *testing.T) {
	p := Paths{Home: "/h"}
	files, dirs := (Muse{}).artifactFiles(p), (Muse{}).artifactDirs(p)
	if !slices.Equal(files, []string{p.MuseChildLines(), p.MuseChildRecords(), p.MuseChildRecords() + ".next", p.MuseHeldOpen(), p.MuseTakeConfig(), p.MuseTakeConfigFresh(), p.MuseNoteHelper(),
		p.MuseNotesInstall(), p.MuseCheckoutLaunch(), p.MuseCheckoutSections(), p.MuseForeignRules(),
		p.MuseHomeRulesOwn(), p.MusePluginOff(), p.MuseWiringError()}) ||
		!slices.Equal(dirs, []string{p.MuseServers(), p.MuseServersFresh(), p.MuseNotesPlugin()}) {
		t.Fatalf("artifacts = %v %v", files, dirs)
	}
	for _, kept := range []string{p.MuseSettings(), p.MuseConfig() + "/auth.json", p.MuseSessions(),
		p.MuseConfig() + "/AGENTS.md", p.MuseSkills() + "/home", p.MuseConfig() + "/skills/home",
		p.Home + "/.local/share/muse/plugins/installed.json", p.MuseServersAdded(), p.MuseHomeRules()} {
		if slices.ContainsFunc(append(files, dirs...), func(gone string) bool {
			return kept == gone || strings.HasPrefix(kept, gone+"/")
		}) {
			t.Errorf("the clear removes %s", kept)
		}
	}
}

// A MUSE SESSION IS JUDGED ON THE SAFE SIDE: its record holds no window and its
// box says no point, so a relaunch hands the summarized telling, thins nothing,
// and counts a brief's byte as a token.
//
// Mutation: charge its brief at 4, or give it a point reader.
func TestAMuseSessionIsJudgedOnTheSafeSide(t *testing.T) {
	got := SessionTraits(MuseName)
	if got.CallKeying != sandbox.CallKeyingNone || got.Charge != 1 {
		t.Fatalf("traits = %+v", got)
	}
	point, err := NewMuse().ReadBoxPoint(t.Context(), sandbox.NewFakeSandbox("b"), sandbox.PointAsk{})
	if err != nil || point.Mark != sandbox.PointUnread {
		t.Fatalf("the box's point = %+v (%v), want unread, so it never proves a session whole", point, err)
	}
}

// MUSE'S ONE RELEASE IS NEVER NONE, so a box or writer whose release does
// not read ("") never equals it and continues nothing.
//
// Mutation: read the release from a profile that states no floor, and a check
// goes red.
func TestMuseIsWrittenForOneRelease(t *testing.T) {
	t.Parallel()
	if museSupported() == "" {
		t.Fatal("the muse-code profile states no executor floor")
	}
	if ok, _ := (Muse{}).Continues("", ""); ok {
		t.Error("an unread box continues an unread writer's session")
	}
}

// MUSE DEFERS AT A COUNT MEASURED ON THE RELEASE IT RUNS: its runner states
// the count of MCP tools past which Muse hides them all, for a launch to weigh
// a seat's browser against, measured on the very release its profile's
// written_for names, so a bump of the pin fails here until the count is
// measured again on the new release and both move together.
//
// Mutations, each red: state no count; move the pin and not the release the
// count was measured on.
func TestMuseDefersAtACountMeasuredOnTheReleaseItRuns(t *testing.T) {
	t.Parallel()
	if museDeferral.release != museSupported() {
		t.Errorf("Muse Code's deferral count was measured on %s, and the runner is written for %s: measure "+
			"the count again on %s and move both", museDeferral.release, museSupported(), museSupported())
	}
	if got := NewMuse().DefersMCPAt(); got <= 0 || got != museDeferral.at {
		t.Errorf("the Muse Code runner states it hides every MCP tool from %d of them, want the measured %d",
			got, museDeferral.at)
	}
}

// THE DOCS STATE MUSE CODE'S COUNT AND THE BROWSER'S AS THE CODE HOLDS THEM:
// code-sandbox.md and the company architect's skill name the count from which
// Muse Code hides every MCP tool (museDeferral) and how many tools a seat's
// browser lists (boxhelper.Tools, its module's ALLOWED), and the range of
// servers' tools between them whose browser is withheld, so a re-measure or a
// Playwright pin that moves either moves the pages in the same commit.
//
// Mutation: change a figure on either page, or the count, and this goes red.
func TestTheDocsStateMusesCountAndTheBrowsersAsTheCodeHoldThem(t *testing.T) {
	t.Parallel()
	at, browserTools := museDeferral.at, len(boxhelper.Tools())
	read := func(rel ...string) string {
		raw, err := os.ReadFile(filepath.Join(append([]string{sourcetree.Root(t)}, rel...)...))
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join(strings.Fields(string(raw)), " ")
	}
	pages := map[string][]string{
		"docs/concepts/code-sandbox.md": {
			fmt.Sprintf("**From %d MCP tools Muse hides them all.** Once a run's servers list %d tools or more", at, at),
			fmt.Sprintf("A [seat's browser](#a-seats-browser) lists %d tools, so a browser seat whose servers list %d "+
				"to %d without it", browserTools, at-browserTools, at-1),
			fmt.Sprintf("one whose servers list %d or more keeps it", at),
			fmt.Sprintf("the browser's %d would bring them to it (`bridge_deferred`): Muse Code, at %d", browserTools, at),
			fmt.Sprintf("where theirs alone would not: Muse Code, at %d", at),
		},
		"skills/company-architect/SKILL.md": {
			fmt.Sprintf("Muse Code hides every MCP tool behind its search once a run has %d", at),
		},
	}
	for page, says := range pages {
		text := read(strings.Split(page, "/")...)
		for _, want := range says {
			if !strings.Contains(text, want) {
				t.Errorf("%s does not say %q", page, want)
			}
		}
	}
}

// A SERVER NAMED IN UP TO 19 CHARACTERS IS SHOWN WHOLE, AND A LONGER ONE STILL
// RUNS: with the run's `-<6 hex>`, a 19-character name is within the 26 Muse
// Code shows the model as written, and a 40-character one, which Muse shows
// as a hash, is written all the same; nothing is refused for its length.
//
// Mutation: lengthen the suffix, or refuse a name for its length.
func TestAMuseServerNameStaysWholeUpTo19Characters(t *testing.T) {
	nonce := sessionNonce("s")
	readable := strings.Repeat("a", 19)
	if full := readable + "-" + nonce; len(full) > museServerNameShown {
		t.Fatalf("a 19-character name runs as %q, past the %d Muse shows whole", full, museServerNameShown)
	}
	box := sandbox.NewFakeSandbox("b")
	long := strings.Repeat("b", 40)
	server := sandbox.MCPServer{URL: "http://e/mcp"}
	err := writeMuseServers(t.Context(), box, "/s", map[string]sandbox.MCPServer{readable: server, long: server}, nonce)
	if err != nil {
		t.Fatalf("names of 19 and 40 characters: %v", err)
	}
	for _, name := range []string{readable, long} {
		if _, err := box.ReadFile(t.Context(), "/s/"+name+"-"+nonce+".json"); err != nil {
			t.Errorf("the server %s is not written under its name and the run's suffix: %v", name, err)
		}
	}
}

// A KILLED MUSE RUN'S PLUGIN RECORDS COME BACK AS THE HOME HELD THEM: the
// script's remove and install drop a person's reject of the nested hook, which
// the run left out; the clear puts the home's own
// `plugin:crewlet-notes:*` capabilities back from the held settings, the run's
// approvals gone, and leaves every other capability as the file holds it.
//
// Mutation: skip the capabilities at the clear, or replace them all.
func TestAKilledMuseRunsPluginRecordsComeBack(t *testing.T) {
	home := []byte(`{"runtime_capabilities":{"plugin:crewlet-notes:hook:posttooluse-checkouts":{"enabled":false},` +
		`"plugin:other:hook:x":{"enabled":false}}}`)
	settings := map[string]json.RawMessage{"runtime_capabilities": json.RawMessage(
		`{"plugin:crewlet-notes:hook:stop":{"enabled":true},"plugin:other:hook:y":{"enabled":true}}`)}
	if err := museCapabilitiesBack(settings, home, "/h/settings.json"); err != nil {
		t.Fatal(err)
	}
	var got map[string]json.RawMessage
	_ = json.Unmarshal(settings["runtime_capabilities"], &got)
	if want := []string{"plugin:crewlet-notes:hook:posttooluse-checkouts", "plugin:other:hook:y"}; !slices.Equal(
		slices.Sorted(maps.Keys(got)), want) {
		t.Errorf("the capabilities after the clear are %v, want %v", slices.Sorted(maps.Keys(got)), want)
	}
}

// A MUSE COPY IS CHECKED AGAINST EVERY SKILL DIRECTORY MUSE WOULD LIST BESIDE
// IT (measured, rows so1-so6): ~/.config/muse/skills and the start
// directory's three beside ~/.agents/skills (the run's skills, which the
// helper reads itself), and ~/.claude/skills and ~/.codex/skills only where
// the home's settings leave Muse listing another harness's skills, each read
// for the skill directories directly in it, as Muse lists them.
//
// Mutation: drop a directory, walk one deeper, check the foreign ones
// whatever the setting,
// name no listing rule (the helper then reads none of them), or leave the
// tags `bundled` and `plugin` free (rows p2, p5: Muse refuses those names).
func TestAMuseCopyIsCheckedAgainstTheSkillsMuseListsBesideIt(t *testing.T) {
	p := Paths{Home: "/h"}
	for _, foreign := range []bool{true, false} {
		var got []string
		for _, d := range museCheckouts(p, foreign).HomeSkills {
			got = append(got, d.Dir)
			if !d.Recursive || d.checkoutWalk != (checkoutWalk{Every: true, Depth: 1}) {
				t.Errorf("foreign skills %v: %s is read as %+v, want the skill directories directly in it", foreign, d.Dir, d)
			}
		}
		want := []string{"/h/.config/muse/skills", "/h/workspace/.agents/skills",
			"/h/workspace/.claude/skills", "/h/workspace/.codex/skills"}
		if foreign {
			want = append(want, "/h/.claude/skills", "/h/.codex/skills")
		}
		if !slices.Equal(got, want) {
			t.Errorf("foreign skills %v: the copies are checked against %q, want %q", foreign, got, want)
		}
		launch := Muse{}.checkoutHome(p).launchConfig(p, museCheckouts(p, foreign), nil)
		if !strings.Contains(string(launch), `"listedAs":"muse"`) {
			t.Errorf("foreign skills %v: the launch names no Muse listing rule, so no home skill is read: %s", foreign, launch)
		}
		if !strings.Contains(string(launch), `"reserved":["crewlet","bundled","plugin"]`) {
			t.Errorf("foreign skills %v: the launch leaves a tag Muse refuses a skill under free: %s", foreign, launch)
		}
	}
	if rules, skills := museForeignOn([]byte(`{"context":{"foreign_personal_skills":false}}`)); !rules || skills {
		t.Errorf("foreign_personal_skills false read as rules %v, skills %v", rules, skills)
	}
}

// A RUN THAT REINSTALLS THE PLUGIN HOLDS THE SETTINGS A NESTED REJECT IS IN,
// AND ONLY SUCH A RUN: with skill loads alone, and no standing text,
// the reinstall drops a person's reject of the nested hook, so the launch
// holds the home's settings for the script to put back whole; with neither
// notes nor loads the plugin is left alone and nothing is held. Either way the
// hook is left out of the plugin and the skip log is handed the line.
//
// Mutation: hold only where there is standing text, hold for every run, or
// install the hook.
func TestAMuseRunHoldsTheNestedRejectWhereItReinstallsThePlugin(t *testing.T) {
	const settings = `{"schema_version":1,"runtime_capabilities":{"plugin:crewlet-notes:hook:posttooluse-checkouts":` +
		`{"enabled":false}}}`
	for _, loads := range []bool{true, false} {
		box := sandbox.NewFakeSandbox("b")
		box.ExecFunc = func(_ context.Context, cmd string, _ sandbox.ExecOptions) (sandbox.ExecResult, error) {
			if cmd == noteHelperUname {
				return sandbox.ExecResult{Stdout: "Linux x86_64\n"}, nil
			}
			return sandbox.ExecResult{}, nil
		}
		p := PathsFor(box)
		if err := box.WriteFile(t.Context(), p.MuseSettings(), []byte(settings)); err != nil {
			t.Fatal(err)
		}
		req := sandbox.RunRequest{Brief: "x"}
		if loads {
			req.SkillLoads = sandbox.SkillWiring{Server: "crewlet", Tool: "skill_loaded", URL: "http://127.0.0.1:7/mcp/t/skill"}
		}
		if _, err := (Muse{}).WriteConfig(t.Context(), box, req, Session{ID: "s"}, p); err != nil {
			t.Fatalf("loads %v: WriteConfig: %v", loads, err)
		}
		want := ""
		if loads {
			want = settings
		}
		if held, _ := box.ReadFile(t.Context(), p.MuseHeldSettings()); string(held) != want {
			t.Errorf("loads %v: the home's settings were held as %q, want %q", loads, held, want)
		}
		if manifest, _ := box.ReadFile(t.Context(), p.MuseNotesPlugin()+"/.muse-plugin/plugin.json"); strings.Contains(
			string(manifest), "muse-nested") {
			t.Errorf("loads %v: the plugin carries the nested hook the person rejected", loads)
		}
		if launch, _ := box.ReadFile(t.Context(), p.MuseCheckoutLaunch()); !strings.Contains(string(launch),
			`"skipped":["a repository cloned during the run is not handed`) {
			t.Errorf("loads %v: the launch hands the skip log no line: %s", loads, launch)
		}
	}
}

// A MUSE RUN'S REQUESTS ARE ITS SESSION'S TRACES ALONE ([museTraceKind]): an
// appended line of another event is none, and one too long to read counts
// where an end shows its trace, or may hide one where neither does.
//
// Mutation: count every appended line, read the kind off the line's stream
// rather than its event, or count a long line by its type alone, and a row
// goes red.
func TestAMuseRunsRequestsAreItsSessionsTracesAlone(t *testing.T) {
	other := []byte(`{"payload_type":"` + museTraceEvent + `","line":{"stream":{"kind":"` + museTraceKind + `"},` +
		`"payload_type":"runtime.session","payload":{"event":{"kind":"model_completed"}}}}` + "\n")
	if dec := museDecoded(t, append(museTraceLines(2), other...)); dec.Requests() != 2 {
		t.Errorf("two traces and a completion count %d requests, want 2", dec.Requests())
	}
	for _, c := range []struct {
		name                string
		head, tail          string
		requests, undecided int
	}{
		{"a trace at its tail", `{"payload_type":"` + museTraceEvent + `","line":{"payload":{"event":{"base_instructions":"`,
			`"kind":"` + museTraceKind + `"},"kind":"run"}}}`, 1, 0},
		{"no trace at either end", `{"payload_type":"` + museTraceEvent + `","line":{"payload":{"event":{"base_instructions":"`,
			`xxx"}}}}`, 0, 1},
	} {
		dec := &museEvents{}
		dec.Skipped(LongLine{Size: 1 << 30, Bound: maxLineBytes, Head: []byte(c.head), Tail: []byte(c.tail)})
		if dec.Requests() != c.requests || dec.Undecided() != c.undecided {
			t.Errorf("%s: %d requests and %d undecided, want %d and %d", c.name, dec.Requests(), dec.Undecided(),
				c.requests, c.undecided)
		}
	}
}

// EVERY COMPACTION'S SUMMARY IS CHARGED ONCE AND IS NO AGENT STEP: Muse makes
// it outside the run's loop, so `run.usage` and the traces leave it out, and
// its candidate's summary_call_metrics states it; the installed event's
// summarizer_usage repeats it without its cache and is not read. The cap
// counts the traces alone, live and at collection. The fixture's three
// compactions (1.4.25, a stand-in) prompted 11422, 11731 and 11714 tokens,
// 400 cached each, and answered 50 each.
//
// Mutation: leave the candidates out of the script, charge a summary twice,
// or count its provider calls as steps — the case fails.
func TestEveryMuseCompactionSummaryIsChargedOnceAndIsNoStep(t *testing.T) {
	const session = "0b5e0000-0000-4000-8000-000000000036"
	main := "/.local/share/muse/sessions/2026/11/22/" + session + "/session.jsonl"
	p := museScriptHome(t, map[string]string{main: "{}\n"})
	before, after := museTraces(p)
	// The one script's line count at launch, carried to its part after exit.
	mb := strings.TrimSpace(string(runSh(t, "s="+session+"\n"+before+`printf '%s' "$mb"`)))
	if mb != "1" {
		t.Fatalf("the session's lines at launch read %q, want its 1", mb)
	}
	f, err := os.OpenFile(p.Home+main, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.Write(museFixture(t, "compacted.session.jsonl"))
	_ = f.Close()
	// The main loop's own usage, as `run.usage` states it: what the fixture's
	// four answered requests record, which is charged once beside it.
	usage := `{"payload_type":"run.usage","payload":{"models":[{"input_tokens":154362,"cached_tokens":1600,"output_tokens":200}]}}` + "\n"
	stream := append(append([]byte(usage), runSh(t, "s="+session+"\nmb="+mb+"\n"+after)...), museTraceLines(4)...)
	dec := museDecoded(t, stream)
	spent, stated := dec.runSpend()
	charged := spent.on(sandbox.Result{})
	if !stated || charged.InputTokens != 154362+11422+11731+11714 || charged.CacheReadTokens != 1600+3*400 ||
		charged.OutputTokens != 200+3*50 {
		t.Errorf("charged %+v (stated %v), want the loop's usage and each summary's once", charged, stated)
	}
	if got := dec.Requests(); got != 4 {
		t.Errorf("steps = %d, want the 4 traces alone", got)
	}
	// The live count reads the session's lines raw, the installed events among
	// them: none, the fixture holding no trace.
	live := &museTraceCount{}
	for l := range bytes.SplitSeq(bytes.TrimSpace(museFixture(t, "compacted.session.jsonl")), []byte("\n")) {
		live.Line(l)
	}
	if live.requests() != 0 {
		t.Errorf("the live count read %d steps, want none of the 3 summaries", live.requests())
	}
	if gap, why := dec.spendGap(); gap != "" {
		t.Errorf("every summary read marks the run (%q, %q), want unmarked", gap, why)
	}
}

// A COMPACTION WHOSE METRICS DID NOT READ MARKS THE RUN'S SPEND SHORT: its
// candidate names a summary no figure states, so it is not charged, and the
// run says its figure is a lower bound.
//
// Mutation: leave such a candidate unmarked, or mark a candidate whose metrics
// read — the case fails.
func TestAMuseCompactionWithNoMetricsMarksItsRun(t *testing.T) {
	t.Parallel()
	candidate := func(diagnostics string) []byte {
		return []byte(`{"payload_type":"runtime.session","payload":{"event":{"kind":"` + museCandidateKind +
			`","diagnostics":[` + diagnostics + `]}}}`)
	}
	var read museCompactions
	read.line(candidate(`{"reason":"` + museSummaryMetrics + `","message":"{\"provider_calls\":1,\"input_tokens\":5}"}`))
	if read.unread || read.spent.InputTokens != 5 {
		t.Fatalf("a candidate whose metrics read left (unread %v, spent %+v), want read, 5 in", read.unread, read.spent)
	}
	var none museCompactions
	none.line(candidate(`{"reason":"other","message":"x"}`))
	if !none.unread || none.spent != (museUsage{}) {
		t.Fatalf("a candidate with no metrics left (unread %v, spent %+v), want unread, none", none.unread, none.spent)
	}
	dec := &museEvents{compactions: none}
	if gap, why := dec.spendGap(); gap != types.SpendUnknown || why != types.SpendWhyCompactionUnread {
		t.Errorf("a run with an unread compaction and no spend marks (%q, %q), want unknown (%q)", gap, why,
			types.SpendWhyCompactionUnread)
	}
}

// A STOP HOOK COUNTS MUSE'S TRACES BY THIS COUNT'S NEEDLE: the note helper's
// count of a record line past its bound reads the same words off its ends
// (internal/notehelper's museTraceNeedle) as this package's count does, so a
// run's hook and its collection never disagree on what was a request.
//
// Mutation: the helper's needle another event kind's.
func TestAStopHookCountsMusesTracesByThisCountsNeedle(t *testing.T) {
	t.Parallel()
	path := filepath.Join("..", "..", "notehelper", "hookcount.go")
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	var found []string
	ast.Inspect(file, func(n ast.Node) bool {
		spec, ok := n.(*ast.ValueSpec)
		if !ok {
			return true
		}
		for i, name := range spec.Names {
			if name.Name != "museTraceNeedle" || i >= len(spec.Values) {
				continue
			}
			lit, ok := spec.Values[i].(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				t.Fatalf("%s's museTraceNeedle is no string literal, so this test cannot read it", path)
			}
			needle, err := strconv.Unquote(lit.Value)
			if err != nil {
				t.Fatal(err)
			}
			found = append(found, needle)
		}
		return true
	})
	if len(found) != 1 || found[0] != museTraceNeedle {
		t.Errorf("%s counts Muse's traces by %q, this package by %q", path, found, museTraceNeedle)
	}
}
