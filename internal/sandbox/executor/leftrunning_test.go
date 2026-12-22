package executor_test

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/runstep"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// leftStreams is, for each runner whose harness lets a command run on past the
// call that started it, what the run's stream says, its script's lines included:
// as that call goes, its return on the last line; as the command ends with exit;
// and as the model stops it, "" where the stream says nothing of that. Measured
// on the releases the runners pin.
var leftStreams = map[string]struct {
	left    func(id int, command string) string
	ended   func(id, exit int) string
	stopped func(id int) string
	// failure is what a run is told of a command that exited 3.
	failure string
}{
	executor.ClaudeCodeName: {func(id int, command string) string {
		return fmt.Sprintf(`{"type":"assistant","message":{"id":"msg_c%[1]d","role":"assistant","content":[{"type":"tool_use","id":"toolu_%[1]d","name":"Bash","input":{"command":%[2]q,"run_in_background":true}}]}}`+"\n"+
			`{"type":"system","subtype":"task_started","task_id":"b%[1]d","tool_use_id":"toolu_%[1]d","is_backgrounded":true,"task_type":"local_bash"}`+"\n"+
			`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_%[1]d","is_error":false,"content":"Command running in background with ID: b%[1]d."}]},"tool_use_result":{"stdout":"","stderr":"","interrupted":false,"backgroundTaskId":"b%[1]d"}}`,
			id, command)
	}, func(id, exit int) string {
		if exit == 0 {
			return claudeTaskEnd(id, "completed", `Background command "run it" completed (exit code 0)`)
		}
		return claudeTaskEnd(id, "failed", fmt.Sprintf(`Background command "run it" failed with exit code %d`, exit))
	}, func(id int) string { return claudeTaskEnd(id, "stopped", "run it") }, "exit code 3"},
	executor.CodexName: {func(id int, command string) string {
		return fmt.Sprintf(`{"type":"item.started","item":{"id":"item_1%d","type":"command_execution","command":%q,"aggregated_output":"","exit_code":null,"status":"in_progress"}}`, id, command)
	}, func(id, exit int) string {
		return fmt.Sprintf(`{"type":"item.completed","item":{"id":"item_1%d","type":"command_execution","command":"","aggregated_output":"","exit_code":%d,"status":%q}}`,
			id, exit, shellCall{exit: exit}.or("completed", "failed"))
	}, func(int) string { return "" }, "exit code 3"},
	executor.CopilotName: {func(id int, command string) string {
		return fmt.Sprintf(`{"type":"tool.execution_start","data":{"toolCallId":"call_%[1]d","toolName":"bash","arguments":{"command":%[2]q,"mode":"async"}}}`+"\n"+
			`{"type":"tool.execution_complete","data":{"toolCallId":"call_%[1]d","success":true,"result":{"content":"<command started in background with shellId: %[1]d>","structuredContent":{"shellId":"%[1]d"}}}}`,
			id, command)
	}, func(id, exit int) string {
		return copilotPiece(id, 0, "two tests ") + "\n" + copilotPiece(id, 1, "failed\n") + "\n" +
			fmt.Sprintf(`{"type":"system.notification","data":{"kind":{"type":"shell_completed","shellId":"%d","exitCode":%d}}}`, id, exit)
	}, func(id int) string {
		return fmt.Sprintf(`{"type":"tool.execution_start","data":{"toolCallId":"stop_%[1]d","toolName":"stop_bash","arguments":{"shellId":"%[1]d"}}}`+"\n"+
			`{"type":"tool.execution_complete","data":{"toolCallId":"stop_%[1]d","success":true,"result":{"content":"<command with id: %[1]d stopped>","structuredContent":{"shellId":"%[1]d"}}}}`, id)
	}, "exit code 3: two tests failed"},
	executor.GrokName: {func(id int, command string) string {
		return fmt.Sprintf(`{"type":"tool_call","toolCallId":"call_%[1]d","kind":"execute","status":"pending","toolName":"run_terminal_command","rawInput":{"command":%[2]q}}`+"\n"+
			`{"type":"tool_call_update","toolCallId":"call_%[1]d","status":"completed","content":[],"rawOutput":{"type":"BackgroundTaskStarted","task_id":"call_%[1]d","task_type":"bash","output_file":"/terminals/%[1]d.txt","status":"running","command":%[2]q,"summary":"Background task %[1]d started"}}`,
			id, command)
	}, func(id, exit int) string {
		return fmt.Sprintf(`{"type":"crewlet.shell","task_id":"call_%d","status":%q,"exit_code":%d}`, id,
			shellCall{exit: exit}.or("succeeded", "failed"), exit)
	}, func(id int) string {
		return fmt.Sprintf(`{"type":"crewlet.shell","task_id":"call_%d","status":"aborted","exit_code":null}`, id)
	}, "exit code 3"},
	executor.AntigravityCLIName: {func(id int, command string) string {
		return fmt.Sprintf(`{"event":"step_update","step_update":{"conversation_id":"0b5e0000-0000-4000-8000-000000000001","step_index":100%d,"state":"ACTIVE","step_type":"tool","tool_name":"run_command","tool_info":{"name":"run_command","parameters":{"CommandLine":%q}}}}`, id, command)
	}, func(id, exit int) string {
		return fmt.Sprintf(`{"event":"step_update","step_update":{"conversation_id":"0b5e0000-0000-4000-8000-000000000001","step_index":100%d,"state":"DONE","step_type":"tool","tool_name":"run_command","duration_seconds":1,"tool_info":{"name":"run_command","parameters":{},"output":"Duration: 1s\nCommand exited with code %d.\n\nCommand output:\n"}}}`, id, exit)
	}, func(int) string { return "" }, "exit code 3"},
	// Qwen Code tells an end twice, and with no code.
	executor.QwenCodeName: {func(id int, command string) string {
		return qwenUpdate(id, `"sessionUpdate":"tool_call","status":"pending","rawInput":{},"_meta":{"toolName":"run_shell_command"}`) + "\n" +
			qwenUpdate(id, fmt.Sprintf(`"sessionUpdate":"tool_call_update","status":"in_progress","rawInput":{"command":%q,"is_background":true},"_meta":{"toolName":"run_shell_command"}`, command)) + "\n" +
			qwenUpdate(id, fmt.Sprintf(`"sessionUpdate":"tool_call_update","status":"completed","content":[],"rawOutput":"Background shell bg_%d started (pid 720).","_meta":{"toolName":"run_shell_command","durationMs":20}`, id))
	}, func(id, exit int) string {
		return qwenTaskEnd("shell", fmt.Sprintf("bg_%d", id), shellCall{exit: exit}.or("completed", "failed"))
	}, func(id int) string { return qwenTaskEnd("shell", fmt.Sprintf("bg_%d", id), "cancelled") }, "failed"},
	executor.OpenCodeName: {func(id int, command string) string {
		return fmt.Sprintf(`{"type":"tool_use","part":{"messageID":"msg_1","type":"tool","id":"call_%[1]d","tool":"shell","state":{"status":"completed","input":{"command":%[2]q,"background":true},"output":"Command moved to the background (shell ID: sh_%[1]d).","metadata":{"metadata":{"status":"running","truncated":false,"shellID":"sh_%[1]d","pid":733}},"time":{"start":1797441173166,"end":1797441173319}}}}`,
			id, command)
	}, func(id, exit int) string {
		return fmt.Sprintf(`{"type":"crewlet.shell","shell":"sh_%d","status":"exited","exit":%d}`, id, exit)
	}, func(id int) string {
		return fmt.Sprintf(`{"type":"crewlet.shell","shell":"sh_%d","status":"exited"}`, id)
	},
		"exit code 3"},
	executor.MuseName: {func(id int, command string) string {
		return museLine("task.lifecycle.proposed", fmt.Sprintf(`{"event":{"kind":"proposed","task_id":"task_%d","task_kind":"tool.bash"}}`, id)) + "\n" +
			museLine("task.lifecycle.side_effect_intent", fmt.Sprintf(`{"event":{"kind":"side_effect_intent","idempotency_key":"tool:call_%[1]d","operation":"tool:bash","task_id":"task_%[1]d"}}`, id)) + "\n" +
			museLine("tool.result", fmt.Sprintf(`{"call_id":"call_%d","text":%q}`, id,
				fmt.Sprintf(`{"chunk_id": "exec-%d-1", "command": %q, "execution_state": "background_running", "output": ""}`, id, command)))
	}, func(id, exit int) string {
		return museShellEnd(id, fmt.Sprintf(`"exit_code": %d, "terminal_status": %q`, exit, shellCall{exit: exit}.or("completed", "failed")))
	}, func(id int) string {
		return museShellEnd(id, `"terminal_status": "cancelled", "terminal_reason": "terminated by bash_input"`)
	}, "exit code 3"},
	executor.KimiName: {func(id int, command string) string {
		return fmt.Sprintf(`{"type":"item.ended","turn_id":"t_1","item":{"type":"tool_call","item_id":"call_%[1]d","status":"ended","name":"Bash","input":{"command":%[2]q,"run_in_background":true},"task_id":"bash-%[1]d","outcome":"completed","output":"task_id: bash-%[1]d\nstatus: running"},"agent_id":"main"}`, id, command)
	}, func(id, exit int) string {
		return kimiTaskEnd(id, shellCall{exit: exit}.or("completed", "failed"), exit)
	},
		func(id int) string { return kimiTaskEnd(id, "killed", -1) }, "exit code 3"},
	// Hermes tells an end only where the model asks after the command.
	executor.HermesName: {func(id int, command string) string {
		return hermesTold("terminal", fmt.Sprintf("call_%d", id), fmt.Sprintf(`{"command":%q,"background":true}`, command),
			fmt.Sprintf(`{"output": "Background process started", "session_id": "proc_%d", "pid": 2119, "exit_code": 0, "error": null}`, id))
	}, func(id, exit int) string {
		return hermesTold("process_manage", fmt.Sprintf("poll_%d", id), fmt.Sprintf(`{"action":"poll","session_id":"proc_%d"}`, id),
			fmt.Sprintf(`{"session_id": "proc_%d", "status": "exited", "output_preview": "", "exit_code": %d, "completion_reason": "exited"}`, id, exit))
	}, func(id int) string {
		return hermesTold("process_manage", fmt.Sprintf("kill_%d", id), fmt.Sprintf(`{"action":"kill","session_id":"proc_%d"}`, id),
			fmt.Sprintf(`{"status": "killed", "session_id": "proc_%d", "completion_reason": "killed", "output": ""}`, id))
	}, "exit code 3"},
}

