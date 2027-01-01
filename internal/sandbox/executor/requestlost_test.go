//go:build unix

package executor_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/prereqtest"
	"github.com/crewlet/crewlet/internal/procgroup"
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

// codexRecord is a line of Codex's server log, JSON as the run asks for: a
// record of target saying message, with what more it holds, name and value in
// turn, in its own order (measured on 0.171.0).
func codexRecord(target, message string, more ...any) string {
	var fields []string
	for pair := range slices.Chunk(append([]any{"message", message}, more...), 2) {
		value, _ := json.Marshal(pair[1]) // strings, numbers and bools
		fields = append(fields, fmt.Sprintf("%q:%s", pair[0], value))
	}
	return `{"timestamp":"2026-12-16T18:40:02.718281Z","level":"WARN","fields":{` + strings.Join(fields, ",") + `},"target":"` + target + `"}`
}

// codexRetry is the record of a turn's request Codex's core sends again for err,
// and codexRequest its HTTP client's of one that failed, or was answered.
func codexRetry(err string) string {
	return codexRecord("codex_core::responses_retry", "stream disconnected - retrying sampling request (1/5 in 218ms)...",
		"turn_id", "t_1", "retries", 1, "max_retries", 5, "sampling_error", err)
}

// codexResent is that record as 0.180.0 writes it, of any request, a compaction's
// of its own making too: the kind of its failure and, where the provider answered
// one, its status.
func codexResent(request, kind string, more ...any) string {
	return codexRecord("codex_core::responses_retry", "retrying response stream", append([]any{"turn_id", "t_1", "request", request,
		"retries", 1, "max_retries", 5, "delay", "186ms", "error_kind", kind}, more...)...)
}

