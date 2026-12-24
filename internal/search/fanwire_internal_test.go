package search

import (
	"testing"

	"github.com/crewlet/crewlet/internal/queue"
)

// A SLICE WEIGHS THE DOCUMENTS OF ITS RANGE, whatever its query asks: a scan
// holds each once, so a corpus or a range twice the size weighs twice, beside
// the reply's bound. One past the node's whole answer budget weighs the budget
// and runs alone, where a weight the budget refuses would leave the range
// missing from every search.
//
// Mutations, each red: weigh the corpus whatever the range; drop the reply's
// bound; weigh past the budget.
func TestASliceWeighsTheDocumentsOfItsRange(t *testing.T) {
	t.Parallel()
	third := Assignment{From: 0, To: 21}
	for _, tc := range []struct {
		name   string
		docs   int
		shards Assignment
		held   int64
	}{
		{"an empty index", 0, Everything(), 0},
		{"every bucket", 64_000, Everything(), 64_000},
		{"a third of them", 64_000, third, 21_000},
		{"a third of twice the documents", 128_000, third, 42_000},
	} {
		if got, want := sliceWeight(tc.docs, tc.shards), tc.held*matchHeldBytes+sliceReplyBytes; got != want {
			t.Errorf("%s: a slice weighs %d, want %d documents at %d and the reply's %d",
				tc.name, got, tc.held, matchHeldBytes, sliceReplyBytes)
		}
	}
	if got := sliceWeight(1<<30, Everything()); got != queue.AnswerBudgetBytes {
		t.Errorf("a slice of a billion documents weighs %d, want the node's whole answer budget of %d",
			got, queue.AnswerBudgetBytes)
	}
}
