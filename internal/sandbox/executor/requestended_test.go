//go:build unix

package executor_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/prereqtest"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/shellword"
)

// endedRow is how one harness's own record ends: in (the path of its main
// agent's record, then of a subagent's), each ending of a run with a request
// unanswered (open), and each of one with none (over): answered, refused or
// ended inside a tool. Every line as a run of the harness wrote it.
type endedRow struct {
	in         func(p executor.Paths) []string
	open, over map[string]string
}

func codexLine(rest string) string {
	return `{"timestamp":"2026-12-16T20:38:46.687Z","ordinal":5,"type":` + rest + "}\n"
}

const (
	claudeAsks     = `{"type":"api-request","sessionId":"s","id":"r","querySource":"sdk","params":{"messages":[{"type":"assistant"}]}}` + "\n"
	claudeAnswered = `{"parentUuid":"p","message":{"id":"msg_1","type":"message","role":"assistant","stop_reason":"tool_use"},"type":"assistant"}` + "\n"
	claudeRefused  = `{"type":"system","subtype":"api_error","level":"error","error":{"status":500},"retryInMs":507}` + "\n"
	claudeHeard    = `{"parentUuid":"p","type":"user","message":{"role":"user","content":[{"type":"tool_result"}]}}` + "\n"

	kimiAsks      = `{"type":"context.append_loop_event","agentId":"main","event":{"type":"step.begin","uuid":"u","step":1}}` + "\n"
	kimiCut       = `{"type":"context.append_loop_event","agentId":"main","event":{"type":"step.end","uuid":"u","step":1,"finishReason":"interrupted"}}` + "\n"
	kimiFailed    = `{"type":"context.append_loop_event","agentId":"main","event":{"type":"step.end","uuid":"u","step":1,"finishReason":"error"}}` + "\n"
	kimiAnswered  = `{"type":"usage.record","agentId":"main","usage":{"inputOther":7,"output":1},"usageScope":"turn"}` + "\n"
	kimiCompacts  = `{"type":"full_compaction.begin","agentId":"main"}` + "\n"
	museEventHead = `{"schema_version":1,"stream":{"kind":"session","id":"s"},"payload_type":"runtime.session","payload":{"event":`

	museAsks     = museEventHead + `{"base_instructions":"b","kind":"model_input_trace_recorded"},"kind":"run"}}` + "\n"
	museOpens    = museEventHead + `{"details":{"facets":[{"attempt":2,"kind":"external_attempt","operation":"model.response"}],"phase":"opening_stream"},"kind":"status"},"kind":"task"}}` + "\n"
	museRefused  = museEventHead + `{"details":{"facets":[{"attempt":1,"error_kind":"server","http_status":500,"kind":"external_attempt"}],"phase":"retry_scheduled"},"kind":"status"},"kind":"task"}}` + "\n"
	museAnswered = museEventHead + `{"kind":"model_completed","model":"m","usage":{"input_tokens":5001,"output_tokens":100}},"kind":"run"}}` + "\n"
	museStopped  = museEventHead + `{"kind":"terminal","reason":"cancelled during model step","terminal":"cancelled"},"kind":"run"}}` + "\n"
	museFailed   = museEventHead + `{"kind":"terminal","reason":"model error","terminal":"failed"},"kind":"run"}}` + "\n"

	grokSteps    = `@anysphere/agent: Running step {"loop":"local_loop","action":"userMessageAction"}` + "\n"
	grokCut      = `debug @anysphere/agent-host:provider-runtime: Model call result rejected {"loop":"local_loop","result":"response","error":"AbortError: The model call was aborted"}` + "\n"
	grokStalled  = `debug @anysphere/agent-host:provider-runtime: Model call result rejected {"loop":"local_loop","result":"response","error":"Error: cancel_action"}` + "\n"
	grokDropped  = `debug @anysphere/agent-host:provider-runtime: Model call result rejected {"loop":"local_loop","result":"response","error":"TypeError: terminated"}` + "\n"
	grokSideCut  = `23:34:40.125 DEBUG Model call result rejected meta={loop: "local_loop", result: "response", error: "AbortError: The model call was aborted"}` + "\n"
	grokAnswered = `xai-grok-agent-host usage {"usage":{"invocationId":"a","usage":{"inputTokens":10,"outputTokens":1}}}` + "\n"
)

// grokRetries is the line of a request a status refused at the time given, to be
// sent again after delay.
func grokRetries(at time.Time, delay time.Duration) string {
	return fmt.Sprintf("%s INFO  Retrying a model call meta={site: \"turn\", requestId: \"r1\", send: 1, step: \"retry\", delayMs: %d, failure: \"http\", status: 500}\n",
		at.UTC().Format("15:04:05.000"), delay.Milliseconds())
}

var (
	codexStarted   = codexLine(`"event_msg","payload":{"type":"task_started","turn_id":"t"}`)
	codexContext   = codexLine(`"turn_context","payload":{"turn_id":"t"}`)
	codexAsked     = codexLine(`"response_item","payload":{"type":"message","id":"m","role":"user","content":[]}`)
	codexAborted   = codexLine(`"response_item","payload":{"type":"message","id":"m","role":"user","content":[{"type":"input_text","text":"<turn_aborted>"}]}`)
	codexCalls     = codexLine(`"response_item","payload":{"type":"function_call","name":"exec_command"}`)
	codexOutput    = codexLine(`"response_item","payload":{"type":"function_call_output","call_id":"c"}`)
	codexAnswered  = codexLine(`"token_usage_record","payload":{"turn_id":"t","response_id":"r","session_id":"` + fixtureSession + `","root_turn_id":"t","usage":{"input_tokens":5,"output_tokens":1}}`)
	codexCompacted = codexLine(`"compacted","payload":{"message":""}`)
	codexFinished  = codexLine(`"event_msg","payload":{"type":"task_complete","turn_id":"t"}`)
	codexStopped   = codexLine(`"event_msg","payload":{"type":"turn_aborted","turn_id":"t"}`)
	codexTold      = codexNotification(codexSubAgent) + "\n"
	codexMessaged  = codexDelivery("/root/kid") + "\n"
	codexCutOff    = codexLine(`"response_item","payload":{"type":"custom_tool_call_output","id":"o","call_id":"c","output":"aborted by user after 1.1s"}`)
	codexCutOffRun = codexLine(`"response_item","payload":{"type":"function_call_output","id":"o","call_id":"c","output":"Wall time: 1.1 seconds\naborted by user"}`)
)

// qwenLifecycle is Qwen Code's word of one request's start or end in its stream.
func qwenLifecycle(id, kind, rest string) string {
	return `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s","update":{"sessionUpdate":"agent_message_chunk",` +
		`"content":{"type":"text","text":""},"_meta":{"executionLifecycle":{"v":1,"kind":"` + kind + `","executionId":"` + id +
		`","promptId":"s###1",` + rest + `}}}}}` + "\n"
}

// qwenChat is one line of Qwen Code's chat file on the request id.
func qwenChat(id, rest string) string {
	return `{"type":"system","subtype":"ui_telemetry","systemPayload":{"uiEvent":{"v":1,"kind":"request","executionId":"` + id +
		`","promptId":"s###1",` + rest + `,"event.name":"request_lifecycle"}}}` + "\n"
}

var qwenAsks, qwenAnswered = qwenChat("e1", `"phase":"started"`), qwenChat("e1", `"phase":"ended","outcome":"success"`)