func claudeTaskEnd(id int, status, summary string) string {
	return fmt.Sprintf(`{"type":"system","subtype":"task_notification","task_id":"b%[1]d","tool_use_id":"toolu_%[1]d","status":%[2]q,"summary":%[3]q}`,
		id, status, summary)
}

func qwenTaskEnd(kind, task, status string) string {
	notice := func(source string) string {
		return fmt.Sprintf(`{"jsonrpc":"2.0","method":"session/update","params":{"update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"Background %[2]s."},"_meta":{"source":%[1]q,"backgroundTask":{"taskId":%[3]q,"status":%[4]q,"kind":%[2]q}}}}}`,
			source, kind, task, status)
	}
	return notice("background_task_completed") + "\n" + notice("background_notification")
}

func museShellEnd(id int, how string) string {
	return fmt.Sprintf(`{"payload_type":"crewlet.muse_shell_ended","line":%s}`, museLine("runtime.session",
		fmt.Sprintf(`{"event":{"chunk":%q,"kind":"output","task_id":"task_%d"}}`, fmt.Sprintf(`{"chunk_id": "exec-%d-2", "command": "make", %s, "output": ""}`, id, how), id)))
}

// kimiTaskEnd is a line of Kimi Code's own record, which a run's stream has after
// its script's mark.
func kimiTaskEnd(id int, status string, exit int) string {
	return fmt.Sprintf(`{"type":"crewlet.usage"}`+"\n"+`{"type":"task.terminated","agentId":"main","info":{"taskId":"bash-%d","status":%q,"kind":"process","exitCode":%d}}`, id, status, exit)
}

