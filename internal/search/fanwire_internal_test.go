package search

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/knowledge"
	"github.com/crewlet/crewlet/internal/queue"
)

// A SLICE WEIGHS ITS QUERY'S TERMS: each distinct term at the postings its
// scan may read and hold, beside the reply's bound, so a repeated word costs
// nothing more; and the longest query a slice takes is still one the node's
// answer budget admits.
//
// Mutations, each red: weigh every slice alike; count a repeated term twice;
// drop the reply's bound.
func TestASliceWeighsItsQuerysTerms(t *testing.T) {
	t.Parallel()
	perTerm := int64(maxPostingScan * postingHeldBytes)
	for _, tc := range []struct {
		text  string
		terms int64
	}{
		{"", 0},
		{"deploy", 1},
		{"deploy rollback deploy", 2},
		{"deploy deploys deployed", 1},
		{"deploy-pipeline", 3},
	} {
		if got, want := sliceWeight(tc.text), tc.terms*perTerm+sliceReplyBytes; got != want {
			t.Errorf("a slice for %q weighs %d, want %d terms at %d and the reply's %d", tc.text, got, tc.terms,
				perTerm, sliceReplyBytes)
		}
	}
	// Names of two words of two letters, a digit in each so no two are forms of one term, and of what room is left the
	// one more name it holds.
	var longest strings.Builder
	word := func(i int) string { return string(rune('a'+i%26)) + string(rune('0'+i/26)) }
	for i := 0; longest.Len()+6 <= knowledge.MaxQueryBytes; i += 2 {
		longest.WriteString(word(i) + "." + word(i+1) + " ")
	}
	longest.WriteString("zz.z")
	if got, want := sliceWeight(longest.String()), 200*perTerm+sliceReplyBytes; got != want ||
		longest.Len() != knowledge.MaxQueryBytes {
		t.Errorf("the longest query a slice takes, of %d bytes, weighs %d, want its 200 terms' %d", longest.Len(), got, want)
	}
	if got := sliceWeight(longest.String()); got > queue.AnswerBudgetBytes {
		t.Errorf("the longest query a slice takes weighs %d, past the node's answer budget of %d", got,
			queue.AnswerBudgetBytes)
	}
}
