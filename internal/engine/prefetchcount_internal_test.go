package engine

import (
	"testing"

	"github.com/crewlet/crewlet/internal/agent/prefetch"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
)

// A TURN WHOSE ATLAS READ MISSED ITS DEADLINE IS COUNTED, and no other: the
// prompt's one line reaches only the seat, so the count is how an operator
// sees a fleet whose seats start their turns without the atlas
// (crewlet/crewlet#2037).
//
// Mutation: drop the count, or count every turn, and the case is red.
func TestATurnWhoseAtlasReadWasLateIsCounted(t *testing.T) {
	t.Parallel()
	rec, err := metrics.New()
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{metrics: rec}
	e.countPrefetch(prefetch.Blocks{Systems: "- orders-db (service)", SystemsNamed: 1})
	e.countPrefetch(prefetch.Blocks{})
	e.countPrefetch(prefetch.Blocks{Systems: prefetch.UnreadSystemsHint, SystemsLate: true})
	var late uint64
	for _, s := range rec.Read() {
		if s.Name == metrics.PrefetchSystemsLate {
			late += s.Total
		}
	}
	if late != 1 {
		t.Errorf("%s counts %d of three turns, one of them late; want 1", metrics.PrefetchSystemsLate, late)
	}
}
