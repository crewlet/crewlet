package executor_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/shellword"
)

// requestStreams is, for each runner, the whole stream of a run its harness
// ended having made n model requests, each shown where its runner's count
// reads it ([executor.Decoder.Requests]): its own events, or the records its
// script appends once the harness exits.
var requestStreams = map[string]func(n int) string{
	executor.ClaudeCodeName: func(n int) string {
		return streamOf(`{"type":"system","subtype":"init","session_id":"0b5e0000-0000-4000-8000-000000000001"}`,
			each(n, `{"type":"assistant","message":{"id":"msg_%d","role":"assistant","content":[{"type":"text","text":"step"}],"usage":{"input_tokens":1,"output_tokens":1}}}`),
			`{"type":"result","subtype":"success","is_error":false,"result":"done"}`)
	},
	executor.CodexName: func(n int) string {
		return streamOf(`{"type":"thread.started","thread_id":"01a20286-faf2-7490-a21d-7f1215273287"}`,
			`{"type":"turn.completed","usage":{"input_tokens":2,"cached_input_tokens":0,"output_tokens":1}}`,
			each(n, `{"type":"crewlet.rollout","line":{"type":"token_usage_record","payload":{"turn_id":"t","response_id":"resp_%d","usage":{"input_tokens":1,"output_tokens":1}}}}`))
	},
	executor.CopilotName: func(n int) string {
		return streamOf(`{"type":"session.start","data":{"sessionId":"0b5e0000-0000-4000-8000-000000000001"}}`,
			`{"type":"result","sessionId":"0b5e0000-0000-4000-8000-000000000001","exitCode":0}`,
			`{"type":"crewlet.usage"}`,
			each(n, `{"type":"session.usage_record","data":{"usage":{"inputTokens":%d,"outputTokens":1}}}`))
	},
	executor.GrokName: func(n int) string {
		return streamOf(each(n, `{"type":"usage","usage":{"input_tokens":0,"output_tokens":0,"n":%d}}`),
			`{"type":"text","data":"done"}`,
			fmt.Sprintf(`{"type":"end","stopReason":"end_turn","sessionId":"0b5e0000-0000-4000-8000-000000000001",`+
				`"modelUsage":{"grok-4.6":{"modelCalls":%d}}}`, n))
	},
	executor.KimiName: func(n int) string {
		return streamOf(`{"type":"turn.started","turn":{"turn_id":"t_1","status":"running","steps":[]}}`,
			each(n, `{"type":"turn.updated","turn_id":"t_1","step":{"index":%d}}`),
			`{"type":"turn.ended","turn":{"turn_id":"t_1","status":"ended","outcome":"completed","steps":[]}}`,
			`{"type":"crewlet.end","asked":false,"code":0}`)
	},
	executor.MuseName: func(n int) string {
		// THE SESSION'S TRACES, one a request, which the script appends after
		// Muse exits; run.usage's calls are its spend's alone.
		return streamOf(
			`{"stream":{"kind":"exec.usage","id":"0b5e0000-0000-4000-8000-000000000002"},"payload_type":"run.usage","payload":{"calls":99,"models":[]}}`,
			`{"stream":{"kind":"session","id":"0b5e0000-0000-4000-8000-000000000001"},"payload_type":"run.terminal.completed","payload":{"text":"done"}}`,
			each(n, `{"payload_type":"crewlet.muse_trace","line":{"schema_version":1,"id":"e%d","stream":{"kind":"session","id":"s"},"payload_type":"runtime.session","payload":{"event":{"base_instructions":"b","kind":"model_input_trace_recorded"},"kind":"run"}}}`))
	},
	executor.OpenCodeName: func(n int) string {
		return streamOf(
			each(n-1, `{"type":"step_start","part":{"messageID":"msg_%[1]d"}}`+"\n"+
				`{"type":"step_finish","part":{"messageID":"msg_%[1]d","reason":"tool-calls"}}`),
			fmt.Sprintf(`{"type":"step_start","part":{"messageID":"msg_%d"}}`, n),
			fmt.Sprintf(`{"type":"text","part":{"messageID":"msg_%d","text":"done"}}`, n),
			fmt.Sprintf(`{"type":"step_finish","part":{"messageID":"msg_%d","reason":"stop"}}`, n))
	},
	executor.HermesName: func(n int) string {
		return streamOf(`{"type": "system", "subtype": "init", "model": "", "session_id": ""}`,
			`{"type": "result", "session_id": "local-1", "exit_code": 0, "text": "done"}`,
			each(n, `{"type":"crewlet.hermes_request","line":{"turn_id":"t_%d","finish_reason":"stop"}}`))
	},
	executor.PiName: func(n int) string {
		return streamOf(`{"type":"session","version":3,"id":"33333333-3333-4333-8333-333333333333","cwd":"/home/user/workspace"}`,
			each(n-1, `{"type":"message_end","message":{"role":"assistant","content":[],"stopReason":"toolUse","timestamp":%d}}`),
			`{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"done"}],"stopReason":"stop"}}`,
			`{"type":"agent_settled","aborted":false}`)
	},
	executor.AntigravityCLIName: func(n int) string {
		return streamOf(`{"event":"init","conversation_id":"0b5e0000-0000-4000-8000-000000000001","init":{"cwd":"/tmp/r","tools":[]}}`,
			each(n, `{"event":"step_update","step_update":{"conversation_id":"0b5e0000-0000-4000-8000-000000000001","step_index":%d,"state":"DONE","step_type":"agent_response","usage":{"input_tokens":1,"output_tokens":1}}}`),
			`{"event":"result","result":{"conversation_id":"0b5e0000-0000-4000-8000-000000000001","status":"SUCCESS","response":"done"}}`)
	},
	executor.QwenCodeName: func(n int) string {
		return streamOf(each(n, `{"jsonrpc":"2.0","method":"session/update","params":{"update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"step %d"},"_meta":{"usage":{"inputTokens":1,"outputTokens":1}}}}}`),
			`{"type":"crewlet_qwen_end","stop_reason":"end_turn"}`)
	},
}

