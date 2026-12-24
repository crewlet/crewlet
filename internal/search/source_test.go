package search_test

import (
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/search"
)

// THE SHARED INDEX HOLDS PAGES AND WORK ITEMS, AND NOTHING ELSE. It is the gate
// behind ADR-0071.
//
// Every member of [search.Sources] is ranked by one set of statistics: how many
// documents hold a word, and how long a document is on average. Chat is the
// corpus somebody will add, since it is the most searched thing in a company
// and the line it takes here is short; its one-line replies would lower the
// average length every page is weighed against, and hand a query to whoever
// typed the shortest reply holding its word. It has an index of its own
// ([search.ChatIndexer]), and so do Gitlet's changes ([search.ChangeIndexer]).
func TestTheSharedIndexIsPagesAndTasksOnly(t *testing.T) {
	t.Parallel()
	want := []search.Source{search.SourcePage, search.SourceTask}
	if !slices.Equal(search.Sources, want) {
		t.Fatalf("one index ranks %v, want %v. A source here moves the statistics "+
			"every page and work item is ranked by: give a corpus of short "+
			"messages an index of its own, or change ADR-0071 and this case "+
			"together", search.Sources, want)
	}
}
