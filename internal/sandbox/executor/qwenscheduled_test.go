package executor_test

import (
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// qwenCron is the updates of one cron call of the main agent's as Qwen Code
// sends them (0.28.4): pending, in progress with its input, and its end with
// its output.
func qwenCron(call, tool string, input map[string]any, output string) []map[string]any {
	meta := map[string]any{"toolName": tool}
	return []map[string]any{
		{"sessionUpdate": "tool_call", "toolCallId": call, "status": "pending", "rawInput": map[string]any{}, "_meta": meta},
		{"sessionUpdate": "tool_call_update", "toolCallId": call, "status": "in_progress", "rawInput": input, "_meta": meta},
		{"sessionUpdate": "tool_call_update", "toolCallId": call, "status": "completed", "rawOutput": output, "_meta": meta},
	}
}

// A QWEN RUN NAMES THE JOBS IT LEFT WITH QWEN CODE'S OWN SCHEDULER: each job a
// cron call made that nothing ended, by its schedule, kind and prompt, a
// durable one so marked; a job deleted, or a one-time job that fired, is not.
//
// Mutations: write no line, keep a deleted job, or keep a one-time job past its
// fire: red.
func TestAQwenRunNamesTheJobsItLeftScheduled(t *testing.T) {
	t.Parallel()
	var updates []map[string]any
	for _, c := range []struct {
		call, tool string
		input      map[string]any
		output     string
	}{
		{"c1", "cron_create", map[string]any{"cron": "*/5 * * * *", "prompt": "check the deploy", "recurring": true}, "Scheduled a0a0a0a0 (*/5 * * * *)"},
		{"c2", "cron_create", map[string]any{"cron": "30 9 * * *", "prompt": "CRONMARK once", "recurring": false}, "Scheduled b0b0b0b0 (30 9 * * *)"},
		{"c3", "cron_create", map[string]any{"cron": "0 * * * *", "prompt": "hourly", "durable": true}, "Scheduled c0c0c0c0 (0 * * * *)"},
		{"c4", "cron_create", map[string]any{"cron": "* * * * *", "prompt": "deleted"}, "Scheduled d0d0d0d0 (* * * * *)"},
		{"c5", "cron_delete", map[string]any{"id": "d0d0d0d0"}, "Deleted d0d0d0d0"},
	} {
		updates = append(updates, qwenCron(c.call, c.tool, c.input, c.output)...)
	}
	updates = append(updates, map[string]any{"sessionUpdate": "user_message_chunk",
		"content": map[string]any{"type": "text", "text": "CRONMARK once"}, "_meta": map[string]any{"source": "cron"}})
	_, stream, code := qwenLeft(t, map[string]any{"asks": []map[string]any{{"tasks": []any{}}}, "updates": updates})
	res := executor.QwenCode{}.Parse(stream)
	want := []string{"*/5 * * * * (recurring): check the deploy", "0 * * * * (recurring, durable): hourly"}
	if code != 0 || !slices.Equal(res.Scheduled, want) || res.ScheduledMore != 0 {
		t.Errorf("exit %d: the run names the pending jobs %q and %d more, want %q", code, res.Scheduled, res.ScheduledMore, want)
	}
}
