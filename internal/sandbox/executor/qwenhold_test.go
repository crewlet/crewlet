package executor_test

import (
	"bytes"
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
	return qwenHeldRunWith(t, nil, background, unheardMs, words...)
}

// qwenHeldRunWith is qwenHeldRun with config's fields set in the helper's
// configuration too.
func qwenHeldRunWith(t *testing.T, config, background map[string]any, unheardMs int, words ...string) (stream []byte, code int,
	saw []map[string]any, started map[string]any, heard []map[string]any) {
	t.Helper()
	return qwenHeldRunEnv(t, config, nil, background, unheardMs, words...)
}

// qwenHeldRunEnv is qwenHeldRunWith with env in the helper's environment, and
// so the stand-in's.
func qwenHeldRunEnv(t *testing.T, config map[string]any, env []string, background map[string]any, unheardMs int,
	words ...string) (stream []byte, code int, saw []map[string]any, started map[string]any, heard []map[string]any) {
	t.Helper()
	helper, log := executor.HoldHelper(t, words...)
	raw, _ := json.Marshal(background)
	hold := map[string]any{"url": "https://engine.example.com/mcp/the-token/hold", "helper": helper,
		"tries": filepath.Join(t.TempDir(), "tries"), "unheardMs": unheardMs}
	full := map[string]any{"hold": hold, "turnCap": 50}
	for k, v := range config {
		full[k] = v
	}
	run := startQwenHelper(t, "", "acp-note.jsonl", full, append([]string{"QWEN_FAKE_BACKGROUND=" + string(raw)}, env...)...)
	stream, _ = io.ReadAll(run.stdout)
	_ = run.cmd.Wait()
	started, heard = executor.HoldHeard(t, log)
	return stream, run.cmd.ProcessState.ExitCode(), run.standinSaw(t), started, heard
}

// A HELD QWEN RUN ASKS THE ENGINE AND ENDS ON ITS WORD: it asks Qwen Code for
// the active-work heartbeat; at rest it reports each background sub-agent,
// shell and monitor by its task's id, with the steps its cap leaves; told
// to end, it stops the sub-agent by its kind, hears the turn telling of that, and
// ends, the shell and the monitor left to Qwen Code's end and named as ended with
// the run.
//
// Mutations: ask for no heartbeat, list a task by another id or kind, count
// another cap, stop none, by another kind or the shell too, or end before the turn
// telling of the stop: red.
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
	}, "said": 0.0, "steps_left": float64(50 - briefRequests)}
	if len(heard) == 0 || !reflect.DeepEqual(heard[0]["report"], want) || briefRequests == 0 {
		t.Errorf("the hold client heard %v first, want the report %v", heard, want)
	}
	if stop := map[string]any{"sessionId": qwenCapturedSession, "taskId": "general-purpose-c1", "taskKind": "agent"}; !reflect.DeepEqual(cancels, []any{stop}) {
		t.Fatalf("the helper stopped %v, want the sub-agent alone, by its kind", cancels)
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

// A QWEN RUN THE ENGINE ENDED IS AS ITS AGENT LEFT IT: the turn Qwen Code opens to
// tell of the sub-agent that end stopped is none of the run's work, so neither its
// words nor how it ends, here at the run's cap, are the run's. One a person's note
// went into is, and a run that left a shell alone stops nothing and ends at once.
//
// Mutations, each red: take such a turn's words for the answer; take how it ended for
// the run's end; leave both out whatever went into it; stop the shell.
func TestAQwenRunTheEngineEndedIsAsItsAgentLeftIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		task    map[string]any
		note    bool
		text    string
		success bool
		stops   int
	}{
		{"a turn on what the end stopped", qwenTask("agent", "c1", "running"), false, "Final answer.", true, 1},
		{"a person's note in that turn", qwenTask("agent", "c1", "running"), true, "NOTE-HEARD", false, 1},
		{"a shell alone", qwenTask("shell", "bg_0123abcd", "running"), false, "Final answer.", true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			opened := filepath.Join(t.TempDir(), "opened")
			bridge := newQwenBridge(t, qwenNote{Seq: 1, ID: "n-1", Inbox: "qwen_1", Message: "ship it", Mark: opened})
			helper, _ := executor.HoldHelper(t, `{"do":"end","why":"the engine ended it"}`)
			background := map[string]any{"noDrain": true, "cancelEnds": "max_turn_requests", "cancelDrains": tc.note,
				"asks": []map[string]any{{"tasks": []any{tc.task}}}}
			if tc.stops > 0 {
				background["launched"] = []string{"c1"}
			}
			raw, _ := json.Marshal(background)
			hold := map[string]any{"url": "https://engine.example.com/mcp/the-token/hold", "helper": helper,
				"tries": filepath.Join(t.TempDir(), "tries"), "unheardMs": 60_000}
			run := startQwenHelper(t, bridge.steer(), "acp-note.jsonl", map[string]any{"hold": hold, "turnCap": 50},
				"QWEN_FAKE_BACKGROUND="+string(raw), "QWEN_FAKE_TURN_MARK="+opened)
			stream, _ := io.ReadAll(run.stdout)
			_ = run.cmd.Wait()
			stops := 0
			for _, s := range run.standinSaw(t) {
				if s["cancel"] != nil {
					stops++
				}
			}
			res := executor.QwenCode{}.Parse(stream)
			if res.Text != tc.text || res.Success != tc.success || stops != tc.stops {
				t.Errorf("the run answers %q, success %v (%s), having stopped %d; want %q, %v and %d:\n%s",
					res.Text, res.Success, res.Error, stops, tc.text, tc.success, tc.stops, stream)
			}
		})
	}
}

