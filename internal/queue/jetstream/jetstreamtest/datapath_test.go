package jetstreamtest

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/jsapi"
	js "github.com/crewlet/crewlet/internal/queue/jetstream"
)

// THE DATA PATH OF A LEAF ON A CUT-OFF MEMBER IS REFUSED, though its first hop
// stands: a leaf naming member 0 alone keeps its links to it while member 0's
// routes are cut, and once the probe has heard "not available" with no success
// for the fast path's thirty seconds, DataPath refuses, saying so. Its link
// reads up throughout, so only an answer from beyond the first hop can tell.
// Production's timing, no seam: the case waits about forty seconds.
//
// Mutant: DataPath reads only the first hop — it never refuses.
// Mutant: the fast path disabled — the member's explicit answers never refuse.
func TestTheDataPathOfALeafOnACutOffMemberIsRefused(t *testing.T) {
	t.Parallel()
	c := withFreshPorts(t.Context(), t, "partitionable cluster with leaf listeners",
		func(ctx context.Context, name string) (*Cluster, error) {
			return startPartitionable(ctx, t, 3, js.Config{}, name, ways{leaves: true})
		})
	const cutOff = 0
	leaf, err := js.StartServer(t.Context(), js.Config{ServerName: "leaf",
		LeafURLs: c.LeafURLs()[cutOff : cutOff+1], Replicas: 3, FleetAuth: fleetAuth()})
	if err != nil {
		t.Fatalf("start a leaf of member %d: %v", cutOff, err)
	}
	t.Cleanup(leaf.Shutdown)
	q, err := leaf.Client(t.Context())
	if err != nil {
		t.Fatalf("a client of the leaf: %v", err)
	}
	t.Cleanup(func() { _ = q.Stop(context.WithoutCancel(t.Context())) })
	path := q.ProveDataPath()
	if err := path(); err != nil {
		t.Fatalf("the data path of a leaf on a whole fleet reads %v", err)
	}

	c.Partition(t, cutOff)
	// LIVENESS: the fast path refuses thirty seconds after the last success
	// and a probe period on; twice that only bounds the wait.
	bound := time.NewTimer(90 * time.Second) //fixedwait:liveness
	defer bound.Stop()
	poll := time.NewTicker(100 * time.Millisecond) //fixedwait:liveness
	defer poll.Stop()
	for {
		err := path()
		if err != nil && strings.Contains(err.Error(), "not available") {
			if !errors.Is(err, js.ErrDataPathUnproven) {
				t.Errorf("the refusal %v does not wrap ErrDataPathUnproven", err)
			}
			break
		}
		select {
		case <-bound.C:
			t.Fatalf("the data path of a leaf on a member cut off from its peers still reads %v", err)
		case <-poll.C:
		}
	}
	if err := q.Link(); err != nil {
		t.Errorf("the leaf's first hop reads %v, so the case never needed the probe", err)
	}
}

// clusterNotAvailable is nats-server's JSClusterNotAvailErr ("JetStream system
// temporarily unavailable"), which a member answers that knows no leader of the
// metadata, or none of the stream or reader it is asked about.
const clusterNotAvailable jetstream.ErrorCode = 10008

// A LEASE LINK ON A CUT-OFF MEMBER IS MOVED, the data link left where it is: a
// leaf naming members 0 and 1 in that order (js.Config.LeafURLsInOrder, so both
// links land on member 0 rather than where a shuffle puts them) has member 0's
// routes cut. Once the lease link's probe refuses member 0 (silent past its
// bound, or "not available" for its budget) the link is dropped and dials
// member 1, across which the fleet's JetStream answers; the data link stays on
// member 0, which says "not available". Where the lease link is, the leaf says.
//
// Mutant: relink never called: the lease link stays on member 0 to the bound.
// Mutant: the leaf's URLs shuffled: in about three runs of four a link lands on
// member 1 before the cut.
func TestALeaseLinkOnACutOffMemberIsMoved(t *testing.T) {
	t.Parallel()
	c := withFreshPorts(t.Context(), t, "partitionable cluster with leaf listeners",
		func(ctx context.Context, name string) (*Cluster, error) {
			return startPartitionable(ctx, t, 3, js.Config{}, name, ways{leaves: true})
		})
	const cutOff = 0
	leaf, err := js.StartServer(t.Context(), js.Config{ServerName: "leaf",
		LeafURLs: c.LeafURLs()[cutOff : cutOff+2], LeafURLsInOrder: true, Replicas: 3,
		FleetAuth: fleetAuth()})
	if err != nil {
		t.Fatalf("start a leaf of members %d and %d: %v", cutOff, cutOff+1, err)
	}
	t.Cleanup(leaf.Shutdown)
	q, err := leaf.Client(t.Context())
	if err != nil {
		t.Fatalf("a client of the leaf: %v", err)
	}
	t.Cleanup(func() { _ = q.Stop(context.WithoutCancel(t.Context())) })
	leases, err := q.DialLeases(t.Context())
	if err != nil {
		t.Fatalf("dial the lease connection: %v", err)
	}
	t.Cleanup(leases.Close)
	onLeases, err := jsapi.Embedded().Client(leases)
	if err != nil {
		t.Fatalf("a JetStream client of the lease connection: %v", err)
	}
	onData, err := jsapi.Embedded().Client(q.Conn())
	if err != nil {
		t.Fatalf("a JetStream client of the data connection: %v", err)
	}
	// ask is what the fleet's JetStream answers on a connection, within a
	// read's term.
	ask := func(on jetstream.JetStream) error {
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		_, err := on.AccountInfo(ctx)
		return err
	}
	// leaderless is a cut-off member's own word, never the leaf's "not
	// enabled" for a link that is down.
	leaderless := func(err error) bool {
		var api *jetstream.APIError
		return errors.As(err, &api) && api.ErrorCode == clusterNotAvailable
	}
	if err := ask(onLeases); err != nil {
		t.Fatalf("the lease connection on a whole fleet hears %v", err)
	}
	member := func(i int) string { return c.Configs[i].ServerName }
	if on := leaf.LeaseLinkTo(); on != member(cutOff) {
		t.Fatalf("before the cut the lease link is to %q, want member %d, %q, the first "+
			"URL it dials", on, cutOff, member(cutOff))
	}

	c.Partition(t, cutOff)
	// LIVENESS: the probe moves the link once member 0 is silent past its
	// bound, or says "not available" for its thirty seconds; this only bounds it.
	eventually(t, 2*time.Minute, "the lease link to move to a member the fleet answers on", func() bool {
		return leaf.LeaseLinkTo() == member(cutOff+1) && ask(onLeases) == nil
	})
	// LIVENESS: a cut-off member says "not available" once it counts itself
	// leaderless; only member 0 says it, so the data link stayed there.
	eventually(t, 2*time.Minute, "the data connection to hear member 0's \"not available\"", func() bool {
		return leaderless(ask(onData))
	})
	eventually(t, time.Minute, "the moved lease link to read proven", func() bool {
		return q.LeaseLink() == nil
	})
}
