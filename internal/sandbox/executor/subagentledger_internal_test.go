package executor

import (
	"bufio"
	"cmp"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/events/types"
)

// subagentRuns are measured runs' records, each the lines its decoder reads of a
// sub-agent's life, with how far the run's answer falls short of them.
var subagentRuns = []struct {
	harness Harness
	release string
	name    string
	gap     types.SubagentGap
	worked  bool
	what    string
}{
	{ClaudeCode{}, "2.1.310", "default", "", false, "a background sub-agent's answer reached the main agent"},
	{ClaudeCode{}, "2.1.310", "fg", "", false, "a foreground one's did"},
	{ClaudeCode{}, "2.1.310", "wf", "", false, "a workflow's did"},
	{ClaudeCode{}, "2.1.330", "wftwo", "", false, "a workflow's two agents' did, its entry turning workflows on"},
	{ClaudeCode{}, "2.1.330", "wfcut", types.SubagentCut, true, "the engine ended the run at its cap with a workflow's agents at work"},
	{ClaudeCode{}, "2.1.310", "ceiling", types.SubagentCut, true, "Claude Code's own wait ran out, its result a success"},
	{ClaudeCode{}, "2.1.310", "cut", types.SubagentCut, true, "the run was ended with one at work"},
	{ClaudeCode{}, "2.1.310", "kill", types.SubagentCut, true, "Claude Code was killed with one at work, its result a success"},
	{ClaudeCode{}, "2.1.310", "stop", "", false, "the main agent stopped one itself"},
	{ClaudeCode{}, "2.1.310", "shell", "", false, "one was heard, and the script ended a run only a shell held"},
	{ClaudeCode{}, "2.1.358", "handback", "", false, "one handed its report over itself, and its end was a turn that asked nothing"},
	{ClaudeCode{}, "2.1.358", "hookended", types.SubagentCut, false, "one ended as the last answer was written, and the run in its Stop hook"},
	{Copilot{}, "1.0.129", "shell", "", false, "one was heard, and the script ended a run only a shell held"},
	{Copilot{}, "1.0.129", "failed", "", false, "the main agent was told of one that failed"},
	{Copilot{}, "1.0.129", "bg", "", false, "a background one's answer reached the main agent"},
	{Copilot{}, "1.0.129", "wf", "", false, "a workflow's did"},
	{Copilot{}, "1.0.129", "wftwo", "", false, "a workflow's two agents' did, its entry turning workflows on"},
	{Copilot{}, "1.0.129", "wfcut", types.SubagentCut, true, "the engine ended the run at its cap with a workflow's agents at work"},
	{Copilot{}, "1.0.129", "foreground", "", false, "a foreground one answered in its call, and its own sub-agent to it"},
	{Copilot{}, "1.0.129", "grand", "", false, "a background one was heard, whose own sub-agent answered it"},
	{Copilot{}, "1.0.129", "mid", "", false, "the main agent was handed it as its turn began, its request yet to be made"},
	{Copilot{}, "1.0.129", "busy", "", false, "the main agent was handed it between its own turns, worked on and answered"},
	{Copilot{}, "1.0.129", "cut", types.SubagentCut, true, "the run was ended with one at work"},
	{Copilot{}, "1.0.129", "timeout", types.SubagentCut, true, "Copilot's own wait ran out, its result a success"},
	{Copilot{}, "1.0.129", "cap3", types.SubagentCut, false, "both ended, and the cap stopped the main agent first"},
	{Copilot{}, "1.0.129", "again", "", false, "one was given more work, and that answer reached the main agent too"},
	{Copilot{}, "1.0.129", "recovered", "", false, "the main agent was refused once, and went on when one ended"},
	{Copilot{}, "1.0.129", "againcut", types.SubagentCut, true, "the run was ended as one did the more work it was given"},
	{Copilot{}, "1.0.129", "ended", types.SubagentCut, true, "the engine ended the run once its main agent was at rest, with one at work"},
	{Copilot{}, "1.0.129", "unheard", types.SubagentCut, false, "one ended with a turn left under the cap, too few to tell of it"},
	{Copilot{}, "1.0.129", "unheardspent", types.SubagentCut, false, "one ended with none left"},
	{Copilot{}, "1.0.129", "unheardboth", types.SubagentCut, false, "one did, then its caller's own shell, and Copilot stayed"},
	{Kimi{}, "2.7.2", "two", "", false, "two foreground ones answered"},
	{Kimi{}, "2.7.2", "bgtwo", "", false, "two background ones were read"},
	{Kimi{}, "2.7.2", "read", "", false, "the main agent read the file its notice named"},
	{Kimi{}, "2.7.2", "unread", "", false, "the main agent went on from its notice by itself, unread"},
	{Kimi{}, "2.7.2", "hold", types.SubagentCut, false, "the run was ended before the main agent replied to what it read"},
	{Kimi{}, "2.7.2", "subshell", "", false, "a shell of its own kept its answer back until the driver ended it"},
	{Kimi{}, "2.7.2", "cap3", "", false, "two stopped at their own step limit and said so"},
	{Kimi{}, "2.7.2", "stop", "", false, "the main agent stopped one itself"},
	{Kimi{}, "2.7.2", "stopwhy", "", false, "the main agent stopped one itself, with a reason of its own"},
	{Kimi{}, "2.7.2", "cut", types.SubagentCut, true, "the run's end stopped one, and the main agent replied since"},
	{Kimi{}, "2.7.2", "refused", types.SubagentCut, false, "it ended, and the model refused the turn that carried its answer"},
	{Kimi{}, "2.7.2", "shell", "", false, "one was read, and the run's end stopped a background shell"},
	{Kimi{}, "2.11.1", "cutatcap", types.SubagentCut, true, "the driver stopped one at work at the run's cap, and refused the turn that told of it"},
	{Kimi{}, "2.11.1", "unheard", types.SubagentCut, false, "one ended with no request left, and the driver refused the turn that told of it"},
	{Hermes{}, "0.23.3", "two", "", false, "two delegated ones answered"},
	{Hermes{}, "0.23.3", "capped", "", false, "two answered, and the main agent then met the run's cap"},
	{Hermes{}, "0.23.3", "childcapped", "", false, "two stopped at their own step limit and said so"},
	{Hermes{}, "0.23.3", "cut", types.SubagentCut, true, "the run was ended inside its delegation"},
	{Hermes{}, "0.23.3", "besideok", "", false, "two answered, and the main agent made its next call and replied"},
	{Hermes{}, "0.23.3", "beside", types.SubagentCut, false, "two answered, and the run was ended in the call made beside their delegation"},
	{Hermes{}, "0.23.3", "later", "", false, "two were heard, and the run was ended in a later call"},
	{OpenCode{}, "2.3.2", "default", "", false, "a background one's answer reached the main agent"},
	{OpenCode{}, "2.3.2", "cap3", "", false, "two were answered one wait at a time"},
	{OpenCode{}, "2.3.2", "cut", types.SubagentCut, true, "the run was ended as it waited on one"},
	{OpenCode{}, "2.3.2", "shellwake", types.SubagentCut, true, "a shell's end woke the main agent, which waited on it again"},
	{OpenCode{}, "2.3.2", "shellwaketool", types.SubagentCut, true, "a shell's end woke the main agent, and the run was ended in its call"},
	{OpenCode{}, "2.3.2", "refused", types.SubagentCut, false, "it ended, and the model refused the step that carried its answer"},
	{OpenCode{}, "2.3.2", "shell", "", false, "one was read, and a background shell still ran at the run's end"},
	{OpenCode{}, "2.3.2", "again", "", false, "one was given more work, and that answer was read too"},
	{OpenCode{}, "2.3.2", "againcut", types.SubagentCut, true, "the run was ended as one did the more work it was given"},
	{OpenCode{}, "2.3.2", "unheard", types.SubagentCut, false, "one ended with too few requests left to tell of it"},
	{OpenCode{}, "2.6.7", "unheard", types.SubagentCut, false, "one did, on a release that says it waits before its step"},
	{Grok{}, "2.0.15", "default", "", false, "a foreground one answered"},
	{Grok{}, "2.0.15", "bg", "", false, "a background one's notice was answered"},
	{Grok{}, "2.0.15", "interrupted", "", false, "the main agent interrupted one to resume it, and heard it"},
	{Grok{}, "2.0.15", "cap3", "", false, "two stopped at their own step limit and said so"},
	{Grok{}, "2.0.15", "cut", types.SubagentCut, true, "the run was ended inside its call"},
	{Grok{}, "2.0.15", "shell", "", false, "one was answered, and Grok stopped a background shell at its end"},
	{Grok{}, "2.0.15", "server", "", false, "one was answered, a shell running beside it to the end"},
	{Grok{}, "2.0.15", "grand", types.SubagentCut, true, "a background one left its own sub-agent at work, which its end stopped"},
	{Grok{}, "2.0.15", "ownendasking", types.SubagentCut, true, "Grok ended by itself, such a one waiting on its model"},
	{Grok{}, "2.0.15", "ownendintool", types.SubagentCut, true, "Grok ended by itself, such a one inside a tool"},
	{Grok{}, "2.0.15", "woken", "", false, "one was heard, and its own sub-agent's end woke it to finish"},
	{Grok{}, "2.0.15", "wokencut", types.SubagentCut, true, "one was heard, and the run was ended as it worked on, woken so"},
	{Grok{}, "2.0.15", "refused", types.SubagentCut, true, "it ended, and the model refused the turn that carried its answer"},
	{Grok{}, "2.0.15", "continued", "", false, "a run that started none, of a session whose last run was ended with one at work"},
	{QwenCode{}, "0.28.4", "bg", "", false, "a background one's answer reached the main agent"},
	{QwenCode{}, "0.28.4", "cap3", types.SubagentCut, false, "it ended, and the cap stopped the main agent first"},
	{QwenCode{}, "0.28.4", "failed", "", false, "the main agent was told of one that failed"},
	{QwenCode{}, "0.28.4", "stop", "", false, "the main agent stopped one itself, which gets no turn"},
	{QwenCode{}, "0.28.4", "shell", "", false, "one was heard, and a background shell still ran at the run's end"},
	{QwenCode{}, "0.28.4", "cut", types.SubagentCut, true, "the run was ended with one at work"},
	{QwenCode{}, "0.28.4", "filebg", "", false, "one whose own file asks for the background was heard"},
	{QwenCode{}, "0.28.4", "filebgcut", types.SubagentCut, true, "the run was ended with such a one at work"},
	{QwenCode{}, "0.28.4", "ownfail", types.SubagentCut, false, "it ended, and the model refused the turn that carried its answer"},
	{QwenCode{}, "0.28.4", "again", "", false, "one was given more work, and that answer was heard too"},
	{QwenCode{}, "0.28.4", "againcut", types.SubagentCut, true, "the run was ended as one did the more work it was given"},
}