// A HELD QWEN RUN SAYS THE ENGINE'S NOTE ONLY THROUGH THE GATE: a note said as a
// cron turn of Qwen Code's own runs waits for the heartbeat at rest; a
// notification turn asked for meanwhile is taken at once, since Qwen Code
// retains a notice refused and beats its hold until a prompt ends, which would
// keep the gate shut for good; and the wait does not count toward the note's
// going unheard.
//
// Mutations: send at once, refuse the turn while the note waits, or run the
// unheard clock at the gate: red.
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
	t.Run("a turn asked for meanwhile is taken at once, before the note", func(t *testing.T) {
		if refused >= 0 || accepted < 0 || accepted > prompt {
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
		updates = append(updates, qwenCron(t, "cron-"+id, "cron_create", map[string]any{"cron": job[0], "prompt": job[1], "recurring": true},
			"Scheduled "+id+" ("+job[0]+")")...)
	}
	stream, code, _, _, _ := qwenHeldRun(t, map[string]any{"launched": []string{"c1"}, "updates": updates, "fold": map[string]any{"prompt": "CRONMARK-A tick"},
		"asks": []map[string]any{{"tasks": []any{qwenTask("agent", "c1", "running")}}}}, 60_000,
		`{"do":"say","say":"HOLD-NOTE-1","said":1}`, `@1 {"do":"end","why":"the engine ended it"}`)
	res := executor.QwenCode{}.Parse(stream)
	if code != 0 || !slices.Equal(res.Folded, []string{"* * * * * (recurring): CRONMARK-A tick"}) ||
		!slices.Equal(res.Dropped, []string{"* * * * * (recurring): CRONMARK-B tick"}) || !res.DroppedUnnamed {
		t.Errorf("exit %d: the run names %q folded and %q dropped, others unnamed %v; want A folded, B dropped, others unnamed",
			code, res.Folded, res.Dropped, res.DroppedUnnamed)
	}
}

// A QWEN NOTICE CROSSING THE NOTE'S WRITE IS TOLD AFTER IT: a sub-agent's end
// shown, and its turn asked for, as the note's prompt goes in is refused, since
// the note is not yet in front of the agent (its display chunk is not the
// note's turn); Qwen Code asks no turn while the prompt is pending, so it asks
// anew as the note's turn ends, which is taken, and the run ends well with the
// note heard.
//
// Mutations: count the display chunk as the note delivered, refuse once the
// note is in front of the agent, or count it delivered only once its turn
// ends: red.
func TestAQwenNoticeCrossingTheNotesWriteIsToldAfterIt(t *testing.T) {
	t.Parallel()
	_, code, saw, _, heard := qwenHeldRun(t, map[string]any{"launched": []string{"c1"}, "slowMs": 300, "crossNotice": "c2",
		"asks": []map[string]any{{"tasks": []any{qwenTask("agent", "c1", "running")}}}}, 60_000,
		`{"do":"say","say":"HOLD-NOTE-1","said":1}`, `@1 {"do":"end","why":"the engine ended it"}`)
	var refused, taken []map[string]any
	for _, s := range saw {
		switch {
		case s["turn"] != "c2":
		case reflect.DeepEqual(s["answer"], map[string]any{"accepted": false}):
			refused = append(refused, s)
		default:
			taken = append(taken, s)
		}
	}
	if len(refused) != 1 {
		t.Fatalf("the notice was refused %v, want once, as the note went in", refused)
	}
	if len(taken) != 1 || taken[0]["turnId"] != refused[0]["turnId"].(string)+"-again" ||
		!reflect.DeepEqual(taken[0]["answer"], map[string]any{}) {
		t.Errorf("the notice was taken %v, want once, asked anew as the note's turn ended", taken)
	}
	delivered, said := false, false
	for _, h := range heard {
		delivered = delivered || h["delivered"] == 1.0
		report, _ := h["report"].(map[string]any)
		said = said || (report != nil && report["said"] == 1.0)
	}
	if code != 0 || !delivered || !said {
		t.Errorf("exit %d: the hold client heard %v, want the note delivered and heard", code, heard)
	}
}

// A HELD QWEN RUN AT REST SAYS A PERSON'S NOTE AT ONCE: Qwen Code hands notes
// only to a turn under way, so a note that comes once the main agent rests is
// sent as a prompt of its own, through the engine's gate, and confirmed read by
// its record; the run asks the engine again once its turn is over.
//
// Mutations: send no note at rest, or confirm none sent so: red.
func TestAHeldQwenRunAtRestSaysAPersonsNoteAtOnce(t *testing.T) {
	t.Parallel()
	const text = "## A note from eve, sent while this turn was running\nuse staging"
	bridge := newQwenBridge(t, qwenNote{Seq: 1, ID: "n-1", Inbox: "qwen_1", Message: text, AtRest: true})
	helper, log := executor.HoldHelper(t, `working {"do":"hold"}`, `{"do":"end","why":"the engine ended it"}`)
	bridge.asked = log
	raw, _ := json.Marshal(map[string]any{"launched": []string{"c1"}, "noDrain": true,
		"asks": []map[string]any{{"tasks": []any{qwenTask("agent", "c1", "running")}}}})
	hold := map[string]any{"url": "https://engine.example.com/mcp/the-token/hold", "helper": helper,
		"tries": filepath.Join(t.TempDir(), "tries"), "unheardMs": 60_000}
	run := startQwenHelper(t, bridge.steer(), "acp-note.jsonl", map[string]any{"hold": hold, "turnCap": 50},
		"QWEN_FAKE_BACKGROUND="+string(raw))
	stream, _ := io.ReadAll(run.stdout)
	_ = run.cmd.Wait()
	prompts := 0
	for _, s := range run.standinSaw(t) {
		if s["prompt"] == text {
			prompts++
		}
	}
	res := executor.QwenCode{}.Parse(stream)
	if code := run.cmd.ProcessState.ExitCode(); code != 0 || !res.Success || prompts != 1 {
		t.Errorf("exit %d, success %v: the note was sent as a prompt %d times, want once and a run that ended well", code, res.Success, prompts)
	}
	if got := bridge.read(); !slices.Equal(got, []string{"n-1"}) {
		t.Errorf("the notes confirmed read are %v, want n-1", got)
	}
}

// A QWEN NOTE IN FLIGHT AS THE ENGINE ENDS THE RUN RUNS WHOLE: told to end
// while its note's turn has yet to show, the run waits for that turn past the
// stop of what it listed, rather than close Qwen Code under it.
//
// Mutation: end once the session beats at rest, whatever note is under way:
// red.
func TestAQwenNoteInFlightAsTheRunEndsRunsWhole(t *testing.T) {
	t.Parallel()
	_, code, saw, _, heard := qwenHeldRun(t, map[string]any{"launched": []string{"c1"}, "slowMs": 2000, "cancelQuiet": true,
		"asks": []map[string]any{{"tasks": []any{qwenTask("agent", "c1", "running")}}}}, 60_000,
		`{"do":"say","say":"HOLD-NOTE-1","said":1}`, `working {"do":"end","why":"the engine ended it"}`)
	cancelled, delivered := false, false
	for _, s := range saw {
		cancelled = cancelled || s["cancel"] != nil
	}
	for _, h := range heard {
		delivered = delivered || h["delivered"] == 1.0
	}
	if code != 0 || !cancelled || !delivered {
		t.Errorf("exit %d, stopped %v: the hold client heard %v, want the note delivered after the stop", code, cancelled, heard)
	}
}

// A QWEN RUN THE ENGINE ENDS SETTLES ON THE BEAT AFTER ITS STOP: Qwen Code
// answers the cancel of the task the engine's end stopped and beats the
// session at rest, which ends the run's wait, never its bound, whether the
// helper reads the answer and the beat apart or in one read, where the beat
// is counted before the cancel's await resumes.
//
// Mutation: count from the beat as the cancel's await resumes: red (one read).
func TestAQwenRunTheEngineEndsSettlesOnTheBeatAfterItsStop(t *testing.T) {
	t.Parallel()
	for name, how := range map[string]any{"one read": "together", "two writes": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			helper, _ := executor.HoldHelper(t, `{"do":"end","why":"the engine ended it"}`)
			raw, _ := json.Marshal(map[string]any{"launched": []string{"c1"}, "cancelQuiet": how,
				"asks": []map[string]any{{"tasks": []any{qwenTask("agent", "c1", "running")}}}})
			hold := map[string]any{"url": "https://engine.example.com/mcp/the-token/hold", "helper": helper,
				"tries": filepath.Join(t.TempDir(), "tries"), "unheardMs": 60_000}
			run := startQwenHelper(t, "", "acp-note.jsonl", map[string]any{"hold": hold, "turnCap": 50},
				"QWEN_FAKE_BACKGROUND="+string(raw))
			_, _ = io.ReadAll(run.stdout)
			_ = run.cmd.Wait()
			cancelled := slices.ContainsFunc(run.standinSaw(t), func(s map[string]any) bool { return s["cancel"] != nil })
			if said := run.stderr.String(); run.cmd.ProcessState.ExitCode() != 0 || !cancelled || strings.Contains(said, qwenUnsettled) {
				t.Errorf("exit %d, stopped %v: the run said\n%s\nwant it stopped and settled on Qwen Code's beat",
					run.cmd.ProcessState.ExitCode(), cancelled, said)
			}
		})
	}
}

