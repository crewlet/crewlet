package executor_test

import (
	"encoding/json"
	"io"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// qwenMonitor is a monitor task of Qwen Code's list (0.28.4's bundle: kind
// `monitor`, id `mon_<16 hex>`), running.
func qwenMonitor() map[string]any {
	return map[string]any{"kind": "monitor", "id": "mon_0123456789abcdef", "description": "tail -f build.log", "status": "running"}
}

// qwenHeldRun is a held run of the helper (config.hold) against the stand-in,
// whose session after the brief is background (QWEN_FAKE_BACKGROUND), its hold
// client the stand-in answering with words: its stream, its exit status, what
// the stand-in saw, and how the hold client was started and what it heard.
func qwenHeldRun(t *testing.T, background map[string]any, unheardMs int, words ...string) (stream []byte, code int,
	saw []map[string]any, started map[string]any, heard []map[string]any) {
	t.Helper()
	helper, log := executor.HoldHelper(t, words...)
	raw, _ := json.Marshal(background)
	hold := map[string]any{"url": "https://engine.example.com/mcp/the-token/hold", "helper": helper,
		"tries": filepath.Join(t.TempDir(), "tries"), "unheardMs": unheardMs}
	run := startQwenHelper(t, "", "acp-note.jsonl", map[string]any{"hold": hold, "turnCap": 50},
		"QWEN_FAKE_BACKGROUND="+string(raw))
	stream, _ = io.ReadAll(run.stdout)
	_ = run.cmd.Wait()
	started, heard = executor.HoldHeard(t, log)
	return stream, run.cmd.ProcessState.ExitCode(), run.standinSaw(t), started, heard
}

// A HELD QWEN RUN ASKS THE ENGINE AND ENDS ON ITS WORD: it asks Qwen Code for
// the active-work heartbeat; at rest it reports each background sub-agent,
// shell and monitor by its task's id, with the requests its cap leaves; told
// to end, it stops each by its kind, hears the turn telling of each, and ends,
// the shell and the monitor named as ended with the run.
//
// Mutations: ask for no heartbeat, list a task by another id or kind, count
// another cap, stop none or by another kind, or end before the turns telling
// of the stops: red.
func TestAHeldQwenRunAsksTheEngineAndEndsOnItsWord(t *testing.T) {
	t.Parallel()
	agent, shell := qwenTask("agent", "c1", "running"), qwenTask("shell", "bg_0123abcd", "running")
	stream, code, saw, started, heard := qwenHeldRun(t, map[string]any{"launched": []string{"c1"},
		"asks": []map[string]any{{"tasks": []any{agent, shell, qwenMonitor()}}}}, 60_000, `{"do":"end","why":"the engine ended it"}`)
	var beat any
	var cancels []any
	for _, s := range saw {
		if s["heartbeat"] != nil {
			beat = s["heartbeat"]
		}
		if s["cancel"] != nil {
			cancels = append(cancels, s["cancel"])
		}
	}
	if b, _ := beat.(map[string]any); b == nil || b["v"] != 1.0 || b["intervalMs"] != 5000.0 ||
		!slices.Contains(b["categories"].([]any), any("notification")) || !slices.Contains(b["categories"].([]any), any("session")) {
		t.Errorf("the helper asked for the heartbeat %v, want v 1 every 5 s holding notifications and sessions", beat)
	}
	if argv, _ := started["argv"].([]any); len(argv) != 7 || !reflect.DeepEqual(append(slices.Clone(argv[:5]), argv[6]),
		[]any{"-adapter", "hold-stdio", "-hold-env", "CREWLET_HOLD_URL", "-tries", "-tells"}) ||
		started["route"] != "https://engine.example.com/mcp/the-token/hold" {
		t.Errorf("the hold client was started as %v on %v", started["argv"], started["route"])
	}
	cut := strings.Index(string(stream), "was cancelled")
	briefRequests := 0
	if cut > 0 {
		briefRequests = executor.QwenCode{}.Parse([]byte(string(stream)[:strings.LastIndex(string(stream)[:cut], "\n")])).Turns
	}
	want := map[string]any{"work": []any{
		map[string]any{"id": "general-purpose-c1", "kind": "subagent", "name": ""},
		map[string]any{"id": "bg_0123abcd", "kind": "shell", "name": "make watch"},
		map[string]any{"id": "mon_0123456789abcdef", "kind": "shell", "name": "tail -f build.log"},
	}, "said": 0.0, "requests_left": float64(50 - briefRequests)}
	if len(heard) == 0 || !reflect.DeepEqual(heard[0]["report"], want) || briefRequests == 0 {
		t.Errorf("the hold client heard %v first, want the report %v", heard, want)
	}
	for i, kind := range []string{"agent", "shell", "monitor"} {
		id := []string{"general-purpose-c1", "bg_0123abcd", "mon_0123456789abcdef"}[i]
		if len(cancels) != 3 || !reflect.DeepEqual(cancels[i], map[string]any{"sessionId": qwenCapturedSession, "taskId": id, "taskKind": kind}) {
			t.Fatalf("the helper stopped %v, want each listed task by its kind", cancels)
		}
	}
	res := executor.QwenCode{}.Parse(stream)
	if code != 0 || !res.Success {
		t.Errorf("exit %d, success %v (%s); want a run that ended well", code, res.Success, res.Error)
	}
	if got := executor.ShellsStopped(executor.QwenCode{}, stream); !slices.Equal(got, []string{"make watch", "tail -f build.log"}) {
		t.Errorf("the run's end stopped %q, want the shell and the monitor", got)
	}
	if gap := executor.SubagentGapOf(executor.QwenCode{}, stream); gap != "" {
		t.Errorf("the run is marked %q, want its stopped sub-agent heard", gap)
	}
}

// A HELD QWEN RUN SAYS THE ENGINE'S NOTE ONLY THROUGH THE GATE: a note said as a
// cron turn of Qwen Code's own runs waits for the heartbeat at rest, a
// notification turn asked for meanwhile is refused and asked again after the
// note, and the wait does not count toward the note's going unheard.
//
// Mutations: send at once, accept the turn, or run the unheard clock at the
// gate: red.
func TestAHeldQwenRunSaysTheEnginesNoteOnlyThroughTheGate(t *testing.T) {
	t.Parallel()
	agent := qwenTask("agent", "c1", "running")
	ask := func(extra map[string]any) map[string]any {
		a := map[string]any{"tasks": []any{agent}}
		for k, v := range extra {
			a[k] = v
		}
		return a
	}
	_, code, saw, _, heard := qwenHeldRun(t, map[string]any{"launched": []string{"c1"}, "asks": []map[string]any{
		ask(nil), ask(map[string]any{"busy": "start"}), ask(map[string]any{"startTurn": true}), ask(nil),
		ask(map[string]any{"busy": "end"}), ask(nil)}}, 600,
		`working {"do":"say","say":"HOLD-NOTE-1","said":1}`, `{"do":"end","why":"the engine ended it"}`)
	busy, idle, prompt, refused, accepted := -1, -1, -1, -1, -1
	for i, s := range saw {
		holds, beat := s["beat"].([]any)
		switch {
		case beat && len(holds) > 0 && busy < 0:
			busy = i
		case beat && len(holds) == 0 && busy >= 0 && idle < 0:
			idle = i
		case s["prompt"] == "HOLD-NOTE-1":
			prompt = i
		case s["turn"] == "bg_busy0000" && reflect.DeepEqual(s["answer"], map[string]any{"accepted": false}):
			refused = i
		case s["turn"] == "bg_busy0000" && reflect.DeepEqual(s["answer"], map[string]any{}):
			accepted = i
		}
	}
	t.Run("the note waits for the cron turn's end", func(t *testing.T) {
		if busy < 0 || idle < busy || prompt < idle {
			t.Errorf("the cron turn began at %d and ended at %d, and the note was sent at %d", busy, idle, prompt)
		}
	})
	t.Run("a turn asked for meanwhile is refused, then taken after the note", func(t *testing.T) {
		if refused < 0 || refused > prompt || accepted < prompt {
			t.Errorf("the turn was refused at %d and taken at %d, and the note sent at %d", refused, accepted, prompt)
		}
	})
	t.Run("the note given is delivered, not lost at the gate", func(t *testing.T) {
		gave, delivered := false, false
		for _, h := range heard {
			gave = gave || h["given"] == true
			delivered = delivered || h["delivered"] == 1.0
		}
		if !gave || !delivered || code != 0 {
			t.Errorf("exit %d: the hold client heard %v, want the note given and delivered", code, heard)
		}
	})
}

// A QWEN NOTE QUEUED IS NOT LOST WHILE QWEN CODE HOLDS IT: a note sent is
// Qwen Code's until it answers the session/prompt, which it runs at once, so
// time its turn takes to say anything never counts toward its going unheard:
// no report has the agent at rest with the note unheard, and it is heard once.
//
// Mutation: run the clock once the note is sent: it counts as lost before its
// turn says anything, and a report has the agent at rest with it unheard.
func TestAQwenNoteQwenCodeHoldsIsNotLost(t *testing.T) {
	t.Parallel()
	_, code, saw, _, heard := qwenHeldRun(t, map[string]any{"launched": []string{"c1"}, "slowMs": 1500,
		"asks": []map[string]any{{"tasks": []any{qwenTask("agent", "c1", "running")}}}}, 300,
		`{"do":"say","say":"HOLD-NOTE-1","said":1}`, `@1 {"do":"end","why":"the engine ended it"}`)
	prompts, given, delivered := 0, false, false
	for _, s := range saw {
		if s["prompt"] == "HOLD-NOTE-1" {
			prompts++
		}
	}
	for _, h := range heard {
		given = given || h["given"] == true
		delivered = delivered || h["delivered"] == 1.0
		report, _ := h["report"].(map[string]any)
		if given && !delivered && report != nil && report["working"] != true && report["said"] == 0.0 {
			t.Errorf("the hold client heard %v while the note was Qwen Code's: the agent at rest with it unheard", report)
		}
	}
	if code != 0 || prompts != 1 || !delivered {
		t.Errorf("exit %d: the note was sent %d times and the hold client heard %v, want it once, delivered", code, prompts, heard)
	}
}

// A HELD QWEN RUN NAMES THE CRON FIRE ITS NOTE CROSSED: a cron turn that begins
// as the note goes in has its prompt folded into the note's turn, and Qwen Code
// drops the fires queued behind it. The run's report names the job folded, the
// jobs due then, and says others may have been dropped where a job's schedule
// does not read; a job not due is not named.
//
// Mutations: name no crossing, name the folded job among the dropped, name a
// job not due, or say nothing of a schedule that does not read: red.
func TestAHeldQwenRunNamesTheCronFireItsNoteCrossed(t *testing.T) {
	t.Parallel()
	var updates []map[string]any
	for i, job := range [][2]string{{"* * * * *", "CRONMARK-A tick"}, {"* * * * *", "CRONMARK-B tick"},
		{"0 0 31 2 *", "CRONMARK-C never"}, {"@hourly", "CRONMARK-D hourly"}} {
		id := []string{"a0a0a0a0", "b0b0b0b0", "c0c0c0c0", "d0d0d0d0"}[i]
		updates = append(updates, qwenCron("cron-"+id, "cron_create", map[string]any{"cron": job[0], "prompt": job[1], "recurring": true},
			"Scheduled "+id+" ("+job[0]+")")...)
	}
	stream, code, _, _, _ := qwenHeldRun(t, map[string]any{"launched": []string{"c1"}, "updates": updates, "fold": "CRONMARK-A tick",
		"asks": []map[string]any{{"tasks": []any{qwenTask("agent", "c1", "running")}}}}, 60_000,
		`{"do":"say","say":"HOLD-NOTE-1","said":1}`, `@1 {"do":"end","why":"the engine ended it"}`)
	res := executor.QwenCode{}.Parse(stream)
	if code != 0 || !slices.Equal(res.Folded, []string{"* * * * * (recurring): CRONMARK-A tick"}) ||
		!slices.Equal(res.Dropped, []string{"* * * * * (recurring): CRONMARK-B tick"}) || !res.DroppedUnnamed {
		t.Errorf("exit %d: the run names %q folded and %q dropped, others unnamed %v; want A folded, B dropped, others unnamed",
			code, res.Folded, res.Dropped, res.DroppedUnnamed)
	}
}