// subagentLines is a measured run's records.
func subagentLines(t *testing.T, h Harness, release, name string) []string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "subagents", h.Name()+"-"+release, name+".jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
}

// subagentsOf decodes lines as a collection does, whole: the run's gap, and
// whether one of its sub-agents was cut at work.
func subagentsOf(h Harness, lines []string) (gap types.SubagentGap, worked bool) {
	dec := h.Events()
	for _, line := range lines {
		dec.Line([]byte(line))
	}
	return dec.(subagentGapper).subagentGap(), dec.(subagentWorker).subagentWorked()
}

// A RUN THAT ENDED WITHOUT A SUB-AGENT'S ANSWER REACHING ITS MAIN AGENT SAYS SO:
// one cut at work, by the run's end or its harness's own time limit, and one that
// ended after its main agent was stopped; never one the main agent replied to,
// whatever it ended on.
//
// Mutation: take an ended sub-agent as heard, take a reply for one to a later
// request, or a request for its reply, or every stop as the main agent's, and a
// row goes red.
func TestARunSaysASubAgentsAnswerNeverReachedItsMainAgent(t *testing.T) {
	t.Parallel()
	for _, run := range subagentRuns {
		t.Run(run.harness.Name()+"/"+run.name, func(t *testing.T) {
			t.Parallel()
			gap, worked := subagentsOf(run.harness, subagentLines(t, run.harness, run.release, run.name))
			if gap != run.gap || worked != run.worked {
				t.Errorf("%s: sub-agents %q, one cut at work %v; want %q, %v", run.what, gap, worked, run.gap, run.worked)
			}
		})
	}
}

