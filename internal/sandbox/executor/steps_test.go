package executor_test

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/runstep"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// shellCall is one command a run made: its id among the run's calls, what it
// printed, a line each, what it exited with, and whether its harness calls it a
// call that went well all the same.
type shellCall struct {
	id      int
	command string
	printed []string
	exit    int
	well    bool
}

// out is what c printed, each line ended with end.
func (c shellCall) out(end string) string {
	var b strings.Builder
	for _, l := range c.printed {
		b.WriteString(l + end)
	}
	return b.String()
}

// or is failed for a command its harness says failed, else well.
func (c shellCall) or(well, failed string) string {
	if c.exit != 0 && !c.well {
		return failed
	}
	return well
}

// code is the code of a command that failed as format says it, "" for one that
// did not.
func (c shellCall) code(format string) string {
	if c.exit == 0 {
		return ""
	}
	return fmt.Sprintf(format, c.exit)
}

// shellStreams is, for each runner, a command as its harness's release streams
// it: the tool that runs one, what its transcript names the command as, and the
// events of one call, which end as that harness ends a command that failed.
var shellStreams = map[string]struct {
	tool, subject string
	events        func(c shellCall) string
}{
	executor.ClaudeCodeName: {"Bash", "%s", func(c shellCall) string {
		return fmt.Sprintf(`{"type":"assistant","message":{"id":"msg_c%[1]d","role":"assistant","content":[{"type":"tool_use","id":"toolu_%[1]d","name":"Bash","input":{"command":%[2]q}}]}}`+"\n"+
			`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_%[1]d","is_error":%[3]s,"content":%[4]q}]}}`,
			c.id, c.command, c.or("false", "true"), c.code("Exit code %d\n")+c.out("\n"))
	}},
	executor.CodexName: {"shell", "/bin/bash -lc '%s'", func(c shellCall) string {
		return fmt.Sprintf(`{"type":"item.started","item":{"id":"item_%[1]d","type":"command_execution","command":%[2]q,"aggregated_output":"","exit_code":null,"status":"in_progress"}}`+"\n"+
			`{"type":"item.completed","item":{"id":"item_%[1]d","type":"command_execution","command":%[2]q,"aggregated_output":%[3]q,"exit_code":%[4]d,"status":%[5]q}}`,
			c.id, "/bin/bash -lc '"+c.command+"'", c.out("\n"), c.exit, c.or("completed", "failed"))
	}},
	// Copilot, Grok Build, Antigravity and OpenCode call a command that failed a
	// success: its code alone tells the two apart.
	executor.CopilotName: {"bash", "%s", func(c shellCall) string {
		return fmt.Sprintf(`{"type":"tool.execution_start","data":{"toolCallId":"call_%[1]d","toolName":"bash","arguments":{"command":%[2]q,"description":"run it"}}}`+"\n"+
			`{"type":"tool.execution_complete","data":{"toolCallId":"call_%[1]d","shellExecution":{"exitCode":%[3]d},"success":true,"result":{"content":%[4]q,"structuredContent":{"shellId":"%[1]d"}}}}`,
			c.id, c.command, c.exit, c.out("\n")+fmt.Sprintf("<shellId: %d completed with exit code %d>", c.id, c.exit))
	}},
	executor.GrokName: {"run_terminal_command", "%s", func(c shellCall) string {
		return fmt.Sprintf(`{"type":"tool_call","toolCallId":"call_%[1]d","title":"run_terminal_command","kind":"execute","status":"pending","toolName":"run_terminal_command","rawInput":{"command":%[2]q,"description":"run it"},"content":[],"locations":[]}`+"\n"+
			`{"type":"tool_call_update","toolCallId":"call_%[1]d","status":"completed","content":[{"type":"content","content":{"type":"text","text":%[3]q}}],"rawOutput":{"type":"Bash","output":[],"output_for_prompt":%[3]q,"exit_code":%[4]d,"signal":null,"timed_out":false}}`,
			c.id, c.command, c.out("\n"), c.exit)
	}},
	executor.AntigravityCLIName: {"run_command", "%s", func(c shellCall) string {
		step := func(state, output string) string {
			return fmt.Sprintf(`{"event":"step_update","step_update":{"conversation_id":"0b5e0000-0000-4000-8000-000000000001","step_index":%d,"state":%q,"step_type":"tool","tool_name":"run_command","tool_info":{"name":"run_command","parameters":{"CommandLine":%q},"output":%q}}}`,
				1000+c.id, state, c.command, output)
		}
		output := "No output from the command."
		if len(c.printed) > 0 {
			output = "Command output:\n" + c.out("\r\n")
		}
		return step("ACTIVE", "") + "\n" + step("DONE", fmt.Sprintf("Command exited with code %d.\n\n%s", c.exit, output))
	}},
	executor.QwenCodeName: {"run_shell_command", "%s", func(c shellCall) string {
		update := func(fields string) string {
			return fmt.Sprintf(`{"jsonrpc":"2.0","method":"session/update","params":{"update":{"toolCallId":"call_%d",%s}}}`, c.id, fields)
		}
		return update(`"sessionUpdate":"tool_call","status":"pending","rawInput":{},"_meta":{"toolName":"run_shell_command"}`) + "\n" +
			update(fmt.Sprintf(`"sessionUpdate":"tool_call_update","status":"in_progress","rawInput":{"command":%q},"_meta":{"toolName":"run_shell_command"}`, c.command)) + "\n" +
			update(fmt.Sprintf(`"sessionUpdate":"tool_call_update","status":%[1]q,"content":[{"type":"content","content":{"type":"text","text":%[4]q}}],"rawOutput":{"type":"shell_result","version":1,"exitCode":%[2]d,"outcome":%[1]q,"output":%[3]q},"_meta":{"toolName":"run_shell_command","durationMs":208}`,
				c.or("completed", "failed"), c.exit, strings.TrimSpace(c.out("\n")), fmt.Sprintf("Command: %s\nExit Code: %d\nProcess Group PGID: 1673", c.command, c.exit)))
	}},
	executor.OpenCodeName: {"shell", "%s", func(c shellCall) string {
		return fmt.Sprintf(`{"type":"tool_use","part":{"messageID":"msg_1","type":"tool","id":"call_%d","tool":"shell","state":{"status":"completed","input":{"command":%q,"description":"run it"},"output":%q,"metadata":{"metadata":{"status":"completed","truncated":false,"exit":%d}},"time":{"start":1797441173166,"end":1797441173319}}}}`,
			c.id, c.command, cmp.Or(c.out("\n"), "(no output)"), c.exit)
	}},
	executor.PiName: {"bash", "%s", func(c shellCall) string {
		return fmt.Sprintf(`{"type":"tool_execution_start","toolCallId":"call_%[1]d","toolName":"bash","args":{"command":%[2]q}}`+"\n"+
			`{"type":"tool_execution_end","toolCallId":"call_%[1]d","toolName":"bash","result":{"content":[{"type":"text","text":%[3]q}],"structuredContent":{"output":%[4]q,"truncated":false,"exit_code":%[5]d,"wall_time_seconds":0}},"isError":%[6]s,"durationMs":18}`,
			c.id, c.command, c.out("\n")+c.code("\n\nCommand exited with code %d"), c.out("\n"), c.exit, c.or("false", "true"))
	}},
	// Muse Code names the command only with its result.
	executor.MuseName: {"bash", "%s", func(c shellCall) string {
		line := func(kind, payload string) string {
			return fmt.Sprintf(`{"stream":{"kind":"session","id":"0b5e0000-0000-4000-8000-000000000001"},"payload_type":%q,"payload":%s}`, kind, payload)
		}
		return line("task.lifecycle.proposed", fmt.Sprintf(`{"event":{"kind":"proposed","task_id":"task_%d","task_kind":"tool.bash"}}`, c.id)) + "\n" +
			line("task.lifecycle.side_effect_intent", fmt.Sprintf(`{"event":{"kind":"side_effect_intent","idempotency_key":"tool:call_%[1]d","operation":"tool:bash","task_id":"task_%[1]d"}}`, c.id)) + "\n" +
			line("tool.result", fmt.Sprintf(`{"call_id":"call_%d","correlation_facts":{"outcome":%q,"tool_name":"bash"},"text":%q}`, c.id,
				c.or("success", "failure"), fmt.Sprintf(`{"command": %q, "exit_code": %d, "terminal_status": %q, "output": %q}`,
					c.command, c.exit, c.or("completed", "failed"), c.out("\n"))))
	}},
	executor.KimiName: {"Bash", "%s", func(c shellCall) string {
		return fmt.Sprintf(`{"type":"item.started","turn_id":"t_1","item":{"type":"tool_call","item_id":"call_%[1]d","status":"running","name":"Bash","stage":"input","input_text":"{\"comm"},"agent_id":"main"}`+"\n"+
			`{"type":"item.updated","turn_id":"t_1","item_id":"call_%[1]d","set":{"stage":"executing","input":{"command":%[2]q}},"agent_id":"main"}`+"\n"+
			`{"type":"item.ended","turn_id":"t_1","item":{"type":"tool_call","item_id":"call_%[1]d","status":"ended","name":"Bash","input":{"command":%[2]q},"outcome":%[3]q,%[4]q:%[5]q},"agent_id":"main"}`,
			c.id, c.command, c.or("completed", "failed"), c.or("output", "error"),
			cmp.Or(c.out("\n"), c.code("Process exited with code %d\n"))+c.code("Command failed with exit code: %d."))
	}},
	executor.HermesName: {"terminal", "%s", func(c shellCall) string {
		return fmt.Sprintf(`{"type":"tool_use","name":"terminal","tool_call_id":"call_%[1]d","input":{"command":%[2]q}}`+"\n"+
			`{"type":"tool_result","name":"terminal","tool_call_id":"call_%[1]d","output":%[3]q,"duration_ms":30,"is_error":%[4]s}`,
			c.id, c.command, fmt.Sprintf(`{"output": %q, "exit_code": %d, "error": null}`, strings.TrimSpace(c.out("\n")), c.exit),
			c.or("false", "true"))
	}},
}

