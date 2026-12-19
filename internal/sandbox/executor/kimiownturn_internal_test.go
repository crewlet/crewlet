package executor

import (
	"slices"
	"strings"
	"testing"
)

// A PERSON'S NOTE NEVER CUTS A TURN KIMI OPENED ITSELF: a note steered into the
// turn a background task's notice opens drops that turn's request and its
// answer (measured on 2.7.2), so one that comes while the main agent's record
// shows such a turn, its prompt none of the run's (`task:<id>:<status>`, as
// measured), is posted as a prompt, which Kimi queues behind it and runs as it
// ends. A note during the run's own turn is still steered into it
// (TestTheKimiDriverReportsOnceAndSteersEachNoteUnderItsInboxID).
//
// Mutation: steer every note, or read the prompt's id out of its text, and the
// case reads it; post every note as a prompt, and the other case does.
func TestAKimiNoteDuringATurnKimiOpenedWaitsForIt(t *testing.T) {
	t.Parallel()
	const notice = `{"type":"turn.prompt","agentId":"main","input":[{"type":"text","text":"<notification id=\"task:agent-t2god6ql:completed\" category=\"task\" type=\"task.completed\" source_kind=\"background_task\" source_id=\"agent-t2god6ql\" agent_id=\"agent-0\">\nTitle: Background agent completed\n</notification>"}],"origin":{"kind":"system"},"promptId":"task:agent-t2god6ql:completed","turnId":1,"trigger":"normal","time":1797718060660}` + "\n"
	main := `{"type":"turn.prompt","agentId":"main","input":[],"origin":{"kind":"user"},"turnId":0,"trigger":"normal","time":1}` + "\n" +
		`{"type":"task.started","agentId":"main","info":{"taskId":"agent-t2god6ql","description":"d","status":"running","detached":true,"kind":"agent","agentId":"agent-0"},"time":1}` + "\n" +
		`{"type":"turn.ended","agentId":"main","turnId":0,"reason":"completed","durationMs":5,"time":1}` + "\n" +
		`{"type":"task.terminated","agentId":"main","info":{"taskId":"agent-t2god6ql","status":"completed","detached":true,"kind":"agent","agentId":"agent-0"},"time":1}` + "\n" +
		notice
	probe := &kimiProbe{t: t, idle: make(chan struct{}, 64), grows: []map[string]string{{"main": main}},
		late: []map[string]any{kimiNote(1, "inbox1", "## A note from ada\n\nAlso docs.")}}
	// Kimi's own turn ends, and the note queued behind it then runs.
	probe.onPrompt = func(id string) {
		if id == "crewlet-note-inbox1" {
			probe.grow(map[string]string{"main": `{"type":"context.append_loop_event","agentId":"main","event":{"type":"step.begin","uuid":"s","turnId":"1","step":1},"time":2}` + "\n" +
				`{"type":"turn.ended","agentId":"main","turnId":1,"reason":"completed","durationMs":5,"time":2}` + "\n" +
				`{"type":"turn.prompt","agentId":"main","input":[],"origin":{"kind":"user"},"promptId":"crewlet-note-inbox1","turnId":2,"trigger":"normal","time":3}` + "\n" +
				`{"type":"turn.ended","agentId":"main","turnId":2,"reason":"completed","durationMs":5,"time":3}` + "\n"})
		}
	}
	probe.idle <- struct{}{}
	cmd, stdout := kimiDriverRun(t, probe, "")
	if code := kimiDriverEnds(t, cmd); code != 0 {
		t.Fatalf("the driver exited %d, want 0:\n%s", code, stdout)
	}
	probe.mu.Lock()
	defer probe.mu.Unlock()
	if len(probe.steers) != 0 || !slices.Contains(probe.calls, "prompt crewlet-note-inbox1") ||
		probe.brief != "## A note from ada\n\nAlso docs." {
		t.Errorf("steers %q, calls:\n%s\nwant the note posted once as a prompt under its inbox id, never steered",
			probe.steers, strings.Join(probe.calls, "\n"))
	}
}
