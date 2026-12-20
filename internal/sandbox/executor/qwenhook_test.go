package executor_test

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// qwenHookBlocked is how a Qwen run that a person's UserPromptSubmit hook
// blocked ends: what the hook said, and the hook by its name and settings.
const qwenHookBlocked = `a UserPromptSubmit hook blocked it (probe hook blocked BLOCKME); the hook "command #1" of its user settings`

// A QWEN RUN WHOSE BRIEF A HOOK BLOCKED ENDS FAILED, NAMING THE HOOK: Qwen Code
// keeps the brief from the model and ends its turn end_turn, which alone
// would read as a run that did its work.
//
// Mutation: read no hook's block: red.
func TestAQwenRunWhoseBriefAHookBlockedEndsFailedNamingIt(t *testing.T) {
	t.Parallel()
	_, stream, code := qwenLeft(t, map[string]any{"blockBrief": true, "asks": []map[string]any{{"tasks": []any{}}}})
	res := executor.QwenCode{}.Parse(stream)
	if code != 1 || res.Success || !strings.Contains(res.Error, "Qwen Code kept the run's brief from the model: "+qwenHookBlocked) {
		t.Errorf("exit %d, success %v (%s); want the run failed naming the hook that kept its brief", code, res.Success, res.Error)
	}
}

// A HELD QWEN RUN WHOSE NOTE A HOOK BLOCKED ENDS FAILED, NAMING THE HOOK: the
// hook's word before the note's turn is not the note in front of the agent,
// nor is a sub-agent's request starting as the hook runs or ending as Qwen
// Code takes its time to say why, and the note blocked is never heard; the run ends once the note's
// prompt is answered, after Qwen Code says why, rather than wait on a note
// that cannot go in.
//
// Mutations: count the hook's word or the sub-agent's request as the note
// delivered, read no hook's block, or end before the prompt's answer: red.
func TestAHeldQwenRunWhoseNoteAHookBlockedEndsFailedNamingIt(t *testing.T) {
	t.Parallel()
	stream, code, _, _, heard := qwenHeldRun(t, map[string]any{"launched": []string{"c1"}, "blockPrompt": "HOLD-NOTE-1", "blockSaysMs": 500,
		"asks": []map[string]any{{"tasks": []any{qwenTask("agent", "c1", "running")}}}}, 60_000,
		`{"do":"say","say":"HOLD-NOTE-1","said":1}`)
	for _, h := range heard {
		if h["delivered"] != nil {
			t.Errorf("the hold client heard %v: a note a hook blocked counted as delivered", h)
		}
	}
	res := executor.QwenCode{}.Parse(stream)
	want := "Qwen Code kept the engine's note 1 on the work the run left running from the model: " + qwenHookBlocked
	if code != 1 || res.Success || !strings.Contains(res.Error, want) {
		t.Errorf("exit %d, success %v (%s); want the run failed naming the hook that kept the note", code, res.Success, res.Error)
	}
}
