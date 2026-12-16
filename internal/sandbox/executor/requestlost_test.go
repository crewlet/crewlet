//go:build unix

package executor_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/prereqtest"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/shellword"
)

// lostRow is how one runner's harness records, outside its stream, that it lost
// a model request: where a stand-in writes a line as it would (into, the shell
// that reads the line on its input), the lines of one lost, each measured
// against a stand-in vendor that dropped the reply or never gave it, and those
// of one a status refused.
type lostRow struct {
	into          func(p executor.Paths) string
	lost, refused []string
}

// appendTo is the shell that adds its input to the file at path.
func appendTo(path string) string {
	q := shellword.Quote
	return "mkdir -p " + q(filepath.Dir(path)) + " && cat >> " + q(path)
}

// ofSession is the shell that sets s to the session the run's record names.
func ofSession(p executor.Paths) string {
	return "s=$(sed -n 's/^id //p' " + shellword.Quote(p.SessionRecord()) + ")\n"
}

const codexRetryLine = "\x1b[2m2026-12-16T18:40:02.718281Z\x1b[0m \x1b[33m WARN\x1b[0m \x1b[2mcodex_core::responses_retry\x1b[0m\x1b[2m:\x1b[0m " +
	"stream disconnected - retrying sampling request (1/5 in 218ms)... \x1b[3mturn_id\x1b[0m\x1b[2m=\x1b[0mt_1 " +
	"\x1b[3mretries\x1b[0m\x1b[2m=\x1b[0m1 \x1b[3mmax_retries\x1b[0m\x1b[2m=\x1b[0m5 \x1b[3msampling_error\x1b[0m\x1b[2m=\x1b[0m"

// codexRequest is the line Codex's HTTP client logs of a model request that
// ended so, with what it says of it, name and value in turn.
func codexRequest(ended string, said ...string) string {
	line := "\x1b[2m2026-12-16T21:42:33.423978Z\x1b[0m \x1b[34mDEBUG\x1b[0m \x1b[2mcodex_http_client::client\x1b[0m\x1b[2m:\x1b[0m Request " + ended
	for pair := range slices.Chunk(append([]string{"method", "POST", "url", "http://127.0.0.1:1/v1/responses"}, said...), 2) {
		line += " \x1b[3m" + pair[0] + "\x1b[0m\x1b[2m=\x1b[0m" + pair[1]
	}
	return line
}

const museRetryHead = `{"record_type":"event","payload_type":"runtime.session","payload":{"event":{"details":{"facets":[{"attempt":1,`

