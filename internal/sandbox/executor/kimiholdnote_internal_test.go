package executor

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

// kimiHeardSaid is whether the stand-in helper was sent a report at rest saying
// note said heard.
func kimiHeardSaid(t *testing.T, log string, said float64) bool {
	t.Helper()
	_, lines := holdHeard(t, log)
	return slices.ContainsFunc(lines, func(line map[string]any) bool {
		r, ok := line["report"].(map[string]any)
		return ok && r["said"] == said && r["working"] == nil
	})
}

// THE ENGINE'S NOTE IS DELIVERED AND HEARD BY ITS OWN TURN, whatever the run
// made of its post: here KAP admitted it though its answer was lost, so the
// run counted it not given, and its turn opening and ending in the main
// agent's record still delivers it and has it heard, the report then saying
// note 1 heard, on which the engine's word comes.
//
// Mutation: read a turn only for the note still counted in flight: the report
// never says it heard, and the run is never ended.
func TestAKimiHoldNoteIsReadByItsTurnWhateverItsPostAnswered(t *testing.T) {
	t.Parallel()
	shell, _ := kimiShell(t)
	helper, log := holdHelper(t, `{"do":"say","say":"HOLDNOTE 1: what becomes of it?","said":1}`,
		`@1 {"do":"end","why":"chosen"}`)
	probe := &kimiProbe{t: t, idle: make(chan struct{}, 64), grows: []map[string]string{kimiHeldRecords(shell.Process.Pid)},
		hold:        map[string]any{"url": "https://engine.example.com/mcp/t/hold", "helper": helper, "tries": t.TempDir() + "/tries"},
		promptCodes: []int{0, 50001}}
	probe.onPrompt = func(id string) {
		if strings.HasPrefix(id, "crewlet-hold-") {
			probe.grow(kimiNoteTurn(id))
		}
	}
	probe.onCancel = func(string) { probe.grow(kimiStoppedRecords()) }
	probe.idle <- struct{}{}
	cmd, stdout := kimiDriverRun(t, probe, "")
	if code := kimiDriverEnds(t, cmd); code != 0 {
		t.Fatalf("the driver exited %d, want 0:\n%s\n%s", code, stdout, probe.stderr.String())
	}
	if !kimiHeardSaid(t, log, 1) {
		_, lines := holdHeard(t, log)
		t.Errorf("the helper heard %v, want a report saying note 1 heard", lines)
	}
}

// THE ENGINE'S NOTE QUEUED BEHIND A TURN KIMI OPENED IS WAITING, NOT LOST: its
// unheard clock runs only while KAP lists it neither active nor queued, or the
// main agent rests, so one queued behind a notice's turn far past the hold's
// unheardMs is never counted not given (no hook's block of it looked for, a
// look at the turns), and is delivered as its turn opens, said advancing to 1.
//
// Mutation: start the clock at the post, or count the time the note is listed
// behind a turn under way: the turns are looked at before the note's opens.
func TestAKimiHoldNoteQueuedBehindAKimiTurnIsNotLost(t *testing.T) {
	t.Parallel()
	shell, _ := kimiShell(t)
	helper, log := holdHelper(t, `{"do":"say","say":"HOLDNOTE 1: what becomes of it?","said":1}`,
		`@1 {"do":"end","why":"chosen"}`)
	// A twelfth of 3 s between looks, so the first second before the driver
	// reads Kimi's turn counts at most four of the twelve; 24 listings outlast
	// the bound at five listings a second at most.
	probe := &kimiProbe{t: t, idle: make(chan struct{}, 64), grows: []map[string]string{kimiHeldRecords(shell.Process.Pid)},
		hold: map[string]any{"url": "https://engine.example.com/mcp/t/hold", "helper": helper, "tries": t.TempDir() + "/tries",
			"unheardMs": 3000},
		queueHolds: 24}
	probe.onPrompt = func(id string) {
		if strings.HasPrefix(id, "crewlet-hold-") {
			probe.grow(map[string]string{"main": `{"type":"turn.prompt","agentId":"main","input":[],"origin":{"kind":"system"},"promptId":"task:bash-x:completed","turnId":1,"trigger":"normal","time":2}` + "\n"})
		}
	}
	probe.onCancel = func(string) { probe.grow(kimiStoppedRecords()) }
	probe.idle <- struct{}{}
	cmd, stdout := kimiDriverRun(t, probe, "")
	if code := kimiDriverEnds(t, cmd); code != 0 {
		t.Fatalf("the driver exited %d, want 0:\n%s\n%s", code, stdout, probe.stderr.String())
	}
	probe.mu.Lock()
	defer probe.mu.Unlock()
	opened := slices.IndexFunc(probe.calls, func(c string) bool { return strings.HasPrefix(c, "open crewlet-hold-") })
	if looked := slices.Index(probe.calls, "turns"); opened < 0 || looked >= 0 && looked < opened {
		t.Errorf("calls:\n%s\nwant the note's turn opened before the turns are looked at", strings.Join(probe.calls, "\n"))
	}
	if !kimiHeardSaid(t, log, 1) {
		t.Error("no report said note 1 heard")
	}
}

