package search_test

import (
	"database/sql"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/search"
)

// A SEARCH SCANS ONLY ITS ASSIGNED BUCKETS, which is the whole point of the
// column: without the predicate the rows a node reads are unchanged by the
// fan-out, and every node still pays for the whole corpus.
func TestASearchScansOnlyItsAssignedBuckets(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	x := search.NewIndexer(db, db.Replicated().Reader())

	// One document per bucket, each carrying the same word, so a search
	// over an assignment returns exactly the documents in it.
	inBucket := map[int]string{}
	var rows []appliedPage
	for i := range 200 {
		id := fmt.Sprintf("p.%03d", i)
		shard := search.ShardOf("page", id)
		if _, held := inBucket[shard]; held {
			continue
		}
		inBucket[shard] = id
		rows = append(rows, appliedPage{id: id, container: "ENG", title: "Doc " + id,
			body: "the migration plan is here", version: 1})
	}
	writePages(t, db, rows...)
	if len(inBucket) < 8 {
		t.Fatalf("only %d of %d buckets were populated — the fixture cannot "+
			"demonstrate a narrowed scan", len(inBucket), search.SearchShards)
	}
	indexAll(t, x)

	whole, err := x.Search(t.Context(), search.LexicalQuery{
		Text: "migration plan", Limit: 500,
	})
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if len(whole) != len(inBucket) {
		t.Fatalf("the unassigned search found %d of %d documents — the zero "+
			"assignment must be EVERY bucket, because one meaning none would "+
			"answer every search with nothing", len(whole), len(inBucket))
	}

	// HALF THE RANGE, and the answer is exactly the documents in it.
	half := search.SearchShards / 2
	part, err := x.Search(t.Context(), search.LexicalQuery{
		Text: "migration plan", Limit: 500,
		Shards: search.Assignment{From: 0, To: half},
	})
	if err != nil {
		t.Fatalf("assigned search: %v", err)
	}
	want := 0
	for shard := range inBucket {
		if shard < half {
			want++
		}
	}
	if len(part) != want {
		t.Fatalf("an assignment of buckets [0,%d) returned %d documents, want "+
			"%d — a scan that ignores its assignment reads the whole corpus "+
			"whatever the fan-out says", half, len(part), want)
	}
	for _, hit := range part {
		source, id, _ := strings.Cut(hit.Key, ":")
		if got := search.ShardOf(source, id); got >= half {
			t.Errorf("%s is in bucket %d and was returned by an assignment of "+
				"[0,%d)", hit.Key, got, half)
		}
	}

	// AND THE TWO HALVES PARTITION THE WHOLE, which is what makes a
	// fan-out lossless: a document in neither half is one no node returns.
	rest, err := x.Search(t.Context(), search.LexicalQuery{
		Text: "migration plan", Limit: 500,
		Shards: search.Assignment{From: half, To: search.SearchShards},
	})
	if err != nil {
		t.Fatalf("the second half: %v", err)
	}
	if len(part)+len(rest) != len(whole) {
		t.Fatalf("two halves returned %d + %d documents and the whole corpus is "+
			"%d — a fan-out that loses a document loses it silently",
			len(part), len(rest), len(whole))
	}
}

// SHARDS ARE EVEN AND STABLE.
//
// EVEN, because a skewed hash puts a company's corpus in a few buckets and the
// node holding them scans as much as the whole fleet did. STABLE, because a
// source that MOVES must keep its bucket: a query scanning the old one misses
// it, and a search returning one fewer result looks exactly like a corpus with
// one fewer document.
func TestSearchShardsAreEvenAndStable(t *testing.T) {
	t.Parallel()

	// THE DISTRIBUTION, over a corpus larger than any single bucket's
	// expected count, checked with a chi-squared statistic against the
	// 99.9% critical value for 63 degrees of freedom.
	const corpus = 100_000
	counts := make([]int, search.SearchShards)
	for i := range corpus {
		counts[search.ShardOf("page", fmt.Sprintf("%08x-0000-4000-8000-000000000000", i))]++
	}
	expected := float64(corpus) / float64(search.SearchShards)
	chi := 0.0
	for _, got := range counts {
		d := float64(got) - expected
		chi += d * d / expected
	}
	// 103.442 is the 99.9th percentile of chi-squared with 63 degrees of
	// freedom. A hash this far from even would put a measurable share of
	// the corpus in the wrong place.
	const critical = 103.442
	if chi > critical {
		t.Errorf("chi-squared over %d buckets is %.1f, past the 99.9%% critical "+
			"value %.3f — the corpus is not evenly divided, so one node's "+
			"share of a fan-out is not one node's share of the work",
			search.SearchShards, chi, critical)
	}
	if math.IsNaN(chi) {
		t.Fatal("the statistic is NaN")
	}

	// STABLE ACROSS EVERYTHING THAT IS NOT THE IDENTITY. A document's
	// bucket is a function of its source kind and its id, so moving it
	// between containers, re-filing it or changing its title cannot move it
	// — none of those are inputs.
	const id = "b1b2b3b4-0000-4000-8000-000000000001"
	first := search.ShardOf("page", id)
	for range 100 {
		if got := search.ShardOf("page", id); got != first {
			t.Fatalf("one id hashed to %d and then to %d", first, got)
		}
	}

	// AND THE SOURCE KIND IS IN THE HASH, because the ids are not one
	// namespace: a page is a uuid and a work item is a project key, and
	// two corpora hashed separately would each be even while their union
	// was not.
	same := 0
	for i := range 1000 {
		key := fmt.Sprintf("ENG-%d", i)
		if search.ShardOf("page", key) == search.ShardOf("item", key) {
			same++
		}
	}
	if same > 1000/search.SearchShards*3 {
		t.Errorf("%d of 1000 ids landed in the same bucket for both source "+
			"kinds — the kind is not reaching the hash", same)
	}
}

