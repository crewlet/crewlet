package engine_test

import (
	"testing"

	"github.com/crewlet/crewlet/internal/engine"
)

// A COMPANY THAT DOES NOT RUN WORKLET HAS NO WORK SEARCH, NOT AN EMPTY ONE.
//
// Every node builds one, but a work search over a vendor's tracker (or none)
// would search nothing, or what the company left behind, and read as "no item
// matches" rather than "no tracker here" (`unknown_query`), the confusion the
// accessor's untyped nil prevents. The control is a company on Worklet, which
// searches.
//
// Mutation: hand the searcher out whatever the tracker backend.
func TestACompanyWithoutWorkletHasNoWorkSearch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		doc    string
		search bool
	}{
		{"no tracker, Doclet", companyDoc + `
tracker:
  backend: none
`, false},
		{"Worklet, the control", companyDoc, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newEngine(t, engine.Options{Company: parsedCompany(t, tc.doc)})
			if !e.NativeStarted() {
				t.Fatal("the premise: this node met its company at boot and " +
					"brought its native halves up")
			}
			if got := engine.WorkSearcher(e) != nil; got != tc.search {
				t.Errorf("WorkSearcher held = %v, want %v — a tool seam over a "+
					"search with no tracker behind it", got, tc.search)
			}
		})
	}
}