// A SUB-AGENT ITS MAIN AGENT STOPPED ITSELF LEAVES NO GAP, though the run ended
// before the main agent's next request: it is owed no answer, and whether its
// request was out is its own record's to say, so a run that finished raises
// nothing for it. The same record cut before the stop leaves a gap.
//
// Mutations, each red: take the stop as an end to be heard, or as a cut.
func TestASubAgentItsMainAgentStoppedLeavesNoGap(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		harness       Harness
		release, stop string
	}{
		{ClaudeCode{}, "2.1.310", `"status":"killed"`},
		{Kimi{}, "2.7.2", `"stopReason":"` + kimiStoppedByAgent},
		{QwenCode{}, "0.28.4", `"status":"completed","rawOutput":null,"_meta":{"toolName":"task_stop"`},
	} {
		t.Run(run.harness.Name(), func(t *testing.T) {
			t.Parallel()
			lines := subagentLines(t, run.harness, run.release, "stop")
			at := slices.IndexFunc(lines, func(l string) bool { return strings.Contains(l, run.stop) })
			if at < 0 {
				t.Fatalf("the record holds no stop of the main agent's: %s", run.stop)
			}
			if gap, _ := subagentsOf(run.harness, lines[:at]); gap != types.SubagentCut {
				t.Errorf("cut before the stop, the run is marked %q, want %q", gap, types.SubagentCut)
			}
			if gap, worked := subagentsOf(run.harness, lines[:at+1]); gap != "" || worked {
				t.Errorf("cut after the stop, the run is marked %q, one cut at work %v; want none", gap, worked)
			}
		})
	}
}

