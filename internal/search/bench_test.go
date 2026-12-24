package search_test

import (
	"cmp"
	"fmt"
	"maps"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/search"
)

// BenchmarkLexicalSearchUnderLoad is what one search costs, by the words it asks
// for, by how much of the corpus it reads and by how many run at once:
// [search.ScanBudget] and [search.FanOutFloor] are decided from it.
//
// A search costs the postings it reads, so the corpus is spread as prose is: a
// few words in half the documents, most in almost none, each query's picked by
// the share of the documents that hold them. One reader on an idle node is the
// cheapest figure there is, and a node answers while its seats take turns, so
// neither figure is quoted without the other. Each cell reports its own median
// and p95: the budget is a p95, which a mean cannot estimate.
func BenchmarkLexicalSearchUnderLoad(b *testing.B) {
	x, held := spreadCorpus(b, search.FanOutFloor)
	for _, q := range []struct {
		name   string
		shares []float64
	}{
		{"one rare word", []float64{.0005}},
		{"three ordinary words", []float64{.03, .005, .0005}},
		{"one word in half the documents", []float64{.5}},
		{"five words, one in half the documents", []float64{.5, .15, .03, .005, .0005}},
	} {
		words := make([]string, len(q.shares))
		for i, share := range q.shares {
			words[i] = held(share)
		}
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
						Text: strings.Join(words, " "), Limit: search.SliceDepth, Shards: part.shards,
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

// spreadCorpus is an index of n documents of 120 words, spread as prose spreads
// them, and a word by the share of the documents that hold it.
func spreadCorpus(b *testing.B, n int) (x *search.Indexer, held func(share float64) string) {
	b.Helper()
	db := openStore(b)
	x = search.NewIndexer(db, db.Replicated().Reader())
	zipf := rand.NewZipf(rand.New(rand.NewPCG(1, 1)), 1.07, 12, 60_000)
	holding := map[string]int{}
	docs := make([]search.Doc, 0, 400)
	for i := range n {
		words := make([]string, 120)
		for j := range words {
			words[j] = coinedWord(zipf.Uint64())
		}
		docs = append(docs, search.Doc{Source: string(search.SourcePage), ID: fmt.Sprintf("p%06d", i),
			Container: "ENG", Title: fmt.Sprintf("Page %d", i), Body: strings.Join(words, " "), Version: 1})
		slices.Sort(words)
		for _, word := range slices.Compact(words) {
			holding[word]++
		}
		if len(docs) == cap(docs) || i == n-1 {
			if err := x.Upsert(b.Context(), docs); err != nil {
				b.Fatalf("index the corpus: %v", err)
			}
			docs = docs[:0]
		}
	}
	coined := slices.Sorted(maps.Keys(holding))
	return x, func(share float64) string {
		return slices.MinFunc(coined, func(one, other string) int {
			return cmp.Compare(math.Abs(float64(holding[one])-share*float64(n)),
				math.Abs(float64(holding[other])-share*float64(n)))
		})
	}
}

// coinedWord is the i-th word of a made-up vocabulary, each its own stem.
func coinedWord(i uint64) string {
	const consonants, vowels = "bdfgklmnprtvz", "aeiou"
	var word strings.Builder
	for n := i + 7; n > 0; n /= 65 {
		word.WriteByte(consonants[n%65/5])
		word.WriteByte(vowels[n%65%5])
	}
	word.WriteByte('k')
	return word.String()
}