// endedRows is each runner whose script reads its harness's own record for a
// request unanswered as its run ended.
var endedRows = map[string]endedRow{
	executor.ClaudeCodeName: {in: func(p executor.Paths) []string {
		dir := p.ClaudeConfigDir() + "/projects/crewlet/" + fixtureSession
		return []string{dir + ".jsonl", dir + "/subagents/agent-1.jsonl"}
	}, open: map[string]string{"asked": claudeAsks, "asked after a tool": claudeAsks + claudeAnswered + claudeHeard + claudeAsks,
		"asked again": claudeAsks + claudeRefused + claudeAsks, "a message came after": claudeAsks + claudeHeard},
		over: map[string]string{"in a tool": claudeAsks + claudeAnswered, "refused": claudeAsks + claudeRefused,
			"before it asked": claudeAsks + claudeAnswered + claudeHeard}},
	executor.CodexName: {in: func(p executor.Paths) []string {
		day := p.CodexSessions() + "/2026/11/25/rollout-2026-11-25T00-00-0"
		return []string{day + "0-" + fixtureSession + ".jsonl", day + "1-" + codexSubAgent + ".jsonl"}
	}, open: map[string]string{"asked": codexContext + codexAsked, "asked after a tool": codexContext + codexAsked + codexCalls + codexAnswered + codexOutput,
		"asked after its last tool": codexContext + codexCalls + codexCalls + codexAnswered + codexOutput + codexOutput,
		"asked for a message":       codexContext + codexAsked + codexAnswered + codexAsked,
		"asked for a sub-agent":     codexContext + codexAsked + codexAnswered + codexTold,
		"asked for its message":     codexContext + codexAsked + codexAnswered + codexMessaged,
		"asked once stopped":        codexContext + codexCalls + codexAnswered + codexCutOff + codexStopped + codexStarted + codexContext + codexMessaged,
		"asked after a compaction":  codexContext + codexAsked + codexAnswered + codexCompacted + codexContext,
		// All Codex 0.171.0 recorded of a turn killed as it waited on that request.
		"in a compaction before its turn": codexStarted + codexContext + codexAsked + codexAnswered + codexFinished + codexStarted},
		over: map[string]string{"in a tool": codexContext + codexAsked + codexCalls + codexAnswered,
			"in one of two tools":         codexContext + codexCalls + codexCalls + codexAnswered + codexOutput,
			"stopped in a tool":           codexContext + codexCalls + codexAnswered + codexAborted,
			"stopped by its caller":       codexContext + codexCalls + codexAnswered + codexCutOff + codexStopped,
			"its command stopped":         codexContext + codexCalls + codexAnswered + codexCutOffRun + codexStopped,
			"stopped beside a tool's end": codexContext + codexCalls + codexCalls + codexAnswered + codexCutOff + codexOutput + codexStopped,
			"compacted, then in a tool":   codexStarted + codexAnswered + codexCompacted + codexContext + codexAsked + codexCalls + codexAnswered,
			"stopped once answered":       codexContext + codexAsked + codexAnswered + codexAborted,
			// Codex writes a sub-agent's end into its caller's rollout as it comes, a turn of it open or not.
			"told of a sub-agent past its turn": codexStarted + codexContext + codexAsked + codexAnswered + codexFinished + codexTold,
			"told of a sub-agent past its stop": codexContext + codexAsked + codexAnswered + codexAborted + codexStopped + codexTold,
			"messaged as its turn ends":         codexContext + codexAsked + codexAnswered + codexMessaged + codexFinished,
			"messaged past its turn":            codexStarted + codexContext + codexAsked + codexAnswered + codexFinished + codexMessaged,
			"refused":                           codexContext + codexAsked + codexFinished, "answered": codexContext + codexAsked + codexAnswered}},
	executor.KimiName: {in: func(p executor.Paths) []string {
		agents := p.KimiSessions() + "/wd_1/session_1/agents"
		return []string{agents + "/main/wire.jsonl", agents + "/agent-0/wire.jsonl"}
	}, open: map[string]string{"asked": kimiAsks, "cut off": kimiAsks + kimiAnswered + kimiAsks + kimiCut, "in a compaction": kimiAsks + kimiAnswered + kimiCompacts},
		over: map[string]string{"in a tool": kimiAsks + kimiAnswered, "stopped in a tool": kimiAsks + kimiAnswered + kimiCut, "refused": kimiAsks + kimiFailed}},
	executor.MuseName: {in: func(p executor.Paths) []string {
		dir := p.MuseSessions() + "/2026/11/25/" + fixtureSession
		return []string{dir + "/session.jsonl", dir + "/subagent/t1/session.jsonl"}
	}, open: map[string]string{"asked": museAsks, "cut off": museAsks + museOpens + museStopped, "asked again": museAsks + museRefused + museOpens},
		over: map[string]string{"in a tool": museAsks + museAnswered + museStopped, "refused": museAsks + museOpens + museRefused, "failed": museAsks + museFailed}},
	executor.GrokName: {in: func(p executor.Paths) []string { return []string{p.GrokDaemonLogs() + "/daemon-1-aa.log"} },
		open: map[string]string{"cut off": grokSteps + grokCut, "stalled": grokSteps + grokStalled,
			"sent again": grokRetries(time.Now().Add(-time.Minute), 5*time.Second) + grokCut, "refused, then answered": grokRetries(time.Now(), time.Hour) + grokAnswered + grokSteps + grokCut},
		over: map[string]string{"in a tool": grokSteps + grokAnswered, "broke off": grokSteps + grokDropped, "a side request given up": grokAnswered + grokSideCut,
			"refused": grokSteps + grokRetries(time.Now(), time.Hour) + grokCut}},
	// Its chat file, which alone holds a request of a background subagent's.
	executor.QwenCodeName: {in: func(p executor.Paths) []string {
		session := p.QwenDir() + "/projects/-w/chats/" + fixtureSession
		return []string{session + ".jsonl", session + ".telemetry.json"}
	}, open: map[string]string{"asked": qwenAsks, "cut off": qwenAsks + qwenChat("e1", `"phase":"ended","outcome":"cancelled"`),
		"a subagent's": qwenAsks + qwenChat("e2", `"subagentId":"a","phase":"started"`) + qwenAnswered},
		over: map[string]string{"in a tool": qwenAsks + qwenAnswered, "refused": qwenAsks + qwenChat("e1", `"phase":"ended","outcome":"error"`)}},
	// Hermes's plugin holds the mark itself (TestTheHermesPluginMarksAnOpenRequest).
	executor.HermesName: {in: func(p executor.Paths) []string { return []string{p.HermesOpenRequests()} },
		open: map[string]string{"asked": executor.UnansweredMark + "\n"}, over: map[string]string{"answered": ""}},
}

// endedStreams is, for each runner whose stream says a request of its run had no
// answer, a stream cut off with one, and one cut off with none. Antigravity CLI
// and OpenCode have tests of their own.
var endedStreams = map[string]endedRow{
	executor.CopilotName: {open: map[string]string{
		"cut off":      `{"type":"model.call_start","data":{}}` + "\n" + `{"type":"model.call_finished","data":{"outcome":"cancelled"}}`,
		"killed":       `{"type":"model.call_start","data":{}}`,
		"a subagent's": `{"type":"model.call_start","agentId":"a","data":{}}` + "\n" + `{"type":"model.call_start","data":{}}` + "\n" + `{"type":"model.call_finished","data":{"outcome":"success"}}`,
	}, over: map[string]string{
		"answered": `{"type":"model.call_start","data":{}}` + "\n" + `{"type":"model.call_finished","data":{"outcome":"success"}}`,
		"refused":  `{"type":"model.call_start","data":{}}` + "\n" + `{"type":"model.call_finished","data":{"outcome":"error"}}`,
	}},
	executor.PiName: {open: map[string]string{
		"asked":           `{"type":"turn_start"}`,
		"in a compaction": `{"type":"compaction_start","reason":"threshold"}`,
	}, over: map[string]string{
		"in a tool": `{"type":"turn_start"}` + "\n" + `{"type":"message_end","message":{"role":"assistant","content":[],"stopReason":"toolUse","usage":{"input":5,"output":1}}}`,
		"refused":   `{"type":"turn_start"}` + "\n" + `{"type":"message_end","message":{"role":"assistant","content":[],"stopReason":"error","errorMessage":"500"}}`,
	}},
	executor.QwenCodeName: {open: map[string]string{
		"killed":       qwenLifecycle("e1", "request", `"phase":"started"`),
		"cut off":      qwenLifecycle("e1", "request", `"phase":"started"`) + qwenLifecycle("e1", "request", `"phase":"ended","outcome":"cancelled"`),
		"a subagent's": qwenLifecycle("e1", "request", `"phase":"started"`) + qwenLifecycle("e2", "request", `"phase":"started"`) + qwenLifecycle("e1", "request", `"phase":"ended","outcome":"success"`),
	}, over: map[string]string{
		"answered":  qwenLifecycle("e1", "request", `"phase":"started"`) + qwenLifecycle("e1", "request", `"phase":"ended","outcome":"success"`),
		"refused":   qwenLifecycle("e1", "request", `"phase":"started"`) + qwenLifecycle("e1", "request", `"phase":"ended","outcome":"error"`),
		"in a tool": qwenLifecycle("e1", "tool", `"phase":"started"`),
	}},
}

// recordsAdded is what the parts of h's script that read its records add to the
// stream, where its run wrote each of written over what before left there.
func recordsAdded(t *testing.T, h executor.Harness, before, written func(p executor.Paths) map[string]string) string {
	t.Helper()
	return recordsAddedClosed(t, h, before, written, false)
}

