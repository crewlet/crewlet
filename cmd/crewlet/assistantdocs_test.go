package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
)

// THE ASSISTANT SEARCHES THIS BUILD'S OWN TABLES: the documentation the binary
// hands its catalogue holds the generated pages whole, where the tree commits a
// marker. The catalogue cannot do it for itself, since it may not import what
// generates them (internal/assistant's import walk).
//
// Mutation: hand the documentation over as committed (a nil expand function).
func TestTheAssistantsDocumentationHoldsTheGeneratedPages(t *testing.T) {
	t.Parallel()
	tools := assistantDocs().Tools()
	i := slices.IndexFunc(tools, func(tool catalog.Tool) bool {
		return tool.Name == catalog.SearchEngineDocsTool
	})
	if i < 0 {
		t.Fatal("the assistant is handed no search of the documentation")
	}
	const page = "docs/reference/metrics.md#counters"
	found, err := tools[i].Docs(catalog.Args{"query": metrics.AlarmTransitionsDropped})
	if err != nil || !strings.Contains(found, ". "+page+"\n") {
		t.Errorf("searching a metric's name does not find %s (%v):\n%s", page, err, found)
	}
}
