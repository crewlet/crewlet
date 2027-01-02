package builtin_test

import (
	"testing"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/tools"
	"github.com/crewlet/crewlet/internal/words/wordstest"
)

// A NEW TOOL OF AN AGENT, AND EACH OF ITS ARGUMENTS, HAS THE WORD THE PAGE HAS
// (docs/reference/words.md), read off the fully wired registry ([fullDeps]).
// Mutation: give any built-in's schema an argument `unit_name`.
func TestNoToolOfAnAgentIsNamedWithAnOldWord(t *testing.T) {
	t.Parallel()
	reg := tools.NewRegistry()
	if _, err := builtin.Register(reg, gated(fullDeps(t))); err != nil {
		t.Fatalf("Register: %v", err)
	}
	var names []wordstest.Name
	for _, e := range reg.List() {
		names = append(names, wordstest.Name{Kind: wordstest.Tool, At: "builtin", Text: e.Name(), In: "the agents' tools"})
		for _, arg := range wordstest.Arguments(e.Tool.Parameters()) {
			names = append(names, wordstest.Name{Kind: wordstest.Argument, At: e.Name(), Text: arg, In: "the agents' tool " + e.Name()})
		}
	}
	wordstest.Hold(t, names, map[wordstest.Kind]int{wordstest.Tool: 100, wordstest.Argument: 600})
}