func hermesTold(tool, call, input, output string) string {
	return fmt.Sprintf(`{"type":"tool_use","name":%[1]q,"tool_call_id":%[2]q,"input":%[3]s}`+"\n"+
		`{"type":"tool_result","name":%[1]q,"tool_call_id":%[2]q,"output":%[4]q,"duration_ms":9,"is_error":false}`, tool, call, input, output)
}

// callResults is the result lines of a transcript, how long each call took left
// out.
func callResults(transcript string) []string {
	var results []string
	for _, l := range regexp.MustCompile(`(?m)^\[(?:ok|failed) .*$`).FindAllString(transcript, -1) {
		results = append(results, regexp.MustCompile(`^(\[\w+ \d+)[^]]*\]`).ReplaceAllString(l, "$1]"))
	}
	return results
}

// A COMMAND A CALL LEFT RUNNING HAS ITS RESULT ONCE IT ENDS, for every runner:
// each harness files the call as one that went well, with the command barely
// begun, so a test run that fails a minute later would be told as one that
// passed. One the model stopped, or that still ran as the run ended, has no
// result, since nobody knows how it would have ended.
//
// Mutations, each red on its runner's row: take the call's return for its
// result; miss an end, or how it ended; take a stopped command for one that
// failed.
func TestACommandLeftRunningHasItsResultOnceItEnds(t *testing.T) {
	t.Parallel()
	for _, h := range executor.Registered() {
		if h.Name() == executor.PiName {
			continue // Its one shell tool waits for every command (1.6.0).
		}
		stream, ok := leftStreams[h.Name()]
		if !ok {
			t.Errorf("%s has no row: give it one with what its release streams of a command left running", h.Name())
			continue
		}
		res := collectCapped(t, h, withCalls(h, stream.left(1, "make test"), stream.left(2, "make lint"),
			stream.left(3, "npm run dev"), stream.left(4, "sleep 100000"), stream.stopped(3), stream.ended(2, 0),
			stream.ended(1, 3)), 0)
		if len(res.Steps) != 1 {
			t.Errorf("%s: steps = %+v, want the one that failed\n%s", h.Name(), res.Steps, res.Transcript)
			continue
		}
		want := runstep.Step{Tool: res.Steps[0].Tool, Call: "make test", Made: 1, Failed: 1, At: 1, Of: res.Steps[0].Of,
			First: stream.failure}
		if res.Steps[0] != want {
			t.Errorf("%s: step = %+v\nwant %+v", h.Name(), res.Steps[0], want)
		}
		var own []string
		for _, l := range callResults(res.Transcript) {
			// The rest are of the calls that asked after a command or stopped one.
			if regexp.MustCompile(`^\[\w+ [1-4]\]`).MatchString(l) {
				own = append(own, l)
			}
		}
		if want := []string{"[ok 2]", "[failed 1] " + stream.failure}; !slices.Equal(own, want) {
			t.Errorf("%s: the calls' results read %q, want %q\n%s", h.Name(), own, want, res.Transcript)
		}
	}
}