// lostRows is each runner whose script, or whose own part in the box, says a
// request was lost.
var lostRows = map[string]lostRow{
	executor.AntigravityCLIName: {into: func(p executor.Paths) string { return appendTo(p.AgyLogs() + "/cli-20261216_214005.log") },
		lost: []string{
			`I1216 19:10:44.495593     766 machine_generate.go:598] Run: attempt 1 failed (unexpected EOF), retrying in 4s`,
			`I1216 21:40:06.038153     644 machine_generate.go:598] Run: attempt 1 failed (doRequest: error sending request: Post "http://127.0.0.1:1/v1beta": read tcp 127.0.0.1:2->127.0.0.1:1: read: connection reset by peer), retrying in 4s`,
		}, refused: []string{
			`I1216 21:30:44.932191     772 machine_generate.go:598] Run: attempt 1 failed (Error 429, Message: {"message": "a person's words"}, Status: 429 Too Many Requests, Details: []), retrying in 4s`,
			`I1216 21:40:05.698512     731 machine_generate.go:598] Run: attempt 1 failed (doRequest: error sending request: Post "http://127.0.0.1:1/v1beta": dial tcp 127.0.0.1:1: connect: connection refused), retrying in 4s`,
		}},
	// Claude Code writes the log only where its launch named it, held to warnings.
	executor.ClaudeCodeName: {into: func(executor.Paths) string {
		return `f=$(ps -o args= -p "$PPID" | sed -n 's/.*--debug-file \([^ ]*\).*/\1/p'); [ "$CLAUDE_CODE_DEBUG_LOG_LEVEL" = warn ] && { printf '\0\n'; cat; } >> "$f"`
	}, lost: []string{
		"2026-12-16T18:23:07.370Z [ERROR] API error (attempt 1/11): undefined Request timed out.",
		"2026-12-16T21:26:37.690Z [ERROR] API error (attempt 10/11): undefined Connection error.",
		"2026-12-16T18:36:22.514Z [WARN] Stream connection error (ECONNRESET) — retrying streaming (1/10)",
		"2026-12-16T19:08:05.324Z [ERROR] Error streaming, falling back to non-streaming mode: Stream idle timeout - no chunks received",
	}, refused: []string{
		"2026-12-16T21:29:46.893Z [ERROR] API error (attempt 11/11): undefined Connection error.",
		"2026-12-16T21:29:46.893Z [ERROR] API error (attempt 1/11): undefined Request was aborted.",
		"2026-12-16T19:08:05.321Z [ERROR] Streaming idle timeout (byte-level): stream idle: no bytes for 300000ms, aborting stream",
		"2026-12-16T19:08:05.324Z [ERROR] Error streaming, falling back to non-streaming mode: 404 a person's words",
		"2026-12-16T19:03:35.320Z [WARN] Streaming idle warning: no chunks received for 150s",
		`2026-12-16T18:36:21.101Z [ERROR] API error (attempt 1/11): 500 500 {"type":"error","error":{"type":"api_error","message":"a person's words: undefined"}}`,
	}},
	// Codex's server logs its retries where its launch asked it to.
	executor.CodexName: {into: func(p executor.Paths) string {
		return `case ",$RUST_LOG," in *,codex_core::responses_retry=warn,codex_http_client::client=debug,*) { printf '\0\n'; cat; } | { ` + appendTo(p.CodexServerLog()) + `; };; esac`
	}, lost: []string{
		codexRetryLine + "stream disconnected before completion: Transport error: network error: error decoding response body",
		codexRetryLine + "stream disconnected before completion: idle timeout waiting for SSE",
		codexRequest("failed", "is_timeout", "false", "is_connect", "false"),
		codexRequest("failed", "is_timeout", "true", "is_connect", "false"),
	}, refused: []string{
		codexRetryLine + "unexpected status 500 Internal Server Error: a person's words",
		codexRequest("failed", "is_timeout", "false", "is_connect", "true"),
		codexRequest("completed", "status", "500 Internal Server Error", "headers", `{"x-said": "a person's words"}`),
	}},
	executor.GrokName: {into: func(p executor.Paths) string { return appendTo(p.GrokDaemonLogs() + "/daemon-1-aa.log") },
		lost: []string{
			`warn @anysphere/agent-client:turn-runner: [AGENT_ERROR_DIAGNOSTICS] requestId=r1 originalRequestId=r1 decision=RETRY (countAsServerError=false, countAsTransportError=true) {"willRetry":true,"transportFailureKind":"socket_reset"}`,
			`warn @anysphere/agent-client:turn-runner: [AGENT_ERROR_DIAGNOSTICS] requestId=r1 originalRequestId=r1 decision=RETRY (countAsServerError=true, countAsTransportError=false) {"willRetry":true,"transportFailureKind":"other","errorName":"TypeError"}`,
			`18:22:33.525 INFO  Retrying a model call meta={site: "turn", requestId: "r1", send: 1, step: "retry", delayMs: 234, failure: "transport"}`,
		}, refused: []string{
			`18:09:27.277 INFO  Retrying a model call meta={site: "turn", requestId: "r1", send: 1, step: "retry", delayMs: 2065, failure: "http", status: 500}`,
		}},
	// Hermes's plugin writes the mark itself (TestTheHermesPluginMarksALostRequest).
	executor.HermesName: {into: func(p executor.Paths) string { return appendTo(p.HermesRecord()) },
		lost: []string{executor.LostRequestMark}},
	executor.MuseName: {into: func(p executor.Paths) string {
		return ofSession(p) + `d=` + shellword.Quote(p.MuseSessions()) + `/2026/12/16/$s; mkdir -p "$d/subagent/t1" && echo "{}" >> "$d/session.jsonl" && cat >> "$d/$at"`
	}, lost: []string{
		museRetryHead + `"error_kind":"transport","kind":"external_attempt","max_attempts":10,"next_attempt":2,"operation":"model.response","system":"meta"}],"phase":"retry_scheduled"},"kind":"status"}}}`,
		museRetryHead + `"error_kind":"model_stream_first_event_timeout","kind":"external_attempt","max_attempts":2,"next_attempt":2,"operation":"retry","system":"turn"}],"phase":"retrying"},"kind":"status"}}}`,
	}, refused: []string{
		museRetryHead + `"error_kind":"transport_connect_unreachable","kind":"external_attempt","max_attempts":10,"next_attempt":2,"operation":"retry","system":"turn"}],"phase":"retrying"},"kind":"status"}}}`,
		museRetryHead + `"error_kind":"server","http_status":500,"kind":"external_attempt","max_attempts":10,"next_attempt":2,"operation":"model.response","system":"meta"}],"phase":"retry_scheduled"},"kind":"status"}}}`,
		museRetryHead + `"error_kind":"stream_succeeded","kind":"external_attempt","max_attempts":10,"operation":"model.response","system":"meta"}],"phase":"stream_succeeded"},"kind":"status"}}}`,
	}},
	// OpenCode's count plugin writes the file itself (TestAnOpenCodeCountPluginMarksALostRequest).
	executor.OpenCodeName: {into: func(p executor.Paths) string { return appendTo(p.OpenCodeRequestLost()) },
		lost: []string{"", "a word of nobody's"}},
	executor.QwenCodeName: {into: func(p executor.Paths) string {
		return ofSession(p) + `d=` + shellword.Quote(p.QwenDir()) + `/projects/-work/chats; mkdir -p "$d" && cat >> "$d/$s.jsonl"`
	}, lost: []string{
		qwenFailed("s###1", `"error_message":"Request timeout after 120s. words"`) + "\n" + qwenStarted("s###1"),
		qwenFailed("s#general-purpose-call_5#1", `"error_message":"terminated (cause: UND_ERR_SOCKET: other side closed)"`) + "\n" +
			qwenStarted("s#general-purpose-call_5#1"),
	}, refused: []string{
		// Never sent again, another prompt's request after it, and one the failure followed.
		qwenFailed("s###1", `"error_message":"terminated"`),
		qwenStarted("s###1") + "\n" + qwenFailed("s###1", `"error_message":"terminated"`) + "\n" + qwenStarted("s###2"),
		qwenFailed("s###1", `"error_message":"Connection error. (cause: connect ECONNREFUSED 127.0.0.1:9429)"`) + "\n" + qwenStarted("s###1"),
		qwenFailed("s###1", `"error_message":"500 a person's words","status_code":500`) + "\n" + qwenStarted("s###1"),
		`{"type":"user","message":{"parts":[{"text":"grep for \"event.name\":\"qwen-code.api_error\""}]}}` + "\n" + qwenStarted("s###1"),
	}},
}

