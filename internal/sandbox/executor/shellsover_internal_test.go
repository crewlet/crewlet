package executor

import (
	"slices"
	"strings"
	"testing"
)

// A RUN NAMES THE SHELLS ITS END STOPPED, off its harness's own records, so the
// next turn is told: each by its command, or by the harness's id for it where
// the record holds no command. A Claude Code run ended in its Stop hook says so before
// its result; one a shell's own limit ended (`sleep 601`), of which the agent was told in
// its next turn, is not the end's.
//
// Mutations, each red: drop any runner's line for it, and its row names nothing; take
// a Claude Code run's Stop hook for its agent at work; keep one stopped before a turn.
func TestARunNamesTheShellsItsEndStopped(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		harness       Harness
		release, name string
		stopped       []string
	}{
		{ClaudeCode{}, "2.1.310", "shell", []string{"sleep 100000"}},
		{ClaudeCode{}, "2.1.310", "hookended", []string{"sleep 60", "sleep 600"}},
		{ClaudeCode{}, "2.1.358", "hookended", []string{"sleep 60", "sleep 600"}},
		{ClaudeCode{}, "2.1.310", "hooklimit", []string{"sleep 600"}},
		{ClaudeCode{}, "2.1.358", "hooklimit", []string{"sleep 600"}},
		{Copilot{}, "1.0.129", "shell", []string{"sleep 100000"}},
		{Kimi{}, "2.7.2", "shell", []string{"sleep 100000"}},
		{OpenCode{}, "2.3.2", "shell", []string{"sleep 100000"}},
		{Grok{}, "2.0.15", "shell", []string{"sleep 100000"}},
		{QwenCode{}, "0.28.4", "shell", []string{"sleep 100000"}},
	} {
		t.Run(run.harness.Name()+"/"+run.release+"/"+run.name, func(t *testing.T) {
			t.Parallel()
			got := shellsOf(run.harness, subagentLines(t, run.harness, run.release, run.name))
			slices.Sort(got)
			if !slices.Equal(got, run.stopped) {
				t.Errorf("the run's end stopped %q, want %q", got, run.stopped)
			}
		})
	}
}