// AN END TOLD BEFORE THE CALL RETURNS IS THAT CALL'S: Claude Code and Qwen Code
// say a command that fails at once is over first, and then that the call left it
// running.
//
// Mutation: drop an end no call has left running yet.
func TestAnEndToldBeforeItsCallReturnsIsItsResult(t *testing.T) {
	t.Parallel()
	for _, h := range []executor.Harness{executor.ClaudeCode{}, executor.QwenCode{}} {
		stream := leftStreams[h.Name()]
		call := strings.Split(stream.left(1, "make test"), "\n")
		first, later, _ := strings.Cut(stream.ended(1, 3), "\n")
		last := len(call) - 1
		res := collectCapped(t, h, withCalls(h, slices.Concat(call[:last], []string{first, call[last], later})...), 0)
		if got := callResults(res.Transcript); !slices.Equal(got, []string{"[failed 1] " + stream.failure}) {
			t.Errorf("%s: the call's results read %q, want its command's failure\n%s", h.Name(), got, res.Transcript)
		}
	}
}

// WHAT THE MODEL SAID WHILE A COMMAND RAN STANDS BEFORE ITS RESULT, as an entry
// of its own: Qwen Code and Grok Build stream its words a piece at a time, which
// wait to be written as one.
//
// Mutation: write the result ahead of the words still waiting.
func TestWordsSaidWhileACommandRanStandBeforeItsResult(t *testing.T) {
	t.Parallel()
	for h, piece := range map[executor.Harness]string{
		executor.QwenCode{}: `{"jsonrpc":"2.0","method":"session/update","params":{"update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":%q}}}}`,
		executor.Grok{}:     `{"type":"text","data":%q}`,
	} {
		say := func(words string) string { return fmt.Sprintf(piece, words) }
		stream := leftStreams[h.Name()]
		res := collectCapped(t, h, withCalls(h, stream.left(1, "make test"), say("Waiting for "), say("the tests."),
			stream.ended(1, 3), say("They failed.")), 0)
		want := "\nWaiting for the tests.\n[failed 1] " + stream.failure + "\nThey failed."
		if !strings.Contains(res.Transcript, want) {
			t.Errorf("%s: the transcript reads\n%s\nwant in it%s", h.Name(), res.Transcript, want)
		}
	}
}