// A SUB-AGENT CUT AT WORK LEAVES THE SPEND SHORT ONLY WHERE A REQUEST WAS OUT, off
// what each harness's own run left: its answer is missing either way, but one ended
// inside a tool had every request answered and charged. A run cut as one asked is
// named for the sub-agent, not for a request still out, so one its harness finished
// over it raises. OpenCode's main agent, told its tool was stopped, asks again.
// Grok's `ownend` runs ended by themselves, over a sub-agent's own sub-agent.
//
// Mutations, each red: mark every run with one at work, or name its request
// unanswered alone; or leave Qwen Code's background sub-agent's request unread.
func TestASubAgentCutAtWorkShortensTheSpendOnlyAsItAsks(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		harness Harness
		release string
		inTool  types.SpendGapWhy
	}{
		{ClaudeCode{}, "2.1.310", ""}, {Copilot{}, "1.0.129", ""}, {Grok{}, "2.0.15", ""}, {Hermes{}, "0.23.3", ""},
		{Kimi{}, "2.7.2", ""}, {OpenCode{}, "2.3.2", types.SpendWhySubagentCut}, {QwenCode{}, "0.28.4", ""},
	} {
		runs := map[string]types.SpendGapWhy{"intool": run.inTool, "asking": types.SpendWhySubagentCut}
		if run.harness.Name() == GrokName {
			runs["ownendintool"], runs["ownendasking"] = "", types.SpendWhySubagentCut
		}
		for name, want := range runs {
			t.Run(run.harness.Name()+"/"+name, func(t *testing.T) {
				t.Parallel()
				reading := (&Runner{harness: run.harness, lineBound: maxLineBytes}).newEventReading(false)
				lines := strings.Join(subagentLines(t, run.harness, run.release, name), "\n") + "\n"
				// A run that is asked says first that it hears its losses: the plugin
				// that recorded these did not say it yet.
				if lostWords()[run.harness.Name()].asked {
					lines = lostHeardMark + "\n" + lines
				}
				if err := reading.feed(bufio.NewReader(strings.NewReader(lines)), true); err != nil {
					t.Fatal(err)
				}
				out := reading.decodedOf(true)
				why := cmp.Or(out.gapWhy, lostOn(run.harness.Name(), chargedOn(run.release), true, out.lost))
				if out.subagents != types.SubagentCut || why != want {
					t.Errorf("sub-agents %q, spend %q; want %q, %q", out.subagents, why, types.SubagentCut, want)
				}
			})
		}
	}
}

