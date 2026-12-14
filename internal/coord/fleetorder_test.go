package coord_test

import (
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
)

// THE FLEET VIEW IS ORDERED BY WHEN THE STORE TOOK EACH RECORD, never by the
// instant its node wrote in it: a node whose clock runs an hour ahead would
// otherwise sit at the top long after it stopped reporting. One instant's
// records order by node id ascending, so a rolling apply that lands every
// report in the same stamp does not reshuffle the list between reads. Both
// backends sort with this one comparator; the contract suite holds each to
// the stored order on its own stamps.
//
// Mutation: order on UpdatedAt, or drop the node-id tie-break, and this is red.
func TestTheFleetViewIsFreshestFirstByTheStoredInstantThenByNodeID(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)
	row := func(node string, stored, wrote time.Duration) coord.NodeApply {
		return coord.NodeApply{NodeID: node, UpdatedAt: at.Add(wrote),
			StoredAt: coord.StoredOn[coord.InApplyStatus](at.Add(stored))}
	}
	rows := []coord.NodeApply{
		row("node-c", 0, 0),
		// Wrote an hour ahead, taken first: its clock must not lift it.
		row("node-ahead", -time.Second, time.Hour),
		row("node-a", 0, -time.Minute),
		// Wrote an hour behind, taken last: the freshest record.
		row("node-behind", time.Second, -time.Hour),
		row("node-b", 0, time.Minute),
	}
	slices.SortFunc(rows, coord.FreshestFirst)
	ids := make([]string, len(rows))
	for i, r := range rows {
		ids[i] = r.NodeID
	}
	want := []string{"node-behind", "node-a", "node-b", "node-c", "node-ahead"}
	if !slices.Equal(ids, want) {
		t.Fatalf("fleet order = %v, want %v: newest stamp first, then node id, whatever each node wrote", ids, want)
	}
}
