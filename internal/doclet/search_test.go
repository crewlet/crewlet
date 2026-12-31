package doclet_test

import (
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/doclet"
	"github.com/crewlet/crewlet/internal/knowledge"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/search"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
)

// searchCorpus is a store holding the pages given, indexed, and a searcher over
// it that hides the tool-skills container.
func searchCorpus(t *testing.T, docs map[string][2]string) *doclet.Searcher {
	t.Helper()
	s, db := searchStore(t, docs)
	t.Cleanup(func() { _ = db.Close() })
	return s
}

// searchStore is [searchCorpus] with the store handed back, for a case that
// takes it away from under the searcher.
func searchStore(t *testing.T, docs map[string][2]string) (*doclet.Searcher, *store.DB) {
	t.Helper()
	db, _ := storetest.OpenEstate(t, filepath.Join(t.TempDir(), "node.db"), store.Options{}, 1)
	for id, doc := range docs {
		insertPage(t, db, id, doc[0], doc[1])
	}
	return doclet.NewSearcher(doclet.SearcherOptions{
		Index: sweptIndex(t, db), SkillsContainer: func() string { return "SKILLS" },
	}), db
}

// insertPage has db hold a published page.
func insertPage(t *testing.T, db *store.DB, id, container, title string) {
	t.Helper()
	if _, err := storetest.ReplicatedDB(t, db.Replicated()).SQL().ExecContext(t.Context(), `
		INSERT INTO pages_heads (id, container, parent_id, title, title_norm, body,
		                         status, author, edit_version, created_at,
		                         updated_at, version, scoped_through, document)
		VALUES (?, ?, '', ?, lower(?), ?, 'published', '', 1, 0, 0, 1, 0, '{}')`,
		id, container, title, title, "how we deploy: "+title); err != nil {
		t.Fatalf("insert page %s: %v", id, err)
	}
}

// sweptIndex is an index over db that has finished its first pass, before which a
// search covers nothing.
func sweptIndex(t *testing.T, db *store.DB) *search.Indexer {
	t.Helper()
	x := search.NewIndexer(db, db.Replicated().Reader())
	for quiet := 0; quiet < 2; {
		worked, err := x.Sweep(t.Context())
		if err != nil {
			t.Fatalf("index sweep: %v", err)
		}
		if worked {
			quiet = 0
		} else {
			quiet++
		}
	}
	return x
}

// A TOOL-SKILL PAGE COSTS THE ANSWER THAT PAGE AND NEVER A PLACE: a search walks
// the ranking past the pages it never returns, so a company whose skills lead
// every ranking still gets a full answer — where cutting first and filtering
// after handed it the short list, or none.
func TestAToolSkillPageCostsTheAnswerNoPlace(t *testing.T) {
	t.Parallel()
	docs := map[string][2]string{}
	for i := range 12 {
		// THE SKILLS LEAD: their titles are the query itself.
		docs[fmt.Sprintf("skill-%02d", i)] = [2]string{"SKILLS", "deploy deploy deploy"}
	}
	for i := range 3 {
		docs[fmt.Sprintf("eng-%02d", i)] = [2]string{"ENG", fmt.Sprintf("Release notes %d", i)}
	}
	s := searchCorpus(t, docs)
	answer := s.Search(t.Context(), knowledge.Query{Text: "deploy", Limit: 3})
	if len(answer.Hits) != 3 {
		t.Fatalf("answered %d hits, want the three ENG pages past twelve hidden skills: %+v",
			len(answer.Hits), answer.Hits)
	}
	for _, hit := range answer.Hits {
		if hit.Container != "ENG" {
			t.Errorf("a %s page was returned: %+v", hit.Container, hit)
		}
	}
}

// A NATIVE HIT IS A COLLEAGUE'S PAGE WITH NOBODY NAMED (ADR-0040): every write
// to a page here is a company principal's, so the surface vouches for whoever
// wrote it — never `own`, since the index does not say who — and every hit a
// search answers carries that label, for whichever node renders it.
func TestANativeHitIsAColleaguesPageWithNobodyNamed(t *testing.T) {
	t.Parallel()
	s := searchCorpus(t, map[string][2]string{
		"eng-00": {"ENG", "Deploy runbook"}, "eng-01": {"ENG", "Deploy checklist"}})
	answer := s.Search(t.Context(), knowledge.Query{Text: "deploy", Limit: 5})
	if len(answer.Hits) != 2 {
		t.Fatalf("answered %+v, want both pages", answer.Hits)
	}
	want := provenance.Label{Source: provenance.SourcePageBody, Trust: provenance.TrustColleague}
	for _, hit := range answer.Hits {
		if !reflect.DeepEqual(hit.Provenance, want) {
			t.Errorf("%s is labelled %+v, want %+v", hit.PageID, hit.Provenance, want)
		}
	}
}