// AN OPENCODE SUB-AGENT ENDED IN A TOOL CUTS NO SPEND WHERE NOTHING WAS OUT. The
// recorded runs all have the main agent asking again, so this is one with that
// request's page in its place stating tokens, as where the end comes first.
//
// Mutation: cut the spend of every run with a sub-agent at work, and it is cut.
func TestAnOpenCodeSubAgentInAToolCutsNoSpendWhereNothingWasOut(t *testing.T) {
	t.Parallel()
	const asked = `"finish":"error","error":{"type":"aborted","message":"Step interrupted"}`
	lines := strings.Join(subagentLines(t, OpenCode{}, "2.3.2", "intool"), "\n")
	if strings.Count(lines, asked) != 1 {
		t.Fatalf("the recorded run has %d requests out, want the main agent's alone", strings.Count(lines, asked))
	}
	dec := &openCodeEvents{}
	gap, why := gapOf(dec, strings.Replace(lines, asked, `"finish":"stop","tokens":{"input":5004,"output":100}`, 1))
	lost := lostOn(OpenCodeName, chargedOn("2.3.2"), true, lostSignsOf(dec, recordMarks{}))
	if !dec.subagentWorked() || dec.subagentGap() != types.SubagentCut || gap != "" || lost != "" {
		t.Errorf("a sub-agent at work %v, its answer %q, the spend %q (%q), lost %q; want true, %q and no mark",
			dec.subagentWorked(), dec.subagentGap(), gap, why, lost, types.SubagentCut)
	}
}

// A RECORD THAT WAS NOT READ LEAVES A SUB-AGENT'S END UNKNOWN, for a runner that
// learns of it from its records: a run whose records read as finished, one of
// them refused; a Kimi run whose records went; and never a Grok run that started
// no sub-agent, nor a runner whose stream says it.
//
// Mutation: mark the spend alone, or take records that went for a run with no
// sub-agent.
func TestAnUnreadRecordLeavesSubAgentsUnknown(t *testing.T) {
	t.Parallel()
	unread := func(lines []string) []string { return append(slices.Clone(lines), unreadRecordMark) }
	long := strings.Repeat("x", maxLineBytes)
	grok := subagentLines(t, Grok{}, "2.0.15", "bg")
	alone := slices.DeleteFunc(slices.Clone(grok), func(l string) bool { return strings.Contains(l, grokSpawn) })
	for name, tc := range map[string]struct {
		harness Harness
		lines   []string
		want    types.SubagentGap
	}{
		"kimi": {Kimi{}, unread(subagentLines(t, Kimi{}, "2.7.2", "bgtwo")), types.SubagentUnknown},
		"kimi, its records gone": {Kimi{}, []string{`{"type":"turn.ended","turn":{"turn_id":"t_1","steps":[{"index":1,"outcome":"completed"}],"outcome":"completed"}}`,
			`{"type":"` + kimiUsageMark + `"}`}, types.SubagentUnknown},
		"grok":                    {Grok{}, unread(grok), types.SubagentUnknown},
		"grok, with no sub-agent": {Grok{}, unread(alone), ""},
		"grok, its call past the bound": {Grok{}, unread(append([]string{`{"type":"tool_call","toolCallId":"call_1","title":"` + grokSpawn +
			`","rawInput":{"prompt":"` + long + `"}}`}, alone...)), types.SubagentUnknown},
		"grok, a line of its record past the bound": {Grok{}, append(slices.Clone(grok), `{"assistant":{"content":[{"text":{"text":"`+long+`"}}]}}`),
			types.SubagentUnknown},
		"claude, whose stream says": {ClaudeCode{}, unread(subagentLines(t, ClaudeCode{}, "2.1.310", "default")), ""},
	} {
		reading := (&Runner{harness: tc.harness, lineBound: maxLineBytes}).newEventReading(false)
		if err := reading.feed(bufio.NewReader(strings.NewReader(strings.Join(tc.lines, "\n")+"\n")), true); err != nil {
			t.Fatal(err)
		}
		if out := reading.decodedOf(true); out.subagents != tc.want {
			t.Errorf("%s: sub-agents %q, want %q", name, out.subagents, tc.want)
		}
	}
}