// QWEN CODE'S WORK IS OF THE TURN THAT STARTED IT, whoever opened that turn: after a
// turn of Qwen Code's own, what the brief's left is dated by the brief's first request,
// and what the later turn starts by that turn. A task Qwen Code gives no start for says none.
//
// Mutations: date by the newest turn; open a turn with each request.
func TestAHeldQwenRunSaysWhichTurnStartedItsWork(t *testing.T) {
	t.Parallel()
	from := func(task map[string]any, starts string) map[string]any { task["starts"] = starts; return task }
	agent, silent := from(qwenTask("agent", "c1", "running"), "brief"), qwenTask("shell", "bg_silent00", "running")
	shell := from(qwenTask("shell", "bg_0123abcd", "running"), "now")
	stream, code, _, _, heard := qwenHeldRun(t, map[string]any{"launched": []string{"c1"}, "asks": []map[string]any{
		{"tasks": []any{agent}, "turns": []any{map[string]any{"text": "NOTICED", "reason": "end_turn"}}},
		{"tasks": []any{agent, silent, shell}}}}, 60_000, `#3 {"do":"end","why":"the engine ended it"}`)
	var first struct {
		Params struct {
			Update struct {
				Meta struct {
					Life struct{ StartedAt float64 } `json:"executionLifecycle"`
				} `json:"_meta"`
			}
		}
	}
	for line := range bytes.Lines(stream) {
		if first.Params.Update.Meta.Life.StartedAt == 0 && bytes.Contains(line, []byte(`"executionLifecycle"`)) {
			_ = json.Unmarshal(line, &first)
		}
	}
	const theirs, own = "general-purpose-c1", "bg_0123abcd"
	var last map[string]any
	for _, h := range heard {
		if opened, _ := h["opened"].(map[string]any); len(opened) > 1 {
			last = opened
		}
	}
	brief := first.Params.Update.Meta.Life.StartedAt
	if later, _ := last[own].(float64); code != 0 || len(last) != 2 || brief == 0 || last[theirs] != brief || later <= brief {
		t.Errorf("exit %d: the run dates its work %v; want the sub-agent of the brief's turn (%.0f) and the shell of the later one", code, last, brief)
	}
}