// streamOf joins a stream's lines, dropping empty ones.
func streamOf(parts ...string) string {
	var kept []string
	for _, p := range parts {
		if p != "" {
			kept = append(kept, p)
		}
	}
	return strings.Join(kept, "\n")
}

// each is format, given each of 1..n, a line apiece.
func each(n int, format string) string {
	out := make([]string, 0, n)
	for i := 1; i <= n; i++ {
		out = append(out, fmt.Sprintf(format, i))
	}
	return strings.Join(out, "\n")
}

// collectCapped is what runner h collects of stream, beside a report and a
// clean exit, from a job its launch handed turnCap.
func collectCapped(t *testing.T, h executor.Harness, stream string, turnCap int) sandbox.Result {
	t.Helper()
	return collectHanded(t, h, stream, sandbox.RunHandle{TurnCap: turnCap})
}

// collectHanded is [collectCapped] of the job handle names.
func collectHanded(t *testing.T, h executor.Harness, stream string, handle sandbox.RunHandle) sandbox.Result {
	t.Helper()
	runner, b := reportedRun(t, h, stream)
	res, err := runner.Collect(t.Context(), b, handle, queue.NewAnswerBudget(nil))
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	return res
}

// reportedRun is a box runner h ran a job in whose event stream is stream,
// beside a report, a clean exit and what else its collection reads.
func reportedRun(t testing.TB, h executor.Harness, stream string) (*executor.Runner, *sandbox.FakeSandbox) {
	t.Helper()
	runner := executor.New(h)
	b := box(t, runner)
	p := paths(b)
	out := h.Output(p)
	b.Put(out.Stdout, stream)
	if out.Result != "" && out.Result != out.Stdout {
		b.Put(out.Result, stream[strings.LastIndex(stream, "\n")+1:])
	}
	b.Put(p.Findings(), "Outcome: succeeded")
	b.Put(p.ExitCode(), "0")
	if h.Name() == executor.HermesName {
		// ITS SESSION STORE BESIDE IT, asked through the box: as many answers
		// as the plugin's record the stream carries holds loop responses, and
		// the summary a run its round cap stopped asks for, which the store
		// records and the plugin's record leaves out; an auxiliary call leaves
		// no row (measured on 0.23.3).
		made := strings.Count(stream, `"crewlet.hermes_request"`) - strings.Count(stream, `"aux_task"`) +
			strings.Count(stream, `"crewlet.round_cap"`)
		b.Put(p.HermesRunStart(), fixtureSession+" 0\n")
		b.ExecFunc = func(_ context.Context, cmd string, _ sandbox.ExecOptions) (sandbox.ExecResult, error) {
			if strings.Contains(cmd, "hcarry requests") {
				return sandbox.ExecResult{Stdout: shellword.LoginAnswer(fmt.Sprintf("crewlet-carry ok %d\n", made))}, nil
			}
			return sandbox.ExecResult{}, nil
		}
	}
	if h.Name() == executor.GrokName {
		// ITS DAEMON LOGS BESIDE IT, asked through the box, which its
		// collection counts: as many requests as the stream's `end` states.
		made := 0
		if m := regexp.MustCompile(`"modelCalls":([0-9]+)`).FindStringSubmatch(stream); m != nil {
			made, _ = strconv.Atoi(m[1])
		}
		b.ExecFunc = func(_ context.Context, cmd string, _ sandbox.ExecOptions) (sandbox.ExecResult, error) {
			if strings.Contains(cmd, "daemon-logs") {
				return sandbox.ExecResult{Stdout: fmt.Sprintf("requests %d\n", made)}, nil
			}
			return sandbox.ExecResult{}, nil
		}
	}
	if h.Name() == executor.OpenCodeName {
		// ITS COUNT PLUGIN'S COUNTER BESIDE IT, loaded: a request for each step
		// the stream names.
		b.Put(p.OpenCodeCount(), keptLine(strconv.Itoa(strings.Count(stream, `"type":"step_start"`))))
	}
	return runner, b
}

