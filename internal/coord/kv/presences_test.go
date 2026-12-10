package kv

import (
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
)

// LIVE PRESENCES ARE THE NODE CLASS'S LIVE LEASES, READ WITHOUT A WRITE: a seat
// lease beside them is not a node, a released presence is not live, and no
// bucket anywhere is created or changed by the reading, the case where the
// lease bucket does not exist included.
func TestLivePresencesListsOnlyLiveNodeLeasesAndWritesNothing(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	js := jsOf(embeddedNATS(t))
	// Each stream's age beside its name: reading must neither create a
	// bucket nor raise one's age.
	streams := func() map[string]time.Duration {
		out := map[string]time.Duration{}
		for info := range js.ListStreams(ctx).Info() {
			out[info.Config.Name] = info.Config.MaxAge
		}
		return out
	}

	if ids, err := LivePresences(ctx, js, "absent", false); err != nil || len(ids) != 0 {
		t.Fatalf("LivePresences with no lease bucket = %v, %v; want none", ids, err)
	}
	if got := streams(); len(got) != 0 {
		t.Fatalf("LivePresences with no lease bucket created %v", got)
	}

	const prefix = "presences"
	s := openStoreAt(t, js, InProcess, time.Minute, prefix)
	acquire := func(resource, owner string) *coord.Lease {
		t.Helper()
		lease, refusal, err := s.TryAcquire(ctx, resource, coord.AcquireOptions{Owner: owner, TTL: time.Minute})
		if err != nil || lease == nil {
			t.Fatalf("acquire %s: %v (%v)", resource, err, refusal)
		}
		return lease
	}
	nodeA := acquire(coord.NodeResource("node-a"), "node-a")
	acquire(coord.NodeResource("node-b"), "node-b")
	acquire(coord.ClassSeat.Resource("ceo"), "node-a")

	before := streams()
	ids, err := LivePresences(ctx, js, prefix, false)
	if err != nil {
		t.Fatalf("LivePresences: %v", err)
	}
	slices.Sort(ids)
	if !slices.Equal(ids, []string{"node-a", "node-b"}) {
		t.Fatalf("LivePresences = %v, want the two nodes and not the seat", ids)
	}
	if after := streams(); !maps.Equal(before, after) {
		t.Fatalf("LivePresences changed the broker's streams from %v to %v", before, after)
	}

	if _, err := s.Release(ctx, nodeA.Resource, nodeA.Owner, nodeA.Epoch); err != nil {
		t.Fatalf("release node-a's presence: %v", err)
	}
	if ids, err = LivePresences(ctx, js, prefix, false); err != nil || !slices.Equal(ids, []string{"node-b"}) {
		t.Fatalf("LivePresences after node-a let go = %v, %v; want node-b alone", ids, err)
	}
}