// A SHELL THAT ENDED BEFORE THE RUN, BY ITSELF OR BY THE MODEL, IS NOT NAMED:
// the next turn is told only what it may have been counting on.
//
// Mutations, each red: take every stop as the run's end; drop a runner's line
// for a shell that finished; take a Claude Code sub-agent's finish for its main agent's;
// name one a call stopped as the main agent rested.
func TestARunNamesNoShellThatEndedBeforeIt(t *testing.T) {
	t.Parallel()
	claude := []string{
		`{"type":"assistant","message":{"id":"m1","content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"make watch"}}]},"parent_tool_use_id":null}`,
		`{"type":"system","subtype":"task_started","task_id":"b1","tool_use_id":"t1","task_type":"local_bash","description":"d"}`}
	claudeEnd := []string{`{"type":"result","subtype":"success","result":"done"}`}
	copilot := []string{
		`{"type":"tool.execution_start","data":{"toolCallId":"c1","toolName":"bash","arguments":{"command":"make watch","mode":"async"}}}`,
		`{"type":"tool.execution_complete","data":{"toolCallId":"c1","success":true,"result":{"content":"<command started in background with shellId: 0>","structuredContent":{"shellId":"0"}}}}`}
	grok := []string{
		`{"type":"tool_call","toolCallId":"c1","toolName":"run_terminal_command","rawInput":{"command":"make watch"}}`,
		`{"type":"tool_call_update","toolCallId":"c1","status":"completed","rawOutput":{"type":"BackgroundTaskStarted","task_id":"c1","command":"make watch"}}`}
	for name, tc := range map[string]struct {
		harness            Harness
		begun, ended, over []string
	}{
		"claude-code, finished": {ClaudeCode{}, claude, []string{`{"type":"system","subtype":"task_notification","task_id":"b1","status":"completed"}`}, claudeEnd},
		"claude-code, stopped by the model": {ClaudeCode{}, claude,
			[]string{`{"type":"system","subtype":"task_updated","task_id":"b1","patch":{"status":"killed"}}`}, claudeEnd},
		"claude-code, stopped by a sub-agent as the main agent rests": {ClaudeCode{}, claude, []string{
			`{"type":"system","subtype":"hook_started","hook_event":"Stop"}`,
			`{"type":"assistant","message":{"id":"m2","content":[{"type":"tool_use","id":"t2","name":"TaskStop","input":{"task_id":"b1"}}]},"parent_tool_use_id":"t0"}`,
			`{"type":"system","subtype":"task_updated","task_id":"b1","patch":{"status":"killed"}}`}, claudeEnd},
		"claude-code, out of time as a sub-agent finishes and the main agent works": {ClaudeCode{}, claude, []string{
			`{"type":"system","subtype":"hook_started","hook_event":"SubagentStop"}`,
			`{"type":"system","subtype":"task_updated","task_id":"b1","patch":{"status":"killed"}}`}, claudeEnd},
		"copilot, finished": {Copilot{}, copilot,
			[]string{`{"type":"system.notification","data":{"kind":{"type":"shell_completed","shellId":"0"}}}`}, []string{`{"type":"crewlet.over"}`}},
		"copilot, read as finished": {Copilot{}, copilot, []string{
			`{"type":"tool.execution_start","data":{"toolCallId":"c2","toolName":"read_bash","arguments":{"shellId":"0"}}}`,
			`{"type":"tool.execution_complete","data":{"toolCallId":"c2","success":true,"result":{"content":"<shellId: 0 completed with exit code 0>","structuredContent":{"shellId":"0"}}}}`},
			[]string{`{"type":"crewlet.over"}`}},
		"copilot, stopped by the model": {Copilot{}, copilot, []string{
			`{"type":"tool.execution_start","data":{"toolCallId":"c2","toolName":"stop_bash","arguments":{"shellId":"0"}}}`,
			`{"type":"tool.execution_complete","data":{"toolCallId":"c2","success":true,"result":{"content":"stopped","structuredContent":{"shellId":"0"}}}}`},
			[]string{`{"type":"crewlet.over"}`}},
		"grok, finished": {Grok{}, grok, []string{`{"type":"crewlet.shell","task_id":"c1","status":"succeeded"}`}, nil},
		"kimi-code, stopped by the model": {Kimi{}, []string{`{"type":"crewlet.usage"}`},
			[]string{`{"type":"crewlet.task_call","agentId":"main","call":"c1","tool":"TaskStop","tasks":"b1"}`,
				`{"type":"task.terminated","agentId":"main","info":{"taskId":"b1","status":"killed","stopReason":"not needed","kind":"process","command":"make watch"}}`},
			[]string{`{"type":"turn.ended","agentId":"main","turnId":0,"reason":"completed"}`}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := shellsOf(tc.harness, slices.Concat(tc.begun, tc.ended, tc.over)); len(got) > 0 {
				t.Errorf("a shell that ended before the run is named: %q", got)
			}
		})
	}
}

// A SHELL STILL RUNNING IS NAMED WHATEVER IT PRINTED: Copilot's word that one
// ended is its result's last line, and those before are the shell's own.
//
// Mutation: look for the word anywhere in the result.
func TestACopilotShellThatPrintsAnothersEndStillRuns(t *testing.T) {
	t.Parallel()
	got := shellsOf(Copilot{}, []string{
		`{"type":"tool.execution_start","data":{"toolCallId":"c1","toolName":"bash","arguments":{"command":"make watch","mode":"async"}}}`,
		`{"type":"tool.execution_complete","data":{"toolCallId":"c1","success":true,"result":{"content":"<command started in background with shellId: 0>","structuredContent":{"shellId":"0"}}}}`,
		`{"type":"tool.execution_start","data":{"toolCallId":"c2","toolName":"read_bash","arguments":{"shellId":"0"}}}`,
		`{"type":"tool.execution_complete","data":{"toolCallId":"c2","success":true,"result":{"content":"<shellId: 0 completed with exit code 0>\n` +
			`<command with shellId: 0 is still running after 10 seconds.>","structuredContent":{"shellId":"0"}}}}`,
		`{"type":"crewlet.over"}`})
	if !slices.Equal(got, []string{"make watch"}) {
		t.Errorf("the run names %q, want make watch", got)
	}
}