// A GROK COUNT THAT SHOWS NO STEP FAILS A CAPPED RUN: daemon logs that gained
// answered requests and no agent's step, as a release that words the step's
// line otherwise writes them, leave the run's turn count unknown, never 0 nor
// the requests charged (5, past a cap of 3). The live watch never ends the
// run for it; the collection fails a capped run, its cap not held and said so
// in its error and transcript, and leaves an uncapped one the success it
// reported. Neither counts the request record withheld.
//
// Mutation: read the unknown count as 0 or as the requests charged, or let a
// capped run with it succeed, and a check goes red.
func TestAGrokCountThatShowsNoStepFailsACappedRun(t *testing.T) {
	t.Parallel()
	for _, turnCap := range []int{3, 0} {
		runner, b := reportedRun(t, executor.Grok{}, requestStreams[executor.GrokName](5))
		b.ExecFunc = func(_ context.Context, cmd string, _ sandbox.ExecOptions) (sandbox.ExecResult, error) {
			if strings.Contains(cmd, "daemon-logs") {
				return sandbox.ExecResult{Stdout: "unmarked\n"}, nil
			}
			return sandbox.ExecResult{}, nil
		}
		live, err := executor.Watch(runner, runner.Count(sandbox.RunHandle{TurnCap: 3})).Read(t.Context(), b)
		if err == nil || live.PastCap(3) {
			t.Errorf("the live read is %+v (%v), want no count and the run not past its cap", live, err)
		}
		res, err := runner.Collect(t.Context(), b, sandbox.RunHandle{TurnCap: turnCap}, queue.NewAnswerBudget(nil))
		if err != nil || res.TurnCapExceeded || len(res.Withheld) > 0 {
			t.Errorf("cap %d: collected exceeded %v, withheld %v (%v); want no verdict and nothing withheld",
				turnCap, res.TurnCapExceeded, res.Withheld, err)
		}
		const said = "its record of them showed answered requests and no agent's step, so its steps were not counted"
		capped := turnCap > 0
		if res.Success == capped || strings.Contains(res.Error, said) != capped ||
			strings.Contains(res.Transcript, "this run's turn count is unknown") != capped {
			t.Errorf("cap %d: collected success %v, %q, transcript %q; want a capped run failed with its cap "+
				"not held, an uncapped one the success it reported", turnCap, res.Success, res.Error, res.Transcript)
		}
	}
}

// A RUN PAST ITS CAP NEVER COLLECTS AS A SUCCESS, for every runner: the
// engine's cap over the requests its stream shows, decided once in the
// collection, whatever the run reported and whatever held the cap in its box.
// A run at its cap, and an uncapped one, are the success they reported. A
// runner with no stream fails the sweep, so none ships without its count.
//
// Mutation: drop the verdict, compare with >= instead of >, count one
// runner's requests as none, or let a report's success win after the verdict,
// and that runner's rows fail; a runner with no row fails the table.
func TestARunPastItsTurnCapNeverCollectsAsASuccess(t *testing.T) {
	t.Parallel()
	const made = 3
	for _, h := range executor.Registered() {
		stream, ok := requestStreams[h.Name()]
		if !ok {
			t.Errorf("%s has no request stream: give it one that shows each model request where its count reads it",
				h.Name())
			continue
		}
		t.Run(h.Name(), func(t *testing.T) {
			t.Parallel()
			if dec := decoded(h, stream(made)); dec.Requests() != made {
				t.Fatalf("the stream of %d requests counts %d", made, dec.Requests())
			}
			for _, within := range []int{0, made, made + 1} {
				if res := collectCapped(t, h, stream(made), within); !res.Success || res.TurnCapExceeded {
					t.Fatalf("%d requests under a cap of %d: success %v, exceeded %v, error %q", made, within,
						res.Success, res.TurnCapExceeded, res.Error)
				}
			}
			res := collectCapped(t, h, stream(made), made-1)
			want := fmt.Sprintf("the turn cap of %d was exceeded: the run took %d agent steps", made-1, made)
			if res.Success || !res.TurnCapExceeded || res.RoundCapped || !strings.HasPrefix(res.Error, want) {
				t.Fatalf("%d requests past a cap of %d: success %v, exceeded %v, capped %v, error %q; want %q first",
					made, made-1, res.Success, res.TurnCapExceeded, res.RoundCapped, res.Error, want)
			}
		})
	}
}