// AN OPENCODE SUB-AGENT GIVEN MORE WORK IS AT WORK AGAIN THOUGH NO WAIT LINE
// SAYS SO, OpenCode printing none that repeats its last: the run's sessions say
// whether it still was as the run ended, and where they went unread it is unknown. An
// end the plugin kept from the main agent went unheard, whatever is known of the rest.
//
// Mutations, each red: take the stop with no wait line as hearing it; take it as
// cut whatever the sessions say; take unread sessions for its being heard; say what
// is unknown ahead of an end kept.
func TestAnOpenCodeSubAgentGivenMoreWorkIsJudgedByItsSession(t *testing.T) {
	t.Parallel()
	const cut = `"outcome":"interrupted","time":{`
	lines := subagentLines(t, OpenCode{}, "2.3.2", "againcut")
	last := len(lines) - 1
	if !strings.Contains(lines[last], openCodeUsageEvent) || strings.Count(lines[last], cut) != 2 {
		t.Fatalf("the record does not end with two sessions interrupted: %s", lines[last])
	}
	ended := regexp.MustCompile(`"outcome":"interrupted","time":\{[^}]*\}`).
		ReplaceAllString(lines[last], `"outcome":"succeeded","time":{"busy":1,"idle":2}`)
	for name, tc := range map[string]struct {
		lines  []string
		want   types.SubagentGap
		worked bool
	}{
		"at work as the run ended": {lines, types.SubagentCut, true},
		"over as the run ended":    {append(slices.Clone(lines[:last]), ended), "", false},
		"its sessions unread":      {lines[:last], types.SubagentUnknown, true},
		"its sessions unread, another's end kept": {append(slices.Clone(lines[:last]),
			`{"type":"`+openCodeUnheardEvent+`","session":"ses_other"}`), types.SubagentCut, true},
	} {
		gap, worked := subagentsOf(OpenCode{}, tc.lines)
		if gap != tc.want || worked != tc.worked {
			t.Errorf("%s: sub-agents %q, one cut at work %v; want %q, %v", name, gap, worked, tc.want, tc.worked)
		}
	}
}

// A COPILOT SUB-AGENT GIVEN MORE WORK IS AT WORK FROM THE MESSAGE, though it takes
// it up only as its main agent's turn ends: a run cut between is marked, and one
// cut before the message is not. One that was still at work as the message came
// is at work again from its own next turn.
//
// Mutations, each red: take it as at work only once its own turn starts, or only
// from the message.
func TestACopilotSubAgentGivenMoreWorkIsOwedAnAnswerAtOnce(t *testing.T) {
	t.Parallel()
	lines := subagentLines(t, Copilot{}, "1.0.129", "again")
	asked := slices.IndexFunc(lines, func(l string) bool { return strings.Contains(l, `"toolName":"write_agent"`) })
	given := slices.IndexFunc(lines, func(l string) bool { return strings.Contains(l, `"content":"Message delivered to agent`) })
	if asked < 0 || given < asked {
		t.Fatalf("the record's write_agent call is at line %d and its result at %d", asked+1, given+1)
	}
	if gap, _ := subagentsOf(Copilot{}, lines[:given]); gap != "" {
		t.Errorf("cut before the sub-agent was given more work, the run is marked %q, want none", gap)
	}
	if gap, _ := subagentsOf(Copilot{}, lines[:given+1]); gap != types.SubagentCut {
		t.Errorf("cut after it, the run is marked %q, want %q", gap, types.SubagentCut)
	}
	turn := slices.IndexFunc(lines[given:], func(l string) bool {
		return strings.Contains(l, `"assistant.turn_start"`) && strings.Contains(l, `"agentId"`)
	})
	if turn < 0 {
		t.Fatal("the record's sub-agent starts no turn after the message")
	}
	queued := append(slices.Clone(lines[:asked]), lines[given+1:given+turn+1]...)
	if gap, _ := subagentsOf(Copilot{}, queued); gap != types.SubagentCut {
		t.Errorf("cut in the turn a message that waited opened, the run is marked %q, want %q", gap, types.SubagentCut)
	}
}