// withCalls is h's stream of a run of one request, with events after its first
// line.
func withCalls(h executor.Harness, events ...string) string {
	first, rest, _ := strings.Cut(requestStreams[h.Name()](1), "\n")
	return streamOf(first, strings.Join(events, "\n"), rest)
}

// A COMMAND THAT FAILED IS A STEP OF ITS RUN AND A FAILED CALL OF ITS
// TRANSCRIPT, for every runner, whatever its harness calls it: Copilot, Grok
// Build, Antigravity and OpenCode file one as a call that completed, and a
// reviewer told nothing would take a red test run for a clean one. Made again,
// it is the same step, which then worked. A runner with no row fails the table.
//
// Mutations, each red on its runner's row: read a call's status alone; count
// the call as Muse Code starts it and again as it names it; leave Copilot's
// last line or Antigravity's carriage returns in what a command printed; lose
// the steps where the result file stands for the stream (Claude Code).
func TestEveryRunnersFailedCommandIsAStepOfItsRun(t *testing.T) {
	t.Parallel()
	for _, h := range executor.Registered() {
		shell, ok := shellStreams[h.Name()]
		if !ok {
			t.Errorf("%s has no shell stream: give it one with the events its release streams of a command", h.Name())
			continue
		}
		t.Run(h.Name(), func(t *testing.T) {
			t.Parallel()
			const command = "make test"
			res := collectCapped(t, h, withCalls(h,
				shell.events(shellCall{id: 1, command: command, printed: []string{"one", "two tests failed"}, exit: 3}),
				shell.events(shellCall{id: 2, command: command, printed: []string{"fine"}})), 0)
			want := []runstep.Step{{Tool: shell.tool, Call: fmt.Sprintf(shell.subject, command), Made: 2, Failed: 1,
				Worked: true, At: 1, Of: 2, First: "exit code 3: one (+1 more line(s))", Last: "two tests failed"}}
			if !slices.Equal(res.Steps, want) || res.StepsDropped != 0 {
				t.Errorf("steps = %+v, %d dropped\nwant    %+v", res.Steps, res.StepsDropped, want)
			}
			for _, line := range []string{
				`\[failed 1( [^]]*)?\] exit code 3: one \(\+1 more line\(s\)\)`,
				`\[ok 2( [^]]*)?\]`,
			} {
				if !regexp.MustCompile(`(?m)^` + line + `$`).MatchString(res.Transcript) {
					t.Errorf("no line of the transcript matches %s:\n%s", line, res.Transcript)
				}
			}
			if !strings.Contains(res.Transcript, fmt.Sprintf(shell.subject, command)) {
				t.Errorf("the transcript names no command:\n%s", res.Transcript)
			}
		})
	}
}