// A HIT CARRIES WHAT ITS PAGE SHOWS OF THE QUERY: the page's text around the words, and those words as the title and the
// text write them, whichever form was typed.
func TestAHitCarriesWhatItsPageShowsOfTheQuery(t *testing.T) {
	t.Parallel()
	s := searchCorpus(t, map[string][2]string{"eng-00": {"ENG", "Rollback runbooks"}})
	answer := s.Search(t.Context(), knowledge.Query{Text: "deploying runbook", Limit: 5})
	if len(answer.Hits) != 1 {
		t.Fatalf("answered %+v, want the one page", answer.Hits)
	}
	if hit := answer.Hits[0]; hit.Snippet != "how we deploy: Rollback runbooks" ||
		!slices.Equal(hit.Matched, []string{"runbooks", "deploy"}) {
		t.Errorf("the hit shows %q and matched %q, want the page's text and the words it writes", hit.Snippet, hit.Matched)
	}
}

// A SEARCH THAT COULD NOT RUN IS AN ERROR TO WHOEVER ANSWERS FOR IT, and an
// empty answer that says so to a turn.
//
// [doclet.Searcher.Answer] is what the estate router serves a search with, and
// its failure is what lets the asking node tell "the knowledge base could not
// be searched" from "nothing matched": degraded to an empty answer here, the
// router would carry an empty list back as if it were the company's. Search,
// which a turn reads, stays best effort — no hits, and this node named as the
// participant that covered none of its range.
func TestASearchThatCouldNotRunIsAnErrorToItsRouter(t *testing.T) {
	t.Parallel()
	s, db := searchStore(t, map[string][2]string{"eng-00": {"ENG", "Deploy runbook"}})
	q := knowledge.Query{Text: "deploy", Limit: 5}
	if got := s.Search(t.Context(), q); len(got.Hits) != 1 {
		t.Fatalf("the open store answered %+v, want its one page", got)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	if answer, err := s.Answer(t.Context(), q); err == nil {
		t.Fatalf("a search over a closed store answered %+v, want its error", answer)
	}
	got := s.Search(t.Context(), q)
	if len(got.Hits) != 0 || got.Coverage.Searched() || got.Coverage.Complete ||
		got.Coverage.BucketsMissing != search.SearchShards {
		t.Fatalf("a search that could not run answered %+v, want no hits, nothing searched "+
			"and every bucket missing", got)
	}
}

// ANSWER AND SEARCH ARE ONE RANKING: a search that runs answers the same hits
// whether the router asked for its error or a turn asked best effort.
func TestASearchThatRanAnswersTheSameEitherWay(t *testing.T) {
	t.Parallel()
	docs := map[string][2]string{}
	for i := range 8 {
		docs[fmt.Sprintf("eng-%02d", i)] = [2]string{"ENG",
			fmt.Sprintf("Deploy step %d %s", i, slices.Repeat([]string{"deploy "}, i))}
	}
	s := searchCorpus(t, docs)
	q := knowledge.Query{Text: "deploy", Limit: 5}
	answered, err := s.Answer(t.Context(), q)
	if err != nil {
		t.Fatalf("answer: %v", err)
	}
	if got := s.Search(t.Context(), q); !reflect.DeepEqual(got, answered) || len(got.Hits) != 5 {
		t.Fatalf("searched %+v, want what Answer answered %+v", got, answered)
	}
}

// THE SEARCH IS OPEN ONCE THE PAGES ARE INDEXED, whatever is left to do for the work items, of which it reads none: a node says until
// then that it is still building, and the dashboard's search is refused for it.
//
// Mutation: ask the index for every corpus it covers.
func TestThePageSearchWaitsForNoWorkItem(t *testing.T) {
	t.Parallel()
	db, _ := storetest.OpenEstate(t, filepath.Join(t.TempDir(), "node.db"), store.Options{}, 1)
	t.Cleanup(func() { _ = db.Close() })
	insertPage(t, db, "eng-00", "ENG", "Deploy runbook")
	if _, err := storetest.ReplicatedDB(t, db.Replicated()).SQL().ExecContext(t.Context(), `
		INSERT INTO tracker_tasks (id, key, project_key, root_id, type, title, status, status_group, priority, rank, document,
		                           version, created_at, updated_at)
		VALUES ('t.one', 'ENG-1', 'ENG', 't.one', 'task', 'Deploy on Friday', 'todo', 'not_started', 'low', 'a0', '{}', 1, 0, 0)`); err != nil {
		t.Fatalf("insert the work item: %v", err)
	}
	index := search.NewIndexer(db, db.Replicated().Reader())
	s := doclet.NewSearcher(doclet.SearcherOptions{Index: index})
	if !s.Building(t.Context()) {
		t.Fatal("an index that was never swept says that it is built")
	}
	for !index.ReadyFor(string(search.SourcePage)) {
		if _, err := index.Sweep(t.Context()); err != nil {
			t.Fatalf("index sweep: %v", err)
		}
	}
	if index.ReadyFor(string(search.SourceTask)) {
		t.Fatal("the premise: the first lap over the work items is over as soon as the one over the pages")
	}
	if s.Building(t.Context()) {
		t.Error("every page is indexed, and the search waits for the work items")
	}
	if answer := s.Search(t.Context(), knowledge.Query{Text: "deploy", Limit: 5}); len(answer.Hits) != 1 || !answer.Coverage.Complete {
		t.Errorf("answered %+v, want the page, and that every page was searched", answer)
	}
}
