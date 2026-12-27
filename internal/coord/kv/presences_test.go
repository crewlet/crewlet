package kv

import (
	"fmt"
	"maps"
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

	if live, err := LivePresences(ctx, js, "absent", false); err != nil || len(live) != 0 {
		t.Fatalf("LivePresences with no lease bucket = %v, %v; want none", live, err)
	}
	if got := streams(); len(got) != 0 {
		t.Fatalf("LivePresences with no lease bucket created %v", got)
	}

	const prefix = "presences"
	s := openStoreAt(t, js, InProcess, time.Minute, prefix)
	acquire := func(resource, owner string, meta map[string]any) *coord.Lease {
		t.Helper()
		lease, refusal, err := s.TryAcquire(ctx, resource, coord.AcquireOptions{Owner: owner, TTL: time.Minute, Meta: meta})
		if err != nil || lease == nil {
			t.Fatalf("acquire %s: %v (%v)", resource, err, refusal)
		}
		return lease
	}
	nodeA := acquire(coord.NodeResource("node-a"), "node-a:1", map[string]any{"roles": "data"})
	acquire(coord.NodeResource("node-b"), "node-b:1", map[string]any{"roles": "seats"})
	acquire(coord.ClassSeat.Resource("ceo"), "node-a:1", nil)

	// says is each node's lease, by the process that holds it and what that one is.
	says := func() map[string]string {
		t.Helper()
		live, err := LivePresences(ctx, js, prefix, false)
		if err != nil {
			t.Fatalf("LivePresences: %v", err)
		}
		out := map[string]string{}
		for node, lease := range live {
			out[node] = fmt.Sprintf("%s %v", lease.Owner, lease.Meta["roles"])
		}
		return out
	}
	before := streams()
	if got, want := says(), (map[string]string{"node-a": "node-a:1 data", "node-b": "node-b:1 seats"}); !maps.Equal(got, want) {
		t.Fatalf("LivePresences = %v, want the two nodes, each by its own lease, and not the seat", got)
	}
	if after := streams(); !maps.Equal(before, after) {
		t.Fatalf("LivePresences changed the broker's streams from %v to %v", before, after)
	}

	if _, err := s.Release(ctx, nodeA.Resource, nodeA.Owner, nodeA.Epoch); err != nil {
		t.Fatalf("release node-a's presence: %v", err)
	}
	if got := says(); !maps.Equal(got, map[string]string{"node-b": "node-b:1 seats"}) {
		t.Fatalf("LivePresences after node-a let go = %v, want node-b alone", got)
	}
}
