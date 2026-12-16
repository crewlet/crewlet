package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A RUN'S SUB-AGENT IS A THREAD WHOSE PARENT CHAIN REACHES THE RUN'S: a
// sub-agent's own sub-agent is one, a thread of another root, one whose chain
// leaves the threads held or loops, never.
//
// Mutation: take the parent alone, or follow a loop, and a row goes red or the
// case never ends.
func TestARunsSubAgentIsAThreadWhoseParentChainReachesTheRuns(t *testing.T) {
	t.Parallel()
	threads := map[string]loadedThread{
		"run": {}, "child": {Parent: "run"}, "grandchild": {Parent: "child"},
		"other": {}, "stranger": {Parent: "other"}, "orphan": {Parent: "gone"},
		"loop-a": {Parent: "loop-b"}, "loop-b": {Parent: "loop-a"},
	}
	for id, want := range map[string]bool{"child": true, "grandchild": true, "run": false, "stranger": false,
		"orphan": false, "loop-a": false} {
		if got := descends(id, "run", threads); got != want {
			t.Errorf("%s descends from the run's thread: %v, want %v", id, got, want)
		}
	}
}

// A SUB-AGENT'S RESULT IS DELIVERED ONCE A RESPONSE FOLLOWS IT IN THE RUN'S
// ROLLOUT: Codex writes the result into the rollout as it puts it in front of
// the model, so one with no response after it reached no request; one never
// written, none either. An earlier run's lines and a torn last line count for
// nothing, and every response is counted.
//
// Mutation: take any result written as delivered, read an earlier run's lines,
// or fail on a torn last line, and a row goes red.
func TestASubAgentsResultIsDeliveredOnceAResponseFollowsIt(t *testing.T) {
	t.Parallel()
	response := `{"timestamp":"t","ordinal":1,"type":"token_usage_record","payload":{"usage":{"input_tokens":1}}}`
	notified := func(thread string) string {
		return `{"timestamp":"t","ordinal":2,"type":"response_item","payload":{"type":"message","role":"user",` +
			`"content":[{"type":"input_text","text":"<subagent_notification>\n{\"agent_path\":\"` + thread +
			`\",\"status\":{\"completed\":\"done\"}}\n</subagent_notification>"}]}}`
	}
	path := filepath.Join(t.TempDir(), "rollout.jsonl")
	lines := []string{notified("early"), response, notified("taken"), response, notified("late")}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"+response[:20]), 0o600); err != nil {
		t.Fatal(err)
	}
	spawned := map[string]loadedThread{"early": {}, "taken": {}, "late": {}, "silent": {}}
	read, err := readRollout(path, 1)
	if err != nil {
		t.Fatalf("readRollout: %v", err)
	}
	if read.responses != 2 || read.undelivered(spawned) != 3 {
		t.Errorf("read %d responses, %d undelivered; want 2, and early (an earlier run's), late and silent",
			read.responses, read.undelivered(spawned))
	}
	if whole, _ := readRollout(path, 0); whole.undelivered(spawned) != 2 {
		t.Errorf("read whole, %d undelivered; want late and silent", whole.undelivered(spawned))
	}
}
