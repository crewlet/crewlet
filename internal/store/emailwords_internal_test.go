package store

import (
	"encoding/json"
	"maps"
	"slices"
	"testing"
)

// EVERY TAG IS SAID TO HOLD SOMEBODY'S WORDS OR NOT. One that nobody decided on goes with the words, and a row shown
// without them would miss it unseen.
//
// Mutation: promote one more field, or take a name off either list.
func TestEveryTagIsSaidToHoldWordsOrNot(t *testing.T) {
	t.Parallel()
	words := []string{"sender"}
	payload := map[string]any{"failed": true, WillRetryTagKey: true, OutsideUnlinkedTagKey: []string{"github"},
		"work_item":       map[string]any{"backend": "worklet", "id": "t-1"},
		"trigger":         map[string]any{"origin": map[string]any{"kind": "email", "id": "m-1", "reason": "answer"}},
		"tool_executions": []any{map[string]any{"source": "mcp:tracker"}},
		"step_marks":      []any{map[string]any{"cause": "wrong_form", "problem": "p1"}}}
	for field := range tagKeys {
		payload[field] = "x"
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	written := slices.Sorted(maps.Keys(ExtractTags(raw)))
	if decided := slices.Sorted(slices.Values(append(slices.Collect(maps.Keys(wordless)), words...))); !slices.Equal(written, decided) {
		t.Errorf("a row can have the tags\n%q\nand of these somebody has decided\n%q", written, decided)
	}
}