// qwenFailed and qwenStarted are the chat file's records of a request of prompt
// that failed, with what more it says of it, and of one started for it.
func qwenFailed(prompt, more string) string {
	return `{"type":"system","subtype":"ui_telemetry","systemPayload":{"uiEvent":{"event.name":"qwen-code.api_error","model":"m","prompt_id":"` +
		prompt + `",` + more + `}}}`
}

func qwenStarted(prompt string) string {
	return `{"type":"system","subtype":"ui_telemetry","systemPayload":{"uiEvent":{"v":1,"kind":"request","promptId":"` + prompt +
		`","phase":"started","event.name":"request_lifecycle"}}}`
}

// A REQUEST A HARNESS LOST AND SENT AGAIN MARKS ITS RUN, where the harness's own
// record is what says so: each runner's whole script runs in a real box, a
// stand-in writing the line where the harness does, and its stream then holds
// the mark once, the run is marked short, and no word of the record is on the
// stream; a request a status refused marks nothing. Muse's are its main
// thread's record and a subagent's alike.
//
// Mutation: leave the read out of a runner's script, narrow its pattern to one
// of the lines, or let a refused one through, and its row goes red.
func TestARequestAHarnessLostMarksItsRun(t *testing.T) {
	t.Parallel()
	prereqtest.OnPath(t, "ps", "a stand-in reads how it was launched", "install procps")
	for name, row := range lostRows {
		ats := []string{""}
		if name == executor.MuseName {
			ats = []string{"session.jsonl", "subagent/t1/session.jsonl"}
		}
		for _, at := range ats {
			for i, line := range append(append([]string{}, row.lost...), row.refused...) {
				lost := i < len(row.lost)
				t.Run(strings.Join([]string{name, at, line[:min(len(line), 90)]}, "/"), func(t *testing.T) {
					t.Parallel()
					runner, b, _ := shellRows[name].box(t)
					p := executor.PathsFor(b)
					scenario := "at=" + shellword.Quote(at) + "\n{ " + row.into(p) + "; } <<'LINE'\n" + line + "\nLINE\n"
					if err := b.WriteFile(t.Context(), b.Home()+"/scenario.sh", []byte(scenario)); err != nil {
						t.Fatal(err)
					}
					seat := seatEnv()
					seat[shellRows[name].signIn] = "sign-in-placeholder"
					handle, err := runner.Start(t.Context(), b, sandbox.RunRequest{Brief: "begin", Env: launchEnv(t, name, runner, b, seat)})
					if err != nil {
						t.Fatalf("Start: %v", err)
					}
					awaitOver(t, runner, b, handle, time.Minute, "a stand-in writing one line takes seconds")
					if said := boxFile(t, b, b.Home()+"/observed.err"); said != "" {
						t.Fatalf("the stand-in could not write its line: %s", said)
					}
					at := p.Result()
					if name == executor.ClaudeCodeName {
						at = p.Stream()
					}
					stream := boxFile(t, b, at)
					marks := strings.Count(stream, executor.LostRequestMark)
					if lost && marks != 1 || !lost && marks != 0 {
						t.Errorf("the stream holds the mark %d times, for a request lost: %v:\n%s", marks, lost, stream)
					}
					if strings.Contains(stream, "words") {
						t.Errorf("the stream holds the record's own words:\n%s", stream)
					}
					for _, kept := range []string{p.ClaudeDebugLog(), p.CodexServerLog()} {
						if _, err := os.Stat(kept); err == nil {
							t.Errorf("%s is left in the box", kept)
						}
					}
					res, err := runner.Collect(t.Context(), b, handle, queue.NewAnswerBudget(nil))
					if err != nil {
						t.Fatalf("Collect: %v", err)
					}
					if got := res.SpendGapWhy == types.SpendWhyRequestLost; lost && res.SpendGap == "" || !lost && got {
						t.Errorf("the run is marked %q (%q), for a request lost: %v", res.SpendGap, res.SpendGapWhy, lost)
					}
				})
			}
		}
	}
}