// A HELD KIMI RUN STOPS EVERY SUB-AGENT IT REPORTED, AT ANY DEPTH, DEEPEST
// FIRST: a sub-agent of a sub-agent out of its turn is reported beside its
// parent, so told to end, the run cancels each by its agent, its background
// with it, never only the main agent's own; the nested one first, since its
// parent's cancel stops it too and a cancel of it after would be refused.
//
// Mutations: stop only the main agent's sub-agents: the nested one is reported
// and left running; cancel the parent first: the run says a sub-agent it
// ended was not stopped.
func TestAHeldKimiRunStopsEverySubAgentItReported(t *testing.T) {
	t.Parallel()
	shell, _ := kimiShell(t)
	helper, log := holdHelper(t, `{"do":"end","why":"chosen"}`)
	records := kimiHeldRecords(shell.Process.Pid)
	records["agent-0"] += `{"type":"task.started","agentId":"agent-0","info":{"taskId":"agent-q7k2m9xa","description":"bisect the flake","status":"running","detached":true,"kind":"agent","agentId":"agent-1"},"time":1}` + "\n" +
		`{"type":"turn.ended","agentId":"agent-0","turnId":0,"reason":"completed","durationMs":5,"time":1}` + "\n"
	records["agent-1"] = `{"type":"turn.prompt","agentId":"agent-1","input":[],"turnId":0,"time":1}` + "\n"
	probe := &kimiProbe{t: t, idle: make(chan struct{}, 64), grows: []map[string]string{records},
		hold: map[string]any{"url": "https://engine.example.com/mcp/t/hold", "helper": helper, "tries": t.TempDir() + "/tries"}}
	probe.onCancel = func(body string) {
		if strings.Contains(body, `"agent-1"`) {
			probe.grow(map[string]string{"agent-1": `{"type":"turn.ended","agentId":"agent-1","turnId":0,"reason":"cancelled"}` + "\n",
				"agent-0": `{"type":"task.terminated","agentId":"agent-0","info":{"taskId":"agent-q7k2m9xa","status":"failed","detached":true,"kind":"agent","agentId":"agent-1"},"time":3}` + "\n"})
			return
		}
		probe.mu.Lock()
		probe.stopped = map[string]bool{"agent-1": true}
		probe.mu.Unlock()
		probe.grow(kimiStoppedRecords())
	}
	probe.idle <- struct{}{}
	cmd, stdout := kimiDriverRun(t, probe, "")
	if code := kimiDriverEnds(t, cmd); code != 0 {
		t.Fatalf("the driver exited %d, want 0:\n%s\n%s", code, stdout, probe.stderr.String())
	}
	_, lines := holdHeard(t, log)
	nested := map[string]any{"id": "agent-q7k2m9xa", "kind": "subagent", "name": "bisect the flake"}
	if len(lines) == 0 || !slices.ContainsFunc(lines[0]["report"].(map[string]any)["work"].([]any), func(w any) bool {
		return reflect.DeepEqual(w, nested)
	}) {
		t.Fatalf("the helper heard %v, want the nested sub-agent reported", lines)
	}
	probe.mu.Lock()
	defer probe.mu.Unlock()
	want := []string{`{"agent_id":"agent-1","include_background":true}`, `{"agent_id":"agent-0","include_background":true}`}
	if !slices.Equal(probe.cancels, want) || strings.Contains(probe.stderr.String(), "did not stop") {
		t.Errorf("cancels %q, stderr:\n%s\nwant %q, each stopped", probe.cancels, probe.stderr.String(), want)
	}
}

// THE ENGINE'S NOTE STILL QUEUED AS IT ENDS THE RUN IS WITHDRAWN: told to end
// while its note waits behind a turn, the run aborts the note's prompt, so it
// never runs after the end, and never opens its turn.
//
// Mutation: withdraw nothing, or withdraw a prompt not the engine's: red.
func TestAKimiHoldNoteStillQueuedAtTheEndIsWithdrawn(t *testing.T) {
	t.Parallel()
	shell, _ := kimiShell(t)
	helper, _ := holdHelper(t, `{"do":"say","say":"HOLDNOTE 1: what becomes of it?","said":1}`,
		`given {"do":"end","why":"chosen"}`)
	probe := &kimiProbe{t: t, idle: make(chan struct{}, 64), grows: []map[string]string{kimiHeldRecords(shell.Process.Pid)},
		hold:       map[string]any{"url": "https://engine.example.com/mcp/t/hold", "helper": helper, "tries": t.TempDir() + "/tries"},
		queueHolds: 1 << 20}
	probe.onCancel = func(string) { probe.grow(kimiStoppedRecords()) }
	probe.idle <- struct{}{}
	cmd, stdout := kimiDriverRun(t, probe, "")
	if code := kimiDriverEnds(t, cmd); code != 0 {
		t.Fatalf("the driver exited %d, want 0:\n%s\n%s", code, stdout, probe.stderr.String())
	}
	probe.mu.Lock()
	defer probe.mu.Unlock()
	if len(probe.holds) != 1 {
		t.Fatalf("holds %q, want the one note posted", probe.holds)
	}
	note, _, _ := strings.Cut(probe.holds[0], " ")
	aborted := slices.Index(probe.calls, "abort "+note)
	if aborted < 0 || slices.ContainsFunc(probe.calls, func(c string) bool { return strings.HasPrefix(c, "open ") }) ||
		slices.Index(probe.calls, "cancel") < aborted {
		t.Errorf("calls:\n%s\nwant the note withdrawn before the stop, its turn never opened", strings.Join(probe.calls, "\n"))
	}
}
