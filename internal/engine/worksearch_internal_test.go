package engine

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/crewlet/crewlet/internal/estate"
	"github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/search"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
	"github.com/crewlet/crewlet/internal/worklet"
)

// THE RANKED WORK SEARCH FOLLOWS THE TRACKER, not the index. Every data node holds
// an item searcher, over an index with no task where the company is on Jira with
// Doclet for its knowledge; handed out, it answers the dashboard's `work_search` with a ranking of nothing where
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
		name    string
		company *Company
		native  *native
		remote  *remoteNative
		want    bool
	}{
		{"a data node on Worklet", onOurs(true, false, false), &native{}, nil, true},
		{"a data node on Doclet alone", onOurs(false, true, false), &native{}, nil, false},
		{"a node without data on Worklet", onOurs(true, false, false), nil, &remoteNative{}, true},
		{"a node without data on Doclet alone", onOurs(false, true, false), nil, &remoteNative{}, false},
		{"a node running no native runtime", onOurs(true, false, false), nil, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := &Engine{router: router}
			e.epoch.current.Store(tc.company)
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

// A WORK SEARCH WAITS FOR NO PAGE: a company that turns Doclet on has every work
// item indexed while its pages' first lap is still to come, and a search that
// finds nothing among the items says so.
//
// Mutation: ask the index for every corpus it covers.
func TestAWorkSearchWaitsForNoPage(t *testing.T) {
	t.Parallel()
	db, _ := storetest.OpenEstate(t, filepath.Join(t.TempDir(), "node.db"), store.Options{}, 1)
	t.Cleanup(func() { _ = db.Close() })
	doclet := false
	index := search.NewIndexer(db, db.Replicated().Reader()).
		WithUse(func(source string) bool { return doclet || source == string(search.SourceTask) })
	appliedTask(t, db, "t.words", "Gateway backoff", "retries hammer the gateway", worklet.PriorityHigh)
	sweptWhole(t, index)
	doclet = true
	if index.ReadyFor(string(search.SourcePage)) {
		t.Fatal("the premise: pages that no lap has read are indexed")
	}
	searcher := worklet.NewSearcher(db.Replicated().Reader(), itemRanker{index: index,
		fan: &search.FanOut{Self: "n1", Local: search.NodeScanner{Index: index}}})
	answer, err := searcher.Search(t.Context(), worklet.SearchQuery{Text: "regatta"})
	if err != nil || len(answer.Hits) != 0 || !answer.Coverage.Complete {
		t.Errorf("answered %+v (%v), want that nothing matched among all the items", answer, err)
	}
}