// THE COUNT PLUGIN MARKS A REQUEST OPENCODE LOST, any session's, in the file its
// options name, and none a status refused: a reply cut off names the 200 it
// began with, one that never began names none (measured on 2.3.2).
//
// Mutation: take any retry, or only one with no status, and a row goes red.
func TestAnOpenCodeCountPluginMarksALostRequest(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		event string
		lost  bool
	}{
		{`{"type":"session.retry.scheduled","data":{"sessionID":"ses_sub","error":{"type":"provider.transport","message":"terminated","status":200}}}`, true},
		{`{"type":"session.retry.scheduled","data":{"sessionID":"ses_a","error":{"type":"provider.transport","message":"Timed out waiting for response headers"}}}`, true},
		{`{"type":"session.retry.scheduled","data":{"sessionID":"ses_a","error":{"type":"provider.internal","message":"m","status":500}}}`, false},
		{`{"type":"session.retry.scheduled","data":{"sessionID":"ses_a","error":{"type":"provider.transport","message":"ECONNREFUSED: Unable to connect. Is the computer able to access the url?"}}}`, false},
		{`{"type":"session.retry.scheduled","data":{"sessionID":"ses_a","error":{"type":"provider.transport","message":"Can't reach vendor.invalid. Check the network connection. (getaddrinfo ENOTFOUND vendor.invalid)"}}}`, false},
		{`{"type":"session.retry.scheduled","data":{"sessionID":"ses_a","error":{"type":"provider.transport","message":"ECONNRESET: The socket connection was closed unexpectedly."}}}`, true},
		{`{"type":"session.usage.updated","data":{"sessionID":"ses_a"}}`, false},
	} {
		dir := t.TempDir()
		options, _ := json.Marshal(map[string]any{"file": filepath.Join(dir, "count.json"), "lost": filepath.Join(dir, "lost"), "capped": false})
		probeCount(t, string(options), "["+c.event+"]")
		mark, err := os.ReadFile(filepath.Join(dir, "lost"))
		if (err == nil) != c.lost || len(mark) > 0 {
			t.Errorf("the plugin marked %v (%q), want %v, for %s", err == nil, mark, c.lost, c.event)
		}
	}
}

// hermesLostProbe loads the plugin as Hermes does, with the run's settings, then
// logs argv's logger and words as Hermes would.
const hermesLostProbe = `import importlib.util, logging, sys
spec = importlib.util.spec_from_file_location("crewlet_plugin", sys.argv[1])
plugin = importlib.util.module_from_spec(spec)
spec.loader.exec_module(plugin)
class Ctx:
    def register_hook(self, *args, **kwargs):
        pass
plugin.register(Ctx())
logging.getLogger(sys.argv[2]).log(int(sys.argv[3]), "%s", sys.argv[4])
`

