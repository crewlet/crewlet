package engine

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/worklet"
)

// THE SNAPSHOT LOOP COUNTS WHAT THE TRIM COUNTS: every node whose row names a
// log, every live data node (one with no row yet is the joiner this count
// decides whether anybody donates to), less tombstones past their window. So a
// joiner with no row counts, a live node holding no data does not, and an
// evicted node's row stops counting once its eviction is past the window.
//
// Judged by name and without this node: whether the running node counts
// itself yet rests on its first positions row and its presence view's next
// listing, two loops on their own clocks, so a baseline size read before it is
// counted lets its own row satisfy the wait for the joiner.
func TestTheSnapshotLoopCountsWhatTheTrimCounts(t *testing.T) {
	t.Parallel()
	e, _ := aRunningNode(t)
	s := e.core.Load().log
	ctx := t.Context()
	now := time.Now()
	// others is every node counted with every log's clock reading at,
	// other than this one.
	others := func(at time.Time) []string {
		t.Helper()
		n, err := e.counted(ctx, s, func(context.Context, string) coord.LogReading { return coord.LogAt(at) })
		if err != nil {
			t.Fatalf("counted: %v", err)
		}
		return slices.DeleteFunc(n, func(id string) bool { return id == s.nodeID })
	}

	// The stateless node is claimed FIRST, so any listing naming the joiner
	// names it too, and the check that it is not counted is not vacuous.
	for _, n := range []struct {
		id    string
		roles []string
	}{
		{"node-seats", []string{"seats"}},
		{"node-joiner", []string{"data", "seats"}},
	} {
		if _, _, err := e.backends.Coord.TryAcquire(ctx, coord.NodeResource(n.id), coord.AcquireOptions{
			Owner: n.id + ":1", TTL: standInLease, Meta: map[string]any{"roles": n.roles},
		}); err != nil {
			t.Fatalf("claim %s's presence: %v", n.id, err)
		}
	}
	e.dataView.Invalidate()
	waitUntil(t, 10*time.Second, "the joiner to be counted", func() bool {
		return slices.Contains(others(now), "node-joiner")
	})
	if got, want := others(now), []string{"node-joiner"}; !slices.Equal(got, want) {
		t.Fatalf("with a joiner and a stateless node live the fleet counts %v "+
			"beside this node, want %v", got, want)
	}

	if err := s.fleet.PutPositions(ctx, coord.NodePositions{
		NodeID: "node-gone", At: now.UTC(),
		Domains: map[string]coord.DomainPosition{worklet.Domain{}.Name(): {Seq: 1,
			StreamCreatedAt: s.Domain(worklet.Domain{}.Name()).runner.KeyedTo()}},
	}); err != nil {
		t.Fatalf("publish node-gone's row: %v", err)
	}
	if got, want := others(now), []string{"node-gone", "node-joiner"}; !slices.Equal(got, want) {
		t.Fatalf("with node-gone's row the fleet counts %v beside this node, want %v", got, want)
	}
	mustApply(t, e, "evict node-gone", func() (worklet.WriteResult, error) {
		return e.native.Load().writer.EvictNode(ctx, statelog.NewOpID(now, "evict-node-gone"), "node-gone")
	})
	if got, want := others(now), []string{"node-gone", "node-joiner"}; !slices.Equal(got, want) {
		t.Errorf("inside the fence window the fleet counts %v beside this node, "+
			"want node-gone still counted (%v), as the trim counts it", got, want)
	}
	past := now.Add(statelog.EvictionFenceWindow + time.Minute)
	if got, want := others(past), []string{"node-joiner"}; !slices.Equal(got, want) {
		t.Errorf("past the fence window the fleet counts %v beside this node, "+
			"want node-gone's row uncounted (%v), as the trim uncounts it", got, want)
	}
}

// A LIVE DATA NODE IS SOMEBODY TO TAKE A SNAPSHOT FOR, EVICTED OR NOT: after a reanchor this node may be the only one to have the
// rows that it needs. The trim goes on without it as before, and beside an evicted node that doesn't run this one is alone.
//
// Mutations: take one only for whom the trim counts; count a live node for the trim though it is evicted; take one for every
// node with a row.
func TestALiveNodeIsSomebodyToTakeASnapshotForThoughItIsEvicted(t *testing.T) {
	t.Parallel()
	e, _ := aRunningNode(t)
	s, ctx := e.core.Load().log, t.Context()
	row := coord.NodePositions{NodeID: "node-back", At: time.Now().UTC(), Domains: map[string]coord.DomainPosition{}}
	for _, running := range s.running() {
		row.Domains[running.domain.Name()] = coord.DomainPosition{StreamCreatedAt: running.runner.KeyedTo()}
	}
	if err := s.fleet.PutPositions(ctx, row); err != nil {
		t.Fatal(err)
	}
	is := func(when string, want int) {
		t.Helper()
		waitUntil(t, 20*time.Second, when, func() bool {
			others, err := e.recipients(ctx, s)
			return err == nil && others == want
		})
	}
	is("a node with a row to be somebody to take one for", 1)
	res, err := e.NodeGate().Evict(ctx, GateRequest{Node: row.NodeID, Force: true,
		OpID: statelog.NewOpID(time.Now(), "evict-back"), By: gateOperator})
	if err != nil || !res.Complete() {
		t.Fatalf("the eviction = %+v (%v), want every log to hold it", res, err)
	}
	waitUntil(t, 20*time.Second, "every log's rows to hold the eviction", func() bool { return len(unevictedOn(t, e, row.NodeID)) == 0 })
	agesEvictions(t, e, statelog.EvictionFenceWindow+time.Minute)
	is("nobody to be there once the eviction has taken effect", 0)

	claimPresences(t, e.backends.Coord, map[string][]string{row.NodeID: {"data"}, "node-seats": {"seats"}})
	e.dataView.Invalidate()
	is("the evicted node to be somebody again as it runs, and the one that keeps no data not", 1)
	counted, err := e.counted(ctx, s, e.domainLogReading)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(counted, row.NodeID) {
		t.Errorf("the trim counts %v, want it to go on without the evicted node though it runs", counted)
	}
	leaves(t, e.backends, row.NodeID)
	e.dataView.Invalidate()
	is("nobody to be there once it has stopped", 0)
}