// ONE REPLICA SCANS EVERYTHING, EXACTLY AS BEFORE.
//
// The column and the predicate are a measurement, not a behaviour change: a
// node that holds the whole corpus must return exactly what it returned
// before, or the step that added the column changed what a company can find.
func TestOneReplicaScansEverythingExactlyAsToday(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	x := search.NewIndexer(db, db.Replicated().Reader())
	for i := range 40 {
		page(t, db, fmt.Sprintf("p.%02d", i), "ENG", fmt.Sprintf("Doc %02d", i),
			"the migration plan is here", 1)
	}
	indexAll(t, x)

	unassigned, err := x.Search(t.Context(), search.LexicalQuery{
		Text: "migration plan", Limit: 100,
	})
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	whole, err := x.Search(t.Context(), search.LexicalQuery{
		Text: "migration plan", Limit: 100,
		Shards: search.Assignment{From: 0, To: search.SearchShards},
	})
	if err != nil {
		t.Fatalf("search over every bucket: %v", err)
	}
	if len(unassigned) != 40 || len(whole) != 40 {
		t.Fatalf("unassigned returned %d and every-bucket returned %d, want 40 "+
			"each", len(unassigned), len(whole))
	}
	// AND IN THE SAME ORDER. A predicate that changed the ranking would be
	// a search that answers differently depending on how the fleet is
	// divided, which is the one thing a fan-out must never do.
	if !slices.Equal(unassigned, whole) {
		t.Fatalf("unassigned ranks\n  %v\nand every bucket ranks\n  %v — the "+
			"predicate moved the ranking", unassigned, whole)
	}
}

// EVERY INDEXED DOCUMENT CARRIES ITS OWN BUCKET. A row whose shard drifted from
// its id is scanned in one bucket and looked for in another, and found in
// neither.
func TestAnIndexedDocumentCarriesItsOwnBucket(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	x := search.NewIndexer(db, db.Replicated().Reader())
	const id = "p.agree"
	page(t, db, id, "ENG", "Agreement", "the migration plan is here", 1)
	indexAll(t, x)

	var stored int
	if err := db.Read(t.Context(), func(tx *sql.Tx) error {
		return tx.QueryRowContext(t.Context(),
			`SELECT search_shard FROM kb_docs WHERE source = ? AND source_id = ?`,
			"page", id).Scan(&stored)
	}); err != nil {
		t.Fatalf("read the indexed shard: %v", err)
	}
	if want := search.ShardOf("page", id); stored != want {
		t.Fatalf("the index stored bucket %d and the function says %d — a row "+
			"whose shard drifted from its id is scanned in one bucket and "+
			"looked for in another", stored, want)
	}
}

// THE SCAN IS BUCKET-LIMITED AND THE STATISTICS ARE GLOBAL.
//
// The fan-out rests on this. BM25 weights a term by corpus rarity and
// normalises by the corpus's average length; computed from the scanned buckets,
// the same document would score differently depending on how the fleet was
// divided, and no merge could put it back. Every data node holds the whole
// corpus, so the statistics come off its complete tables whatever range the
// scan read.
func TestTheStatisticsAreGlobalWhateverWasScanned(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	x := search.NewIndexer(db, db.Replicated().Reader())

	// A CORPUS WITH A LOPSIDED TERM: "retention" is in almost every
	// document, "migration" in a handful. Split by bucket, a slice's own
	// view of how rare each is differs from the corpus's.
	target := ""
	var rows []appliedPage
	for i := range 300 {
		body := "this page is about retention and the sweep that enforces it"
		if i%50 == 0 {
			body = "the migration plan is here, and retention follows it"
			if target == "" {
				target = fmt.Sprintf("p.%03d", i)
			}
		}
		rows = append(rows, appliedPage{id: fmt.Sprintf("p.%03d", i), container: "ENG",
			title: fmt.Sprintf("Doc %03d", i), body: body, version: 1})
	}
	writePages(t, db, rows...)
	indexAll(t, x)
	if target == "" {
		t.Fatal("the fixture wrote no document holding the rare term")
	}
	shard := search.ShardOf("page", target)

	score := func(a search.Assignment) float64 {
		t.Helper()
		hits, err := x.Search(t.Context(), search.LexicalQuery{
			Text: "migration retention", Limit: 500, Shards: a,
		})
		if err != nil {
			t.Fatalf("search: %v", err)
		}
		for _, hit := range hits {
			if hit.Key == "page:"+target {
				return hit.Score
			}
		}
		t.Fatalf("%s was not returned by an assignment that contains its "+
			"bucket %d", target, shard)
		return 0
	}

	whole := score(search.Everything())
	// The narrowest range that still holds the document, which is the
	// most lopsided view of the corpus a participant can have.
	alone := score(search.Assignment{From: shard, To: shard + 1})
	if whole != alone {
		t.Fatalf("%s scores %.6f when the whole corpus is scanned and %.6f "+
			"when only its own bucket is — the statistics followed the scan, "+
			"so a document's rank depends on how the fleet was divided and no "+
			"merge across the slices can put it back", target, whole, alone)
	}

	// AND THE SAME OVER A HALF, because a single bucket is a special case
	// a partial predicate might happen to get right.
	half := score(search.Assignment{
		From: (shard / 32) * 32, To: (shard/32)*32 + 32,
	})
	if whole != half {
		t.Fatalf("%s scores %.6f over the whole corpus and %.6f over half of "+
			"it", target, whole, half)
	}
}
