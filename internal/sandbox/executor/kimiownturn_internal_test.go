package executor

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

// A PERSON'S NOTE NEVER CUTS A TURN KIMI OPENED ITSELF: a note steered into the
// turn a background task's notice opens drops that turn's request and its
// answer (measured on 2.7.2), so one that comes while KAP's active prompt is
// none of the run's own is posted as a prompt, which Kimi queues behind that
// turn and runs as it ends. A note during the run's own turn is still steered
// into it (TestTheKimiDriverReportsOnceAndSteersEachNoteUnderItsInboxID).
//
// Mutation: steer every note, or steer where the active prompt is unknown, and
// a case here reads it; post every note as a prompt, and the other test does.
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
	if len(probe.steers) != 0 || !slices.Contains(probe.posted, "crewlet-note-inbox1 ## A note from ada\n\nAlso docs.") {
		t.Errorf("steers %q, calls:\n%s\nwant the note posted once as a prompt under its inbox id, never steered",
			probe.steers, strings.Join(probe.calls, "\n"))
	}
}

// A NOTE WHILE KAP'S LIVE ACTIVE PROMPT IS KIMI'S OWN IS QUEUED, a background
// task's notice or a cron job's fire, whatever the records yet show: the
// driver reads the active prompt off KAP as it sends, never the record. A
// fire's prompt id is the one 2.7.2 gave a real fire (cron.wire.jsonl), which
// KAP named the active prompt while it ran, and behind which a prompt posted
// then was queued and ran as the fire's turn ended (both measured).
//
// Mutation: read the record, or steer where the active prompt is not the run's.
func TestAKimiNoteWhileKimisOwnPromptIsActiveIsQueued(t *testing.T) {
	t.Parallel()
	var fire string
	for line := range strings.Lines(string(kimiFixture(t, kimiSupported(), "cron.wire.jsonl"))) {
		var rec struct {
			Type     string `json:"type"`
			PromptID string `json:"promptId"`
			Origin   struct {
				Kind string `json:"kind"`
			} `json:"origin"`
		}
		if json.Unmarshal([]byte(line), &rec) == nil && rec.Type == "turn.prompt" && rec.Origin.Kind == "cron_job" {
			fire = rec.PromptID
		}
	}
	if fire == "" {
		t.Fatal("cron.wire.jsonl holds no cron fire's turn.prompt")
	}
	for name, active := range map[string]string{
		"a task's notice": "task:agent-t2god6ql:completed",
		"a cron fire":     fire,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			probe := &kimiProbe{t: t, idle: make(chan struct{}, 4), liveID: active,
				early: []map[string]any{kimiNote(1, "inbox1", "## A note from ada\n\nAlso docs.")}}
			cmd, stdout := kimiDriverRun(t, probe, "")
			if code := kimiDriverEnds(t, cmd); code != 0 {
				t.Fatalf("the driver exited %d, want 0:\n%s", code, stdout)
			}
			probe.mu.Lock()
			defer probe.mu.Unlock()
			if len(probe.steers) != 0 || !slices.Contains(probe.posted, "crewlet-note-inbox1 ## A note from ada\n\nAlso docs.") {
				t.Errorf("steers %q, posted %q; want the note posted as a prompt, never steered", probe.steers, probe.posted)
			}
		})
	}
}