// THE PLUGIN MARKS A REQUEST HERMES LOST, in the record of the run's responses
// and with none of the warning's words: a reply dropped part-way, and a call
// whose connection failed; a status error, on either logger, marks nothing.
//
// Mutation: drop a logger, take every failed call, or write the words, and a
// row goes red.
func TestTheHermesPluginMarksALostRequest(t *testing.T) {
	t.Parallel()
	python := prereqtest.OnPath(t, "python3", "Hermes's plugin runs on it", "install python3")
	plugin, err := filepath.Abs("hermes_plugin.py")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		logger, level, words string
		lost                 bool
	}{
		{"agent.stream_diag", "30", "Stream drop on attempt 1/3 — retrying. subagent_id=sa-0 depth=1 error_type=RemoteProtocolError", true},
		{"agent.conversation_loop", "30", "API call failed (attempt 1/3) error_type=APIConnectionError thread=t provider=p summary=Connection error.", true},
		{"agent.conversation_loop", "30", "API call failed (attempt 1/3) error_type=APITimeoutError thread=t provider=p summary=Request timed out.", true},
		{"agent.conversation_loop", "30", "API call failed (attempt 1/3) error_type=InternalServerError thread=t provider=p summary=HTTP 500: Connection words", false},
		{"agent.conversation_loop", "30", "Retrying API call in 2.8s (attempt 1/3) error=Connection error.", false},
		{"agent.conversation_loop", "30", "API call failed (attempt 3/3) error_type=APIConnectionError thread=t provider=p summary=Connection error.", false},
		{"agent.conversation_loop", "30", "API call failed (attempt 1/3) error_type=ConnectTimeout thread=t provider=p summary=timed out", false},
		{"agent.conversation_loop", "30", "API call failed (attempt 1/3) error_type=PoolTimeout thread=t provider=p summary=timed out", false},
		{"agent.conversation_loop", "30", "API call failed (attempt 1/3) error_type=RateLimitError thread=t summary=HTTP 429: (attempt 1/3) error_type=ReadTimeout", false},
		{"agent.conversation_loop.retries", "30", "Another warning of Hermes's", false},
		{"agent.stream_diag", "30", "Another warning of Hermes's", false},
		{"agent.conversation_loop", "20", "API call #2: model=m in=5 out=1", false},
		{"agent.chat_completion_helpers", "40", "Streaming failed before delivery: Error code: 500", false},
	} {
		dir := t.TempDir()
		record, settings := filepath.Join(dir, "record.jsonl"), filepath.Join(dir, "settings.json")
		raw, _ := json.Marshal(map[string]string{"record": record})
		if err := os.WriteFile(settings, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(t.Context(), python, "-I", "-c", hermesLostProbe, plugin, c.logger, c.level, c.words) //nolint:gosec // the probe under test
		cmd.Env = append(os.Environ(), "CREWLET_HERMES_PLUGIN="+settings, "PYTHONDONTWRITEBYTECODE=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("the plugin: %v\n%s", err, out)
		}
		want := ""
		if c.lost {
			want = executor.LostRequestMark + "\n"
		}
		if got, _ := os.ReadFile(record); string(got) != want {
			t.Errorf("the record holds %q after %q on %s, want %q", got, c.words, c.logger, want)
		}
	}
}

// lostOnStream is, for each runner whose stream says it lost a request, a line
// that does (TestAStreamThatSaysARequestWasLostMarksItsRun has every one).
var lostOnStream = map[string]string{
	executor.AntigravityCLIName: `{"event":"step_update","step_update":{"step_index":90,"state":"ERROR","step_type":"agent_response","usage":{"input_tokens":5002,"output_tokens":0}}}`,
	executor.ClaudeCodeName:     `{"type":"system","subtype":"api_retry","attempt":1,"max_retries":10,"retry_delay_ms":507,"error_status":null,"error":"unknown"}`,
	executor.CopilotName:        `{"type":"model.call_failure","data":{"failureKind":"transport","errorMessage":"unexpected EOF"}}`,
	executor.PiName:             `{"type":"auto_retry_start","attempt":1,"maxAttempts":3,"delayMs":2000,"errorMessage":"terminated: other side closed (UND_ERR_SOCKET)"}`,
}

// EVERY REGISTERED RUNNER'S LOST REQUEST IS DRIVEN HERE, through its whole
// script or its collection, so a new runner cannot only declare how it says one.
//
// Mutation: register a runner with no row, and it goes red.
func TestEveryRegisteredRunnersLostRequestIsDriven(t *testing.T) {
	t.Parallel()
	elsewhere := map[string]string{
		executor.KimiName:      "its driver writes the mark: TestTheKimiDriverMarksALostRequestOfAnyAgent",
		executor.GeminiCLIName: "its support is being removed, and what it says of a lost request was not measured",
	}
	for _, name := range executor.Names() {
		_, script := lostRows[name]
		_, stream := lostOnStream[name]
		if !script && !stream && elsewhere[name] == "" {
			t.Errorf("no test drives a request %s lost: add its row to lostRows or lostOnStream", name)
		}
	}
}

// A STREAM'S LOST REQUEST MARKS THE RUN COLLECTED FROM IT, and nothing else of
// the run, for every runner whose stream says it.
//
// Mutation: hand [recordMarks.lostWhy] false for the decoder's answer, and every
// row goes red.
func TestAStreamsLostRequestMarksTheRunCollected(t *testing.T) {
	t.Parallel()
	for name, line := range lostOnStream {
		h := harnessOf(t, name)
		whole := statedStream(name)
		first := strings.IndexByte(whole, '\n') + 1
		runner, b := reportedRun(t, h, whole[:first]+line+"\n"+whole[first:])
		res, _ := collectedFrom(t, runner, b, nil)
		if res.SpendGap == "" || res.SpendGapWhy != types.SpendWhyRequestLost {
			t.Errorf("%s: marked %q (%q), want %q", name, res.SpendGap, res.SpendGapWhy, types.SpendWhyRequestLost)
		}
		if !res.Success {
			t.Errorf("%s: the run failed: %s", name, res.Error)
		}
	}
}