// EACH HARNESS'S OWN WAYS OF TELLING AN END, one result to a call whichever come:
// a command that merely took long is told ended as one left running is, a model
// that looks finds an end before the harness tells it, and a time limit or a
// signal leaves no code.
//
// Mutation: read an end whoever told of it first, or a call by its status alone,
// and a case goes red.
func TestACommandsEndIsToldOnceHoweverItIsLearned(t *testing.T) {
	t.Parallel()
	left := func(h executor.Harness) string { return leftStreams[h.Name()].left(1, "make test") }
	ended := func(h executor.Harness) string { return leftStreams[h.Name()].ended(1, 3) }
	bash := func(id int, outcome, text string) string {
		return museLine("task.lifecycle.proposed", fmt.Sprintf(`{"event":{"kind":"proposed","task_id":"task_%d","task_kind":"tool.%s"}}`, id, map[bool]string{true: "bash", false: "bash_input"}[id == 1])) + "\n" +
			museLine("task.lifecycle.side_effect_intent", fmt.Sprintf(`{"event":{"kind":"side_effect_intent","idempotency_key":"tool:call_%[1]d","task_id":"task_%[1]d"}}`, id)) + "\n" +
			museLine("tool.result", fmt.Sprintf(`{"call_id":"call_%d","correlation_facts":{"outcome":%q},"text":%q}`, id, outcome, text))
	}
	claude := strings.Split(shellStreams[executor.ClaudeCodeName].events(shellCall{id: 1, command: "make test",
		printed: []string{"two tests failed"}, exit: 3}), "\n")
	for name, tc := range map[string]struct {
		harness executor.Harness
		events  []string
		want    []string
	}{
		"Claude Code, a command waited for past two seconds": {executor.ClaudeCode{},
			[]string{claude[0], claudeTaskEnd(1, "failed", `Background command "run it" failed with exit code 3`), claude[1]},
			[]string{"[failed 1] exit code 3: two tests failed"}},
		"Claude Code, a watched command": {executor.ClaudeCode{}, []string{
			`{"type":"assistant","message":{"id":"msg_c1","role":"assistant","content":[{"type":"tool_use","id":"toolu_1","name":"Monitor","input":{"command":"make watch"}}]}}`,
			`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"Monitor started (task b1)."}]},"tool_use_result":{"taskId":"b1","timeoutMs":30000}}`,
			claudeTaskEnd(1, "failed", `Monitor "watch it" script failed (exit 3)`)}, []string{"[failed 1] exit code 3"}},
		"Copilot, read before it was told": {executor.Copilot{}, []string{left(executor.Copilot{}),
			`{"type":"tool.execution_start","data":{"toolCallId":"read_1","toolName":"read_bash","arguments":{"shellId":"1"}}}`,
			`{"type":"tool.execution_complete","data":{"toolCallId":"read_1","success":true,"result":{"content":"two tests failed\n<shellId: 1 completed with exit code 3>","structuredContent":{"shellId":"1"}}}}`,
			ended(executor.Copilot{})}, []string{"[failed 1] exit code 3: two tests failed", "[ok 2]"}},
		"Hermes, waited for, then listed": {executor.Hermes{}, []string{left(executor.Hermes{}),
			hermesTold("process_manage", "wait_1", `{"action":"wait","session_id":"proc_1"}`, `{"status": "exited", "exit_code": 3, "completion_reason": "exited", "output": "two tests failed\n"}`),
			hermesTold("process_manage", "list_1", `{"action":"list"}`, `{"processes": [{"session_id": "proc_1", "status": "exited", "exit_code": 3, "completion_reason": "exited"}]}`)},
			[]string{"[failed 1] exit code 3: two tests failed", "[ok 2]", "[ok 3]"}},
		"Hermes, listed while it runs, then listed": {executor.Hermes{}, []string{left(executor.Hermes{}),
			hermesTold("process_manage", "list_1", `{"action":"list"}`, `{"processes": [{"session_id": "proc_1", "status": "running"}]}`),
			hermesTold("process_manage", "list_2", `{"action":"list"}`, `{"processes": [{"session_id": "proc_1", "status": "exited", "exit_code": 3, "completion_reason": "exited", "output_preview": "two tests failed\n"}]}`)},
			[]string{"[ok 2]", "[failed 1] exit code 3: two tests failed", "[ok 3]"}},
		"Qwen Code, a watched command": {executor.QwenCode{}, []string{
			qwenUpdate(1, `"sessionUpdate":"tool_call","status":"pending","rawInput":{},"_meta":{"toolName":"monitor"}`),
			qwenUpdate(1, `"sessionUpdate":"tool_call_update","status":"in_progress","rawInput":{"command":"make watch"},"_meta":{"toolName":"monitor"}`),
			qwenUpdate(1, `"sessionUpdate":"tool_call_update","status":"completed","rawOutput":"Monitor started: watch (it) (mon_1)","_meta":{"toolName":"monitor"}`),
			qwenTaskEnd("monitor", "mon_1", "failed")}, []string{"[failed 1] failed"}},
		"Kimi Code, past its time": {executor.Kimi{}, []string{left(executor.Kimi{}), kimiTaskEnd(1, "timed_out", -1)},
			[]string{"[failed 1] timed out"}},
		"OpenCode, past its time": {executor.OpenCode{}, []string{left(executor.OpenCode{}),
			`{"type":"crewlet.shell","shell":"sh_1","status":"timeout"}`}, []string{"[failed 1] timed out"}},
		"Muse Code, ended by a signal": {executor.Muse{}, []string{left(executor.Muse{}),
			museShellEnd(1, `"terminal_status": "failed", "terminal_reason": "process exited with signal: 9 (SIGKILL)"`)},
			[]string{"[failed 1] process exited with signal: 9 (SIGKILL)"}},
		"Muse Code, waited for and ended by a signal": {executor.Muse{}, []string{bash(1, "failure",
			`{"command": "make test", "terminal_status": "failed", "terminal_reason": "process exited with signal: 9 (SIGKILL)", "output": "out\n"}`)},
			[]string{"[failed 1] process exited with signal: 9 (SIGKILL)"}},
		"Muse Code, stopped by a call that did what it was for": {executor.Muse{}, []string{left(executor.Muse{}), bash(2, "cancelled",
			`{"command": "make test", "terminal_status": "cancelled", "terminal_reason": "terminated by bash_input", "output": ""}`),
			leftStreams[executor.MuseName].stopped(1)}, []string{"[ok 2]"}},
		"Muse Code, nothing there to stop": {executor.Muse{}, []string{bash(2, "failure", "tool failed: unified exec session 99 is not live")},
			[]string{"[failed 1] tool failed: unified exec session 99 is not live"}},
	} {
		res := collectCapped(t, tc.harness, withCalls(tc.harness, tc.events...), 0)
		if got := callResults(res.Transcript); !slices.Equal(got, tc.want) {
			t.Errorf("%s: the calls' results read %q, want %q\n%s", name, got, tc.want, res.Transcript)
		}
	}
}
