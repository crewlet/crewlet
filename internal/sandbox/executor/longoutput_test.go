package executor_test

import (
	"cmp"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/runstep"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// longForm is a way a harness's release streams a command that failed and
// printed a lot.
type longForm struct {
	// events is the stream's lines of one that exited 3 having printed printed.
	events func(printed string) string
	// noEnd is whether they leave out how a long output ended.
	noEnd bool
	// told is what the step's first line opens on, where that is not the code
	// and the output's own first line.
	told string
}

// longForms is, for each runner, the forms its harness gives such a command, each
// measured on the release its runner names. A harness that shows a part cuts it
// at a character, inside a line, but where its row says otherwise.
var longForms = map[string][]longForm{
	executor.ClaudeCodeName: {
		{events: claudeLong, noEnd: true},
		// Within the 30,000 characters it keeps, its end is the output's.
		{events: func(printed string) string { return claudeLong(printed[:4] + tail(printed, 20_000)) }},
	},
	executor.CodexName: {{events: asShort(executor.CodexName)}},
	executor.CopilotName: {
		{events: func(printed string) string {
			return copilotLong(printed, copilotPiece(1, 0, printed[:4]), copilotPiece(1, 1, printed[4:30_000]),
				copilotPiece(1, 2, printed[30_000:]))
		}},
		// Its session's own record has no pieces.
		{events: func(printed string) string { return copilotLong(printed) }, noEnd: true},
	},
	// Whole lines.
	executor.GrokName: {{events: func(printed string) string {
		end := tail(printed, 5000)
		return asShort(executor.GrokName)("[... earlier output omitted: 8003 lines, 38916 characters dropped from the start ...]\n" +
			end[strings.IndexByte(end, '\n')+1:])
	}, told: "exit code 3: [... earlier output omitted: 8003 lines"}},
	executor.QwenCodeName: {{events: func(printed string) string {
		return asShort(executor.QwenCodeName)(printed[:16_000] +
			"\n[... truncated for saved session preview; original length: 53124 characters ...]\n" + tail(strings.TrimSpace(printed), 16_000))
	}}},
	// Whole lines, the last 2,000.
	executor.OpenCodeName: {{events: func(printed string) string {
		end := tail(printed, 20_000)
		return fmt.Sprintf(`{"type":"tool_use","part":{"messageID":"msg_1","type":"tool","id":"call_1","tool":"shell","state":{"status":"completed","input":{"command":"make test"},"output":%s,"metadata":{"metadata":{"status":"completed","truncated":true,"exit":3}}}}}`,
			quoted(end[strings.IndexByte(end, '\n')+1:]+"\n\n[showing lines 2003-4002 of 4002; full output saved to /home/.local/share/opencode/shell/sh_1.out]"))
	}, told: "exit code 3: "}},
	executor.PiName: {{events: func(printed string) string {
		return fmt.Sprintf(`{"type":"tool_execution_start","toolCallId":"call_1","toolName":"bash","args":{"command":"make test"}}`+"\n"+
			`{"type":"tool_execution_end","toolCallId":"call_1","toolName":"bash","result":{"content":[{"type":"text","text":%s}],"structuredContent":{"output":%s,"truncated":false,"exit_code":3}},"isError":true}`,
			quoted(tail(printed, 5000)+"\n\n[Showing lines 2003-4002 of 4002. Full output: /home/.tmp/pi-bash-1.log]\n\nCommand exited with code 3"), quoted(printed))
	}}},
	executor.MuseName: {{events: func(printed string) string {
		return asShort(executor.MuseName)("<persisted-output>\nOutput too large (97.7KB). Full output saved to: " +
			"/home/.local/share/muse/tool-results/call_1.txt\n\nPreview (first 38.8KB):\n" + printed[:38_800] + "\n...\n</persisted-output>")
	}, noEnd: true}},
	executor.KimiName: {{events: func(printed string) string {
		printed += "Command failed with exit code: 3."
		return fmt.Sprintf(`{"type":"item.ended","turn_id":"t_1","item":{"type":"tool_call","item_id":"call_1","status":"ended","name":"Bash","input":{"command":"make test"},"outcome":"failed","error":%s},"agent_id":"main"}`,
			quoted("Tool output exceeded 50000 characters; the full output was saved to a file.\ntool_name: Bash\ntool_call_id: call_1\n"+
				"output_size_chars: 66921\noutput_path: /home/.kimi-code/tasks/bash-1/output.log\n"+
				"next_step: Use Read with output_path to page through the saved output, or Grep to search it.\n\n"+
				"[preview: chars [0, 4096)]\n"+printed[:4096]+"\n\n[elided: chars [4096, 65930)]\n\n[preview: chars [65930, 66954)]\n"+
				tail(printed, 1024)+"\n\ntask_id: bash-1\noutput_size_bytes: 66921\n"+
				`next_step: Use TaskOutput(task_id="bash-1") to query the task output.`))
	}}},
	executor.HermesName: {
		{events: func(printed string) string { return hermesLong(printed, true) + "\n" + hermesEnd(printed, 3) }},
		// It says a command that failed again went well.
		{events: func(printed string) string { return hermesLong(printed, false) + "\n" + hermesEnd(printed, 3) }},
		// A run that is cut short leaves no record.
		{events: func(printed string) string { return hermesLong(printed, true) }, noEnd: true, told: "one"},
	},
	executor.AntigravityCLIName: {{events: func(printed string) string {
		printed = strings.ReplaceAll(printed, "\n", "\r\n")
		return fmt.Sprintf(`{"event":"step_update","step_update":{"conversation_id":"0b5e0000-0000-4000-8000-000000000001","step_index":1001,"state":"DONE","step_type":"tool","tool_name":"run_command","tool_info":{"name":"run_command","parameters":{"CommandLine":"make test"},"output":%s}}}`,
			quoted("The tool's output was truncated due to being too long. You can find the full output in a file at file:///home/.gemini/steps/6/output.txt.\n\n"+
				"Here is a preview with the middle of the output truncated:\nCommand exited with code 3.\n\nCommand output:\n"+
				printed[:4900]+"\n<truncated 70076 of 79968 bytes from the middle of the output>\n"+tail(printed, 4900)))
	}}},
}

// tail is the last n bytes of s, and quoted s as a JSON string.
func tail(s string, n int) string { return s[len(s)-n:] }

func quoted(s string) string {
	raw, _ := json.Marshal(s)
	return string(raw)
}

// asShort is the events h's release streams of a short command that failed.
func asShort(h string) func(printed string) string {
	return func(printed string) string {
		events := shellStreams[h].events(shellCall{id: 1, command: "make test", printed: []string{strings.TrimSuffix(printed, "\n")}, exit: 3})
		return strings.ReplaceAll(events, `\x1b`, `\u001b`) // As JSON writes it, not Go.
	}
}

// claudeLong is Claude Code's result: it keeps an output's first 30,000
// characters, and shows the first and last 5,000 of the code's line and those.
func claudeLong(printed string) string {
	kept := "Exit code 3\n" + strings.TrimSpace(printed[:min(len(printed), 30_000)])
	return fmt.Sprintf(`{"type":"assistant","message":{"id":"msg_c1","role":"assistant","content":[{"type":"tool_use","id":"toolu_1","name":"Bash","input":{"command":"make test"}}]}}`+"\n"+
		`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","is_error":true,"content":%s}]}}`,
		quoted(fmt.Sprintf("%s\n\n... [%d characters truncated] ...\n\n%s", kept[:5000], len(kept)-10_000, tail(kept, 5000))))
}

// copilotLong is Copilot's call, pieces what it streams as the command runs, and
// copilotPiece one of the call id.
func copilotLong(printed string, pieces ...string) string {
	return strings.Join(append(append(
		[]string{`{"type":"tool.execution_start","data":{"toolCallId":"call_1","toolName":"bash","arguments":{"command":"make test"}}}`}, pieces...),
		fmt.Sprintf(`{"type":"tool.execution_complete","data":{"toolCallId":"call_1","shellExecution":{"exitCode":3},"success":true,"result":{"content":%s,"structuredContent":{"shellId":"1"}}}}`,
			quoted("Output too large to read at once (97.7 KB). Saved to: /home/.tmp/copilot-tool-output.txt\nConsider using tools like grep "+
				"(for searching), head/tail (for viewing start/end), view with view_range (for specific sections), or jq (for JSON) to "+
				"examine portions of the output.\n\nPreview (first 500 chars):\n"+printed[:500]+"\n<shellId: 1 completed with exit code 3>"))), "\n")
}

func copilotPiece(id, n int, text string) string {
	return fmt.Sprintf(`{"type":"tool.shell_output","data":{"toolCallId":"call_%d","stream":"stdout","text":%s,"sequence":%d},"ephemeral":true}`,
		id, quoted(text), n)
}

// hermesLong is Hermes's call, its answer cut at 5,000 characters, and hermesEnd
// what the run's plugin records of it.
func hermesLong(printed string, isError bool) string {
	return fmt.Sprintf(`{"type":"tool_use","name":"terminal","tool_call_id":"call_1","input":{"command":"make test"}}`+"\n"+
		`{"type":"tool_result","name":"terminal","tool_call_id":"call_1","output":%s,"duration_ms":30,"is_error":%t}`,
		quoted((`{"output": ` + quoted(strings.TrimSpace(printed)))[:5000]+"..."), isError)
}

func hermesEnd(printed string, exit int) string {
	printed = strings.TrimSpace(printed)
	return fmt.Sprintf(`{"type":"crewlet.hermes_request","line":{"command":{"tool_call_id":"call_1","exit_code":%d,"start":%s,"end":%s,"over":true}}}`,
		exit, quoted(printed[:1024]), quoted(tail(printed, 1024)))
}

// longStep is the step h's run tells of a command that failed as c streams it.
func longStep(t *testing.T, h executor.Harness, c longForm, printed string) (step runstep.Step, transcript string) {
	t.Helper()
	res := collectCapped(t, h, withCalls(h, c.events(printed)), 0)
	if len(res.Steps) != 1 || res.Steps[0].Made != 1 || res.Steps[0].Failed != 1 || res.Steps[0].Worked {
		t.Errorf("%s: steps = %+v, want one call that failed\n%.600s", h.Name(), res.Steps, res.Transcript)
		return runstep.Step{}, res.Transcript
	}
	return res.Steps[0], res.Transcript
}

// A COMMAND THAT PRINTED A LOT AND FAILED IS A FAILED STEP TOLD BY ITS OWN WORDS,
// for every runner. Past a size of its own each harness shows a part of what a
// command printed and says so in words of its own, before it, after it or around
// it: read as the command's, they hide its code, so a red test run reads as a
// clean one, or stand for its last line, so every long failure reads as the same
// one. Where the harness kept no end, the last line says so. The output names a
// failure on its way that is not the command's. A runner with no row fails.
//
// Mutations, each red on its runner's row: look for Antigravity's code before the
// first blank line; read Kimi Code's off the last line; keep the words OpenCode,
// Muse Code or Copilot puts round it; take Hermes's word for a command it says
// went well; take the last Claude Code shows for the last printed.
func TestALongFailureIsToldByTheCommandsOwnWords(t *testing.T) {
	t.Parallel()
	printed := "one\n" + strings.Repeat("\x1b[32mok\x1b[0m\tpkg/a\t0.21s\nCommand failed with exit code: 9.\n", 1500) + "two tests failed\n"
	for _, h := range executor.Registered() {
		if len(longForms[h.Name()]) == 0 {
			t.Errorf("%s has no row: give it one with what its release streams of a failed command that printed a lot", h.Name())
		}
		for i, c := range longForms[h.Name()] {
			step, transcript := longStep(t, h, c, printed)
			last := "two tests failed"
			if c.noEnd {
				last = runstep.Cut
			}
			if told := cmp.Or(c.told, "exit code 3: one"); !strings.HasPrefix(step.First, told) || step.Last != last {
				t.Errorf("%s, form %d: told by %q and %q, want %q and %q", h.Name(), i, step.First, step.Last, told, last)
			}
			if !strings.Contains(transcript, "[failed 1") {
				t.Errorf("%s, form %d: no line of the transcript says the call failed:\n%.600s", h.Name(), i, transcript)
			}
		}
	}
}

// NO HALF LINE IS TOLD AS A LINE: a harness, and what holds a command's ends here,
// cuts an output inside one, and half a line may hold half a secret, which no
// redaction knows. The last whole line is told, or that the rest was cut.
//
// Mutation: keep the half lines beside a cut.
func TestNoHalfLineOfALongFailureIsTold(t *testing.T) {
	t.Parallel()
	const begins = "it begins here"
	long := "one\n" + strings.Repeat("ok\n", 10_000) + begins + strings.Repeat(" and goes on", 3000)
	for _, h := range executor.Registered() {
		for i, c := range longForms[h.Name()] {
			for _, end := range []string{"\nFAIL\n", "\n"} {
				step, _ := longStep(t, h, c, long+end)
				switch {
				case step.Last == "", step.Last == runstep.Cut, step.Last == strings.TrimSpace(end), strings.HasPrefix(step.Last, begins):
				default:
					t.Errorf("%s, form %d, ending on %q: the last line is told as %q", h.Name(), i, end, step.Last)
				}
			}
		}
	}
}

// A HERMES COMMAND'S RESULT IS ITS EXIT CODE, WHATEVER HERMES CALLS THE CALL: it
// adds a warning to the answer of a command that failed again, and calls such a
// call one that went well; and a long answer's code is in the run's record alone.
//
// Mutations: read an answer only where it is JSON to its end; count a long command
// that worked for nothing.
func TestAHermesCommandsResultIsItsExitCode(t *testing.T) {
	t.Parallel()
	command := func(id, exit int, warning string) string {
		return strings.Replace(shellStreams[executor.HermesName].events(shellCall{id: id, command: "make test",
			printed: []string{"two tests failed"}, exit: exit, well: true}), `"error\": null}"`, `"error\": null}`+warning+`"`, 1)
	}
	const warned = `\n\n[Tool loop warning: repeated_exact_failure_warning; count=2; terminal has failed 2 times with identical arguments.]`
	worked := strings.ReplaceAll(hermesLong(strings.Repeat("ok\n", 5000), false)+"\n"+hermesEnd(strings.Repeat("ok\n", 5000), 0), "call_1", "call_3")
	h := executor.Hermes{}
	res := collectCapped(t, h, withCalls(h, command(1, 2, ""), command(2, 2, warned), worked), 0)
	if len(res.Steps) != 1 || res.Steps[0].Made != 3 || res.Steps[0].Failed != 2 || !res.Steps[0].Worked ||
		res.Steps[0].First != "exit code 2: two tests failed" {
		t.Errorf("steps = %+v, want one call made three times that failed twice and then worked", res.Steps)
	}
	if got := callResults(res.Transcript); len(got) != 3 || got[2] != "[ok 3]" {
		t.Errorf("the calls' results read %q, want two that failed and one that went well", got)
	}
}
