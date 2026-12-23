package advisor

import (
	"testing"

	"golang.org/x/net/publicsuffix"
)

// NO FILE'S ENDING ENDS A HOST'S NAME, or a look could send its reader there under the name
// of a file. Mutation: add sh, md or py, each a country's.
func TestNoFileEndingIsAHostsEnd(t *testing.T) {
	t.Parallel()
	for _, ending := range fileEndings {
		if _, listed := publicsuffix.PublicSuffix("a." + ending); listed || endsNoHost([]string{"a", ending}) {
			t.Errorf(".%s ends a host's name, or needs no entry", ending)
		}
	}
	if _, listed := publicsuffix.PublicSuffix("a.sh"); !listed {
		t.Error("premise: .sh ends no host's name")
	}
}
