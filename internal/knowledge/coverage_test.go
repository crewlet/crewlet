package knowledge

import "testing"

// A SEARCH NOBODY RAN IS NOT ONE THAT FOUND NOTHING: a seat told nothing
// matched writes the page again.
func TestAnAnswerNobodyCoveredWasNotSearched(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		coverage Coverage
		want     bool
	}{
		"nothing ran":                     {Coverage{}, false},
		"every participant was silent":    {Coverage{Nodes: []NodeCoverage{{ID: "a"}, {ID: "b"}}, BucketsMissing: 64}, false},
		"one of two answered":             {Coverage{Nodes: []NodeCoverage{{ID: "a"}, {ID: "b", Answered: true}}, BucketsMissing: 32}, true},
		"every participant answered":      {Coverage{Nodes: []NodeCoverage{{ID: "a", Answered: true}}, Complete: true}, true},
		"a vendor's one service answered": {Coverage{Complete: true}, true},
	} {
		if got := tc.coverage.Searched(); got != tc.want {
			t.Errorf("%s: Searched() = %v, want %v", name, got, tc.want)
		}
	}
}
