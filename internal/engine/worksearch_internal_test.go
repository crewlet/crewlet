package engine

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/doclet"
	"github.com/crewlet/crewlet/internal/estate"
	"github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/search"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
	"github.com/crewlet/crewlet/internal/worklet"
)

// THE INDEX FOLLOWS BOTH BACKENDS, not the wiki's alone: a company running
// Worklet with Confluence for its knowledge must index its work items, or it
// serves no ranked item search.
func TestTheIndexFollowsEitherNativeBackend(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		tracker, wiki bool
		want          []string
	}{
		{"both", true, true, []string{"task", "page"}},
		{"tracker only, Confluence knowledge", true, false, []string{"task"}},
		{"wiki only, Jira tracker", false, true, []string{"page"}},
		{"neither", false, false, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := indexedCorpora(tc.tracker, tc.wiki)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("a node with tracker=%v wiki=%v indexes %v, want %v",
					tc.tracker, tc.wiki, got, tc.want)
			}
		})
	}
}

// AND THE SOURCES THE INDEXER IS ACTUALLY BUILT OVER ARE THOSE ONES, or
// [indexedCorpora] would be a list nothing reads, a test asserting a function
// against itself while the startup does whatever it does.
func TestTheIndexerIsBuiltOverTheCorporaTheBackendsName(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ tracker, wiki bool }{
		{true, true}, {true, false}, {false, true}, {false, false},
	} {
		want := indexedCorpora(tc.tracker, tc.wiki)
		var got []string
		for _, source := range lexicalSources(tc.tracker, tc.wiki) {
			got = append(got, source.Source())
		}
		if !slices.Equal(got, want) {
			t.Errorf("tracker=%v wiki=%v builds the index over %v and names %v",
				tc.tracker, tc.wiki, got, want)
		}
	}
}

// THE RANKED WORK SEARCH FOLLOWS THE TRACKER, not the index alone. The index is
// built under EITHER backend, so a data node of a company on Jira with Doclet
// for its knowledge holds an item searcher over an index with no task; handed
// out, it answers the dashboard's `work_search` with a ranking of nothing where
// every other Worklet question answers unknown and a node without `data` hands
// out none. "Nothing matched" is the one answer a person acts on by filing the
// duplicate.
func TestTheRankedWorkSearchFollowsTheTracker(t *testing.T) {
	t.Parallel()
	q := memory.NewBroker().Client()
	if err := q.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = q.Stop(context.Background()) })
	router, err := estate.NewRouter(estate.RouterOptions{
		Self: "data-self", Queue: q, Placement: twoDataNodes{}, Git: noGitletNodes{},
		Session: estate.NewSession(), Envelopes: routerEnvelopes(t), Timing: estate.Production(),
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		native *native
		remote *remoteNative
		want   bool
	}{
		{"a data node on Worklet",
			&native{trackerReader: &worklet.Reader{}, itemSearch: &worklet.Searcher{}}, nil, true},
		{"a data node on Jira with Doclet",
			&native{pageReader: &doclet.Reader{}, itemSearch: &worklet.Searcher{}}, nil, false},
		{"a node without data on Worklet", nil, &remoteNative{tracker: true}, true},
		{"a node without data on Jira with Doclet",
			nil, &remoteNative{wiki: true}, false},
		{"a node running no native runtime", nil, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := &Engine{router: router}
			if tc.native != nil {
				e.native.Store(tc.native)
			}
			if tc.remote != nil {
				e.remote.Store(tc.remote)
			}
			if got := WorkSearcher(e) != nil; got != tc.want {
				t.Errorf("the ranked work search handed out = %v, want %v", got, tc.want)
			}
		})
	}
}

