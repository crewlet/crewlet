package operator_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/words/wordstest"
)

// A NEW TOOL OF A PERSON'S OWN ASSISTANT, AND EACH OF ITS ARGUMENTS, HAS THE
// WORD THE PAGE HAS (docs/reference/words.md), read as a client is told them
// from the whole catalogue ([fullSurface]). Mutation: give any of them an
// argument `seat_name`.
func TestNoToolOfAPersonsAssistantIsNamedWithAnOldWord(t *testing.T) {
	t.Parallel()
	s := fullSurface(t)
	sess := dialOperator(t, s, machine("token:ops-bot", append([]iam.Grant{iam.GrantAdmin}, iam.Apps...)...))
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	listed, err := sess.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("list tools: %v", err)
	}
	if len(listed.Tools) != len(s.Tools()) {
		t.Fatalf("a client is listed %d tools of the catalogue's %d, so this reads a part of it", len(listed.Tools), len(s.Tools()))
	}
	var names []wordstest.Name
	for _, tool := range listed.Tools {
		names = append(names, wordstest.Name{Kind: wordstest.OwnTool, At: "operator", Text: tool.Name, In: "the tools of a person's own assistant"})
		raw, err := json.Marshal(tool.InputSchema)
		if err != nil {
			t.Fatal(err)
		}
		var schema map[string]any
		if err := json.Unmarshal(raw, &schema); err != nil {
			t.Fatalf("%s: %v", tool.Name, err)
		}
		for _, arg := range wordstest.Arguments(schema) {
			names = append(names, wordstest.Name{Kind: wordstest.OwnArgument, At: tool.Name, Text: arg,
				In: "the tool " + tool.Name + " of a person's own assistant"})
		}
	}
	wordstest.Hold(t, names, map[wordstest.Kind]int{wordstest.OwnTool: 125, wordstest.OwnArgument: 840})
}
