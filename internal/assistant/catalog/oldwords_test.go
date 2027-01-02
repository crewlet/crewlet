package catalog_test

import (
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/words/wordstest"
)

// A NEW TOOL OF ASK CREWLET, AND EACH OF ITS ARGUMENTS, HAS THE WORD THE PAGE HAS
// (docs/reference/words.md), a turn's browser tools among them. Mutation: give
// any of them an argument `seat_name`.
func TestNoToolOfAskCrewletIsNamedWithAnOldWord(t *testing.T) {
	t.Parallel()
	var names []wordstest.Name
	for _, tool := range slices.Concat(everyTool(), catalog.BrowserTools(), catalog.TabBrowserTools()) {
		names = append(names, wordstest.Name{Kind: wordstest.AskTool, At: "catalog", Text: tool.Name, In: "Ask Crewlet's tools"})
		for _, arg := range wordstest.Arguments(tool.Parameters) {
			names = append(names, wordstest.Name{Kind: wordstest.AskArgument, At: tool.Name, Text: arg, In: "Ask Crewlet's tool " + tool.Name})
		}
	}
	wordstest.Hold(t, names, map[wordstest.Kind]int{wordstest.AskTool: 45, wordstest.AskArgument: 180})
}