// harnessOf is the registered harness named name.
func harnessOf(t *testing.T, name string) executor.Harness {
	t.Helper()
	for _, h := range executor.Registered() {
		if h.Name() == name {
			return h
		}
	}
	t.Fatalf("no runner is named %s", name)
	return nil
}

// statedStream is runner's stream of a run of two requests ([requestStreams]),
// Claude Code's result stating what it spent, without which the run has a gap of
// its own.
func statedStream(runner string) string {
	return strings.Replace(requestStreams[runner](2), `"result":"done"`, `"result":"done","usage":{"input_tokens":2,"output_tokens":2}`, 1)
}

// A MARK NEVER REPLACES A RUN'S RESULT, for every runner: with the mark after the
// harness's last line, a run collects what it does without, but for the mark's
// own gap, whether its result was copied to a file of its own or the copy was
// lost and the stream's last line stands in.
//
// Mutation: note the stream's last line before the marks are taken, and Claude
// Code's row without its copy goes red.
func TestAMarkNeverReplacesARunsResult(t *testing.T) {
	t.Parallel()
	for _, h := range executor.Registered() {
		t.Run(h.Name(), func(t *testing.T) {
			t.Parallel()
			whole := statedStream(h.Name())
			// reported has no findings, which would stand for the result's own words.
			reported := func(stream string) (*executor.Runner, *sandbox.FakeSandbox) {
				runner, b := reportedRun(t, h, stream)
				b.Put(executor.PathsFor(b).Findings(), "")
				return runner, b
			}
			runner, b := reported(whole)
			want, _ := collectedFrom(t, runner, b, nil)
			out := h.Output(executor.PathsFor(b))
			if out.Result != "" && out.Result != out.Stdout && !want.Success {
				t.Fatalf("the run failed without a mark: %s", want.Error)
			}
			want.SpendGap, want.SpendGapWhy = "", ""
			last := whole[strings.LastIndexByte(whole, '\n')+1:]
			for _, copied := range []string{last, ""} {
				runner, b := reported(whole + "\n" + executor.LostRequestMark + "\n")
				if out.Result != "" && out.Result != out.Stdout {
					b.Put(out.Result, copied)
				} else if copied == "" {
					continue // its stream is its result
				}
				got, _ := collectedFrom(t, runner, b, nil)
				if got.SpendGap == "" || got.SpendGapWhy == "" {
					t.Errorf("copied %t: the mark left no gap", copied != "")
				}
				got.SpendGap, got.SpendGapWhy = "", ""
				if !reflect.DeepEqual(got, want) {
					t.Errorf("copied %t: the run collects\n%+v\nwant\n%+v", copied != "", got, want)
				}
			}
		})
	}
}

// claudeLosesOne is the body of a stand-in `claude` that answers, having lost a
// request its debug log alone says, then runs end.
func claudeLosesOne(end string) string {
	return `while [ "$#" -gt 0 ] && [ "$1" != --debug-file ]; do shift; done
echo '2026-12-16T18:36:22.514Z [WARN] Stream connection error (ECONNRESET) — retrying streaming (1/10)' >> "$2"
echo '{"type":"assistant","message":{"id":"msg_1","role":"assistant","content":[{"type":"text","text":"step"}],"usage":{"input_tokens":5,"output_tokens":1}}}'
echo '{"type":"result","subtype":"success","is_error":false,"result":"the answer","usage":{"input_tokens":5,"output_tokens":1}}'
` + end
}

// A CLAUDE CODE RUN THAT LOST A REQUEST KEEPS ITS RESULT, through its whole
// script and wrapper: it succeeds with its answer and is marked short; and one
// its bridge's guard refused a call of still fails as refused, marked too.
//
// Mutation: print the mark on the script's own output, and both rows go red.
func TestAClaudeCodeRunThatLostARequestKeepsItsResult(t *testing.T) {
	t.Parallel()
	for _, refused := range []bool{false, true} {
		runner, b := realBox(t)
		p := executor.PathsFor(b)
		end := ""
		if refused {
			end = "echo 'agent shadow' > " + shellword.Quote(p.ClaudeUnbridged())
		}
		installClaude(t, b, claudeLosesOne(end))
		handle, err := runner.Start(t.Context(), b, sandbox.RunRequest{Brief: "begin", MCPServers: map[string]sandbox.MCPServer{
			"crewlet-bridge": {Name: "crewlet-bridge", Transport: sandbox.TransportHTTP,
				URL: "http://127.0.0.1:7/mcp/" + bridgeToken, AlwaysLoaded: true}}})
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		awaitOver(t, runner, b, handle, time.Minute, "a stand-in answering at once takes seconds")
		res, err := runner.Collect(t.Context(), b, handle, queue.NewAnswerBudget(nil))
		if err != nil {
			t.Fatalf("Collect: %v", err)
		}
		if res.Success == refused || !refused && res.Text != "the answer" ||
			refused && !strings.Contains(res.Error, "the run's guard refused it") {
			t.Errorf("refused %t: success %t, text %q, error %q", refused, res.Success, res.Text, res.Error)
		}
		if res.SpendGapWhy != types.SpendWhyRequestLost {
			t.Errorf("refused %t: marked %q (%q), want a lost request", refused, res.SpendGap, res.SpendGapWhy)
		}
	}
}