// itemSearchNode is one node's ranked item search as the engine wires it — a
// [worklet.Searcher] over [itemRanker] over a [search.FanOut] with a
// [search.NodeScanner] on a task corpus — with its store and its index, which
// nothing has swept.
func itemSearchNode(t *testing.T) (*worklet.Searcher, *store.DB, *search.Indexer) {
	t.Helper()
	db, _ := storetest.OpenEstate(t, filepath.Join(t.TempDir(), "node.db"), store.Options{}, 1)
	t.Cleanup(func() { _ = db.Close() })
	index := search.NewIndexerOver(db, db.Replicated().Reader(), []search.LexicalSource{search.TaskSource{}})
	return worklet.NewSearcher(db.Replicated().Reader(), itemRanker{index: index,
		fan: &search.FanOut{Self: "n1", Local: search.NodeScanner{Index: index}}}), db, index
}

// appliedTask writes one applied work item.
func appliedTask(t *testing.T, db *store.DB, id, title, body string, priority worklet.Priority) {
	t.Helper()
	if _, err := storetest.ReplicatedDB(t, db.Replicated()).SQL().ExecContext(t.Context(), `
		INSERT INTO tracker_tasks (id, key, project_key, root_id, type, title,
		                           status, status_group, priority, rank, document,
		                           version, created_at, updated_at)
		VALUES (?, ?, 'ENG', ?, 'task', ?, 'todo', 'not_started', ?, 'a0',
		        json_object('body', ?), 1, 0, 0)`,
		id, id, id, title, string(priority), body); err != nil {
		t.Fatalf("insert task %s: %v", id, err)
	}
}

// sweptWhole drives index until two sweeps in a row find nothing.
func sweptWhole(t *testing.T, index *search.Indexer) {
	t.Helper()
	for quiet, sweeps := 0, 0; quiet < 2; sweeps++ {
		if sweeps == 200 {
			t.Fatal("the indexer never settled")
		}
		worked, err := index.Sweep(t.Context())
		if err != nil {
			t.Fatalf("index sweep: %v", err)
		}
		if quiet++; worked {
			quiet = 0
		}
	}
}

// A WORK SEARCH ANSWERS WITH THE ITEM ITS WORDS ARE IN, and says how much the
// item matters and that the search covered every item: the command palette
// draws a ranked task with the Board's priority bars, and a hit without one
// draws every result at the same weight.
func TestAWorkSearchHitCarriesItsOwnPriority(t *testing.T) {
	t.Parallel()
	searcher, db, index := itemSearchNode(t)
	appliedTask(t, db, "t.words", "Gateway backoff", "retries hammer the gateway", worklet.PriorityHigh)
	appliedTask(t, db, "t.other", "Sailing regatta", "the schedule of the races", worklet.PriorityLow)
	sweptWhole(t, index)
	answer, err := searcher.Search(t.Context(), worklet.SearchQuery{Text: "backoff gateway"})
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if len(answer.Hits) != 1 || answer.Hits[0].ID != "t.words" ||
		answer.Hits[0].Priority != worklet.PriorityHigh {
		t.Fatalf("hits = %+v, want t.words alone, carrying priority high", answer.Hits)
	}
	if !answer.Coverage.Complete {
		t.Errorf("the coverage is %+v, want every item searched", answer.Coverage)
	}
}

// AN EMPTY ANSWER FROM AN INDEX STILL BUILDING IS REFUSED AS THAT, never
// answered as "nothing matched", which a person acts on by filing the
// duplicate.
func TestAWorkSearchOverABuildingIndexIsNotNothingMatched(t *testing.T) {
	t.Parallel()
	searcher, db, index := itemSearchNode(t)
	appliedTask(t, db, "t.words", "Gateway backoff", "retries hammer the gateway", worklet.PriorityHigh)
	if index.Ready() {
		t.Fatal("the premise: an index that was never swept reports itself ready")
	}
	answer, err := searcher.Search(t.Context(), worklet.SearchQuery{Text: "backoff gateway"})
	if !errors.Is(err, worklet.ErrIndexBuilding) {
		t.Fatalf("a search on a building index answered %+v (%v), want ErrIndexBuilding", answer, err)
	}
}