// WHAT A RUN ASKED AS IT WAS STOPPED COSTS IT NO ANSWER, for every runner: its box was
// told to end once its agent had answered within the cap, a sub-agent still at work.
// A request more than that end lets through is past the cap, as any run's is.
//
// Mutations, each red: judge it on its cap alone; let any number through; say it was
// stopped at its cap.
func TestARunToldToEndKeepsItsAnswerPastItsCap(t *testing.T) {
	t.Parallel()
	const made = 5
	for _, h := range executor.Registered() {
		t.Run(h.Name(), func(t *testing.T) {
			t.Parallel()
			stream := requestStreams[h.Name()](made)
			res := collectHanded(t, h, stream, sandbox.RunHandle{TurnCap: made - 2, Straggling: 2})
			if !res.Success || res.TurnCapExceeded || res.RoundCapped || res.StoppedAtCap {
				t.Errorf("%d requests, two past its cap: success %v, exceeded %v, capped %v, stopped %v (%s); want the "+
					"success it reported", made, res.Success, res.TurnCapExceeded, res.RoundCapped, res.StoppedAtCap, res.Error)
			}
			res = collectHanded(t, h, stream, sandbox.RunHandle{TurnCap: made - 3, Straggling: 2})
			if res.Success || !res.TurnCapExceeded {
				t.Errorf("%d requests, three past its cap: success %v, exceeded %v; want it past its cap", made, res.Success,
					res.TurnCapExceeded)
			}
		})
	}
}

// A KIMI RUN KEEPS ITS ANSWER WHERE A SUB-AGENT ITS DRIVER STOPPED AT THE CAP HAD BEGUN
// ONE REQUEST MORE: the main agent's last allowed one was still being answered as the
// stop went out. The recorded run, two sub-agents in the background and one at work at
// the end, held to a cap one short of its count, its driver's line naming that one.
//
// Mutations, each red: drop what the line says of it; let two through; let one through
// where the main agent's last turn was cut.
func TestAKimiRunKeepsItsAnswerPastItsStoppedSubAgentsRequest(t *testing.T) {
	t.Parallel()
	raw := capFixture(t, "kimi", "2.7.2", "subagents/bgtwocapped.stream.jsonl")
	line := regexp.MustCompile(`(?m)^\{"type":"crewlet\.turn_cap"[^\n]*$`)
	made := decoded(executor.Kimi{}, raw).Requests()
	named := line.ReplaceAllString(raw, fmt.Sprintf(`{"type":"crewlet.turn_cap","requests":%d,"stopped":1}`, made-1))
	if named == raw {
		t.Fatal("the premise: the recorded run holds no driver's line")
	}
	const ends = `},"outcome":"completed","ended_at"`
	last := strings.LastIndex(named, ends)
	cut := named[:last] + `},"outcome":"interrupted","ended_at"` + named[last+len(ends):]
	for _, c := range []struct {
		name     string
		stream   string
		cap      int
		success  bool
		exceeded bool
	}{
		{"one past its cap", named, made - 1, true, false},
		{"two past it", named, made - 2, false, true},
		{"its line naming none", raw, made - 1, false, true},
		{"its last turn cut", cut, made - 1, false, false},
	} {
		res := collectCapped(t, executor.Kimi{}, c.stream, c.cap)
		if res.Success != c.success || res.TurnCapExceeded != c.exceeded {
			t.Errorf("%s: success %v, exceeded %v (%s); want %v, %v", c.name, res.Success, res.TurnCapExceeded, res.Error,
				c.success, c.exceeded)
		}
	}
}

// A STREAM CUT SHORT NEVER COLLECTS AS A SUCCESS, for every runner, whether
// it was cut at a line or inside one: a harness that never said how its run
// ended did not finish it, however few requests the stream still shows and
// whatever report it left.
//
// Mutation: read a report as a success without the harness's end, or have one
// runner's Ended hold on a cut stream, and that runner's rows fail.
func TestACappedRunWhoseStreamWasCutShortNeverCollectsAsASuccess(t *testing.T) {
	t.Parallel()
	const made = 3
	for _, h := range executor.Registered() {
		stream, ok := requestStreams[h.Name()]
		if !ok {
			continue // TestARunPastItsTurnCapNeverCollectsAsASuccess names it
		}
		whole := stream(made)
		first := whole[:strings.Index(whole, "\n")]
		for name, cut := range map[string]string{
			"at its first line":     first,
			"inside its first line": first[:len(first)/2],
		} {
			t.Run(h.Name()+"/"+name, func(t *testing.T) {
				t.Parallel()
				if res := collectCapped(t, h, cut, made); res.Success {
					t.Fatalf("a stream cut %s collected as a success: %q", name, res.Text)
				}
			})
		}
	}
}

// decoded is stream read whole through a fresh decoder of h's.
func decoded(h executor.Harness, stream string) executor.Decoder {
	dec := h.Events()
	for line := range strings.Lines(stream) {
		dec.Line([]byte(strings.TrimRight(line, "\n")))
	}
	return dec
}