// A COLLECTION TAKES THE NAMES A RUNNER'S OWN RESULT HOLDS as it takes a
// decoder's list, the count past them too: Muse Code's script bounds its own.
//
// Mutation: take a decoder's list alone, and a Muse run names nothing.
func TestACollectionKeepsTheShellsARunnersResultNames(t *testing.T) {
	t.Parallel()
	reading := &eventReading{dec: Muse{}.Events()}
	reading.dec.Line([]byte(`{"payload_type":"` + museShellsEvent + `","stopped":7,"names":["make watch","npm run dev"]}`))
	out := reading.decodedOf(true)
	if !slices.Equal(out.shells, []string{"make watch", "npm run dev"}) || out.shellsMore != 5 {
		t.Errorf("the collection names %q and %d more, want both names and 5 more", out.shells, out.shellsMore)
	}
}

// shellsOf is the shells the stream lines say the run's end stopped.
func shellsOf(h Harness, lines []string) []string {
	dec := h.Events()
	for _, line := range lines {
		dec.Line([]byte(line))
	}
	return dec.(shellsStopper).shellsStopped()
}

// A RESULT A RUN'S SCRIPT ENDED AFTER IS THE RUN'S: the line that closes the
// stream of a Claude Code run the script ended holds it, and is read as it.
//
// Mutation: read the line as Claude Code's own, and the run never reported.
func TestAClaudeRunTheScriptEndedKeepsItsResult(t *testing.T) {
	t.Parallel()
	lines := subagentLines(t, ClaudeCode{}, "2.1.310", "shell")
	last := lines[len(lines)-1]
	if !strings.HasPrefix(last, `{"type":"`+claudeOverEvent+`"`) {
		t.Fatalf("the stream ends in %.80q", last)
	}
	if res := (ClaudeCode{}).Parse([]byte(last)); !res.Success || res.Text != "MAIN-DONE" || res.InputTokens == 0 {
		t.Errorf("the run reads as %+v, want its own success, answer and spend", res)
	}
}

// A QWEN RUN THE CAP STOPPED AS ITS MAIN AGENT WAS TOLD OF A SUB-AGENT KEEPS ITS
// BRIEF'S ANSWER, and is capped.
//
// Mutation: blank a capped run's words whatever was answered before.
func TestAQwenRunCappedOnANoticeKeepsItsBriefsAnswer(t *testing.T) {
	t.Parallel()
	res := QwenCode{}.Parse([]byte(strings.Join(subagentLines(t, QwenCode{}, "0.28.4", "cap3"), "\n")))
	if res.Text != "MAIN-DONE" || res.Success || !res.StoppedAtCap {
		t.Errorf("the run reads as text %q, success %v, capped %v; want MAIN-DONE and the cap", res.Text, res.Success, res.StoppedAtCap)
	}
}

// A QWEN RUN WHOSE TURN ON A SUB-AGENT'S ANSWER WAS REFUSED ANSWERS WITH THE WORDS
// BEFORE IT: Qwen Code prints the provider's error there as if it were the
// model's words, and ends the turn as any other (measured on 0.28.4).
//
// Mutation: take the error for a reply, and it is the run's answer.
func TestAQwenTurnRefusedOnANoticeIsNoAnswer(t *testing.T) {
	t.Parallel()
	res := QwenCode{}.Parse([]byte(strings.Join(subagentLines(t, QwenCode{}, "0.28.4", "ownfail"), "\n")))
	if res.Text != "MAIN-DONE" || !res.Success {
		t.Errorf("the run reads as text %q, success %v; want MAIN-DONE and a success", res.Text, res.Success)
	}
	if !strings.Contains(res.Transcript, "400 stub refuses this request") {
		t.Errorf("the transcript leaves the refusal out:\n%s", res.Transcript)
	}
}