// A COMMAND THAT PRINTED NOTHING FAILED WITH ITS CODE ALONE. Kimi Code, OpenCode
// and Antigravity say that it did in words of their own: read as the command's,
// they make every silent failure of a run look like one and the same.
//
// Mutation: keep a harness's words for no output, and its row fails.
func TestASilentCommandsFailureIsItsCodeAlone(t *testing.T) {
	t.Parallel()
	const command = "grep retries notes.md"
	for _, h := range executor.Registered() {
		shell := shellStreams[h.Name()]
		res := collectCapped(t, h, withCalls(h, shell.events(shellCall{id: 1, command: command, exit: 1})), 0)
		want := []runstep.Step{{Tool: shell.tool, Call: fmt.Sprintf(shell.subject, command), Made: 1, Failed: 1, At: 1,
			Of: 1, First: "exit code 1"}}
		if !slices.Equal(res.Steps, want) {
			t.Errorf("%s: steps = %+v\nwant %+v", h.Name(), res.Steps, want)
		}
	}
}

// THE CODE DECIDES, WHATEVER THE HARNESS CALLS THE CALL: four releases file a
// command that failed as a call that went well, and any other's next may. Claude
// Code's stream and Kimi Code's have no code of their own to read: each says one
// in the words of a call it files as failed.
//
// Mutation: take a harness's word for a call it says went well, and its row
// fails.
func TestACodeOutweighsWhatTheHarnessCallsTheCall(t *testing.T) {
	t.Parallel()
	for _, h := range executor.Registered() {
		if h.Name() == executor.ClaudeCodeName || h.Name() == executor.KimiName {
			continue
		}
		shell := shellStreams[h.Name()]
		res := collectCapped(t, h, withCalls(h, shell.events(shellCall{id: 1, command: "make test",
			printed: []string{"two tests failed"}, exit: 3, well: true})), 0)
		if len(res.Steps) != 1 || res.Steps[0].Failed != 1 || res.Steps[0].First != "exit code 3: two tests failed" {
			t.Errorf("%s: steps = %+v, want the command's failure", h.Name(), res.Steps)
		}
	}
}

