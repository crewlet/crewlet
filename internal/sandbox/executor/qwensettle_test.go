package executor_test

import (
	"bufio"
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// qwenTask is one entry of Qwen Code's list of a session's tasks (0.28.4).
func qwenTask(kind, call, status string) map[string]any {
	switch kind {
	case "shell":
		return map[string]any{"kind": kind, "id": call, "label": "make watch", "description": "make watch", "status": status}
	case "monitor":
		return map[string]any{"kind": kind, "id": call, "label": "watch the deploy", "description": "watch the deploy",
			"command": "tail -f deploy.log", "status": status}
	}
	return map[string]any{"kind": kind, "id": "general-purpose-" + call, "toolUseId": call, "isBackgrounded": true, "status": status}
}

// qwenLeft is a run of the helper whose turn leaves background in hand
// (QWEN_FAKE_BACKGROUND), run to its end: its lines, its status, the answer and
// how it ended as the runner reads them, and what the stand-in saw.
func qwenLeft(t *testing.T, background map[string]any) (run *qwenHelperRun, stream []byte, code int) {
	t.Helper()
	raw, _ := json.Marshal(background)
	run = startQwenHelper(t, "", "acp-note.jsonl", nil, "QWEN_FAKE_BACKGROUND="+string(raw))
	var out bytes.Buffer
	scanner := bufio.NewScanner(run.stdout)
	scanner.Buffer(nil, 1<<20)
	for scanner.Scan() {
		out.Write(append(bytes.Clone(scanner.Bytes()), '\n'))
		if bytes.Contains(scanner.Bytes(), []byte("Background agent completed.")) && background["stop"] == true {
			_ = run.cmd.Process.Signal(syscall.SIGTERM)
		}
	}
	_ = run.cmd.Wait()
	return run, out.Bytes(), run.cmd.ProcessState.ExitCode()
}

// A QWEN RUN IS OVER ONCE EVERY SUB-AGENT IT LEFT IN THE BACKGROUND HAS
// REPORTED TO ITS MAIN AGENT, WHATEVER SHELL STILL RUNS: in a turn of its own,
// the last of which holds the answer, or inside one under way. A cancelled one is
// told of nowhere, a paused one is marked and a shell or a monitor named, none
// waited for.
//
// Mutations, each red: end at the turn's end; leave a monitor unnamed; wait on a
// paused sub-agent, a stopped one's notice or a shell; take an end as told before
// its notice, or the end of more work by the notice before it; wait for a turn
// where the notice came inside one; keep Qwen Code's own words in the answer;
// lose the first answer where the cap ended the turn.
func TestAQwenRunWaitsForItsBackgroundSubAgents(t *testing.T) {
	t.Parallel()
	type turn = map[string]any
	type ask = map[string]any
	running, completed := qwenTask("agent", "c1", "running"), qwenTask("agent", "c1", "completed")
	heard := []turn{{"toolUseId": "c1", "text": "SECOND-ANSWER", "reason": "end_turn"}}
	earlier := qwenTask("agent", "c0", "completed")
	for name, tc := range map[string]struct {
		launched []string
		told     []string
		asks     []ask
		asked    int
		text     string
		shells   []string
		capped   bool
		gap      types.SubagentGap
	}{
		"nothing left": {asks: []ask{{"tasks": []any{}}}, asked: 1, text: "Final answer."},
		"one at work, then heard": {launched: []string{"c1"}, asked: 3, text: "SECOND-ANSWER",
			asks: []ask{{"tasks": []any{running}}, {"tasks": []any{completed}, "turns": heard}, {"tasks": []any{completed}}}},
		"one that ended before its turn": {launched: []string{"c1"}, asked: 3, text: "SECOND-ANSWER",
			asks: []ask{{"tasks": []any{completed}}, {"tasks": []any{completed}, "turns": heard}, {"tasks": []any{completed}}}},
		"one given more work, ended before its turn": {launched: []string{"c1"}, asked: 4, text: "SECOND-ANSWER",
			asks: []ask{{"tasks": []any{completed}, "turns": []turn{{"toolUseId": "c1", "again": "c1", "text": "Go on.", "reason": "end_turn"}}},
				{"tasks": []any{completed}}, {"tasks": []any{completed}, "turns": heard}, {"tasks": []any{completed}}}},
		"one of a session continued, given more work": {launched: []string{"c1"}, asked: 4, text: "SECOND-ANSWER",
			asks: []ask{{"tasks": []any{completed}, "turns": []turn{{"toolUseId": "c1", "again": "c0", "text": "Go on.", "reason": "end_turn"}}},
				{"tasks": []any{earlier}}, {"tasks": []any{earlier}, "turns": []turn{{"toolUseId": "c0", "text": "SECOND-ANSWER", "reason": "end_turn"}}},
				{"tasks": []any{earlier}}}},
		"one whose end was told inside the brief's turn": {launched: []string{"c1"}, told: []string{"c1"}, asked: 1, text: "Final answer.",
			asks: []ask{{"tasks": []any{completed}}}},
		"one that failed": {launched: []string{"c1"}, asked: 2, text: "SECOND-ANSWER",
			asks: []ask{{"tasks": []any{qwenTask("agent", "c1", "failed")}, "turns": heard}}},
		"one cancelled, which is told of nowhere": {launched: []string{"c1"}, asked: 1, text: "Final answer.", gap: types.SubagentCut,
			asks: []ask{{"tasks": []any{qwenTask("agent", "c1", "cancelled")}}}},
		"one paused, which nothing resumes": {launched: []string{"c1"}, asked: 1, text: "Final answer.", gap: types.SubagentCut,
			asks: []ask{{"tasks": []any{qwenTask("agent", "c1", "paused")}}}},
		"one of a session continued, paused": {asked: 1, text: "Final answer.",
			asks: []ask{{"tasks": []any{qwenTask("agent", "c0", "paused")}}}},
		"one of a session continued": {asked: 1, text: "Final answer.", asks: []ask{{"tasks": []any{completed}}}},
		"a shell beside one": {launched: []string{"c1"}, asked: 2, text: "SECOND-ANSWER", shells: []string{"make watch"},
			asks: []ask{{"tasks": []any{completed, qwenTask("shell", "bg_1", "running")}, "turns": heard}}},
		"a shell alone": {asked: 1, text: "Final answer.", shells: []string{"make watch"},
			asks: []ask{{"tasks": []any{qwenTask("shell", "bg_1", "running")}}}},
		"a monitor beside a shell": {asked: 1, text: "Final answer.", shells: []string{"make watch", "watch the deploy"},
			asks: []ask{{"tasks": []any{qwenTask("shell", "bg_1", "running"), qwenTask("monitor", "mon_0123456789abcdef", "running")}}}},
		"one the cap kept from its main agent": {launched: []string{"c1"}, asked: 2, text: "Final answer.", capped: true, gap: types.SubagentCut,
			asks: []ask{{"tasks": []any{completed}, "turns": []turn{{"toolUseId": "c1", "reason": "max_turn_requests"}}}}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			run, stream, code := qwenLeft(t, map[string]any{"launched": tc.launched, "told": tc.told, "asks": tc.asks})
			res := executor.QwenCode{}.Parse(stream)
			if code != 0 || res.Text != tc.text || res.Success == tc.capped || res.StoppedAtCap != tc.capped {
				t.Errorf("exit %d: text %q, success %v, capped %v (%s); want %q, %v, %v", code, res.Text, res.Success,
					res.StoppedAtCap, res.Error, tc.text, !tc.capped, tc.capped)
			}
			if got := executor.ShellsStopped(executor.QwenCode{}, stream); !slices.Equal(got, tc.shells) {
				t.Errorf("the run's end stopped %q, want %q", got, tc.shells)
			}
			if gap := executor.SubagentGapOf(executor.QwenCode{}, stream); gap != tc.gap {
				t.Errorf("the run is marked %q, want %q", gap, tc.gap)
			}
			asked := 0
			for _, saw := range run.standinSaw(t) {
				if saw["method"] == "qwen/status/session/tasks" {
					asked++
				}
				if answer, ok := saw["answer"].(map[string]any); saw["turn"] != nil && (!ok || answer["code"] != nil) {
					t.Errorf("the helper refused a turn: %v", saw)
				}
			}
			if asked != tc.asked {
				t.Errorf("the helper asked for the tasks %d times, want %d", asked, tc.asked)
			}
		})
	}
}

