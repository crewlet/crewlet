package doclet_test

import (
	"bytes"
	"database/sql"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/doclet"
	"github.com/crewlet/crewlet/internal/knowledge"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/providers/embeddings"
	"github.com/crewlet/crewlet/internal/search"
	"github.com/crewlet/crewlet/internal/statelog"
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
	estate := storetest.ReplicatedDB(t, db.Replicated())
	for id, doc := range docs {
		if _, err := estate.SQL().ExecContext(t.Context(), `
			INSERT INTO pages_heads (id, container, parent_id, title, title_norm, body,
			                         status, author, edit_version, created_at,
			                         updated_at, version, scoped_through, document)
			VALUES (?, ?, '', ?, lower(?), ?, 'published', '', 1, 0, 0, 1, 0, '{}')`,
			id, doc[0], doc[1], doc[1], "how we deploy: "+doc[1]); err != nil {
			t.Fatalf("insert page %s: %v", id, err)
		}
	}
	return doclet.NewSearcher(doclet.SearcherOptions{
		Index: sweptIndex(t, db), SkillsContainer: func() string { return "SKILLS" },
	}), db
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
// the fused order past the pages it never returns, so a company whose skills
// lead every ranking still gets a full answer — where cutting first and
// filtering after handed it the short list, or none.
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

// A VECTOR WHOSE PAGE IS GONE ANSWERS NOTHING, and costs the page behind it no place:
// a vectors' log restored from an older copy can bring one back after its withdrawal.
//
// Mutation: hand back a candidate the index could not read, and the answer is an empty hit.
func TestAVectorOfAPageThatIsGoneAnswersNothing(t *testing.T) {
	t.Parallel()
	const model, dim = "suite-embed", 8
	_, db := searchStore(t, map[string][2]string{"here": {"ENG", "Release notes"}})
	t.Cleanup(func() { _ = db.Close() })
	applier := search.NewApplier()
	if err := db.Replicated().Tx(t.Context(), func(tx *sql.Tx) error {
		for i, id := range []string{"gone", "here"} {
			subject := search.Subject{Source: search.SourcePage, ID: id}
			payload, err := search.VectorRecord{
				RecordEnvelope: search.RecordEnvelope{
					Subject: subject, Op: search.OpEmbed, Gen: 1, CreatedAt: time.Now().UTC(),
					Scope: statelog.ScopeSet{Paths: []string{search.ScopePath("ENG", subject)}},
				},
				Container: "ENG", Model: model, Dim: dim,
				Embedding: bytes.Repeat([]byte{0, 0, 128, 63}, dim),
			}.Encode()
			if err != nil {
				return err
			}
			if _, err := applier.Apply(t.Context(), tx, statelog.Record{
				Position: statelog.Position{Stream: "S", Generation: 1, Seq: uint64(i) + 1}, Payload: payload,
			}, statelog.ApplyOptions{}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("apply the vectors: %v", err)
	}
	s := doclet.NewSearcher(doclet.SearcherOptions{
		Index: sweptIndex(t, db),
		Vectors: search.NewQueryVectors(func() (embeddings.Embedder, string, bool) {
			return embeddings.NewFake(dim), model, true
		}),
	})
	answer := s.Search(t.Context(), knowledge.Query{Text: "what shipped", Mode: knowledge.ModeSemantic, Limit: 1})
	if answer.Outcome.Degraded != knowledge.NotDegraded || answer.Outcome.Coverage.BucketsMissing != 0 {
		t.Fatalf("the search by meaning did not run: %+v", answer.Outcome)
	}
	if len(answer.Hits) != 1 || answer.Hits[0].PageID != "here" {
		t.Errorf("answered %+v, want the one page there is", answer.Hits)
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

// A SEARCH THAT COULD NOT RUN IS AN ERROR TO WHOEVER ANSWERS FOR IT, and an
// empty answer that says so to a turn.
//
// [doclet.Searcher.Answer] is what the estate router serves a search with, and
// its failure is what lets the asking node tell "the knowledge base could not
// be searched" from "nothing matched": degraded to an empty answer here, the
// router would carry an empty list back as if it were the company's. Search,
// which a turn reads, stays best effort — no hits, nothing served, and this
// node named as the participant that covered none of its range.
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
	if len(got.Hits) != 0 || got.ServedMode != "" || got.Coverage.Complete ||
		got.Coverage.BucketsMissing != search.SearchShards {
		t.Fatalf("a search that could not run answered %+v, want no hits, nothing served "+
			"and every bucket missing", got.Outcome)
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
