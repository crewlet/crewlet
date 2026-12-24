package search_test

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/search"
)

// BenchmarkLexicalSearchUnderLoad is what one search costs, by the words it asks
// for, by how much of the corpus it reads and by how many run at once:
// [search.ScanBudget] and [search.FanOutFloor] are decided from it.
//
// A search costs the lists of its own words, so each query's are picked by the
// share of the documents that hold them. The question holds what one in plain
// words does over this repository's own docs, a section a document: seven words in
// a quarter to nearly all of them, four times the corpus between them. One reader
// on an idle node is the cheapest figure there is, and a node answers while its
// seats take turns, so neither figure is quoted without the other. Each cell
// reports its own median and p95: the budget is a p95, which a mean cannot
// estimate.
func BenchmarkLexicalSearchUnderLoad(b *testing.B) {
	x := spreadCorpus(b, search.FanOutFloor)
	for _, q := range []struct{ name, text string }{
		{"one rare word", "zopak"},
		{"three ordinary words", "tarok venik zopak"},
		{"one word in half the documents", "bodek"},
		{"five words, one in half the documents", "bodek lumik tarok venik zopak"},
		{"a question", "pelom gemol kuvit tarok jasep dovar venik rinad hirun lumik"},
	} {
		for _, part := range []struct {
			name   string
			shards search.Assignment
		}{
			{"every bucket", search.Everything()},
			{"a third", search.Assignment{From: 0, To: search.SearchShards / 3}},
		} {
			for _, readers := range []int{1, 8} {
				b.Run(fmt.Sprintf("%s/%s/readers=%d", q.name, part.name, readers), func(b *testing.B) {
					searchUnderLoad(b, x, readers, search.LexicalQuery{
						Text: q.text, Limit: search.SliceDepth, Shards: part.shards,
					})
				})
			}
		}
	}
}

// searchUnderLoad runs b.N searches of q over readers goroutines and reports
// the median and the p95 of what each took. EACH READER TAKES ITS NEXT SEARCH
// ITSELF: handed out over a channel, a quick one went back to whoever had just
// answered, and two readers of eight ever ran.
func searchUnderLoad(b *testing.B, x *search.Indexer, readers int, q search.LexicalQuery) {
	b.Helper()
	var taken atomic.Int64
	took := make(chan time.Duration, b.N)
	var wg sync.WaitGroup
	for range readers {
		wg.Go(func() {
			for taken.Add(1) <= int64(b.N) {
				started := time.Now()
				if _, err := x.Search(b.Context(), q); err != nil {
					b.Error(err)
				}
				took <- time.Since(started) //fixedwait:measure the figure this benchmark reports
			}
		})
	}
	wg.Wait()
	close(took)
	samples := make([]time.Duration, 0, b.N)
	for one := range took {
		samples = append(samples, one)
	}
	slices.Sort(samples)
	for name, at := range map[string]float64{"p50-ms": .5, "p95-ms": .95} {
		one := samples[min(int(float64(len(samples))*at), len(samples)-1)]
		b.ReportMetric(float64(one.Microseconds())/1000, name)
	}
}

// spreadCorpus is an index of n documents that hold the benchmark's words alone,
// each word in its share of them, one to three times, as itself or as its plural: a
// list is read by itself, so what other words a document holds costs a search
// nothing.
func spreadCorpus(b *testing.B, n int) *search.Indexer {
	b.Helper()
	words := []struct {
		word  string
		share float64
	}{{"dovar", .95}, {"gemol", .9}, {"hirun", .75}, {"jasep", .6}, {"bodek", .5}, {"kuvit", .4}, {"pelom", .3},
		{"rinad", .25}, {"lumik", .15}, {"tarok", .03}, {"venik", .005}, {"zopak", .0005}}
	db := openStore(b)
	x := search.NewIndexer(db, db.Replicated().Reader())
	ids, draw := rand.NewChaCha8([32]byte{1}), rand.New(rand.NewPCG(1, 1))
	docs := make([]search.Doc, 0, 400)
	for i := range n {
		id, err := uuid.NewRandomFromReader(ids)
		if err != nil {
			b.Fatal(err)
		}
		var body []string
		for _, one := range words {
			if draw.Float64() < one.share {
				for range 1 + draw.IntN(3) {
					body = append(body, one.word+[]string{"", "s"}[draw.IntN(2)])
				}
			}
		}
		docs = append(docs, search.Doc{Source: string(search.SourcePage), ID: id.String(),
			Container: "ENG", Body: strings.Join(body, " "), Version: 1})
		if len(docs) == cap(docs) || i == n-1 {
			if err := x.Upsert(b.Context(), docs); err != nil {
				b.Fatalf("index the corpus: %v", err)
			}
			docs = docs[:0]
		}
	}
	return x
}
