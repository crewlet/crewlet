package main

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
)

// A BUILD NOBODY ELSE HAS OFFERS NO SOURCE, as this test's own is: the nearest public one
// would mislead whoever looked a fault up in it. Mutation: ask for it all the same.
func TestADevelopmentBuildOffersNoSource(t *testing.T) {
	t.Parallel()
	if got := engineSource(); got != nil {
		t.Errorf("this build offers %+v as its source, want none", got)
	}
}

// A SERVED NODE'S ASSISTANT SEARCHES THIS BUILD'S OWN TABLES: the catalogue the
// node mounts offers the documentation, its generated pages whole where the tree
// commits a marker. The catalogue can do neither for itself: it may not import
// what generates them (internal/assistant's import walk), and one handed no
// documentation offers no search of it and says nothing.
//
// Mutations, each red: mount the catalogue with no Docs; hand the documentation
// over as committed (an expand function that returns its page).
func TestAServedNodesAssistantSearchesTheGeneratedPages(t *testing.T) {
	t.Parallel()
	surface, err := serveNode(t, bootstrapFor(t, reservePort(t)), testEngine(t))
	if err != nil {
		t.Fatalf("serveNode: %v", err)
	}
	if surface == nil {
		t.Fatal("no HTTP surface")
	}
	t.Cleanup(func() { surface.stop(context.Background(), logging.Get("test")) })
	if surface.assistant == nil {
		t.Fatal("the node mounted no assistant")
	}
	person := iam.Principal{ID: uuid.New(), Kind: iam.KindPerson, Stage: iam.StageActive}
	tools := surface.assistant.tools.Offered(person, nil)
	i := slices.IndexFunc(tools, func(tool catalog.Tool) bool {
		return tool.Name == catalog.SearchEngineDocsTool
	})
	if i < 0 {
		t.Fatal("the node's assistant is offered no search of the documentation")
	}
	const page = "docs/reference/metrics.md#counters"
	found, err := tools[i].Docs(catalog.Args{"query": metrics.AlarmTransitionsDropped})
	if err != nil || !strings.Contains(found, ". "+page+"\n") {
		t.Errorf("searching a metric's name does not find %s (%v):\n%s", page, err, found)
	}
}