// A DOMAIN'S LOG CLOCK IS READ ONLY WHERE THIS NODE RUNS ITS LOG: the clock
// that stamped the tombstones this node's copy holds. A domain it runs no log
// of, or an engine with no state log, reads unread, which ages no tombstone
// and so uncounts nobody (ADR-0210).
//
// Mutation: read another clock where no log runs, and the unread arms read.
func TestADomainsLogClockIsReadOnlyWhereThisNodeRunsItsLog(t *testing.T) {
	t.Parallel()
	e, _ := aRunningNode(t)
	if got := e.domainLogReading(t.Context(), worklet.Domain{}.Name()); !got.Read() {
		t.Errorf("the tracker log's clock went unread on the node that runs it")
	}
	if got := e.domainLogReading(t.Context(), "no-such-domain"); got.Read() {
		t.Errorf("a domain this node runs no log of read the clock %v", got.At())
	}
	if got := (&Engine{}).domainLogReading(t.Context(), worklet.Domain{}.Name()); got.Read() {
		t.Errorf("an engine with no state log read the clock %v", got.At())
	}
}

// THE ATLAS TOOLS AGE AN AGENT'S CLAIM ON THE ATLAS LOG'S CLOCK, as the node
// running that log reads it (ADR-0210); an engine running none reads it unread.
//
// Mutation: hand the tools no Clock and every claim is aged on nothing.
func TestTheAtlasToolsReadTheAtlasLogsClockWhereThisNodeRunsIt(t *testing.T) {
	t.Parallel()
	e, _ := aRunningNode(t)
	if clock := AtlasToolDeps(e).Clock; clock == nil || !clock(t.Context()).Read() {
		t.Error("the atlas tools read no atlas log clock on the node that runs the log")
	}
	if got := AtlasToolDeps(&Engine{}).Clock(t.Context()); got.Read() {
		t.Errorf("an engine with no state log read the atlas log's clock %v", got.At())
	}
}

// A PRESENCE VIEW THAT CANNOT ANSWER COUNTS THE REGISTER'S HALF, and fails
// nothing: the count decides whether a copy is worth taking, and a
// coordination blip that says nothing about this node's disk must not stamp a
// failed take on its row.
func TestAnUnansweredPresenceViewCountsTheRegisterAlone(t *testing.T) {
	t.Parallel()
	view, err := coord.NewLeaseView(failingLister{}, coord.ClassNode,
		coord.ViewOptions{Every: time.Hour, Trust: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = view.Run(ctx)
	}()
	t.Cleanup(func() { cancel(); <-done })

	fleet := newCountedFleet(t, "node-a", "node-b")
	e := &Engine{dataView: view}
	s := &stateLog{fleet: fleet}
	n, err := e.counted(t.Context(), s, e.domainLogReading)
	if err != nil {
		t.Fatalf("an unanswered presence view failed the count: %v", err)
	}
	if len(n) != 2 {
		t.Errorf("counted %v, want the register's two rows", n)
	}
	if others, err := e.recipients(t.Context(), s); err != nil || others != 2 {
		t.Errorf("there are %d node(s) to take a snapshot for (%v), want the register's two", others, err)
	}
}

// failingLister is a coordination store whose every listing and watch fails.
type failingLister struct{}

func (failingLister) ListLive(context.Context, coord.Class) ([]coord.Lease, error) {
	return nil, errors.New("coordination timed out")
}

func (failingLister) WatchLive(context.Context, coord.Class) (<-chan coord.LeaseWrite, error) {
	return nil, errors.New("coordination timed out")
}

// newCountedFleet is a fleet whose positions register holds a row for each node,
// naming the tracker's log.
func newCountedFleet(t *testing.T, nodes ...string) coord.Fleet {
	t.Helper()
	fleet := coordmem.NewFleet()
	for _, id := range nodes {
		if err := fleet.PutPositions(t.Context(), coord.NodePositions{
			NodeID: id, At: time.Now().UTC(),
			Domains: map[string]coord.DomainPosition{worklet.Domain{}.Name(): {Seq: 1}},
		}); err != nil {
			t.Fatalf("publish %s's row: %v", id, err)
		}
	}
	return fleet
}