func codexRequest(message string, more ...any) string {
	return codexRecord("codex_http_client::client", message,
		append([]any{"method", "POST", "url", "http://127.0.0.1:1/v1/responses"}, more...)...)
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
		"2026-12-16T18:36:22.514Z [WARN] Stream broken off by a cause of next year — retrying streaming (1/10)",
		"2026-12-16T18:36:22.514Z [ERROR] API error (attempt 1/11): API returned an empty or malformed response (HTTP 200) — check for a proxy",
		`2026-12-16T18:36:22.514Z [ERROR] "API error (attempt 1/11): undefined Connection error.\nand its cause"`,
	}, refused: []string{
		`2026-12-16T18:36:21.101Z [ERROR] "API error (attempt 1/11): 502 502 <html>\n2026-12-16T18:36:22.514Z [WARN] Stream connection error (ECONNRESET) — retrying streaming (1/10)\n</html>"`,
		`2026-12-16T18:36:21.101Z [ERROR] "API error (attempt 11/11): undefined Connection error.\nand its cause"`,
		"2026-12-16T18:36:21.101Z [WARN] Mid-stream 529 before content — retrying streaming (1/3)",
		"2026-12-16T21:29:46.893Z [ERROR] API error (attempt 11/11): undefined Connection error.",
		"2026-12-16T21:29:46.893Z [ERROR] API error (attempt 1/11): undefined Request was aborted.",
		"2026-12-16T19:08:05.321Z [ERROR] Streaming idle timeout (byte-level): stream idle: no bytes for 300000ms, aborting stream",
		"2026-12-16T19:08:05.324Z [ERROR] Error streaming, falling back to non-streaming mode: 404 a person's words",
		"2026-12-16T19:03:35.320Z [WARN] Streaming idle warning: no chunks received for 150s",
		`2026-12-16T18:36:21.101Z [ERROR] API error (attempt 1/11): 500 500 {"type":"error","error":{"type":"api_error","message":"a person's words: undefined"}}`,
	}},
	// Codex's server logs its retries where its launch asked it to.
	executor.CodexName: {into: func(p executor.Paths) string {
		return `case ",$RUST_LOG,$LOG_FORMAT," in *,"codex_core::responses_retry=warn,codex_http_client::client[{is_connect}]=debug,codex_core::post_sampling_token_estimate=trace,codex_mcp::rmcp_client=warn,codex_mcp_startup=warn,codex_otel.trace_safe=info",json,*) { printf '\0\n'; cat; } | { ` + appendTo(p.CodexServerLog()) + `; };; esac`
	}, lost: []string{
		codexRetry("stream disconnected before completion: Transport error: network error: error decoding response body"),
		codexRetry("stream disconnected before completion: idle timeout waiting for SSE"),
		codexRecord("codex_core::responses_retry", "remote compaction v2 stream failed; retrying request after delay",
			"turn_id", "t_1", "retries", 1, "max_retries", 5, "compact_error", "stream disconnected before completion: idle timeout waiting for SSE"),
		codexRequest("Request failed", "is_timeout", false, "is_connect", false),
		codexRequest("Request failed", "is_timeout", true, "is_connect", false),
		codexResent("Sampling", "stream"),
		codexResent("LocalCompaction(PreTurn)", "stream"),
		codexResent("RemoteCompactionV2(PreTurn)", "a_kind_of_next_year"),
		codexResent("Sampling", "server_overloaded"), // a 503's, or a reply's own that had begun
	}, refused: []string{
		codexResent("Sampling", "unexpected_status", "http_status_code", 502),
		codexResent("LocalCompaction(PreTurn)", "internal_server_error"),
		codexRecord("codex_core::responses_retry", "stream connection failed; waiting to retry",
			"error", "Connection failed: error sending request", "retry_delay", "5s"),
		codexRetry("We’re currently experiencing high demand, which may cause temporary errors."), // a 500
		codexRetry("unexpected status 500 Internal Server Error: a person's words"),
		codexRecord("codex_core::responses_retry", "remote compaction v2 stream failed; retrying request after delay",
			"turn_id", "t_1", "retries", 1, "max_retries", 5, "compact_error", "unexpected status 500 Internal Server Error: a person's words"),
		codexRequest("Request failed", "is_timeout", false, "is_connect", true),
		codexRequest("Request failed", "is_connect", true, "is_timeout", false), // a later field's false is not its own
		codexRequest("Request completed", "status", "500 Internal Server Error", "headers", `{"x-said": "a person's words"}`),
		codexRecord("codex_core::server", codexRequest("Request failed", "is_timeout", false, "is_connect", false)), // a record that quotes one
		// Another part's records of the same words, naming the retries' parts elsewhere.
		codexRecord("codex_core::server", "Request failed", "method", "POST", "url", "http://127.0.0.1:1/v1/responses",
			"is_timeout", false, "is_connect", false, "by", "codex_http_client::client"),
		codexRecord("codex_core::server", "stream disconnected - retrying sampling request (1/5 in 218ms)...", "by", "codex_core::responses_retry"),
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
		// With a key no release measured writes between each two.
		museRetryHead + `"error_kind":"transport","a":1,"kind":"external_attempt","b":{"c":2},"max_attempts":10,"d":[3],"next_attempt":2}],"phase":"retry_scheduled"},"kind":"status"}}}`,
		museRetryHead + `"error_kind":"model_stream_first_event_timeout","kind":"external_attempt","max_attempts":2,"next_attempt":2,"operation":"retry","system":"turn"}],"phase":"retrying"},"kind":"status"}}}`,
	}, refused: []string{
		museRetryHead + `"error_kind":"transport_connect_unreachable","kind":"external_attempt","max_attempts":10,"next_attempt":2,"operation":"retry","system":"turn"}],"phase":"retrying"},"kind":"status"}}}`,
		museRetryHead + `"error_kind":"server","http_status":500,"kind":"external_attempt","max_attempts":10,"next_attempt":2,"operation":"model.response","system":"meta"}],"phase":"retry_scheduled"},"kind":"status"}}}`,
		museRetryHead + `"error_kind":"server","kind":"external_attempt","max_attempts":10,"next_attempt":2,"z_http":1,"http_status":500}],"phase":"retry_scheduled"},"kind":"status"}}}`,
		museRetryHead + `"error_kind":"stream_succeeded","kind":"external_attempt","max_attempts":10,"operation":"model.response","system":"meta"}],"phase":"stream_succeeded"},"kind":"status"}}}`,
	}},
	// OpenCode's count plugin writes the file itself (TestAnOpenCodeCountPluginMarksALostRequest).
	executor.OpenCodeName: {into: func(p executor.Paths) string { return appendTo(p.OpenCodeRequestLost()) },
		lost: []string{"", "a word of nobody's"}},
	executor.QwenCodeName: {into: func(p executor.Paths) string {
		return ofSession(p) + `d=` + shellword.Quote(p.QwenDir()) + `/projects/-work/chats; mkdir -p "$d" && echo "{}" >> "$d/$s.jsonl" && cat >> "$d/$s$at"`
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

// qwenFailed and qwenStarted are Qwen Code's records of a request of prompt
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
// thread's record and a subagent's alike, Qwen Code's its chat file and the file
// beside it.
//
// Mutation: leave the read out of a runner's script, narrow its pattern to one
// of the lines, let a refused one through, or don't say that Antigravity CLI's log
// told of one, and its row goes red.
func TestARequestAHarnessLostMarksItsRun(t *testing.T) {
	t.Parallel()
	prereqtest.OnPath(t, "ps", "a stand-in reads how it was launched", "install procps")
	for name, row := range lostRows {
		ats := []string{""}
		switch name {
		case executor.MuseName:
			ats = []string{"session.jsonl", "subagent/t1/session.jsonl"}
		case executor.QwenCodeName:
			ats = []string{".jsonl", ".telemetry.json"}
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
					if name == executor.AntigravityCLIName && strings.Count(stream, executor.LostHeardMark) != 1 {
						t.Errorf("the stream doesn't say that the log told of a request sent again:\n%s", stream)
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

// A RETRY CODEX WORDS IN A WAY THIS BUILD HAS NOT MET LEAVES THE SPEND MARKED SHORT,
// as words not read, never whole: its log is read by its form on any release, so a
// form of none known is said. One known beside it says what it says too, and another
// part's record that quotes one says nothing.
//
// Mutation: pass over a retry in no form known, or take any record for one, and a row
// goes red.
func TestACodexRetryInNoFormKnownIsSaid(t *testing.T) {
	t.Parallel()
	prereqtest.OnPath(t, "ps", "a stand-in reads how it was launched", "install procps")
	anew := codexRecord("codex_core::responses_retry", "asking the model once more", "turn_id", "t_1", "cause", "a person's words")
	name := executor.CodexName
	for label, c := range map[string]struct {
		lines []string
		want  types.SpendGapWhy
	}{
		"worded anew":          {[]string{anew}, types.SpendWhyLostUnread},
		"beside one known":     {[]string{anew, codexResent("Sampling", "stream")}, types.SpendWhyRequestLost},
		"beside a refused one": {[]string{codexResent("Sampling", "internal_server_error"), anew}, types.SpendWhyLostUnread},
		"never connected": {[]string{codexRecord("codex_core::responses_retry", "stream connection failed; waiting to retry",
			"error", "Connection failed: a person's words", "retry_delay", "5s")}, ""},
		"quoted by another part":  {[]string{codexRecord("codex_core::server", anew)}, ""},
		"a known one, in a quote": {[]string{codexRecord("codex_core::responses_retry", "asking again", "after", codexResent("Sampling", "stream"))}, types.SpendWhyLostUnread},
	} {
		t.Run(label, func(t *testing.T) {
			t.Parallel()
			runner, b, _ := shellRows[name].box(t)
			p := executor.PathsFor(b)
			scenario := "{ " + lostRows[name].into(p) + "; } <<'LINE'\n" + strings.Join(c.lines, "\n") + "\nLINE\n"
			if err := b.WriteFile(t.Context(), b.Home()+"/scenario.sh", []byte(scenario)); err != nil {
				t.Fatal(err)
			}
			seat := seatEnv()
			seat[shellRows[name].signIn] = "sign-in-placeholder"
			handle, err := runner.Start(t.Context(), b, sandbox.RunRequest{Brief: "begin", Env: launchEnv(t, name, runner, b, seat)})
			if err != nil {
				t.Fatalf("Start: %v", err)
			}
			awaitOver(t, runner, b, handle, time.Minute, "a stand-in writing a few lines takes seconds")
			res, err := runner.Collect(t.Context(), b, handle, queue.NewAnswerBudget(nil))
			if err != nil {
				t.Fatalf("Collect: %v", err)
			}
			if res.SpendGapWhy != c.want {
				t.Errorf("the run is marked %q (%q), want %q", res.SpendGap, res.SpendGapWhy, c.want)
			}
			if stream := boxFile(t, b, p.Result()); strings.Contains(stream, "words") {
				t.Errorf("the stream holds the record's own words:\n%s", stream)
			}
		})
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
// Mutation: drop a logger, take every failed call, name one kind of drop, or
// write the words, and a row goes red.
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
		{"agent.stream_diag", "30", "Stream drop on attempt 1/10 — retrying. subagent_id=sa-0 depth=1 error_type=RemoteProtocolError", true},
		{"agent.stream_diag", "30", "Stream drop on attempt 3/3 — retrying. subagent_id=sa-0 depth=1 error_type=RemoteProtocolError", false},
		{"agent.stream_diag", "30", "Stream drop mid tool-call on attempt 1/3 — retrying. subagent_id=- depth=0 error_type=RemoteProtocolError", true},
		{"agent.stream_diag", "30", "Stream exhausted on attempt 3/3 — retrying. subagent_id=- depth=0 error_type=RemoteProtocolError", false},
		{"agent.stream_diag", "30", "Streaming failed after partial delivery, not retrying: on attempt 1/3", false},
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
	executor.CodexName:          `{"type":"error","message":"Reconnecting... 1/5 (stream disconnected before completion: idle timeout waiting for SSE)"}`,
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
		executor.KimiName: "its driver writes the mark: TestTheKimiDriverMarksALostRequestOfAnyAgent",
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
// Mutation: leave the decoder's answer out of [lostSignsOf], and every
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
// Claude Code's result and Codex's turn stating what they spent, without which
// the run has a gap of its own.
func statedStream(runner string) string {
	return strings.NewReplacer(
		`"result":"done"`, `"result":"done","usage":{"input_tokens":2,"output_tokens":2}`,
		`"payload":{"turn_id":"t",`, `"payload":{"turn_id":"t","turn_token_usage":{"input_tokens":2,"output_tokens":2},`,
	).Replace(requestStreams[runner](2))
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
	signalsDeliverable()
	for _, sig := range []string{"TERM", "INT", "HUP"} {
		p := executor.Paths{Home: t.TempDir()}
		for _, dir := range []string{p.WorkDir(), p.ClaudeConfigDir()} {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		dir := t.TempDir()
		writeStandIn(t, filepath.Join(dir, "claude"), "#!/bin/sh\n[ \"$1\" = --version ] && { echo '2.1.330 (Claude Code)'; exit 0; }\n"+
			claudeLosesOne("kill -"+sig+" 0\nexec sleep 30\n"))
		cmd := exec.Command("sh", scriptFile(t, scriptFor(claude(), sandbox.RunRequest{Brief: "x"}, p, ""))) //nolint:gosec // the script under test
		cmd.Env = []string{"PATH=" + dir + ":" + os.Getenv("PATH"), "HOME=" + p.Home}
		said, err := os.Create(filepath.Join(dir, "said")) //nolint:gosec // the case's own file
		if err != nil {
			t.Fatal(err)
		}
		// Its group is signalled, then what is left of it killed, as a teardown does: a
		// signal that comes between the harness's start and `harness=$!` ends the script
		// alone, and one started in the background has SIGINT ignored.
		procgroup.Set(cmd)
		cmd.Stdout, cmd.Stderr = said, said
		if err = cmd.Start(); err != nil {
			t.Fatal(err)
		}
		err = cmd.Wait()
		_ = procgroup.Kill(cmd.Process.Pid)
		_ = said.Close()
		out, _ := os.ReadFile(said.Name())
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

// A BOX SEALED FOR ANOTHER NODE HOLDS NO LOG OF CLAUDE CODE'S: a run killed outright
// leaves the one it had, and a server's own words may stand in it. The next launch in
// the box it lies in clears it.
//
// Mutation: keep the log in the work directory, or out of the clear, and this goes red.
func TestASealedBoxHoldsNoLogOfClaudeCodes(t *testing.T) {
	t.Parallel()
	local, err := sandbox.NewLocal(sandbox.LocalOptions{Placement: sandbox.Direct, StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	box, _, err := local.CreateProvisioned(t.Context(), sandbox.Spec{TurnID: "t1", Placement: sandbox.Direct}, nil)
	if err != nil {
		t.Fatal(err)
	}
	log, kept := executor.PathsFor(box).ClaudeDebugLog(), executor.PathsFor(box).ClaudeMarks()
	for _, file := range []string{log, kept} {
		if err = box.WriteFile(t.Context(), file, []byte("a server's words\n")); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = local.KeepBox(t.Context(), box.ID(), nil, nil); err != nil {
		t.Fatal(err)
	}
	var sealed bytes.Buffer
	home, err := local.SealBox(t.Context(), box.ID(), &sealed)
	if err != nil {
		t.Fatal(err)
	}
	restored, err := local.RestoreBox(t.Context(), sandbox.Spec{TurnID: "t2", Placement: sandbox.Direct}, nil,
		executorkeep.BoxArchiveRow{Handle: "swe", Turn: "t1", Base: home.Base, BaseKey: home.BaseKey}, bytes.NewReader(sealed.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { restored.Close(t.Context()) })
	at := executor.PathsFor(restored)
	if _, err = os.Stat(at.ClaudeMarks()); err != nil {
		t.Fatalf("the box came back without its work directory, so the case says nothing: %v", err)
	}
	if _, err = os.Stat(at.ClaudeDebugLog()); !os.IsNotExist(err) {
		t.Errorf("the sealed box holds the log (%v)", err)
	}
	if out, err := exec.Command("sh", "-c", executor.PathsFor(box).ClaudeClear()).CombinedOutput(); err != nil { //nolint:gosec // the clear under test
		t.Fatalf("the clear: %v\n%s", err, out)
	}
	if _, err = os.Stat(log); !os.IsNotExist(err) {
		t.Errorf("the next launch's clear leaves the log (%v)", err)
	}
}

// CLAUDE CODE KEEPS ITS LOG ON EVERY RELEASE THAT TAKES THE OPTION, one no list could
// name yet among them: an older one would end at an option it doesn't know. A RUN WITH
// NOTHING TO LOG IS NO LOG LOST: the harness writes no file then.
//
// Mutation: start every release with it, or those of a list alone, or leave the file to
// the harness to make, and a row goes red.
func TestClaudeCodeKeepsItsLogOnEveryReleaseThatTakesIt(t *testing.T) {
	t.Parallel()
	for version, want := range map[string]bool{"2.1.143 (Claude Code)": true, "2.1.358 (Claude Code)": true,
		"2.1.3300 (Claude Code)": true, "2.2.0 (Claude Code)": true, "": true, "2.1.142 (Claude Code)": false, "2.1.71 (Claude Code)": false} {
		p := executor.Paths{Home: t.TempDir()}
		if err := os.MkdirAll(p.WorkDir(), 0o700); err != nil {
			t.Fatal(err)
		}
		args, _ := scriptArgv(t, boxShell{}, scriptFor(claude(), sandbox.RunRequest{Brief: "x"}, p, ""), version)
		if got := strings.Contains(strings.Join(args, " "), "--debug-file "+p.ClaudeDebugLog()); got != want {
			t.Errorf("%q: the log is kept %t, want %t (argv %q)", version, got, want, args)
		}
		if marks, err := os.ReadFile(p.ClaudeMarks()); err != nil || strings.Contains(string(marks), executor.LostUnreadMark) { //nolint:gosec // the case's own file
			t.Errorf("%q: a run with nothing to log left the marks %q (%v), want none of a log not read", version, marks, err)
		}
	}
}

// A LOG THAT CAN'T BE MADE ENDS NO RUN, AND IS SAID: the harness starts without the option,
// and its run says that what it lost wasn't read, on a release that takes one alone.
//
// Mutations, each red: make the file in the script's own shell, or leave its failure unsaid.
func TestAClaudeCodeLogThatCannotBeMadeEndsNoRunAndIsSaid(t *testing.T) {
	t.Parallel()
	for name, inTheWay := range map[string]func(executor.Paths) error{
		"a file in its directory's place": func(p executor.Paths) error { return os.WriteFile(filepath.Dir(p.ClaudeDebugLog()), nil, 0o600) },
		"a directory in its own place":    func(p executor.Paths) error { return os.MkdirAll(p.ClaudeDebugLog(), 0o700) },
	} {
		for _, sh := range boxShells(t) {
			for version, said := range map[string]bool{"2.1.358 (Claude Code)": true, "2.1.142 (Claude Code)": false} {
				t.Run(name+", "+sh.name+", "+version, func(t *testing.T) {
					t.Parallel()
					p := executor.Paths{Home: t.TempDir()}
					if err := errors.Join(os.MkdirAll(p.WorkDir(), 0o700), inTheWay(p)); err != nil {
						t.Fatal(err)
					}
					args, _ := scriptArgv(t, sh, scriptFor(claude(), sandbox.RunRequest{Brief: "x"}, p, ""), version)
					if slices.Contains(args, "--debug-file") {
						t.Errorf("the harness was handed a log that couldn't be made: %q", args)
					}
					marks, err := os.ReadFile(p.ClaudeMarks()) //nolint:gosec // the case's own file
					if err != nil || strings.Contains(string(marks), executor.LostUnreadMark) != said {
						t.Errorf("the marks are %q (%v), want a log not read said %t", marks, err, said)
					}
				})
			}
		}
	}
}

// A CODEX RUN THAT FAILS SAYS ITS SERVER'S LAST WORDS AND NONE OF ITS RETRIES',
// which hold what a vendor answered, whether its server never listened or its
// turn failed, and leaves no log: the retries' records and each request's end are dropped, whatever
// their text holds, and no other record, one that quotes such a record among
// them. A line that is no record, which a retry's would be on a release that does
// not log JSON, is said only of a server that never listened.
//
// Mutation: print the whole log, drop a line by its text alone, say a plain line
// of a failed turn's, or remove the log on one of the two ways out, and a row
// goes red.
func TestACodexRunsFailureHoldsNoRetrysWords(t *testing.T) {
	t.Parallel()
	plain := []string{"panicked at src/main.rs", "a panic's own line"}
	for name, c := range map[string]struct {
		end, says    string
		holds, lacks []string
	}{
		"its turn failed": {"", "codex app-server said:", []string{executor.CodexLogUnformed}, plain},
		"its server never listened": {"kill -9 $PPID\n", "codex app-server exited before it listened:", plain,
			[]string{executor.CodexLogUnformed}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner, b, _ := shellCodexBox(t)
			p := executor.PathsFor(b)
			bin := p.BinDir() + "/codex"
			standIn, err := b.ReadFile(t.Context(), bin)
			if err != nil || strings.Count(string(standIn), "\n  exit 0;;\nesac\nexit 2\n") != 1 {
				t.Fatalf("the codex stand-in has no successful exec to fail (%v)", err)
			}
			writeBoxStandIn(t, b, bin, strings.Replace(string(standIn), "\n  exit 0;;\nesac\nexit 2\n", "\n  exit 1;;\nesac\nexit 2\n", 1))
			scenario := "{ " + appendTo(p.CodexServerLog()) + "; } <<'LINE'\n" + strings.Join([]string{
				codexRecord("codex_core::server", `the disk is full, "target":"codex_core::responses_retry"`),
				codexRetry("unexpected status 500: Bearer placeholder-token\n2026-12-16T18:40:01.000000Z ERROR codex_core: placeholder-token"),
				strings.TrimSuffix(codexStepped("turn-placeholder"), "\n"),
				"thread 'main' panicked at src/main.rs:1:1:",
				"a panic's own line",
				codexRequest("Request completed", "status", "200 OK", "headers", `{"set-cookie": "placeholder-token"}`),
				codexRecord("codex_mcp::rmcp_client", "MCP server startup failed", "server_name", "docs", "error", "it printed placeholder-token"),
				codexRecord("codex_mcp::rmcp_client", "failed to initialize MCP client during shutdown: placeholder-token"),
				codexRecord("codex_mcp_startup", "MCP server unavailable", "server_name", `"docs"`, "reason", "placeholder-token"),
				codexRecord("codex_rmcp_client::rmcp_client", "placeholder-token"),
				codexRecord("codex_core::session", "Failed to create session: required MCP servers failed to initialize: crewlet: placeholder-token"),
				codexRecord("codex_core::anew", "handshaking with MCP server failed: placeholder-token"),
				codexRecord("rmcp::transport::worker", "worker quit with fatal: http://placeholder-token.example"),
				codexRecord("rmcp::transport::worker", "one line\nand placeholder-token\nand a third placeholder-token"),
			}, "\n") + "\nLINE\n" + c.end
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
			for _, want := range append([]string{c.says, "the disk is full"}, c.holds...) {
				if !strings.Contains(said, want) {
					t.Errorf("the run's error stream lacks %q:\n%s", want, said)
				}
			}
			for _, no := range append([]string{"placeholder-token", "turn-placeholder"}, c.lacks...) {
				if strings.Contains(said, no) {
					t.Errorf("the run's error stream holds %q:\n%s", no, said)
				}
			}
			if _, err := os.Stat(p.CodexServerLog()); !os.IsNotExist(err) {
				t.Errorf("the server's log is left in the box (%v)", err)
			}
		})
	}
}

// A RUN ON A RELEASE NOT MEASURED SAYS ITS LOST REQUESTS WERE NOT READ where
// words of its harness tell one from a refusal, whatever they say there; where a
// field does it is read as on any other, and a run with none lost is not short. A
// run charged nothing is none short, and a gap the run has of its own stands, as
// the fixtures of the runners not named have: they make requests and state no
// spend. Every runner's kind is held by [TestEveryRegisteredRunnerSaysALostRequest].
//
// Mutation: take the words of any release, gate a field by it, mark over the
// run's own gap, or mark a run charged nothing, and a row goes red.
func TestARunOnAReleaseNotMeasuredSaysItsLostRequestsWereNotRead(t *testing.T) {
	t.Parallel()
	const lost, unread = types.SpendWhyRequestLost, types.SpendWhyLostUnread
	// What a run says there with no mark, and with its script's.
	elsewhere := map[string][2]types.SpendGapWhy{
		executor.AntigravityCLIName: {"", lost}, executor.ClaudeCodeName: {"", lost},
		executor.CodexName: {"", lost}, executor.CopilotName: {"", lost},
		executor.HermesName: {unread, lost}, executor.MuseName: {"", lost}, executor.PiName: {"", lost},
	}
	chargeNone := []string{executor.HermesName, executor.MuseName, executor.PiName}
	for _, name := range executor.Names() {
		h := harnessOf(t, name)
		marked := func(release, mark string) (types.SpendGap, types.SpendGapWhy) {
			runner, b := reportedRun(t, h, statedStream(name)+"\n"+mark+"\n")
			b.Put(executor.PathsFor(b).SessionRecord(), "id 9a8b7c6d-0000-4000-8000-000000000001\ncontinued no\nwhy \nrelease "+release+"\n")
			res, _ := collectedFrom(t, runner, b, nil)
			return res.SpendGap, res.SpendGapWhy
		}
		measured := executor.LostMeasured(name)
		ownGap, own := marked(measured, "")
		says, whole := elsewhere[name]
		if whole != (ownGap == "") {
			t.Errorf("%s on a release measured, no request lost, is marked %q (%q)", name, ownGap, own)
			continue
		}
		for _, c := range []struct {
			release, mark string
			want          types.SpendGapWhy
		}{
			{measured, executor.LostRequestMark, lost},
			{"99.0.0", "", says[0]},
			{"99.0.0", executor.LostRequestMark, says[1]},
			{"", "", says[0]},
		} {
			wantGap, want := types.SpendCut, c.want
			none := slices.Contains(chargeNone, name)
			switch {
			case ownGap != "":
				wantGap, want = ownGap, own
			case want == "", none && want == unread:
				wantGap, want = "", ""
			case none:
				wantGap = types.SpendUnknown
			}
			if gap, why := marked(c.release, c.mark); gap != wantGap || why != want {
				t.Errorf("%s %q, mark %q: marked %q (%q), want %q (%q)", name, c.release, c.mark, gap, why, wantGap, want)
			}
		}
	}
}

// CLAUDE CODE ON A RELEASE THAT KEEPS NO LOG is short only where its stream cannot
// state every lost request: its sub-agents', which only its log words, one whose
// reply went quiet, the answer to which came without streaming, a compaction's
// summary, a web tool's own and one of a model no line named. The main thread's
// others it states by a field, read there too.
//
// Mutation: gate Claude Code's field by its release, or hold its stream to state
// every lost request, and a row goes red.
func TestClaudeCodeWithNoLogSaysWhatItsStreamCannot(t *testing.T) {
	t.Parallel()
	charged := func(models ...string) string {
		spend := `{"inputTokens":2,"outputTokens":2}`
		return `{"type":"result","subtype":"success","result":"done","usage":{"input_tokens":2,"output_tokens":2},"model_usage_since_last_result":{"` +
			strings.Join(models, `":`+spend+`,"`) + `":` + spend + `}}`
	}
	by := func(model, parent, stop string) string {
		return `{"type":"assistant","parent_tool_use_id":` + parent + `,"message":{"id":"m` + strings.ReplaceAll(stop+parent, `"`, "") + `","model":"` + model + `",` +
			`"stop_reason":` + stop + `,"content":[{"type":"text","text":"hi"}],"usage":{"input_tokens":2,"output_tokens":2}}}`
	}
	const sonnet = "claude-sonnet-4-5"
	answer := func(parent, stop string) string { return by(sonnet, parent, stop) }
	called := func(tool string) string {
		return `{"type":"assistant","parent_tool_use_id":null,"message":{"id":"m1","model":"claude-sonnet-4-5","stop_reason":null,` +
			`"content":[{"type":"tool_use","id":"toolu_2","name":"` + tool + `","input":{}}],"usage":{"input_tokens":2,"output_tokens":2}}}`
	}
	const streamed, unlogged = "null", "2.1.142"
	for name, c := range map[string]struct {
		lines []string // its result's line last, where it names other models than its answer's
		want  types.SpendGapWhy
	}{
		"a model no line named":        {[]string{answer("null", streamed), charged(sonnet, "claude-haiku-4-5")}, types.SpendWhyLostUnread},
		"a model named by its date":    {[]string{by(sonnet+"-20250929", "null", streamed), charged(sonnet)}, ""},
		"an unknown one by its date":   {[]string{by("claude-quartz-9-20300102", "null", streamed), charged("claude-quartz-9[1m]")}, ""},
		"two models, each named":       {[]string{by("claude-haiku-4-5", "null", streamed), answer("null", streamed), charged(sonnet, "claude-haiku-4-5")}, ""},
		"a later minor of its version": {[]string{by("claude-sonnet-5", "null", streamed), charged("claude-sonnet-5", "claude-sonnet-5-1")}, types.SpendWhyLostUnread},
		"its first minor, unnamed":     {[]string{by("claude-sonnet-4-20250514", "null", streamed), charged("claude-sonnet-4-0")}, ""},
		"another of its family":        {[]string{by("claude-sonnet-5", "null", streamed), charged(sonnet)}, types.SpendWhyLostUnread},
		"its main thread alone":        {[]string{answer("null", streamed)}, ""},
		"a request refused": {[]string{`{"type":"system","subtype":"api_retry","attempt":1,"error_status":500}`,
			answer("null", streamed)}, ""},
		"a request lost": {[]string{`{"type":"system","subtype":"api_retry","attempt":1,"error_status":null}`,
			answer("null", streamed)}, types.SpendWhyRequestLost},
		"a sub-agent's requests":        {[]string{answer(`"toolu_1"`, streamed), answer("null", streamed)}, types.SpendWhyLostUnread},
		"a compaction":                  {[]string{`{"type":"system","subtype":"compact_boundary"}`, answer("null", streamed)}, types.SpendWhyLostUnread},
		"a tool that asks a model":      {[]string{called("WebFetch"), answer("null", streamed)}, types.SpendWhyLostUnread},
		"another that asks a model":     {[]string{called("WebSearch"), answer("null", streamed)}, types.SpendWhyLostUnread},
		"a tool that asks none":         {[]string{called("Bash"), answer("null", streamed)}, ""},
		"an answer that did not stream": {[]string{answer("null", `"end_turn"`)}, types.SpendWhyLostUnread},
	} {
		if !strings.HasPrefix(c.lines[len(c.lines)-1], `{"type":"result"`) {
			c.lines = append(c.lines, charged(sonnet))
		}
		runner, b := reportedRun(t, harnessOf(t, executor.ClaudeCodeName), strings.Join(c.lines, "\n")+"\n")
		b.Put(executor.PathsFor(b).SessionRecord(), "id 9a8b7c6d-0000-4000-8000-000000000001\ncontinued no\nwhy \nrelease "+unlogged+"\n")
		wantGap := types.SpendCut
		if c.want == "" {
			wantGap = ""
		}
		if res, _ := collectedFrom(t, runner, b, nil); res.SpendGap != wantGap || res.SpendGapWhy != c.want {
			t.Errorf("%s: marked %q (%q), want %q (%q)", name, res.SpendGap, res.SpendGapWhy, wantGap, c.want)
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

// A BOX'S LOG FILTER A PERSON HIDES FROM THE MODEL'S COMMANDS STAYS HIDDEN:
// Codex lays `set` over what `exclude` took out, so the script hands back only
// what the home's own policy lets through.
//
// Mutation: hand every name back, and the hidden filter is on the command line.
func TestACodexRunHandsBackNoLogFilterItsHomeHides(t *testing.T) {
	t.Parallel()
	runner, b, record := shellCodexBox(t)
	for file, body := range map[string]string{b.Home() + "/scenario.sh": "true\n",
		executor.PathsFor(b).CodexLiveConfig(): "[shell_environment_policy]\nexclude = [\"RUST_*\"]\n"} {
		if err := b.WriteFile(t.Context(), file, []byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	seat := seatEnv()
	seat["CODEX_API_KEY"], seat["RUST_LOG"], seat["LOG_FORMAT"] = "sign-in-placeholder", "trace", "pretty"
	handle, err := runner.Start(t.Context(), b, sandbox.RunRequest{Brief: "begin", Env: launchEnv(t, executor.CodexName, runner, b, seat)})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	awaitOver(t, runner, b, handle, time.Minute, "a stand-in that does nothing takes seconds")
	said := strings.Join(recorded(t, record, "server-argv"), "\n")
	if strings.Contains(said, "shell_environment_policy.set.RUST_LOG") ||
		!strings.Contains(said, `shell_environment_policy.set.LOG_FORMAT="pretty"`) {
		t.Errorf("the server was started with\n%s\nwant the box's format handed back and its hidden filter not", said)
	}
}

// A BOX'S OWN RUST_LOG REACHES THE MODEL'S COMMANDS as it set it, beside the
// filter the run's server logs its retries by, which reaches none of them.
// At any level the box sets, trace included, the server's WebSocket library logs
// its errors alone: at trace it writes the key the run is signed in with.
//
// Mutation: drop the hand-back, the exclusion, or the library's level, and it
// goes red.
func TestACodexRunsLogFilterIsItsServersAlone(t *testing.T) {
	t.Parallel()
	for own, want := range map[string]string{"": "", "trace": `shell_environment_policy.set.RUST_LOG="trace"`,
		`info,a="b\c"`: `shell_environment_policy.set.RUST_LOG="info,a=\"b\\c\""`} {
		runner, b, record := shellCodexBox(t)
		if err := b.WriteFile(t.Context(), b.Home()+"/scenario.sh", []byte("printenv RUST_LOG; printenv LOG_FORMAT\n")); err != nil {
			t.Fatal(err)
		}
		seat := seatEnv()
		seat["CODEX_API_KEY"] = "sign-in-placeholder"
		if own != "" {
			seat["RUST_LOG"], seat["LOG_FORMAT"] = own, "pretty"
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
		if got := strings.Contains(said, `shell_environment_policy.set.LOG_FORMAT="pretty"`); got != (want != "") {
			t.Errorf("RUST_LOG=%q: the box's own format handed back: %t\n%s", own, got, said)
		}
		first := own
		if first == "" {
			first = "error"
		}
		if got := boxFile(t, b, b.Home()+"/observed"); got != first+",tungstenite=error,codex_core::responses_retry=warn,codex_http_client::client[{is_connect}]=debug,codex_core::post_sampling_token_estimate=trace,codex_mcp::rmcp_client=warn,codex_mcp_startup=warn,codex_otel.trace_safe=info\njson\n" {
			t.Errorf("RUST_LOG=%q: the server logs by %q", own, got)
		}
		if excluded := codexShellExcluded(t, codexConfigSeen(t, record)); !slices.Contains(excluded, "RUST_LOG") || !slices.Contains(excluded, "LOG_FORMAT") {
			t.Errorf("the server's filter reaches the model's commands: %v", excluded)
		}
	}
}