// A RUN WHOSE CAP'S ENFORCER NEVER RAN FAILS BESIDE ITS REPORT, where the
// harness's own end and a clean exit would otherwise make the report a
// success: nothing held the run to its cap, however few requests it made.
// The same run whose enforcer said it ran is the success it reported.
//
// Mutation: let the report's success stand over the decoder's word that the
// enforcer never ran, and the unarmed rows succeed.
func TestARunWhoseCapsEnforcerNeverRanFailsBesideItsReport(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		harness        executor.Harness
		unarmed, armed string
		says           string
	}{
		{executor.Copilot{},
			streamOf(`{"type":"crewlet.cap","data":{"turns":3}}`, requestStreams[executor.CopilotName](1)),
			streamOf(`{"type":"crewlet.cap","data":{"turns":3}}`,
				`{"type":"session.info","data":{"infoType":"notification","message":"crewlet: the run's extension is running"}}`,
				requestStreams[executor.CopilotName](1)),
			"the extension that enforces it never ran"},
		{executor.Pi{},
			streamOf(`{"type":"crewlet.extension"}`, requestStreams[executor.PiName](1)),
			streamOf(`{"type":"crewlet.extension"}`,
				`{"type":"entry_appended","entry":{"type":"custom","customType":"crewlet-armed","data":{}}}`,
				requestStreams[executor.PiName](1)),
			"the run's extension never ran"},
	} {
		t.Run(c.harness.Name(), func(t *testing.T) {
			t.Parallel()
			if res := collectCapped(t, c.harness, c.unarmed, 3); res.Success || !strings.Contains(res.Error, c.says) {
				t.Errorf("a run whose enforcer never ran, beside a report: success %v, error %q; want a failure "+
					"saying %q", res.Success, res.Error, c.says)
			}
			if res := collectCapped(t, c.harness, c.armed, 3); !res.Success {
				t.Errorf("the run whose enforcer ran failed: %q", res.Error)
			}
		})
	}
}

// capStops is, for each runner, the requests its own enforcer cannot stop once
// it has fired ([executor.Decoder.InFlight]), as measured, and, where there
// are any, the stream of a run that enforcer stopped having made n requests.
var capStops = map[string]struct {
	inFlight int
	stopped  func(n int) string
}{
	executor.ClaudeCodeName: {}, executor.CopilotName: {}, executor.GrokName: {},
	executor.KimiName: {}, executor.MuseName: {}, executor.OpenCodeName: {},
	executor.PiName: {}, executor.QwenCodeName: {}, executor.AntigravityCLIName: {},
	executor.HermesName: {inFlight: 1, stopped: func(n int) string {
		return streamOf(`{"type": "system", "subtype": "init", "model": "", "session_id": ""}`,
			`{"type": "result", "session_id": "local-1", "exit_code": 1, "text": "the limit was reached"}`,
			each(n-1, `{"type":"crewlet.hermes_request","line":{"api_request_id":"t:api:%d","turn_id":"t","finish_reason":"tool_calls","tool_calls":1}}`),
			fmt.Sprintf(`{"type":"crewlet.round_cap","rounds":%d}`, n-1))
	}},
	executor.CodexName: {inFlight: 1, stopped: func(n int) string {
		return streamOf(`{"type":"thread.started","thread_id":"01a20286-faf2-7490-a21d-7f1215273287"}`,
			each(n, `{"type":"crewlet.rollout","line":{"type":"token_usage_record","payload":{"turn_id":"t","response_id":"resp_%d","usage":{"input_tokens":1,"output_tokens":1}}}}`),
			`{"type":"crewlet.rollout","line":{"type":"event_msg","payload":{"type":"turn_aborted","reason":"interrupted"}}}`,
			`{"type":"crewlet.round_cap","rounds":1}`)
	}},
}

// A RUN ITS OWN ENFORCER STOPPED PAST ITS CAP BY NO MORE THAN WHAT WAS ALREADY
// IN FLIGHT COLLECTS AS STOPPED AT ITS CAP, never as a success: the measured
// in-flight requests and the enforcer's stop choose only which failure it is.
// Past them, or with no stop in its stream, it collects as past its cap, its
// stop still said ([sandbox.Result.StoppedAtCap]). A runner with no row fails
// the table, so none ships without its allowance.
//
// Mutation: let the allowance make the run a success, ignore the stop, clear
// it past the cap, or change a runner's declared allowance, and a row fails.
func TestARunStoppedWithARequestInFlightCollectsAsStoppedNeverASuccess(t *testing.T) {
	t.Parallel()
	for _, h := range executor.Registered() {
		row, ok := capStops[h.Name()]
		if !ok {
			t.Errorf("%s has no in-flight row: measure what its enforcer cannot stop once fired", h.Name())
			continue
		}
		t.Run(h.Name(), func(t *testing.T) {
			t.Parallel()
			if got := h.Events().InFlight(); got != row.inFlight {
				t.Fatalf("declares %d requests in flight, the table measured %d", got, row.inFlight)
			}
			const made = 4
			// WITH NO STOP, the allowance is nothing: past the cap is past it.
			if res := collectCapped(t, h, requestStreams[h.Name()](made), made-1); res.Success || !res.TurnCapExceeded {
				t.Fatalf("one past the cap with no stop: success %v, exceeded %v", res.Success, res.TurnCapExceeded)
			}
			if row.stopped == nil {
				return
			}
			res := collectCapped(t, h, row.stopped(made), made-row.inFlight)
			if res.Success || res.TurnCapExceeded || !res.RoundCapped {
				t.Fatalf("stopped within its in-flight requests: success %v, exceeded %v, capped %v, error %q",
					res.Success, res.TurnCapExceeded, res.RoundCapped, res.Error)
			}
			res = collectCapped(t, h, row.stopped(made), made-row.inFlight-1)
			if res.Success || !res.TurnCapExceeded || res.RoundCapped || !res.StoppedAtCap {
				t.Fatalf("stopped past its in-flight requests: success %v, exceeded %v, capped %v, stopped %v",
					res.Success, res.TurnCapExceeded, res.RoundCapped, res.StoppedAtCap)
			}
		})
	}
}

