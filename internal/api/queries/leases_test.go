package queries_test

import (
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/coord"
)

// A CASE'S NODE LAPSES WHEN THE CASE SAYS SO, never as real time passes: a
// presence held for a nanosecond is live until the clock is moved.
//
// Mutation: leave the store on time.Now, and the first read finds no node.
func TestACasesNodeLapsesOnlyWhenTheCaseMovesTheClock(t *testing.T) {
	t.Parallel()
	leases := queries.StillLeases()
	if held, _, err := leases.TryAcquire(t.Context(), coord.NodeResource("node-a"),
		coord.AcquireOptions{Owner: "node-a:1", TTL: time.Nanosecond}); err != nil || held == nil {
		t.Fatalf("claim node-a's presence: %v, %v", held, err)
	}
	live := func() int {
		t.Helper()
		nodes, err := leases.ListLive(t.Context(), coord.ClassNode)
		if err != nil {
			t.Fatal(err)
		}
		return len(nodes)
	}
	if got := live(); got != 1 {
		t.Errorf("%d nodes live before the clock moved, want 1", got)
	}
	leases.Advance(time.Nanosecond)
	if got := live(); got != 0 {
		t.Errorf("%d nodes live once the clock passed the lease, want 0", got)
	}
}
