//go:build unix

package executor_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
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

const museRetryHead = `{"record_type":"event","payload_type":"runtime.session","payload":{"event":{"details":{"facets":[{"attempt":1,`

// lostRows is each runner whose script, or whose own part in the box, says a
// request was lost.
var lostRows = map[string]lostRow{
	// Claude Code writes the log only where its launch named it, held to warnings.
	executor.ClaudeCodeName: {into: func(executor.Paths) string {
		return `f=$(ps -o args= -p "$PPID" | sed -n 's/.*--debug-file \([^ ]*\).*/\1/p'); [ "$CLAUDE_CODE_DEBUG_LOG_LEVEL" = warn ] && cat >> "$f"`
	}, lost: []string{
		"2026-12-16T18:23:07.370Z [ERROR] API error (attempt 1/11): undefined Request timed out.",
		"2026-12-16T18:36:22.514Z [WARN] Stream connection error (ECONNRESET) — retrying streaming (1/10)",
		"2026-12-16T19:08:05.321Z [ERROR] Streaming idle timeout (byte-level): stream idle: no bytes for 300000ms, aborting stream",
		"2026-12-16T19:08:05.324Z [ERROR] Error streaming, falling back to non-streaming mode: Stream idle timeout - no chunks received",
	}, refused: []string{
		"2026-12-16T19:08:05.324Z [ERROR] Error streaming, falling back to non-streaming mode: 404 a person's words",
		"2026-12-16T19:03:35.320Z [WARN] Streaming idle warning: no chunks received for 150s",
		`2026-12-16T18:36:21.101Z [ERROR] API error (attempt 1/11): 500 500 {"type":"error","error":{"type":"api_error","message":"a person's words: undefined"}}`,
	}},
	// Codex's server logs its retries where its launch asked it to.
	executor.CodexName: {into: func(p executor.Paths) string {
		return `case ",$RUST_LOG," in *,codex_core::responses_retry=warn,*) ` + appendTo(p.CodexServerLog()) + `;; esac`
	}, lost: []string{
		codexRetryLine + "stream disconnected before completion: Transport error: network error: error decoding response body",
		codexRetryLine + "stream disconnected before completion: idle timeout waiting for SSE",
	}, refused: []string{codexRetryLine + "unexpected status 500 Internal Server Error: a person's words"}},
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
		museRetryHead + `"error_kind":"server","http_status":500,"kind":"external_attempt","max_attempts":10,"next_attempt":2,"operation":"model.response","system":"meta"}],"phase":"retry_scheduled"},"kind":"status"}}}`,
		museRetryHead + `"error_kind":"stream_succeeded","kind":"external_attempt","max_attempts":10,"operation":"model.response","system":"meta"}],"phase":"stream_succeeded"},"kind":"status"}}}`,
	}},
	// OpenCode's count plugin writes the file itself (TestAnOpenCodeCountPluginMarksALostRequest).
	executor.OpenCodeName: {into: func(p executor.Paths) string { return appendTo(p.OpenCodeRequestLost()) },
		lost: []string{"", "a word of nobody's"}},
	executor.QwenCodeName: {into: func(p executor.Paths) string {
		return ofSession(p) + `d=` + shellword.Quote(p.QwenDir()) + `/projects/-work/chats; mkdir -p "$d" && cat >> "$d/$s.jsonl"`
	}, lost: []string{
		`{"type":"system","subtype":"ui_telemetry","systemPayload":{"uiEvent":{"event.name":"qwen-code.api_error","model":"m","duration_ms":120049,"error_message":"Request timeout after 120s."}}}`,
		`{"type":"system","subtype":"ui_telemetry","systemPayload":{"uiEvent":{"event.name":"qwen-code.api_error","model":"m","subagent_id":"a","error_message":"terminated"}}}`,
	}, refused: []string{
		`{"type":"system","subtype":"ui_telemetry","systemPayload":{"uiEvent":{"event.name":"qwen-code.api_error","model":"m","error_message":"500 a person's words","status_code":500}}}`,
		`{"type":"user","message":{"parts":[{"text":"grep for \"event.name\":\"qwen-code.api_error\""}]}}`,
	}},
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
		if got := boxFile(t, b, b.Home()+"/observed"); got != first+",codex_core::responses_retry=warn\n" {
			t.Errorf("RUST_LOG=%q: the server logs by %q", own, got)
		}
		if excluded := codexShellExcluded(t, argv); !strings.Contains(strings.Join(excluded, " "), "RUST_LOG") {
			t.Errorf("the server's filter reaches the model's commands: %v", excluded)
		}
	}
}
