package engine

import (
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/chatlet"
)

// WHAT AN EVICTION COSTS IS ASKED ONCE FOR EACH NODE. The facts that answer it name who is past these rows, and ask it again of
// those: one that stayed among them though it's taken as evicted would have the log walked without end. It isn't counted then.
//
// Mutations: ask again of nodes that are taken as evicted already; take the nodes of one question alone, and forget the last.
func TestWhatAnEvictionCostsIsAskedOnceForEachNode(t *testing.T) {
	t.Parallel()
	log := &runningLog{domain: chatlet.Domain{}, spec: chatlet.Domain{}.Stream()}
	first, further := log.evicting([]string{"b"})
	if !further || !slices.Equal(first.evicts, []string{"b"}) {
		t.Fatalf("b is asked about first: %v, over %q", further, first.evicts)
	}
	both, further := first.evicting([]string{"c", "b"})
	if !further || !slices.Equal(both.evicts, []string{"b", "c"}) {
		t.Fatalf("c is new beside b: %v, over %q, want both taken as evicted", further, both.evicts)
	}
	if _, further = both.evicting([]string{"c"}); further {
		t.Fatal("c is taken as evicted already, and is asked about again")
	}
	defer func() {
		if asked := recover(); asked != nil {
			t.Errorf("the facts are read once more for nodes that are taken as evicted already: %v", asked)
		}
	}()
	// AN ENGINE THAT HAS NOTHING TO READ: only an answer without another look gets through.
	if cost := (&Engine{}).onceEvicted(t.Context(), both, nil, []string{"b", "c"}); !cost.Uncounted || cost.Records != 0 {
		t.Errorf("what evicting them once more costs is %+v, want it not counted", cost)
	}
}