// A COPILOT RUN THE SCRIPT ENDED IS WHAT ITS MAIN AGENT'S LAST TURN WAS: it
// ended, though Copilot writes no `result` once interrupted, and succeeds though
// Copilot wrote an `aborted` idle as it was. One whose last turn was aborted
// before that did not finish, nor one whose main agent's own turn failed. All
// but the last two as recorded.
//
// Mutations, each red: judge the end's status; take any aborted idle for its last
// turn's, or none; take the script's word for no end.
func TestACopilotRunTheScriptEndedIsWhatItsLastTurnWas(t *testing.T) {
	t.Parallel()
	late := subagentLines(t, Copilot{}, "1.0.129", "lateidle")
	// last is its main agent's last turn's end: the second of two such lines.
	last := slices.Index(late, `{"type":"abort","data":{"reason":"user_initiated"}}`) - 1
	with := func(lines []string, at int, line string) []string {
		lines = slices.Clone(lines)
		lines[at] = line
		return lines
	}
	for name, tc := range map[string]struct {
		lines []string
		want  string
	}{
		"a finished run":                      {subagentLines(t, Copilot{}, "1.0.129", "shell"), ""},
		"an aborted idle after the interrupt": {late, ""},
		"no result, as Copilot wrote none":    {subagentLines(t, Copilot{}, "1.0.129", "noresult"), ""},
		"a failed turn, then one that ended":  {subagentLines(t, Copilot{}, "1.0.129", "recovered"), ""},
		"a turn aborted before it":            {with(late, last, `{"type":"assistant.idle","data":{"aborted":true}}`), "aborted"},
		"a turn that failed":                  {with(late, last, `{"type":"session.error","data":{"errorType":"query","message":"400 refused"}}`), "400 refused"},
	} {
		res := Copilot{}.Parse([]byte(strings.Join(tc.lines, "\n") + "\n"))
		dec := Copilot{}.Events()
		for _, line := range tc.lines {
			dec.Line([]byte(line))
		}
		if !dec.Ended() {
			t.Errorf("%s: the run never reported its end", name)
		}
		if res.Success != (tc.want == "") || !strings.Contains(res.Error, tc.want) || res.Text != "MAIN-DONE" {
			t.Errorf("%s: success %v, error %q, text %q; want the error %q", name, res.Success, res.Error, res.Text, tc.want)
		}
	}
}

// COPILOT'S NOTICE THAT A SUB-AGENT ENDED HANDS ITS ANSWER OVER BY ITSELF: 1.0.129
// puts a `read_agent` of its own after each, and a main agent asked on the notice
// alone has still been told.
//
// Mutation: take the read alone.
func TestACopilotNoticeAloneHandsASubAgentsAnswerOver(t *testing.T) {
	t.Parallel()
	lines := slices.DeleteFunc(subagentLines(t, Copilot{}, "1.0.129", "mid"), func(l string) bool {
		return strings.Contains(l, `"read_agent"`)
	})
	if gap, _ := subagentsOf(Copilot{}, lines); gap != "" {
		t.Errorf("with the notice alone, sub-agents %q, want none", gap)
	}
}

// A SHELL TWO RECORDS SAY THE END STOPPED IS NAMED ONCE: Kimi's driver says it of
// one it kills, and Kimi of one its own cancel caught first.
//
// Mutation: name it for each line.
func TestAShellStoppedTwiceIsNamedOnce(t *testing.T) {
	t.Parallel()
	lines := []string{`{"type":"` + kimiUsageMark + `"}`, `{"type":"` + kimiShellStopped + `","task":"bash-1","command":"serve"}`,
		`{"type":"task.terminated","agentId":"agent-0","info":{"taskId":"bash-1","command":"serve","status":"killed","kind":"process"}}`,
		`{"type":"task.terminated","agentId":"main","info":{"taskId":"bash-2","command":"serve","status":"killed","kind":"process"}}`}
	if got := shellsOf(Kimi{}, lines); !slices.Equal(got, []string{"serve", "serve"}) {
		t.Errorf("the run's end stopped %q, want each of its two shells once", got)
	}
}