// A QWEN RUN HELD BY A SUB-AGENT THAT NEVER ENDS, OR WHOSE END IS NEVER TOLD,
// ASKS THE MODEL FOR NOTHING AND LEAVES ON THE ENGINE'S END: the helper asks for
// the session's tasks, and nothing more, for as long as it is held, and the
// stopped run is marked cut.
//
// Mutation: wait on through the signal, prompt the main agent as it waits, or
// take an end never told as heard.
func TestAQwenRunHeldByASubAgentEndsOnRequest(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"running", "completed"} {
		t.Run(status, func(t *testing.T) {
			t.Parallel()
			run, stream, code := qwenLeft(t, map[string]any{"launched": []string{"c1"}, "stopAt": 4,
				"asks": []map[string]any{{"tasks": []any{qwenTask("agent", "c1", status)}}}})
			asked := map[any]int{}
			for _, saw := range run.standinSaw(t) {
				asked[saw["method"]]++
			}
			if code != 143 || asked["session/prompt"] != 1 || asked["qwen/status/session/tasks"] != 4 {
				t.Errorf("exit %d after %d prompts and %d asks for the tasks, want 143 after 1 and 4", code,
					asked["session/prompt"], asked["qwen/status/session/tasks"])
			}
			if gap := executor.SubagentGapOf(executor.QwenCode{}, stream); gap != types.SubagentCut {
				t.Errorf("the run is marked %q, want %q", gap, types.SubagentCut)
			}
		})
	}
}

// A QWEN RUN STOPPED AS IT WAITS ON ITS SUB-AGENTS ENDS AT ONCE AND SAYS SO: a
// turn under way is cancelled and its end read, and the run is marked as one
// whose sub-agent was cut, whether that turn was cancelled or had ended well.
//
// Mutation: wait on through the signal, and the helper never ends; or end as
// the last turn did, and a run stopped between turns reads as finished.
func TestAQwenRunStoppedAsItWaitsIsStopped(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		turn map[string]any
	}{
		{"a turn under way", map[string]any{"toolUseId": "c1"}},
		{"its last turn ended", map[string]any{"toolUseId": "c1", "text": "Heard.", "reason": "end_turn"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			running := qwenTask("agent", "c2", "running")
			_, stream, code := qwenLeft(t, map[string]any{"launched": []string{"c1", "c2"}, "stop": true,
				"asks": []map[string]any{{"tasks": []any{qwenTask("agent", "c1", "completed"), running},
					"turns": []map[string]any{tc.turn}}}})
			res := executor.QwenCode{}.Parse(stream)
			if code != 143 || res.Success || !strings.Contains(res.Error, "cancelled") {
				t.Errorf("exit %d, success %v, error %q; want a run stopped", code, res.Success, res.Error)
			}
			if gap := executor.SubagentGapOf(executor.QwenCode{}, stream); gap != types.SubagentCut {
				t.Errorf("the run is marked %q, want %q", gap, types.SubagentCut)
			}
		})
	}
}