// recordsAddedClosed is [recordsAdded], where closed has the records before left
// unreadable while the launch's part reads them: links, which no reader follows
// and which hold for a test run as root too.
func recordsAddedClosed(t *testing.T, h executor.Harness, before, written func(p executor.Paths) map[string]string, closed bool) string {
	t.Helper()
	p := executor.Paths{Home: t.TempDir()}
	if err := os.MkdirAll(p.WorkDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	session := fixtureSession
	if h.Name() == executor.KimiName {
		session = "session_1"
	}
	puts := func(records func(p executor.Paths) map[string]string) string {
		var b strings.Builder
		for path, content := range records(p) {
			// WHOSE THE RECORD IS, as Codex opens one.
			if strings.Contains(path, codexSubAgent) {
				content = executor.CodexMetaLine(session, codexSubAgent) + content
			}
			b.WriteString("{ " + appendTo(path) + "; } <<'LINES'\n" + content + "LINES\n")
		}
		return b.String()
	}
	launch, read := executor.RecordParts(t, h, p, session)
	earlier := "k=no\n"
	if before != nil {
		earlier = "k=yes\n" + puts(before)
	}
	if closed {
		var opened strings.Builder
		for path := range before(p) {
			at := shellword.Quote(path)
			earlier += "mv " + at + " " + at + ".kept; ln -s " + at + ".kept " + at + "\n"
			opened.WriteString("rm " + at + "; mv " + at + ".kept " + at + "\n")
		}
		launch += opened.String()
	}
	// The record a launch writes is what a subagent's is newer than.
	script := "cd " + shellword.Quote(p.Home) + "\n" + earlier + launch +
		"[ ! -e " + shellword.Quote(p.SessionRecord()) + " ] || touch -d '1 minute ago' " + shellword.Quote(p.SessionRecord()) + "\n" + puts(written) + read
	out, err := exec.CommandContext(t.Context(), "sh", "-c", script).Output() //nolint:gosec // the script under test
	if err != nil {
		t.Fatalf("the script's parts failed: %v", err)
	}
	return string(out)
}

// A REQUEST UNANSWERED AS ITS RUN ENDED IS MARKED off the harness's own record,
// its main agent's and a subagent's alike, and a run ended inside a tool or on a
// refused request is not: the run collected reads interrupted, charged what it
// states, and no word of the record's is on the stream.
//
// Mutation: leave the read out of a runner's script, or open or close a request
// on one line the fewer, and its row goes red.
func TestARequestUnansweredAsItsRunEndedIsMarked(t *testing.T) {
	t.Parallel()
	for name, row := range endedRows {
		h := harnessOf(t, name)
		for at := range row.in(executor.Paths{}) {
			for _, open := range []bool{true, false} {
				endings := row.over
				if open {
					endings = row.open
				}
				for how, lines := range endings {
					t.Run(fmt.Sprintf("%s/%d/%s", name, at, how), func(t *testing.T) {
						t.Parallel()
						added := recordsAdded(t, h, nil, func(p executor.Paths) map[string]string {
							main := row.in(p)[0]
							files := map[string]string{main: "{}\n"}
							if len(row.in(p)) > 1 {
								// ANOTHER RECORD THAT ENDED ANSWERED, a subagent's or the session's
								// other file, says nothing of this one's: each request is in one file.
								files[row.in(p)[1]] = strings.ReplaceAll(row.over[slices.Sorted(maps.Keys(row.over))[0]],
									`"executionId":"e1"`, `"executionId":"e0"`)
							}
							files[row.in(p)[at]] = lines
							return files
						})
						if got := strings.Count(added, executor.UnansweredMark); got != 0 != open || got > 1 {
							t.Fatalf("the script adds the mark %d times, for a request unanswered: %v:\n%s", got, open, added)
						}
						runner, b := endedRun(t, name, added)
						res, _ := collectedFrom(t, runner, b, nil)
						if interrupted := res.SpendGapWhy == types.SpendWhyInterrupted; interrupted != open {
							t.Errorf("the run is marked %q (%q), for a request unanswered: %v", res.SpendGap, res.SpendGapWhy, open)
						}
					})
				}
			}
		}
	}
}

// A HERMES RUN SAYS THAT IT SENT NO REQUEST only where its plugin was loaded and
// says so: not where a request was answered, refused or is open, nor where the
// plugin left nothing at all.
//
// Mutation: leave the line out of the script, or print it whatever the plugin left,
// and it goes red.
func TestAHermesRunSaysThatItSentNoRequest(t *testing.T) {
	t.Parallel()
	for how, tc := range map[string]struct {
		left []string
		want int
	}{
		"none sent":           {[]string{executor.NoneSentMark + "\n"}, 1},
		"answered or refused": {[]string{""}, 0},
		"open":                {[]string{executor.UnansweredMark + "\n"}, 0},
		"no plugin":           {nil, 0},
	} {
		added := recordsAdded(t, harnessOf(t, executor.HermesName), nil, func(p executor.Paths) map[string]string {
			files := map[string]string{}
			for _, content := range tc.left {
				files[p.HermesOpenRequests()] = content
			}
			return files
		})
		if got := strings.Count(added, executor.NoneSentMark); got != tc.want {
			t.Errorf("%s: the script says no request was sent %d times, want %d:\n%s", how, got, tc.want, added)
		}
	}
}

// A SIDE REQUEST GROK BUILD GAVE UP IS NAMED FOR WHAT IT IS, not as a run
// interrupted: its run finished. One whose main request was out too is interrupted.
// So is each memory capture 2.0.15 gave up, as its daemon logged it (measured):
// one cancelled as a run without --memory-flush exited, and one whose two
// attempts each timed out at 120 seconds, neither attempt a usage line.
//
// Mutation: say either as the other, or read a timed-out capture as answered,
// and a row goes red.
func TestASideRequestGrokGaveUpIsNamed(t *testing.T) {
	t.Parallel()
	fixture := func(name string) string {
		raw, err := os.ReadFile(filepath.Join("testdata", "grok", "2.0.15", name+".daemon-log.txt"))
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	for log, want := range map[string]types.SpendGapWhy{
		grokSteps + grokAnswered + grokSideCut: types.SpendWhySideUnanswered,
		grokSteps + grokCut + grokSideCut:      types.SpendWhyInterrupted,
		fixture("capture-cancelled"):           types.SpendWhySideUnanswered,
		fixture("capture-timed-out"):           types.SpendWhySideUnanswered,
	} {
		h := harnessOf(t, executor.GrokName)
		added := recordsAdded(t, h, nil, func(p executor.Paths) map[string]string {
			return map[string]string{p.GrokDaemonLogs() + "/daemon-1-aa.log": log}
		})
		runner, b := reportedRun(t, h, statedStream(executor.GrokName)+"\n"+added)
		if res, _ := collectedFrom(t, runner, b, nil); res.SpendGapWhy != want {
			t.Errorf("the run is marked %q (%q), want %q, for:\n%s", res.SpendGap, res.SpendGapWhy, want, log)
		}
	}
}

// codexTurn is one line of a Codex turn of its own id, a usage record's response
// id made of both.
func codexTurn(turn, response, line string) string {
	return strings.NewReplacer(`"turn_id":"t"`, `"turn_id":"`+turn+`"`, `"response_id":"r"`, `"response_id":"`+turn+response+`"`).Replace(line)
}

// codexStepped is Codex's server's line as one request of each turn is over.
func codexStepped(turns ...string) string {
	var b strings.Builder
	for _, turn := range turns {
		b.WriteString(codexRecord("codex_core::post_sampling_token_estimate", "post sampling token estimate", "turn_id", turn,
			"estimated_token_count", "Some(5132)") + "\n")
	}
	return b.String()
}

// A REPLY DROPPED FOR A NEWER MESSAGE IS MARKED, on the two runners that drop one,
// in the run's own thread and in a subagent's: the run reads short for it, and
// one handed the same message during a tool, or whose replies were all kept, does
// not. What tells Codex's is what its server logged against what its threads hold.
//
// Mutations, each red: read either of a dropped reply's two sides short; count the
// steps of a turn no thread holds, as Codex's memory's agent keeps none.
func TestAReplyDroppedForANewerMessageIsMarked(t *testing.T) {
	t.Parallel()
	// calls is a request answered with a call and the call's result; told, the
	// message and the last answer.
	calls := func(turn, response string) string {
		return codexCalls + codexTurn(turn, response, codexAnswered) + codexOutput
	}
	told := func(turn string) string { return codexAsked + codexTurn(turn, "2", codexAnswered) + codexFinished }
	opens := func(turn string) string { return codexTurn(turn, "", codexContext) + codexAsked }
	codex, kimi := endedRows[executor.CodexName].in, endedRows[executor.KimiName].in
	for _, tc := range []struct {
		name, runner        string
		log, main, subAgent string
		dropped             bool
	}{
		{"its own", executor.CodexName, codexStepped("t", "t", "t"), opens("t") + calls("t", "1") + told("t"), "", true},
		{"its first", executor.CodexName, codexStepped("t", "t"), opens("t") + told("t"), "", true},
		{"a subagent's", executor.CodexName, codexStepped("t", "t") + codexStepped("u", "u", "u"),
			opens("t") + calls("t", "1") + told("t"), opens("u") + calls("u", "1") + told("u"), true},
		{"beside a compaction", executor.CodexName, codexStepped("t", "t", "t"),
			opens("t") + calls("t", "1") + codexTurn("t", "c", codexAnswered) + codexCompacted + told("t"), "", true},
		{"then stopped in a tool", executor.CodexName, codexStepped("t", "t"),
			opens("t") + calls("t", "1") + codexAsked + codexCalls + codexTurn("t", "2", codexAnswered), "", true},
		{"and a thread that holds its records again", executor.CodexName, codexStepped("t", "t", "t"),
			opens("t") + calls("t", "1") + told("t"), opens("t") + calls("t", "1") + codexTurn("t", "1", codexAnswered), true},
		{"its connection reset mid-reply, with no message", executor.CodexName,
			codexStepped("t") + codexRetry("Connection reset by peer (os error 104)") + "\n" + codexStepped("t"),
			opens("t") + calls("t", "1") + codexTurn("t", "2", codexAnswered) + codexFinished, "", false},
		{"beside an agent that keeps no session", executor.CodexName, codexStepped("m", "t", "m", "t"),
			opens("t") + calls("t", "1") + told("t"), "", false},
		{"the message came during a tool", executor.CodexName, codexStepped("t", "t"), opens("t") + calls("t", "1") + told("t"), "", false},
		{"a compaction a thread holds again", executor.CodexName, codexStepped("t", "t", "t"),
			opens("t") + calls("t", "1") + codexTurn("t", "c", codexAnswered) + codexCompacted + told("t"),
			opens("t") + codexTurn("t", "own", codexAnswered) + codexTurn("t", "c", codexAnswered) + codexCompacted, false},
		{"its own", executor.KimiName, "", kimiAsks + kimiAnswered + kimiAsks + kimiCut + kimiAsks + kimiAnswered, "", true},
		{"a subagent's", executor.KimiName, "", kimiAsks + kimiAnswered, kimiAsks + kimiCut + kimiAsks + kimiAnswered, true},
		{"the message came during a tool", executor.KimiName, "", kimiAsks + kimiAnswered + kimiCut + kimiAsks + kimiAnswered, "", false},
		{"refused, then asked again", executor.KimiName, "", kimiAsks + kimiFailed + kimiAsks + kimiAnswered, "", false},
		{"cut off, then nothing more asked", executor.KimiName, "", kimiAsks + kimiAnswered + kimiAsks + kimiCut, "", false},
	} {
		t.Run(tc.runner+"/"+tc.name, func(t *testing.T) {
			t.Parallel()
			h, in := harnessOf(t, tc.runner), codex
			if tc.runner == executor.KimiName {
				in = kimi
			}
			added := recordsAdded(t, h, nil, func(p executor.Paths) map[string]string {
				records := map[string]string{in(p)[0]: "{}\n" + tc.main, in(p)[1]: tc.subAgent}
				if tc.log != "" {
					records[p.CodexServerLog()] = tc.log
				}
				return records
			})
			if got := strings.Count(added, executor.DroppedMark); got != 0 != tc.dropped || got > 1 {
				t.Fatalf("the script adds the mark %d times, for a reply dropped: %v:\n%s", got, tc.dropped, added)
			}
			runner, b := reportedRun(t, h, statedStream(tc.runner)+"\n"+added)
			res, _ := collectedFrom(t, runner, b, nil)
			if strings.Contains(tc.log, "stream disconnected") && (res.SpendGap != types.SpendCut || res.SpendGapWhy != types.SpendWhyRequestLost) {
				t.Errorf("the run is marked %q (%q), for a reply its connection lost; want it cut for that", res.SpendGap, res.SpendGapWhy)
			}
			if got := res.SpendGapWhy == types.SpendWhyReplyDropped; got != tc.dropped {
				t.Errorf("the run is marked %q (%q), for a reply dropped: %v", res.SpendGap, res.SpendGapWhy, tc.dropped)
			}
		})
	}
}

// A CODEX THAT LOGS NO REQUEST OF ITS OWN AS OVER IS SAID SO: a turn that ended with a
// reply on record and a log that was read holding no such line is a release that writes
// none this build knows, so a dropped reply would go unsaid. A turn not ended, or a log
// that is not there, says nothing of it.
//
// Mutation: pass over a log with no such line, or say it of a turn still at work or a
// log not read, and a row goes red.
func TestACodexThatLogsNoRequestOverIsSaid(t *testing.T) {
	t.Parallel()
	turn := codexContext + codexAsked + codexAnswered
	other := codexRecord("codex_core::server", "post sampling token estimate of next year", "turn_id", "t") + "\n"
	for name, c := range map[string]struct {
		log, main string
		want      types.SpendGapWhy
	}{
		"logged":        {codexStepped("t"), turn + codexFinished, ""},
		"not logged":    {other, turn + codexFinished, types.SpendWhyLostUnread},
		"still at work": {other, turn, ""},
		"no log":        {"", turn + codexFinished, ""},
	} {
		h := harnessOf(t, executor.CodexName)
		added := recordsAdded(t, h, nil, func(p executor.Paths) map[string]string {
			records := map[string]string{endedRows[executor.CodexName].in(p)[0]: "{}\n" + c.main}
			if c.log != "" {
				records[p.CodexServerLog()] = c.log
			}
			return records
		})
		runner, b := reportedRun(t, h, statedStream(executor.CodexName)+"\n"+added)
		if res, _ := collectedFrom(t, runner, b, nil); res.SpendGapWhy != c.want {
			t.Errorf("%s: the run is marked %q (%q), want %q:\n%s", name, res.SpendGap, res.SpendGapWhy, c.want, added)
		}
	}
}

// A NOTE HANDED TO CODEX MID-REPLY MARKS ITS RUN ONCE, off what Codex 0.171.0 wrote
// of three such runs: charged the replies it stated, short by the one it dropped,
// and where a request was lost beside it, for the loss, which is named first.
//
// Mutation: name the dropped reply before the lost request, or read either of the
// recorded files short, and a row goes red.
func TestACodexRunHandedANoteIsMarkedAsRecorded(t *testing.T) {
	t.Parallel()
	h := harnessOf(t, executor.CodexName)
	for name, c := range map[string]struct {
		in  int
		gap types.SpendGap
		why types.SpendGapWhy
	}{
		"note":            {10004, types.SpendCut, types.SpendWhyReplyDropped},
		"reset-then-note": {10005, types.SpendCut, types.SpendWhyRequestLost},
		"note-in-a-tool":  {10003, "", ""},
	} {
		read := func(kind string) string {
			raw, err := os.ReadFile(filepath.Join("testdata", "codex", "0.171.0", "steered", name+kind))
			if err != nil {
				t.Fatal(err)
			}
			return string(raw)
		}
		added := recordsAdded(t, h, nil, func(p executor.Paths) map[string]string {
			return map[string]string{endedRows[executor.CodexName].in(p)[0]: "{}\n" + read(".rollout.jsonl"), p.CodexServerLog(): read(".server.jsonl")}
		})
		runner, b := reportedRun(t, h, statedStream(executor.CodexName)+"\n"+added)
		res, _ := collectedFrom(t, runner, b, nil)
		if res.InputTokens != c.in || res.OutputTokens != 200 || res.SpendGap != c.gap || res.SpendGapWhy != c.why {
			t.Errorf("%s: charged %d in, %d out, marked %q (%q); want %d, 200, %q (%q)", name, res.InputTokens, res.OutputTokens,
				res.SpendGap, res.SpendGapWhy, c.in, c.gap, c.why)
		}
	}
}

// A CODEX SUB-AGENT CUT IN A TOOL LEAVES ITS RUN'S SPEND EXACT, off what Codex
// 0.171.0 wrote of two runs stopped as a sub-agent worked: one waiting on its model
// is named for it, and one inside a tool, every request of it answered, is charged
// exactly. Either leaves the answer short of its work. A request out with no
// sub-agent at work is a run interrupted.
//
// Mutation: mark a sub-agent at work whatever it did, or its request alone, and a
// row goes red.
func TestACodexSubAgentInAToolLeavesItsRunsSpendExact(t *testing.T) {
	t.Parallel()
	h := harnessOf(t, executor.CodexName)
	for name, c := range map[string]struct {
		recorded string
		active   int
		gap      types.SpendGap
		why      types.SpendGapWhy
	}{
		"waiting on its model":           {"asked", 1, types.SpendCut, types.SpendWhySubagentCut},
		"in a tool":                      {"in-a-tool", 1, "", ""},
		"waiting, and no longer at work": {"asked", 0, types.SpendCut, types.SpendWhyInterrupted},
	} {
		read := func(kind string) string {
			raw, err := os.ReadFile(filepath.Join("testdata", "codex", "0.171.0", "ended", c.recorded+"."+kind+".rollout.jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			return string(raw)
		}
		main, steps := read("main"), codexStepped("t", "t", "t")
		if c.recorded == "asked" {
			steps += codexStepped("u") // logged once its request's tools are over
		}
		in := endedRows[executor.CodexName].in
		added := recordsAdded(t, h, nil, func(p executor.Paths) map[string]string {
			return map[string]string{in(p)[0]: "{}\n" + main, in(p)[1]: read("subagent"), p.CodexServerLog(): steps}
		})
		runner, b := reportedRun(t, h, statedStream(executor.CodexName)+"\n"+subagentsWant(1, c.active, 1)+"\n"+added)
		res, _ := collectedFrom(t, runner, b, nil)
		if res.InputTokens != 15510 || res.OutputTokens != 307 || res.SpendGap != c.gap || res.SpendGapWhy != c.why ||
			res.SubagentGap != types.SubagentCut {
			t.Errorf("%s: charged %d in, %d out, marked %q (%q), sub-agents %q; want 15510, 307, %q (%q), cut", name, res.InputTokens,
				res.OutputTokens, res.SpendGap, res.SpendGapWhy, res.SubagentGap, c.gap, c.why)
		}
	}
}

// A CODEX SUB-AGENT'S OWN LINES ALONE SAY WHAT IT ASKED, off what 0.180.0 wrote of two of its
// own models' (v2): their rollouts open with a copy of their caller's, the messages it asked
// on among them. One its caller stopped in a tool asked nothing past it, nor did one with no
// line of its own: either run is charged exactly.
//
// Mutations, each red: read the rollout whole; take a stopped tool's result for one asked on.
func TestACodexSubAgentsOwnLinesAloneSayWhatItAsked(t *testing.T) {
	t.Parallel()
	h := harnessOf(t, executor.CodexName)
	// Its recorded first line stands, [recordsAdded] putting one before codexSubAgent's alone.
	const kid = "0b5e0000-0000-4000-8000-00000000000d"
	for name, c := range map[string]struct {
		recorded string
		own      bool
		in, out  int
	}{
		"stopped in a tool by its caller": {"stopped", true, 29000, 290},
		"with no line of its own":         {"left", false, 28000, 280},
	} {
		read := func(kind string) []string {
			raw, err := os.ReadFile(filepath.Join("testdata", "codex", "0.180.0", "copied", c.recorded+"."+kind+".rollout.jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			return strings.SplitAfter(string(raw), "\n")
		}
		sub := read("subagent")
		if begins := slices.IndexFunc(sub, func(l string) bool { return strings.Contains(l, `"turn_id":"u"`) }); begins < 2 {
			t.Fatalf("%s: its own turn begins at line %d, with no copy before it", name, begins)
		} else if !c.own {
			sub = sub[:begins]
		}
		added := recordsAdded(t, h, nil, func(p executor.Paths) map[string]string {
			in := endedRows[executor.CodexName].in(p)
			return map[string]string{in[0]: strings.Join(read("main"), ""), strings.ReplaceAll(in[1], codexSubAgent, kid): strings.Join(sub, ""),
				p.CodexServerLog(): codexStepped("t", "t", "t")}
		})
		runner, b := reportedRun(t, h, statedStream(executor.CodexName)+"\n"+subagentsWant(1, 0, 0)+"\n"+added)
		res, _ := collectedFrom(t, runner, b, nil)
		if res.InputTokens != c.in || res.OutputTokens != c.out || res.SpendGap != "" || res.SubagentGap != "" {
			t.Errorf("%s: charged %d in, %d out, marked %q (%q), sub-agents %q; want %d, %d and no mark", name, res.InputTokens,
				res.OutputTokens, res.SpendGap, res.SpendGapWhy, res.SubagentGap, c.in, c.out)
		}
	}
}

// A RECORD AN EARLIER RUN LEFT OPEN MARKS NO LATER ONE, for every runner whose
// record a continued session's runs share.
//
// Mutation: read a record from its first line, and its row goes red.
func TestAnEarlierRunsUnansweredRequestMarksNoLaterOne(t *testing.T) {
	t.Parallel()
	for name, ending := range map[string][2]string{
		executor.CodexName: {codexContext + codexAsked, codexAnswered}, executor.KimiName: {kimiAsks, kimiAnswered},
		executor.MuseName: {museAsks, museAnswered}, executor.GrokName: {grokSteps + grokCut, grokAnswered},
		executor.QwenCodeName: {qwenAsks, qwenChat("e2", `"phase":"started"`) + qwenChat("e2", `"phase":"ended","outcome":"success"`)},
	} {
		in, places := endedRows[name].in, 1
		if name == executor.QwenCodeName {
			places = 2 // either file of the session
		}
		for at := range places {
			left := func(lines string) func(p executor.Paths) map[string]string {
				return func(p executor.Paths) map[string]string {
					files := map[string]string{in(p)[0]: "{}\n"}
					files[in(p)[at]] = lines
					return files
				}
			}
			added := recordsAdded(t, harnessOf(t, name), left(ending[0]), left(ending[1]))
			if strings.Contains(added, executor.UnansweredMark) {
				t.Errorf("%s: an earlier run's request in %s marks this one:\n%s", name, in(executor.Paths{})[at], added)
			}
		}
	}
}

// endedRun is a run of the runner named that stated its spend, its stream closed
// by lines. Qwen Code's has its chat file and usage line beside it, either missing
// a gap of its own.
func endedRun(t *testing.T, name, lines string) (*executor.Runner, *sandbox.FakeSandbox) {
	t.Helper()
	runner, b := reportedRun(t, harnessOf(t, name), statedStream(name)+"\n"+lines)
	if name != executor.QwenCodeName {
		return runner, b
	}
	chat, _ := qwenRunFixture(t, "subagent", "inline")
	usage, err := os.ReadFile(filepath.Join("testdata", "qwen", "0.28.4", "subagent", "inline.usage.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	b = qwenChargeBox(t, runner, chat, 0, statedStream(name)+"\n"+lines, "0")
	b.Put(executor.PathsFor(b).QwenUsageBefore(), "0\n")
	b.Put(executor.PathsFor(b).QwenUsageRecord(), string(usage))
	return runner, b
}

// A STREAM THAT ENDS ON AN UNANSWERED REQUEST SAYS SO, and one that ends inside a
// tool or on a refused request does not.
//
// Mutation: drop a runner's unanswered, or its event that closes one, and its row
// goes red.
func TestAStreamEndedOnAnUnansweredRequestMarksItsRun(t *testing.T) {
	t.Parallel()
	for name, row := range endedStreams {
		for _, open := range []bool{true, false} {
			endings := row.over
			if open {
				endings = row.open
			}
			for how, lines := range endings {
				runner, b := endedRun(t, name, lines)
				res, _ := collectedFrom(t, runner, b, nil)
				if got := res.SpendGapWhy == types.SpendWhyInterrupted; got != open {
					t.Errorf("%s, %s: marked %q (%q), for a request unanswered: %v", name, how, res.SpendGap, res.SpendGapWhy, open)
				}
			}
		}
	}
}

// A KIMI RUN ITS DRIVER HELD TO ITS CAP IS MARKED INTERRUPTED, off real 2.7.2
// runs, each its driver's stream and its main agent's wire.jsonl read by the
// run's script: the request Kimi begins after the driver's cancel is aborted
// with no usage record, so the script marks it unanswered and the run, stopped
// at its cap, collects cut and `run interrupted while it worked`, which a round
// cap makes expected. A goal run at a cap of 3 made one request past it; one at
// a cap of 1 had its next turn's request aborted before it reached the model. A
// single-turn run whose capped request was its final answer (at caps of 1 and
// 3, the answer 4 s long) is not cancelled, and collects whole, unmarked.
//
// Mutation: close a step `interrupted` in kimiUnanswered as one answered, or
// leave the driver's cap line unread — the capped rows go red.
func TestAKimiRunItsDriverHeldToItsCapIsMarkedInterrupted(t *testing.T) {
	t.Parallel()
	h := harnessOf(t, executor.KimiName)
	for _, c := range []struct {
		run    string
		capped bool
	}{{"goal-capped", true}, {"goal-capped-at-one", true}, {"plain-capped", false}, {"plain-capped-three", false}} {
		read := func(kind string) string {
			raw, err := os.ReadFile(filepath.Join("testdata", "kimi", "2.7.2", c.run+"."+kind+".jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			return string(raw)
		}
		stream, wire := read("stream"), read("wire")
		// THE DRIVER'S OWN LINES, its `crewlet.end` the last: what the script adds
		// after them comes of the record, read again here.
		driver := stream[:strings.Index(stream, `{"type":"crewlet.end"`)]
		driver += stream[len(driver) : len(driver)+strings.Index(stream[len(driver):], "\n")+1]
		added := recordsAdded(t, h, nil, func(p executor.Paths) map[string]string {
			return map[string]string{endedRows[executor.KimiName].in(p)[0]: wire}
		})
		runner, b := reportedRun(t, h, driver+added)
		res, _ := collectedFrom(t, runner, b, nil)
		switch {
		case c.capped && (!res.RoundCapped || res.SpendGap != types.SpendCut || res.SpendGapWhy != types.SpendWhyInterrupted):
			t.Errorf("%s: capped %v, spend %q (%q), want stopped at its cap, cut, %q", c.run, res.RoundCapped,
				res.SpendGap, res.SpendGapWhy, types.SpendWhyInterrupted)
		case !c.capped && (!res.Success || res.SpendGap != ""):
			t.Errorf("%s: success %v, spend %q (%q), want a success charged whole", c.run, res.Success, res.SpendGap,
				res.SpendGapWhy)
		}
	}
}

// A RUN STOPPED IN ITS FIRST REQUEST WAS INTERRUPTED, as Muse Code 1.4.25 and Qwen
// Code 0.28.4 recorded one (their first-request.stream.jsonl): no figure is
// missing where nothing was answered. One whose answered request's figure is
// missing beside the one still out reads so, and so does Qwen's usage line
// missing of a run it had no time to write it for: its stream shows no memory
// recall, which the line alone counts (first-request.recall-usage.jsonl, written
// for one by a run asked to end in its first request). The kills past their grace
// are written by hand: no recording holds one.
//
// Mutation: say interrupted of either wherever a request is out, of neither, or
// of a Qwen run killed past its grace, and a row goes red.
func TestARunStoppedInItsFirstRequestWasInterrupted(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		runner, dir     string
		answered        func(line string) string
		missing, killed types.SpendGapWhy
	}{
		{executor.MuseName, "muse/1.4.25", func(line string) string {
			if strings.Contains(line, "crewlet.muse_trace") {
				return line + "\n" + line
			}
			return line
		}, types.SpendWhyNothingStated, types.SpendWhyInterrupted},
		{executor.QwenCodeName, "qwen/0.28.4", func(line string) string {
			if strings.Contains(line, `"phase":"started"`) {
				return line + "\n" + qwenLifecycle("e0", "request", `"phase":"started"`) +
					strings.TrimSpace(qwenLifecycle("e0", "request", `"phase":"ended","outcome":"success"`))
			}
			return line
		}, types.SpendWhyUsageLineMissing, types.SpendWhyUsageLineMissing},
	} {
		raw, err := os.ReadFile(filepath.Join("testdata", filepath.FromSlash(c.dir), "first-request.stream.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		first := strings.Split(strings.TrimSpace(string(raw)), "\n")
		second := make([]string, len(first))
		for i, line := range first {
			second[i] = c.answered(line)
		}
		for _, run := range []struct {
			lines []string
			ended sandbox.JobEnd
			usage string
			why   types.SpendGapWhy
		}{
			{first, sandbox.JobEndAsked, "", types.SpendWhyInterrupted},
			{first, sandbox.JobEndKilled, "", c.killed},
			{first, "", "", c.killed},
			{second, sandbox.JobEndAsked, "", c.missing},
			{first, sandbox.JobEndAsked, "first-request.recall-usage.jsonl", types.SpendWhyInterrupted},
		} {
			if run.usage != "" && c.runner != executor.QwenCodeName {
				continue
			}
			stream := strings.Join(run.lines, "\n") + "\n"
			runner, b := reportedRun(t, harnessOf(t, c.runner), stream)
			if c.runner == executor.QwenCodeName {
				b = qwenChargeBox(t, runner, []byte(`{"type":"user","message":{"role":"user"}}`+"\n"), 0, stream, "143")
				b.Put(executor.PathsFor(b).QwenUsageBefore(), "0\n")
			}
			in, out, gap := 0, 0, types.SpendUnknown
			if run.usage != "" {
				line, err := os.ReadFile(filepath.Join("testdata", filepath.FromSlash(c.dir), run.usage))
				if err != nil {
					t.Fatal(err)
				}
				b.Put(executor.PathsFor(b).QwenUsageRecord(), string(line))
				in, out, gap = 5001, 100, types.SpendCut
			}
			b.Put(executor.PathsFor(b).JobEnded(), string(run.ended))
			res, _ := collectedFrom(t, runner, b, nil)
			if res.InputTokens != in || res.OutputTokens != out || res.SpendGap != gap || res.SpendGapWhy != run.why {
				t.Errorf("%s, ended %q: charged %d in, %d out, marked %q (%q); want %d, %d, %q (%q)", c.runner, run.ended,
					res.InputTokens, res.OutputTokens, res.SpendGap, res.SpendGapWhy, in, out, gap, run.why)
			}
		}
	}
}

// EVERY REGISTERED RUNNER'S UNANSWERED REQUEST IS DRIVEN, so a new runner cannot
// leave a stopped run's spend short and silent.
//
// Mutation: register a runner with no row, and it goes red.
func TestEveryRegisteredRunnersUnansweredRequestIsDriven(t *testing.T) {
	t.Parallel()
	elsewhere := map[string]string{
		executor.AntigravityCLIName: "its interrupted result: antigravityevents.go's spendGap",
		executor.OpenCodeName:       "its stopped sessions: openCodeEvents.cutShort",
	}
	for _, name := range executor.Names() {
		if endedRows[name].in == nil && endedStreams[name].open == nil && elsewhere[name] == "" {
			t.Errorf("no test drives a request of %s's with no answer as its run ends", name)
		}
	}
}

// claudeTotals is a `cost-state` line of Claude Code's: what a session has spent.
func claudeTotals(in, out int) string {
	return fmt.Sprintf(`{"type":"cost-state","sessionId":"s","totalCostUSD":%d.5,"modelUsage":{"claude-sonnet-4-5":{"inputTokens":%d,"outputTokens":%d,`+
		`"cacheReadInputTokens":0,"cacheCreationInputTokens":0,"costUSD":0.5}}}`, in, in, out) + "\n"
}

// A STOPPED CLAUDE CODE RUN IS CHARGED ITS SESSION'S SAVED TOTALS, less what they
// held before it: exactly where it was stopped in a tool, and marked cut where
// in a request. With none saved, as a kill leaves it, what it spent is unknown.
//
// Mutation: charge the stream's lines, leave the earlier totals in, or charge a
// result that states no figures of its run's own its totals, and a row goes red.
func TestAStoppedClaudeCodeRunIsChargedItsSessionsTotals(t *testing.T) {
	t.Parallel()
	h := harnessOf(t, executor.ClaudeCodeName)
	whole := strings.Split(statedStream(executor.ClaudeCodeName), "\n")
	stopped := strings.Join(whole[:len(whole)-1], "\n")
	for how, c := range map[string]struct {
		before, lines, stream string
		in, out               int
		gap                   types.SpendGap
		why                   types.SpendGapWhy
	}{
		"in a tool":            {"", claudeAsks + claudeAnswered + claudeTotals(5001, 100), stopped, 5001, 100, "", ""},
		"in a request":         {"", claudeAsks + claudeAnswered + claudeAsks + claudeTotals(5001, 100), stopped, 5001, 100, types.SpendCut, types.SpendWhyInterrupted},
		"of a continued run":   {claudeTotals(7000, 300), claudeAsks + claudeAnswered + claudeTotals(12001, 400), stopped, 5001, 100, "", ""},
		"in its first request": {"", claudeAsks, whole[0], 0, 0, types.SpendUnknown, types.SpendWhyNoResult},
		"killed in a tool":     {"", claudeAsks + claudeAnswered, stopped, 0, 0, types.SpendUnknown, types.SpendWhyNoResult},
		"killed, continued":    {claudeTotals(7000, 300), claudeAsks + claudeAnswered, stopped, 0, 0, types.SpendUnknown, types.SpendWhyNoResult},
		"finished":             {"", claudeAsks + claudeAnswered + claudeTotals(5001, 100), strings.Join(whole, "\n"), 2, 2, "", ""},
	} {
		in := func(lines string) func(p executor.Paths) map[string]string {
			return func(p executor.Paths) map[string]string {
				return map[string]string{endedRows[executor.ClaudeCodeName].in(p)[0]: lines}
			}
		}
		added := recordsAdded(t, h, in(c.before), in(c.lines))
		runner, b := reportedRun(t, h, c.stream+"\n"+added)
		result := ""
		if how == "finished" {
			result = whole[len(whole)-1]
		}
		b.Put(h.Output(executor.PathsFor(b)).Result, result)
		res, _ := collectedFrom(t, runner, b, nil)
		if res.InputTokens != c.in || res.OutputTokens != c.out || res.SpendGap != c.gap || res.SpendGapWhy != c.why {
			t.Errorf("%s: charged %d in, %d out, marked %q (%q); want %d, %d, %q (%q)\nadded %s", how, res.InputTokens, res.OutputTokens,
				res.SpendGap, res.SpendGapWhy, c.in, c.out, c.gap, c.why, added)
		}
	}
}

// A FINISHED CLAUDE CODE RUN IS CHARGED THE LARGER of what its results state and
// what its session's saved totals gained: what it asked once its answer was
// printed is in the totals alone. AN EARLIER RUN OF THE SESSION IS NEVER CHARGED
// AGAIN: only what the totals gained counts, and totals that cannot say what they
// began at count nothing. Totals missing, unread or lower in any kind of token
// leave the results' sum, and unread ones mark it as one that may fall short.
//
// Mutation: charge the totals whole, both figures' sum, the totals whatever they
// say, or a record that could not be read at the start as one holding none; or
// leave unread totals unsaid, and a row goes red.
func TestAFinishedClaudeCodeRunIsChargedTheLargerOfItsResultsAndItsTotals(t *testing.T) {
	t.Parallel()
	h := harnessOf(t, executor.ClaudeCodeName)
	whole := strings.Split(statedStream(executor.ClaudeCodeName), "\n")
	last := len(whole) - 1
	// The run's own figures, beside `usage`, which is the session's.
	stated := strings.TrimSuffix(whole[last], "}") + `,"model_usage_since_last_result":{"claude-sonnet-4-5":` +
		`{"inputTokens":3000,"outputTokens":60,"cacheReadInputTokens":0,"cacheCreationInputTokens":0,"costUSD":0.25}}}`
	whole[last] = stated
	asked := claudeAsks + claudeAnswered
	torn := func(line string) string { return line[:len(line)/2] + "\n" }
	for how, c := range map[string]struct {
		before, lines string
		// closed is whether the record could not be read as the run began.
		closed  bool
		in, out int
		// short is whether its spend is marked as one that may fall short.
		short bool
	}{
		"asked more after its answer":  {"", asked + claudeTotals(5001, 100), false, 5001, 100, false},
		"asked nothing more":           {"", asked + claudeTotals(3000, 60), false, 3000, 60, false},
		"continued":                    {claudeTotals(7000, 300), asked + claudeTotals(12001, 400), false, 5001, 100, false},
		"continued twice":              {claudeTotals(7000, 300) + claudeTotals(9000, 340), asked + claudeTotals(14001, 440), false, 5001, 100, false},
		"no totals saved":              {"", asked, false, 3000, 60, false},
		"continued, none saved":        {claudeTotals(7000, 300), asked, false, 3000, 60, false},
		"totals torn":                  {"", asked + torn(claudeTotals(5001, 100)), false, 3000, 60, true},
		"the earlier totals torn":      {torn(claudeTotals(7000, 300)), asked + claudeTotals(12001, 400), false, 3000, 60, true},
		"the earlier record closed":    {claudeTotals(7000, 300), asked + claudeTotals(12001, 400), true, 3000, 60, true},
		"totals lower":                 {"", asked + claudeTotals(2000, 50), false, 3000, 60, false},
		"totals lower in output alone": {"", asked + claudeTotals(5001, 50), false, 3000, 60, false},
		"totals gone down":             {claudeTotals(7000, 300), asked + claudeTotals(5001, 100), false, 3000, 60, true},
	} {
		in := func(lines string) func(p executor.Paths) map[string]string {
			return func(p executor.Paths) map[string]string {
				return map[string]string{endedRows[executor.ClaudeCodeName].in(p)[0]: lines}
			}
		}
		added := recordsAddedClosed(t, h, in(c.before), in(c.lines), c.closed)
		runner, b := reportedRun(t, h, strings.Join(whole, "\n")+"\n"+added)
		b.Put(h.Output(executor.PathsFor(b)).Result, stated)
		res, _ := collectedFrom(t, runner, b, nil)
		gap, why := types.SpendGap(""), types.SpendGapWhy("")
		if c.short {
			gap, why = types.SpendCut, types.SpendWhyUsageTotalUnread
		}
		if !res.Success || res.InputTokens != c.in || res.OutputTokens != c.out || res.SpendGap != gap || res.SpendGapWhy != why {
			t.Errorf("%s: success %v, charged %d in, %d out, marked %q (%q); want %d, %d, %q (%q)\nadded %s", how, res.Success,
				res.InputTokens, res.OutputTokens, res.SpendGap, res.SpendGapWhy, c.in, c.out, gap, why, added)
		}
	}
}

// selectorShell is one sh a box may run a Claude Code run's script under, with
// the tools it finds there: dir, where set, holds them first on PATH.
type selectorShell struct {
	name string
	argv []string
	dir  string
}

// selectorShells are the shells a box's image runs /bin/sh as (sandbox's
// sweepShells: dash, bash, mksh, busybox's) and this machine's, each with this
// machine's tools; and busybox's with busybox's own tools first on PATH, its ls
// and find among them, as an Alpine box has them.
func selectorShells(t *testing.T) []selectorShell {
	t.Helper()
	shells := []selectorShell{{name: "sh", argv: []string{"sh"}}}
	for _, name := range []string{"dash", "bash", "mksh", "busybox"} {
		at := prereqtest.OnPath(t, name, "a box's image may run its scripts under it", "install "+name+", as ci.yml does")
		argv := map[string][]string{"bash": {at, "--posix"}, "busybox": {at, "sh"}}[name]
		if argv == nil {
			argv = []string{at}
		}
		shells = append(shells, selectorShell{name: name, argv: argv})
	}
	busybox := shells[len(shells)-1].argv[0]
	applets, err := exec.CommandContext(t.Context(), busybox, "--list").Output()
	if err != nil {
		t.Fatalf("listing busybox's applets: %v", err)
	}
	dir := t.TempDir()
	for applet := range strings.FieldsSeq(string(applets)) {
		if err := os.Symlink(busybox, filepath.Join(dir, applet)); err != nil {
			t.Fatal(err)
		}
	}
	return append(shells, selectorShell{name: "busybox-tools", argv: []string{busybox, "sh"}, dir: dir})
}

// command runs script under sh, with its tools.
func (sh selectorShell) command(t *testing.T, script string) *exec.Cmd {
	cmd := exec.CommandContext(t.Context(), sh.argv[0], append(sh.argv[1:len(sh.argv):len(sh.argv)], scriptFile(t, script))...) //nolint:gosec // the script under test
	if sh.dir != "" {
		cmd.Env = append(os.Environ(), "PATH="+sh.dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	}
	return cmd
}

// selectorEnv is what a box's environment may set that a run's selector
// script must not read: GNU ls's BLOCK_SIZE, which would scale the size a look
// reads off its listing.
const selectorEnv = "BLOCK_SIZE=1K; export BLOCK_SIZE\n"

// claudeSelectorRun runs the parts of a Claude Code run's script that mark its
// memory selector, under sh, as release, around a harness that writes written, the run's
// records, after before, what they held as it began: the watcher looks once at
// the session's own, then, where later is set, the transcript takes it: renamed
// over the old one as a compaction's trim does, written over it in place, or
// appended, as how says; then the read once the harness is over. It answers
// what the read added.
func claudeSelectorRun(t *testing.T, sh selectorShell, release string, before, written func(p executor.Paths) map[string]string,
	later func(p executor.Paths) string, how string, aged, left bool) string {
	t.Helper()
	p := executor.Paths{Home: t.TempDir()}
	if err := os.MkdirAll(p.WorkDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	q := shellword.Quote
	puts := func(records func(p executor.Paths) map[string]string) string {
		var b strings.Builder
		if records != nil {
			for path, content := range records(p) { // as written, a last line cut short too
				b.WriteString("printf %s " + q(content) + " | { " + appendTo(path) + "; }\n")
			}
		}
		return b.String()
	}
	launch, read := executor.RecordParts(t, harnessOf(t, executor.ClaudeCodeName), p, fixtureSession)
	main := endedRows[executor.ClaudeCodeName].in(p)[0]
	script := selectorEnv + "cd " + q(p.Home) + "\ncrrelease=" + q(release) + "\n" + puts(before)
	if left { // what a run before left where the selector's notes go, then the clear before this launch
		for _, at := range []string{p.ClaudeMemorySeen(), p.ClaudeMemoryLooks()} {
			script += "mkdir -p " + q(at+"/locked") + " && chmod 0 " + q(at+"/locked") + "\n"
		}
		script += p.ClaudeClear() + " || exit 1\n"
	}
	script += launch + puts(written) + "cmmain\n"
	switch {
	case later == nil:
	case how == "in place":
		script += "cat > " + q(main) + " <<'LINES'\n" + later(p) + "LINES\n"
	case how == "appended":
		script += "printf %s " + q(later(p)) + " >> " + q(main) + "\n"
	default:
		script += "cat > " + q(main+".trim") + " <<'LINES'\n" + later(p) + "LINES\nmv " + q(main+".trim") + " " + q(main) + "\n"
	}
	if aged { // its mtime before the run's, as a write in the tick of a look or the launch leaves it
		script += "touch -t 200001010000 " + q(main) + "\n"
	}
	out, err := sh.command(t, script+read).Output()
	if err != nil {
		t.Fatalf("%s: the script's parts failed: %v", sh.name, err)
	}
	return string(out)
}

// THE WATCHER JUDGES THE DIRECTORY THE STREAM'S INIT LINE NAMES ONLY ONCE THE
// LINE IS WHOLE: a look that finds it half written reads it again at the
// next, under every sh a box may run.
//
// Mutation, red: judge a line still being written.
func TestTheWatcherReadsTheInitLineOnceItIsWhole(t *testing.T) {
	t.Parallel()
	for _, sh := range selectorShells(t) {
		t.Run(sh.name, func(t *testing.T) {
			t.Parallel()
			p := executor.Paths{Home: t.TempDir()}
			if err := os.MkdirAll(p.WorkDir(), 0o700); err != nil {
				t.Fatal(err)
			}
			head, rest := `{"type":"system","subtype":"init","cwd":"/w",`, `"memory_paths":{"auto":"`+p.Home+`/notes/"}}`
			if err := os.WriteFile(p.Stream(), []byte(head), 0o600); err != nil {
				t.Fatal(err)
			}
			q := shellword.Quote
			launch, _ := executor.RecordParts(t, harnessOf(t, executor.ClaudeCodeName), p, fixtureSession)
			script := selectorEnv + "cd " + q(p.Home) + "\ncrrelease=2.1.330\n" + launch + "cmmain\nprintf '%s\\n' " +
				q(rest) + " >> " + q(p.Stream()) + "\ncmmain\necho \"at:$cmdir\"\n"
			out, err := sh.command(t, script).Output()
			if err != nil {
				t.Fatalf("the script failed: %v", err)
			}
			if want := "at:" + p.Home + "/notes"; !strings.Contains(string(out), want+"\n") {
				t.Errorf("the watcher judged %q, want %q", out, want)
			}
		})
	}
}

// A LOOK AT A CLAUDE CODE RECORD WHOSE FILE AND SIZE ARE UNCHANGED READS
// NOTHING OF IT: the watcher looks at the session's record every second, and a
// re-read would cost a box's CPU for nothing (claudeMemorySelected). A grown
// record is read again, and a launch on a fresh session writes nothing to the
// script's errors; under every sh and tools a box may run, its readers counted
// by functions, which a shell runs ahead of applets and PATH alike. So is the
// run's stream: none, an empty one, or one whose init line was read once.
//
// Mutation: drop the early return and the unchanged look runs a reader; key it
// on the file alone, or drop the ls's block size, and the grown one reads
// nothing; open the record before its error stream is sent away and the fresh
// launch writes one; read the init line on every look, or an empty stream.
func TestALookAtAnUnchangedClaudeRecordReadsNothing(t *testing.T) {
	t.Parallel()
	for _, sh := range selectorShells(t) {
		for _, stream := range []string{"", "an empty", "a"} {
			name := sh.name
			if stream != "" {
				name += " with " + stream + " stream"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				p := executor.Paths{Home: t.TempDir()}
				if err := os.MkdirAll(p.WorkDir(), 0o700); err != nil {
					t.Fatal(err)
				}
				if stream != "" {
					init := `{"type":"system","subtype":"init","cwd":"/w","memory_paths":{"auto":"~/notes"}}` + "\n"
					if stream == "an empty" {
						init = ""
					}
					if err := os.WriteFile(p.Stream(), []byte(init), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				q := shellword.Quote
				ran := filepath.Join(t.TempDir(), "ran")
				var counted strings.Builder
				for _, name := range []string{"awk", "grep", "head", "mktemp", "tail", "tr", "wc"} {
					counted.WriteString(name + "() { echo " + name + " >> " + q(ran) + "; command " + name + ` "$@"; }` + "\n")
				}
				launch, _ := executor.RecordParts(t, harnessOf(t, executor.ClaudeCodeName), p, fixtureSession)
				main := endedRows[executor.ClaudeCodeName].in(p)[0]
				line := `{"type":"attachment","attachment":{"type":"relevant_memories","memories":[]},"timestamp":"2999-01-01T00:00:00.000Z"}`
				looked := func(label string) string {
					return "rm -f " + q(ran) + "; cmmain; echo " + label + ":$(command tr -d '\\n' 2> /dev/null < " + q(ran) + ")\n"
				}
				script := selectorEnv + "cd " + q(p.Home) + "\ncrrelease=2.1.330\n" + launch + "{ " + appendTo(main) + "; } <<'L'\n" +
					line + "\nL\n" + counted.String() + looked("first") + looked("unchanged") +
					"echo " + q(line) + " >> " + q(main) + "\n" + looked("grown") + "touch " + q(main) + "\n" + looked("touched")
				var stderr strings.Builder
				cmd := sh.command(t, script)
				cmd.Stderr = &stderr
				out, err := cmd.Output()
				if err != nil {
					t.Fatalf("the script failed: %v\n%s", err, stderr.String())
				}
				if stderr.Len() > 0 {
					t.Errorf("the script wrote errors:\n%s", stderr.String())
				}
				got := map[string]string{}
				for l := range strings.Lines(string(out)) {
					if label, readers, ok := strings.Cut(strings.TrimSpace(l), ":"); ok {
						got[label] = readers
					}
				}
				if got["first"] == "" || got["grown"] == "" {
					t.Errorf("a first look or one at a grown record read nothing: %q", out)
				}
				if got["unchanged"] != "" || got["touched"] != "" {
					t.Errorf("a look at an unchanged record ran %q (a touched one %q), want nothing", got["unchanged"], got["touched"])
				}
			})
		}
	}
}

// A CLAUDE CODE RUN WHOSE MEMORY SELECTOR RAN IS MARKED, off its session's own
// records, each told the run's by its time: where a file the selector picked
// reached its model or a subagent's, or, from 2.1.330 on, where the index its
// launch named held notes beside a topic and the instructions, folded to the
// run's end, left it out. Never off an earlier run's records, another AutoMem
// entry or change, a lone index or a silent harness; a trace a trim dropped
// counts, and the end reads every record whole, under every sh, past what a
// run before left at the notes (the clear removes it).
// Mutation: read an earlier subagent pick, a change as out, a half line or only
// what is newer than a stamp; drop the fold's removal, the index, topic, written
// check, AutoMem path, notes, re-reads, block size, whole end, gate, dir, clear
// or the launch's second place.
func TestAClaudeRunWhoseMemorySelectorRanIsMarked(t *testing.T) {
	t.Parallel()
	const earlier, now = "2000-01-01T00:00:00.000Z", "2999-01-01T00:00:00.000Z"
	attachment := func(ts, body string) string {
		// The keys after the record's time, as 2.1.330 writes them (measured).
		return `{"parentUuid":"p","isSidechain":false,"attachment":` + body + `,"type":"attachment","uuid":"u","timestamp":"` +
			ts + `","userType":"external","entrypoint":"sdk-cli","cwd":"/w","sessionId":"s","version":"2.1.330"}` + "\n"
	}
	pickedAt := func(ts, entry string) string {
		return attachment(ts, `{"type":"relevant_memories","memories":[{"path":"/m/topic.md","content":"x","header":"h",`+
			`"mtimeMs":1`+entry+`}]}`)
	}
	picked := func(ts string) string { return pickedAt(ts, "") }
	loaded := func(path string) func(ts string) func(p executor.Paths) string {
		return func(ts string) func(p executor.Paths) string {
			return func(p executor.Paths) string {
				at := path
				if at == "" {
					at = p.ClaudeMemoryIndex()
				}
				return attachment(ts, `{"type":"instructions","files":[{"path":"`+at+`","type":"AutoMem","content":"- [A](a.md)"}]}`)
			}
		}
	}
	in := loaded("")
	// Where a launch moved the memory, by a setting it named the script.
	moved := func(p executor.Paths) string { return p.Home + "/notes/MEMORY.md" }
	inMoved := func(ts string) func(p executor.Paths) string {
		return func(p executor.Paths) string {
			return attachment(ts, `{"type":"instructions","files":[{"path":"`+moved(p)+`","type":"AutoMem","content":"- [A](a.md)"}]}`)
		}
	}
	out := func(ts string) func(p executor.Paths) string {
		return func(p executor.Paths) string {
			return attachment(ts, `{"type":"instructions","files":[],"removed":["`+p.ClaudeMemoryIndex()+
				`"],"changed":true,"reason":"session_start"}`)
		}
	}
	other := func(ts string) string {
		return attachment(ts, `{"type":"instructions","files":[{"path":"/w/CLAUDE.md","type":"Project","content":"x"}],`+
			`"changed":true,"reason":"session_start"}`)
	}
	lines := func(parts ...any) func(p executor.Paths) string {
		return func(p executor.Paths) string {
			var b strings.Builder
			for _, part := range parts {
				switch part := part.(type) {
				case string:
					b.WriteString(part)
				case func(p executor.Paths) string:
					b.WriteString(part(p))
				}
			}
			return b.String()
		}
	}
	asked := claudeAsks + claudeAnswered
	// Past the pick's own mark, before the record's time.
	half := strings.Index(picked(now), "memories") + 20
	rows := map[string]struct {
		release          string
		index, topic     bool
		moved            bool
		also             string // the launch's second line, where it restored the memory as well: "default" or "empty"
		said             string // where the stream's init line says the memory is: "moved", "default" or none
		before, run, sub func(p executor.Paths) string
		later            func(p executor.Paths) string
		how              string
		aged, left       bool
		want             bool
	}{
		"a file picked": {run: lines(asked, picked(now)), want: true},
		"a file picked past what a run before left at the selector's notes": {left: true,
			run: lines(asked, picked(now)), want: true},
		"a file picked by an earlier run": {before: lines(picked(earlier)), run: lines(asked)},
		"a pick whose entry holds an earlier time": {run: lines(asked, pickedAt(now, `,"timestamp":"`+earlier+`"`)),
			want: true},
		"an earlier pick whose entry holds a later time": {before: lines(pickedAt(earlier, `,"timestamp":"`+now+`"`)),
			run: lines(asked)},
		"a file picked for a subagent": {run: lines(asked), sub: lines(picked(now)), want: true},
		"a subagent's earlier pick":    {run: lines(asked), sub: lines(picked(earlier), asked)},
		"the index left out":           {index: true, topic: true, run: lines(asked), want: true},
		"the index loaded":             {index: true, topic: true, run: lines(in(now), asked)},
		"the index loaded by an earlier run": {index: true, topic: true, before: lines(in(earlier)),
			run: lines(asked)},
		"the index taken out as a continued run began": {index: true, topic: true, before: lines(in(earlier)),
			run: lines(out(now), asked), want: true},
		"another AutoMem file loaded": {index: true, topic: true, run: lines(loaded("/home/x/agent-memory/a/MEMORY.md")(now),
			asked), want: true},
		"another file changed after the index was in": {index: true, topic: true,
			before: lines(in(earlier), other(earlier)), run: lines(other(now), asked)},
		"an index with no topic beside it": {index: true, run: lines(asked)},
		"a topic with no index":            {topic: true, run: lines(asked)},
		"no record written":                {index: true, topic: true},
		"the index left out in a record aged past its run": {index: true, topic: true, run: lines(asked), aged: true,
			want: true},
		"a pick appended to a record aged past its look": {run: lines(asked), later: lines(picked(now)),
			how: "appended", aged: true, want: true},
		"a pick a trim dropped": {run: lines(asked, picked(now)), later: lines(asked), want: true},
		"a record cut in place to a pick": {run: lines(strings.Repeat(asked, 20)), later: lines(picked(now)),
			how: "in place", want: true},
		"a longer record with a pick written in place": {run: lines(asked),
			later: lines(picked(now), strings.Repeat(asked, 20)), how: "in place", want: true},
		"a longer record with a pick renamed over it": {run: lines(asked),
			later: lines(picked(now), strings.Repeat(asked, 20)), want: true},
		"a pick half written as the watcher looked": {run: lines(asked, picked(now)[:half]),
			later: lines(picked(now)[half:]), how: "appended", want: true},
		"a long session trimmed after the index was taken out": {index: true, topic: true,
			before: lines(in(earlier), strings.Repeat(asked, 300)), run: lines(out(now), strings.Repeat(asked, 40)),
			later: lines(strings.Repeat(asked, 15)), want: true},
		"a long session trimmed with the index in": {index: true, topic: true,
			before: lines(in(earlier), strings.Repeat(asked, 300)), run: lines(strings.Repeat(asked, 40)),
			later: lines(in(now), strings.Repeat(asked, 15))},
		"the index left out below the floor": {release: "2.1.322", index: true, topic: true, run: lines(asked)},
		"a file picked below the floor":      {release: "2.1.322", run: lines(asked, picked(now)), want: true},
		"the index left out where the launch moved it": {moved: true, index: true, topic: true, run: lines(asked),
			want: true},
		"the index loaded where the launch moved it": {moved: true, index: true, topic: true,
			run: lines(inMoved(now), asked)},
		"the index left out where the launch and the harness put it": {moved: true, said: "moved", index: true,
			topic: true, run: lines(asked), want: true},
		"the index loaded where the harness said, not where the launch named": {moved: true, said: "default",
			index: true, topic: true, run: lines(in(now), asked)},
		"the index left out where the harness said, not where the launch named": {moved: true, said: "default",
			index: true, topic: true, run: lines(asked)},
		"the index left out where the harness said, the launch's place as well": {moved: true, also: "default",
			said: "default", index: true, topic: true, run: lines(asked), want: true},
		"the index loaded where the harness said, the launch's place as well": {moved: true, also: "default",
			said: "default", index: true, topic: true, run: lines(in(now), asked)},
		"the index left out where the harness said, the launch's second line empty": {moved: true, also: "empty",
			said: "default", index: true, topic: true, run: lines(asked)},
	}
	for _, sh := range selectorShells(t) {
		t.Run(sh.name, func(t *testing.T) {
			t.Parallel()
			for how, c := range rows {
				release := c.release
				if release == "" {
					release = "2.1.330"
				}
				before := func(p executor.Paths) map[string]string {
					got := map[string]string{}
					if c.before != nil {
						got[endedRows[executor.ClaudeCodeName].in(p)[0]] = c.before(p)
					}
					index := p.ClaudeMemoryIndex()
					if c.moved {
						index = moved(p)
						got[p.MemoryAnnounced()] = filepath.Dir(index)
						switch c.also {
						case "default":
							got[p.MemoryAnnounced()] += "\n" + filepath.Dir(p.ClaudeMemoryIndex()) + "\n"
						case "empty":
							got[p.MemoryAnnounced()] += "\n\n"
						}
					}
					if c.index {
						got[index] = "- [A](topic-a.md) — notes\n"
					}
					if c.topic {
						got[filepath.Dir(index)+"/topic-a.md"] = "---\nname: a\n---\n\nnotes\n"
					}
					return got
				}
				written := func(p executor.Paths) map[string]string {
					got := map[string]string{}
					at := endedRows[executor.ClaudeCodeName].in(p)
					if dir := map[string]string{"moved": filepath.Dir(moved(p)),
						"default": filepath.Dir(p.ClaudeMemoryIndex())}[c.said]; dir != "" {
						got[p.Stream()] = `{"type":"system","subtype":"init","cwd":"/w","memory_paths":{"auto":"` + dir +
							`/"}}` + "\n"
					}
					if c.run != nil {
						got[at[0]] = c.run(p)
					}
					if c.sub != nil {
						got[at[1]] = c.sub(p)
					}
					return got
				}
				added := claudeSelectorRun(t, sh, release, before, written, c.later, c.how, c.aged, c.left)
				if marked := strings.Contains(added, `{"type":"`+executor.ClaudeMemoryEvent+`"}`); marked != c.want {
					t.Errorf("%s: marked %v, want %v\nadded %s", how, marked, c.want, added)
				}
			}
		})
	}
}

// A STOPPED MUSE CODE RUN IS CHARGED ITS ANSWERED REQUESTS, which its session
// states where no `run.usage` was printed, and never twice where one was.
//
// Mutation: leave the main thread's completions out, or add them to its
// `run.usage`, and a row goes red.
func TestAStoppedMuseRunIsChargedItsAnsweredRequests(t *testing.T) {
	t.Parallel()
	h := harnessOf(t, executor.MuseName)
	usage := `{"stream":{"kind":"exec.usage","id":"u"},"payload_type":"run.usage","payload":{"calls":1,"models":[{"input_tokens":5001,"output_tokens":100}]}}`
	for how, c := range map[string]struct {
		lines, stream string
		gap           types.SpendGap
	}{
		"in a tool":              {museAsks + museAnswered + museStopped, "", ""},
		"in a request":           {museAsks + museAnswered + museAsks + museStopped, "", types.SpendCut},
		"finished":               {museAsks + museAnswered, usage, ""},
		"one its usage left out": {museAsks + museAnswered, strings.NewReplacer("5001", "4000", `"output_tokens":100`, `"output_tokens":60`).Replace(usage), ""},
	} {
		added := recordsAdded(t, h, nil, func(p executor.Paths) map[string]string {
			return map[string]string{endedRows[executor.MuseName].in(p)[0]: c.lines}
		})
		runner, b := reportedRun(t, h, streamOf(c.stream, added))
		res, _ := collectedFrom(t, runner, b, nil)
		if res.InputTokens != 5001 || res.OutputTokens != 100 || res.SpendGap != c.gap {
			t.Errorf("%s: charged %d in, %d out, marked %q (%q); want 5001, 100, %q", how, res.InputTokens, res.OutputTokens,
				res.SpendGap, res.SpendGapWhy, c.gap)
		}
	}
}

// AN OPENCODE RUN KILLED BEFORE IT SAID A WORD HAS SPENT WHAT NOBODY KNOWS, told
// by the line its script writes as it starts the client; one never started spent
// nothing, and the line is no output of the harness's.
//
// Mutation: leave the line out of the gap, or take it for output, and it goes red.
func TestAnOpenCodeRunKilledBeforeItSpokeReadsUnknown(t *testing.T) {
	t.Parallel()
	const began = `{"type":"crewlet.began"}`
	for stream, want := range map[string]types.SpendGap{began: types.SpendUnknown, "": ""} {
		runner, b := reportedRun(t, harnessOf(t, executor.OpenCodeName), stream)
		if res, _ := collectedFrom(t, runner, b, nil); res.SpendGap != want || strings.Contains(res.Text, "crewlet.began") {
			t.Errorf("%q: marked %q (%q), text %q; want %q", stream, res.SpendGap, res.SpendGapWhy, res.Text, want)
		}
	}
}

// hermesOpenProbe loads the plugin with the run's settings, then fires the hooks
// argv names, each "hook=request id", as Hermes does: a session sends one at a
// time, so each id is a session's of its own.
const hermesOpenProbe = `import importlib.util, sys
spec = importlib.util.spec_from_file_location("crewlet_plugin", sys.argv[1])
plugin = importlib.util.module_from_spec(spec)
spec.loader.exec_module(plugin)
hooks = {}
class Ctx:
    def register_hook(self, name, hook):
        hooks.setdefault(name, []).append(hook)
plugin.register(Ctx())
for fired in sys.argv[2:]:
    name, request = fired.split("=")
    for hook in hooks.get(name, []):
        hook(api_request_id=request, session_id="s-" + request)
`

// THE PLUGIN HOLDS A MARK WHILE A REQUEST OF HERMES'S HAS NO ANSWER, so a run
// ended then says so though nothing of it ran again: its main agent's or a
// subagent's, sent again after a refusal, and not one answered or refused.
//
// Mutation: leave a hook out, or count one request for another, and a row goes red.
func TestTheHermesPluginMarksAnOpenRequest(t *testing.T) {
	t.Parallel()
	python := prereqtest.OnPath(t, "python3", "Hermes's plugin runs on it", "install python3")
	plugin, err := filepath.Abs("hermes_plugin.py")
	if err != nil {
		t.Fatal(err)
	}
	const asks, answered, refused = "pre_api_request=", "post_api_request=", "api_request_error="
	for _, c := range []struct {
		fired []string
		open  bool
	}{
		{[]string{asks + "a"}, true},
		{[]string{asks + "a", answered + "a"}, false},
		{[]string{asks + "a", refused + "a"}, false},
		{[]string{asks + "a", refused + "a", asks + "a"}, true},
		{[]string{asks + "a", answered + "a", asks + "b"}, true},
		{[]string{asks + "a", asks + "b", answered + "b"}, true},
		{[]string{asks + "a", asks + "b", answered + "b", answered + "a"}, false},
	} {
		dir := t.TempDir()
		open, settings := filepath.Join(dir, "open"), filepath.Join(dir, "settings.json")
		raw, _ := json.Marshal(map[string]string{"record": filepath.Join(dir, "record.jsonl"), "open": open})
		if err := os.WriteFile(settings, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(t.Context(), python, append([]string{"-I", "-c", hermesOpenProbe, plugin}, c.fired...)...) //nolint:gosec // the probe under test
		cmd.Env = append(os.Environ(), "CREWLET_HERMES_PLUGIN="+settings, "PYTHONDONTWRITEBYTECODE=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("the plugin: %v\n%s", err, out)
		}
		want := ""
		if c.open {
			want = executor.UnansweredMark + "\n"
		}
		if got, _ := os.ReadFile(open); string(got) != want {
			t.Errorf("after %v the file holds %q, want %q", c.fired, got, want)
		}
	}
}