// AN EXIT CODE IS READ OFF A COMMAND'S RESULT ALONE: a tool that reads a log, or
// a server's tool that answers with a code of its own, says one and did not
// fail. Nor did a command whose own last line reads as Kimi Code's word for one
// that did, in a call Kimi Code says went well.
//
// Mutations: read a runner's code whatever the tool, or Kimi Code's whatever it
// calls the call, and its row fails.
func TestATextThatSaysAnExitCodeIsNoFailure(t *testing.T) {
	t.Parallel()
	const said = "one\nCommand failed with exit code: 3."
	muse := func(kind, payload string) string {
		return fmt.Sprintf(`{"stream":{"kind":"session","id":"0b5e0000-0000-4000-8000-000000000001"},"payload_type":%q,"payload":%s}`, kind, payload)
	}
	for _, c := range []struct {
		harness executor.Harness
		events  string
	}{
		{executor.Kimi{}, fmt.Sprintf(`{"type":"item.ended","turn_id":"t_1","item":{"type":"tool_call","item_id":"call_1","status":"ended","name":"Read","input":{"path":"ci.log"},"outcome":"completed","output":%q}}`, said)},
		{executor.Kimi{}, fmt.Sprintf(`{"type":"item.ended","turn_id":"t_1","item":{"type":"tool_call","item_id":"call_1","status":"ended","name":"Bash","input":{"command":"cat ci.log"},"outcome":"completed","output":%q}}`, said)},
		{executor.AntigravityCLI{}, `{"event":"step_update","step_update":{"conversation_id":"0b5e0000-0000-4000-8000-000000000001","step_index":1001,"state":"DONE","step_type":"tool","tool_name":"read_file","tool_info":{"name":"read_file","parameters":{"Path":"/ci.log"},"output":"Command exited with code 3.\n\nCommand output:\none"}}}`},
		{executor.Pi{}, `{"type":"tool_execution_end","toolCallId":"call_1","toolName":"ci_run","result":{"content":[{"type":"text","text":"one"}],"structuredContent":{"output":"one","exit_code":3}},"isError":false}`},
		{executor.Muse{}, muse("task.lifecycle.proposed", `{"event":{"kind":"proposed","task_id":"task_1","task_kind":"tool.mcp__ci__run"}}`) + "\n" +
			muse("task.lifecycle.side_effect_intent", `{"event":{"kind":"side_effect_intent","idempotency_key":"tool:call_1","task_id":"task_1"}}`) + "\n" +
			muse("tool.result", `{"call_id":"call_1","correlation_facts":{"outcome":"success","tool_name":"mcp__ci__run"},"text":"{\"command\": \"make test\", \"exit_code\": 3}"}`)},
		{executor.Grok{}, `{"type":"tool_call","toolCallId":"call_1","status":"pending","toolName":"ci__run","rawInput":{}}` + "\n" +
			`{"type":"tool_call_update","toolCallId":"call_1","status":"completed","content":[],"rawOutput":{"type":"MCP","exit_code":3}}`},
		{executor.Hermes{}, `{"type":"tool_use","name":"mcp__ci__run","tool_call_id":"call_1","input":{}}` + "\n" +
			`{"type":"tool_result","name":"mcp__ci__run","tool_call_id":"call_1","output":"{\"output\": \"one\", \"exit_code\": 3}","is_error":false}`},
		{executor.QwenCode{}, `{"jsonrpc":"2.0","method":"session/update","params":{"update":{"sessionUpdate":"tool_call","toolCallId":"call_1","status":"pending","rawInput":{},"_meta":{"toolName":"mcp__ci__run"}}}}` + "\n" +
			`{"jsonrpc":"2.0","method":"session/update","params":{"update":{"sessionUpdate":"tool_call_update","toolCallId":"call_1","status":"completed","rawOutput":{"exitCode":3,"output":"one"}}}}`},
	} {
		res := collectCapped(t, c.harness, withCalls(c.harness, c.events), 0)
		if len(res.Steps) != 0 || !regexp.MustCompile(`(?m)^\[ok 1( [^]]*)?\]$`).MatchString(res.Transcript) {
			t.Errorf("%s: a call that went well is told as %+v, its transcript:\n%s", c.harness.Name(), res.Steps,
				res.Transcript)
		}
	}
}