// A MUSE RUN ITS END CUT OFF MID-REQUEST COLLECTS ITS REQUESTS, the cut-off one
// included: Muse prints no run.usage for a run its job's end stopped, so the
// requests are read off the session's traces its script appends, one a
// request made (measured on 1.4.25: 4 traces for 3 answered requests and the
// one the end cut off). Past a cap of 3, it fails as past it.
//
// Mutation: count Muse's requests off its run.usage, and the run collects
// with none, within its cap.
func TestAMuseRunEndedMidRequestCollectsItsRequests(t *testing.T) {
	t.Parallel()
	runner := executor.New(executor.Muse{})
	b := box(t, runner)
	p := paths(b)
	b.Put(executor.Muse{}.Output(p).Stdout, streamOf(
		`{"stream":{"kind":"session","id":"0b5e0000-0000-4000-8000-000000000001"},"payload_type":"run.output.delta","payload":{"text":"working"}}`,
		each(4, `{"payload_type":"crewlet.muse_trace","line":{"schema_version":1,"id":"e%d","stream":{"kind":"session","id":"s"},"payload_type":"runtime.session","payload":{"event":{"base_instructions":"b","kind":"model_input_trace_recorded"},"kind":"run"}}}`)))
	b.Put(p.ExitCode(), "143")
	b.Put(p.JobEnded(), "asked")
	res, err := runner.Collect(t.Context(), b, sandbox.RunHandle{TurnCap: 3}, queue.NewAnswerBudget(nil))
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	const want = "the turn cap of 3 was exceeded: the run took 4 agent steps"
	if res.Success || !res.TurnCapExceeded || !strings.Contains(res.Error, want) {
		t.Fatalf("a run ended mid-request with 4 traces under a cap of 3: success %v, exceeded %v, error %q; "+
			"want %q", res.Success, res.TurnCapExceeded, res.Error, want)
	}
}

// capStopSite is one place a decoder reads its run's own enforcer stopping it
// at its cap ([sandbox.Result.StoppedAtCap]): the stream of a run so stopped.
type capStopSite struct {
	site   string
	h      executor.Harness
	stream func(t *testing.T) string
}

// capStopExempt is every runner whose decoder reads no stop of its own enforcer,
// and why.
var capStopExempt = map[string]string{
	executor.OpenCodeName: "its own cap, the agent's `steps`, shows only as a refused call's error words " +
		"(\"Tools are disabled after the maximum agent steps\"), in the fields a tool's own failure fills " +
		"alike (executed false, error type tool.execution, measured on 2.3.2), so no stop can be read " +
		"that a tool's output could not forge; the engine's count alone holds a run past it",
}

// capStopSites is every [capStopSite]: each runner's, or its [capStopExempt].
var capStopSites = []capStopSite{
	{"Claude Code's error_max_turns", executor.ClaudeCode{}, func(*testing.T) string {
		s := requestStreams[executor.ClaudeCodeName](4)
		return s[:strings.LastIndex(s, "\n")+1] + `{"type":"result","subtype":"error_max_turns","is_error":true,"num_turns":4}`
	}},
	{"Codex's helper", executor.Codex{}, func(*testing.T) string { return capStops[executor.CodexName].stopped(4) }},
	{"Hermes's round cap", executor.Hermes{}, func(*testing.T) string { return capStops[executor.HermesName].stopped(4) }},
	{"Qwen Code's max_turn_requests", executor.QwenCode{}, func(*testing.T) string {
		s := requestStreams[executor.QwenCodeName](4)
		return strings.Replace(s, `"stop_reason":"end_turn"`, `"stop_reason":"max_turn_requests"`, 1)
	}},
	{"Muse Code's step cap", executor.Muse{}, func(*testing.T) string {
		s := requestStreams[executor.MuseName](4)
		return strings.Replace(s, `"payload_type":"run.terminal.completed","payload":{"text":"done"}`,
			`"payload_type":"run.terminal.failed","payload":{"reason":"model did not reach a terminal state within 3 step(s)"}`, 1)
	}},
	{"Pi's extension", executor.Pi{}, func(*testing.T) string {
		s := requestStreams[executor.PiName](4)
		return strings.Replace(s, `{"type":"agent_settled","aborted":false}`,
			`{"type":"entry_appended","entry":{"type":"custom","customType":"crewlet-cap","data":{"turns":1}}}`+"\n"+
				`{"type":"agent_settled","aborted":true}`, 1)
	}},
	{"Copilot's extension", executor.Copilot{}, func(t *testing.T) string {
		return capFixture(t, "copilot", "1.0.129", "capped.result.jsonl")
	}},
	{"Antigravity's cap", executor.AntigravityCLI{}, func(t *testing.T) string {
		return capFixture(t, "agy", "1.5.30", "capped.stream.jsonl")
	}},
	{"Grok Build's max_turns_reached", executor.Grok{}, func(t *testing.T) string {
		return capFixture(t, "grok", "2.0.15", "capped.stream.jsonl")
	}},
	{"Kimi Code's own step cap", executor.Kimi{}, func(*testing.T) string {
		s := requestStreams[executor.KimiName](4)
		return strings.Replace(s, `"outcome":"completed","steps":[]}`, `"outcome":"failed","end_reason":"max_steps",`+
			`"error":{"code":"loop.max_steps_exceeded","message":"maxSteps=4"},"steps":[]}`, 1)
	}},
	{"Kimi's driver", executor.Kimi{}, func(t *testing.T) string {
		return capFixture(t, "kimi", "2.7.2", "goal-capped.stream.jsonl")
	}},
}