// A TEARDOWN READS AND REMOVES CLAUDE CODE'S LOG AS AN END DOES, so what it says
// of the run's requests is never left in the box.
//
// Mutation: leave the read out of a signal's trap, and its row goes red.
func TestATeardownReadsAndRemovesClaudeCodesLog(t *testing.T) {
	t.Parallel()
	for _, sig := range []string{"TERM", "INT", "HUP"} {
		p := executor.Paths{Home: t.TempDir()}
		for _, dir := range []string{p.WorkDir(), p.ClaudeConfigDir()} {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		dir := t.TempDir()
		writeStandIn(t, filepath.Join(dir, "claude"), "#!/bin/sh\n[ \"$1\" = --version ] && { echo '2.1.330 (Claude Code)'; exit 0; }\n"+
			claudeLosesOne("kill -"+sig+" \"$PPID\"\nexec sleep 30\n"))
		cmd := exec.Command("sh", "-c", scriptOf(t, commandOf(claude(), sandbox.RunRequest{Brief: "x"}, p, ""))) //nolint:gosec // the script under test
		cmd.Env = []string{"PATH=" + dir + ":" + os.Getenv("PATH"), "HOME=" + p.Home}
		out, err := cmd.CombinedOutput()
		if code := cmd.ProcessState.ExitCode(); code < 129 {
			t.Fatalf("%s: the script exited %d (%v):\n%s", sig, code, err, out)
		}
		if marks, _ := os.ReadFile(p.ClaudeMarks()); !strings.Contains(string(marks), executor.LostRequestMark) { //nolint:gosec // the case's own file
			t.Errorf("%s: the marks hold %q", sig, marks)
		}
		if _, err := os.Stat(p.ClaudeDebugLog()); !os.IsNotExist(err) {
			t.Errorf("%s: the log is left in the box (%v)", sig, err)
		}
	}
}

// CLAUDE CODE KEEPS ITS LOG ONLY ON A RELEASE IT WAS MEASURED ON: another's may
// hold a request's own text, or word a lost one otherwise.
//
// Mutation: gate on a floor, or start every release with it, and a row goes red.
func TestClaudeCodeKeepsItsLogOnAMeasuredReleaseAlone(t *testing.T) {
	t.Parallel()
	for version, want := range map[string]bool{"2.1.310 (Claude Code)": true, "2.1.330 (Claude Code)": true,
		"2.1.311 (Claude Code)": false, "2.1.3300 (Claude Code)": false, "2.1.71 (Claude Code)": false, "2.2.0 (Claude Code)": false, "": false} {
		p := executor.Paths{Home: t.TempDir()}
		if err := os.MkdirAll(p.WorkDir(), 0o700); err != nil {
			t.Fatal(err)
		}
		args, _ := scriptArgv(t, boxShell{}, scriptOf(t, commandOf(claude(), sandbox.RunRequest{Brief: "x"}, p, "")), version)
		if got := strings.Contains(strings.Join(args, " "), "--debug-file "+p.ClaudeDebugLog()); got != want {
			t.Errorf("%q: the log is kept %t, want %t (argv %q)", version, got, want, args)
		}
	}
}

// A FAILED CODEX RUN'S ERROR STREAM HOLDS ITS SERVER'S LAST WORDS, AND NONE OF
// ITS RETRIES', which hold what a vendor answered.
//
// Mutation: remove the log before the run's failure is said, or keep its retry
// lines, and it goes red.
func TestAFailedCodexRunSaysItsServersWordsWithoutItsRetries(t *testing.T) {
	t.Parallel()
	runner, b, _ := shellCodexBox(t)
	p := executor.PathsFor(b)
	bin := p.BinDir() + "/codex"
	standIn, err := b.ReadFile(t.Context(), bin)
	if err != nil || strings.Count(string(standIn), "\n  exit 0;;\nesac\nexit 2\n") != 1 {
		t.Fatalf("the codex stand-in has no successful exec to fail (%v)", err)
	}
	writeBoxStandIn(t, b, bin, strings.Replace(string(standIn), "\n  exit 0;;\nesac\nexit 2\n", "\n  exit 1;;\nesac\nexit 2\n", 1))
	scenario := "{ " + appendTo(p.CodexServerLog()) + "; } <<'LINE'\n" +
		"\x1b[2m2026-12-16T18:40:01.000000Z\x1b[0m \x1b[31mERROR\x1b[0m \x1b[2mcodex_core::server\x1b[0m\x1b[2m:\x1b[0m the disk is full\n" +
		codexRetryLine + "unexpected status 500: Bearer placeholder-token\nand a second line, placeholder-token\n" +
		codexRequest("completed", "status", "200 OK", "headers", `{"set-cookie": "placeholder-token"}`) + "\nLINE\n"
	if err := b.WriteFile(t.Context(), b.Home()+"/scenario.sh", []byte(scenario)); err != nil {
		t.Fatal(err)
	}
	seat := seatEnv()
	seat["CODEX_API_KEY"] = "sign-in-placeholder"
	handle, err := runner.Start(t.Context(), b, sandbox.RunRequest{Brief: "begin", Env: launchEnv(t, executor.CodexName, runner, b, seat)})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	awaitOver(t, runner, b, handle, time.Minute, "a stand-in failing at once takes seconds")
	said := boxFile(t, b, p.Err())
	if !strings.Contains(said, "codex app-server said:") || !strings.Contains(said, "the disk is full") {
		t.Errorf("the run's error stream lacks its server's words:\n%s", said)
	}
	if strings.Contains(said, "placeholder-token") {
		t.Errorf("the run's error stream holds a retry's words:\n%s", said)
	}
	for _, left := range []string{p.CodexServerLog(), p.CodexServerLog() + ".said"} {
		if _, err := os.Stat(left); !os.IsNotExist(err) {
			t.Errorf("%s is left in the box (%v)", left, err)
		}
	}
}

// A LOG AN EARLIER RUN LEFT MARKS NO LATER RUN: Antigravity CLI writes one a
// process, and a run's script reads those made since it launched.
//
// Mutation: read every log there, and it goes red.
func TestAnEarlierAntigravityRunsLogMarksNoLaterRun(t *testing.T) {
	t.Parallel()
	const name = executor.AntigravityCLIName
	runner, b, _ := shellRows[name].box(t)
	p := executor.PathsFor(b)
	if err := b.WriteFile(t.Context(), p.AgyLogs()+"/cli-20261216_214005.log", []byte(lostRows[name].lost[0]+"\n")); err != nil {
		t.Fatal(err)
	}
	if err := b.WriteFile(t.Context(), b.Home()+"/scenario.sh", []byte("true\n")); err != nil {
		t.Fatal(err)
	}
	seat := seatEnv()
	seat[shellRows[name].signIn] = "sign-in-placeholder"
	handle, err := runner.Start(t.Context(), b, sandbox.RunRequest{Brief: "begin", Env: launchEnv(t, name, runner, b, seat)})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	awaitOver(t, runner, b, handle, time.Minute, "a stand-in that does nothing takes seconds")
	if stream := boxFile(t, b, p.Result()); strings.Contains(stream, executor.LostRequestMark) {
		t.Errorf("the run is marked by an earlier one's log:\n%s", stream)
	}
}

// A BOX'S OWN RUST_LOG REACHES THE MODEL'S COMMANDS as it set it, beside the
// filter the run's server logs its retries by, which reaches none of them.
//
// Mutation: drop the hand-back, or the exclusion, and it goes red.
func TestACodexRunsLogFilterIsItsServersAlone(t *testing.T) {
	t.Parallel()
	for own, want := range map[string]string{"": "", `info,a="b\c"`: `shell_environment_policy.set.RUST_LOG="info,a=\"b\\c\""`} {
		runner, b, record := shellCodexBox(t)
		if err := b.WriteFile(t.Context(), b.Home()+"/scenario.sh", []byte("printenv RUST_LOG\n")); err != nil {
			t.Fatal(err)
		}
		seat := seatEnv()
		seat["CODEX_API_KEY"] = "sign-in-placeholder"
		if own != "" {
			seat["RUST_LOG"] = own
		}
		handle, err := runner.Start(t.Context(), b, sandbox.RunRequest{Brief: "begin", Env: launchEnv(t, executor.CodexName, runner, b, seat)})
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		awaitOver(t, runner, b, handle, time.Minute, "a stand-in printing a variable takes seconds")
		argv := recorded(t, record, "server-argv")
		said := strings.Join(argv, "\n")
		if got := strings.Contains(said, "shell_environment_policy.set.RUST_LOG"); got != (want != "") || !strings.Contains(said, want) {
			t.Errorf("RUST_LOG=%q: the server was started with\n%s\nwant %q", own, said, want)
		}
		first := own
		if first == "" {
			first = "error"
		}
		if got := boxFile(t, b, b.Home()+"/observed"); got != first+",codex_core::responses_retry=warn,codex_http_client::client=debug\n" {
			t.Errorf("RUST_LOG=%q: the server logs by %q", own, got)
		}
		if excluded := codexShellExcluded(t, argv); !strings.Contains(strings.Join(excluded, " "), "RUST_LOG") {
			t.Errorf("the server's filter reaches the model's commands: %v", excluded)
		}
	}
}