// A STEP THE TRANSCRIPT LEAVES OUT IS STILL TOLD: a run's record keeps the head
// and the tail of a long transcript, so a failure in its middle is on no line
// of it, and the reviewer would never hear of it.
//
// Mutation: read the steps off the transcript the record keeps.
func TestAStepTheTranscriptLeavesOutIsStillTold(t *testing.T) {
	t.Parallel()
	h := executor.Codex{}
	shell := shellStreams[h.Name()]
	var events []string
	const calls = 3001
	for id := 1; id <= calls; id++ {
		c := shellCall{id: id, command: fmt.Sprintf("echo %d %s", id, strings.Repeat("x", 100)), printed: []string{"fine"}}
		if id == calls/3 {
			c = shellCall{id: id, command: "make test", printed: []string{"two tests failed"}, exit: 3}
		}
		events = append(events, shell.events(c))
	}
	res := collectCapped(t, h, withCalls(h, events...), 0)
	if res.TranscriptElidedLines == 0 || strings.Contains(res.Transcript, "two tests failed") {
		t.Fatalf("the transcript is %d bytes and leaves out %d lines; want the failure among them",
			len(res.Transcript), res.TranscriptElidedLines)
	}
	want := []runstep.Step{{Tool: "shell", Call: "/bin/bash -lc 'make test'", Made: 1, Failed: 1, At: calls / 3,
		Of: calls, First: "exit code 3: two tests failed"}}
	if !slices.Equal(res.Steps, want) || res.StepsDropped != 0 {
		t.Errorf("steps = %+v, %d dropped\nwant    %+v", res.Steps, res.StepsDropped, want)
	}
}