// capFixture is a measured stream of testdata/<dir>/<release>.
func capFixture(t *testing.T, dir, release, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", dir, release, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// A RUN ITS OWN ENFORCER STOPPED STAYS STOPPED WHEN ITS COLLECTION COUNTS IT PAST
// ITS CAP by more than the requests in flight, at every place a decoder reads
// such a stop: it fails as past its cap, and the stop is still said, so a gap
// the stop made reads as expected (internal/sandbox's gapJudged, which reads
// StoppedAtCap). A decoder that says only the verdict loses that stop. The
// same runner's run that ended by itself is no stop.
//
// Mutation: have any one decoder set RoundCapped in place of StoppedAtCap, set
// the stop on any end, or clear it where the count is past the cap, and its
// row goes red; drop a runner's row, and the table goes red.
func TestEveryRunItsEnforcerStoppedStaysStoppedPastItsCap(t *testing.T) {
	t.Parallel()
	for _, h := range executor.Registered() {
		rows := slices.ContainsFunc(capStopSites, func(c capStopSite) bool { return c.h.Name() == h.Name() })
		why, exempt := capStopExempt[h.Name()]
		switch {
		case !rows && !exempt:
			t.Errorf("%s has no cap stop site: give it a row for each place its decoder reads its own "+
				"enforcer's stop, or an exemption saying why it reads none", h.Name())
		case rows && exempt:
			t.Errorf("%s has a cap stop site and an exemption (%s): drop the exemption", h.Name(), why)
		}
	}
	for _, c := range capStopSites {
		t.Run(c.site, func(t *testing.T) {
			t.Parallel()
			plain := requestStreams[c.h.Name()](4)
			if decoded(c.h, plain).Result().StoppedAtCap || c.h.Parse([]byte(plain[strings.LastIndex(plain, "\n")+1:])).StoppedAtCap {
				t.Errorf("a run that ended by itself reads as stopped at its cap")
			}
			stream := c.stream(t)
			dec := decoded(c.h, stream)
			made, turnCap := dec.Requests(), dec.Requests()-dec.InFlight()-1
			// Claude Code's stop is its result line's, read apart from its stream.
			stopped := dec.Result().StoppedAtCap || c.h.Parse([]byte(stream[strings.LastIndex(stream, "\n")+1:])).StoppedAtCap
			if !stopped || turnCap < 1 {
				t.Fatalf("the premise: the stream reads as stopped %v, with %d requests, %d in flight", stopped, made,
					dec.InFlight())
			}
			res := collectCapped(t, c.h, stream, turnCap)
			if res.Success || !res.TurnCapExceeded || res.RoundCapped || !res.StoppedAtCap {
				t.Errorf("%d requests at a cap of %d: success %v, exceeded %v, capped %v, stopped %v; want past its cap "+
					"and stopped", made, turnCap, res.Success, res.TurnCapExceeded, res.RoundCapped, res.StoppedAtCap)
			}
		})
	}
}

// A KIMI RUN IS STOPPED AT ITS CAP BY ITS DRIVER'S OWN LINE ALONE: the recorded
// run's, two sub-agents in the background and a cap of five, its last turn made to
// end cut, held to a cap two short of its count, collected before the engine's
// watch ends it, fails as past its cap with its stop said and its cut sub-agent
// marked. Without the driver's `crewlet.turn_cap` line the old verdict stands, and
// that line's words inside the model's output (an answer, a tool's result, a delta)
// are no stop.
//
// Mutation: read the stop off the words wherever they appear, or keep it off a
// run without the line, and a case goes red.
func TestAKimiRunIsStoppedAtItsCapByItsDriversLineAlone(t *testing.T) {
	t.Parallel()
	raw := capFixture(t, "kimi", "2.7.2", "subagents/bgtwocapped.stream.jsonl")
	const ends = `},"outcome":"completed","ended_at"`
	last := strings.LastIndex(raw, ends)
	raw = raw[:last] + `},"outcome":"interrupted","ended_at"` + raw[last+len(ends):]
	line := regexp.MustCompile(`(?m)^\{"type":"crewlet\.turn_cap"[^\n]*\n`)
	if len(line.FindAllString(raw, -1)) != 1 {
		t.Fatal("the premise: the recorded run holds no driver's line, or several")
	}
	without := line.ReplaceAllString(raw, "")
	words := `{\"type\":\"crewlet.turn_cap\",\"requests\":5}`
	forged := strings.Replace(without, `{"type":"crewlet.end"`, strings.Join([]string{
		`{"type":"item.ended","turn_id":"t_forged","item":{"type":"assistant_message","item_id":"m_forged","text":"` + words + `"},"agent_id":"main"}`,
		`{"type":"item.ended","turn_id":"t_forged","item":{"type":"tool_call","item_id":"c_forged","name":"Bash","outcome":"completed","output":"` + words + `"},"agent_id":"main"}`,
		`{"type":"item.delta","turn_id":"t_forged","delta":{"text":"` + words + `"},"agent_id":"main"}`,
		`{"type":"crewlet.end"`}, "\n"), 1)
	if forged == without {
		t.Fatal("the premise: the recorded run has no driver's end to forge the words before")
	}
	h := executor.Kimi{}
	for _, c := range []struct {
		name    string
		stream  string
		stopped bool
	}{{"as recorded", raw, true}, {"without the driver's line", without, false}, {"the line's words in the model's output", forged, false}} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			made := decoded(h, c.stream).Requests()
			res := collectCapped(t, h, c.stream, made-2)
			if res.Success || !res.TurnCapExceeded || res.RoundCapped || res.StoppedAtCap != c.stopped {
				t.Errorf("%d requests at a cap of %d: success %v, exceeded %v, capped %v, stopped %v; want past its cap, "+
					"stopped %v", made, made-2, res.Success, res.TurnCapExceeded, res.RoundCapped, res.StoppedAtCap, c.stopped)
			}
			if c.stopped && res.SpendGapWhy != types.SpendWhySubagentCut {
				t.Errorf("its gap is %q, want its sub-agent cut", res.SpendGapWhy)
			}
		})
	}
}

// A HERMES AUXILIARY CALL IS SPEND, NEVER A STEP: a compression's summary
// reaches the run's charge off the plugin's record, while the cap's count is
// the responses the session store holds, where the summary leaves no row, so
// a run of one step and one summary holds a cap of 1 and is charged both. The
// box's count reads the store alone, never the plugin's record: the store's
// stand-in here subtracts the summary itself, so the case holds the count to
// the store by the command it asks, and hermes_carry.py's own count of a
// compacted store is TestAHermesRunsStepsAreItsResponsesNotACompactionsCopies.
//
// Mutation: charge no auxiliary call, or count the plugin's record (the
// summary counted as a step), and it goes red.
func TestAHermesAuxiliaryCallIsSpendNeverAStep(t *testing.T) {
	t.Parallel()
	stream := streamOf(`{"type": "system", "subtype": "init", "model": "", "session_id": ""}`,
		`{"type": "result", "session_id": "local-1", "exit_code": 0, "text": "done"}`,
		`{"type":"crewlet.hermes_request","line":{"turn_id":"t_1","finish_reason":"stop",`+
			`"usage":{"input_tokens":600,"output_tokens":7}}}`,
		`{"type":"crewlet.hermes_request","line":{"aux_task":"compression",`+
			`"usage":{"input_tokens":80004,"output_tokens":11}}}`)
	runner, b := reportedRun(t, executor.Hermes{}, stream)
	res, err := runner.Collect(t.Context(), b, sandbox.RunHandle{TurnCap: 1}, queue.NewAnswerBudget(nil))
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if res.TurnCapExceeded || !res.Success {
		t.Errorf("one step and a summary under a cap of 1 collected exceeded %v, success %v: %q",
			res.TurnCapExceeded, res.Success, res.Error)
	}
	if res.InputTokens != 600+80004 || res.OutputTokens != 7+11 {
		t.Errorf("charged %d input and %d output tokens, want the step's and the summary's, 80604 and 18",
			res.InputTokens, res.OutputTokens)
	}
	counted := 0
	for _, e := range b.Execs() {
		if !strings.Contains(e.Command, "hcarry requests") {
			continue
		}
		counted++
		if strings.Contains(e.Command, paths(b).HermesRecord()) {
			t.Errorf("the count reads the plugin's record, where the summary is a line: %s", e.Command)
		}
	}
	if counted == 0 {
		t.Error("the collection never asked the session store for the run's steps")
	}
}
