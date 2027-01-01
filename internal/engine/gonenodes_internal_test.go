package engine

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/advisor"
	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/raftpeer"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/worklet"
)

// A NODE IS GONE WHERE NONE OF IT IS THERE, and told with how many logs still count it: for
// how long is the register's to say, never the instant the node wrote in its row; an eviction
// is taken off as it lands, and the logs that carry none with the last of them. One that runs
// without the estate is there. An eviction nobody can read is an error, never a node somebody
// has already evicted.
//
// Mutations: age the row by its own instant; leave the presence out; count a log whose
// eviction landed, or stop counting the two that carry none at the first; answer nobody
// where the evictions are unread.
func TestAGoneNodeIsToldWithTheLogsThatStillCountIt(t *testing.T) {
	t.Parallel()
	e, _ := aRunningNode(t)
	quietRetention(t, e)
	const away, moved = "node-away", "node-moved"
	for _, id := range []string{away, moved} {
		row := coord.NodePositions{NodeID: id, At: time.Now().UTC().Add(-48 * time.Hour),
			Domains: map[string]coord.DomainPosition{}}
		// AT THIS NODE'S OWN GENERATION: one ahead of it reads as a peer that re-anchored
		// the log, over which this node stops applying it.
		for _, running := range e.core.Load().log.running() {
			at := running.runner.Committed()
			row.Domains[running.domain.Name()] = coord.DomainPosition{Generation: at.Generation, Seq: at.Seq,
				AppliedThrough: at.Seq, StreamCreatedAt: running.runner.KeyedTo()}
		}
		if err := e.backends.Fleet.PutPositions(t.Context(), row); err != nil {
			t.Fatalf("publish %s's row: %v", id, err)
		}
	}
	runs := placement.NodeProfile{ID: moved, Roles: placement.Roles(placement.RoleSeats), Broker: placement.BrokerLeaf}
	if lease, _, err := e.backends.Coord.TryAcquire(t.Context(), coord.NodeResource(moved),
		coord.AcquireOptions{Owner: moved + ":1", TTL: standInLease, Meta: runs.Meta()}); err != nil || lease == nil {
		t.Fatalf("hold %s's presence: %v, %v", moved, lease, err)
	}
	gone := func(when string, logs int) {
		t.Helper()
		got, err := e.GoneNodes(t.Context())
		if err != nil {
			t.Fatalf("%s: %v", when, err)
		}
		if len(got) != 1 || got[0].Node != away || got[0].Logs != logs || got[0].Member {
			t.Fatalf("%s: %+v are gone, want %s alone, counted by %d logs and no broker", when, got, away, logs)
		}
		if got[0].Silent >= time.Hour {
			t.Errorf("%s: %s has been silent for %s by its own clock, not the register's", when, away, got[0].Silent)
		}
	}
	every := len(registeredNames())
	gone("before any eviction", every)
	mustApply(t, e, "evict the node on the tracker's log alone", func() (worklet.WriteResult, error) {
		return e.native.Load().writer.EvictNode(t.Context(), statelog.NewOpID(time.Now(), "evict-one"), away)
	})
	gone("evicted on one log", every-1)
	res, err := e.core.Load().gate.Evict(t.Context(), GateRequest{
		Node: away, OpID: statelog.NewOpID(time.Now(), "evict"), By: gateOperator})
	if err != nil || !res.Complete() {
		t.Fatalf("evict %s: %v (%+v)", away, err, res)
	}
	for _, running := range identityLogs(t, e.core.Load().log) {
		waitApplied(t, running)
	}
	gone("evicted on every log, inside the fence window", 0)

	blind := &Engine{id: e.id, incarnation: e.incarnation, profile: e.profile, backends: &Backends{
		Fleet: e.backends.Fleet, Coord: e.backends.Coord, broker: e.backends.broker}}
	if got, err := blind.GoneNodes(t.Context()); err == nil {
		t.Errorf("with the evictions unread the node answers %+v, want an error", got)
	}
}

// A GONE NODE IS TOLD WITH THE VOTE THE BROKER STILL COUNTS, after every log has let go of
// it too, and one that nothing counts as counted by nothing: left out, a node that was evicted
// would read as one that is back. A group nobody could read is an error: read as no vote, a
// removal half made would look finished. One that somebody removed is its removal's to see to,
// until they have it back, and nobody is told of any where the removals can't be read.
//
// Mutations: go by the logs alone; leave out one that nothing counts; pass over the unread
// group, or over unread removals; tell of one that was removed, or of none that comes back.
func TestAGoneNodeIsToldWithTheVoteTheBrokerStillCounts(t *testing.T) {
	t.Parallel()
	fleet := newBrokerFleet(t)
	a := fleet.node(t, member("node-a", placement.RoleData),
		&fakeMember{group: nameless(groupOf("node-a", "node-b", "node-c", "node-d"), "node-d")})
	fleet.present(t, member("node-b", placement.RoleData))
	view, err := a.FleetBroker().List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	var rows []coord.NodePositions
	for i, id := range []string{"node-e", "node-d", "node-c", "node-b", "node-a", "node-f", "node-g"} {
		rows = append(rows, coord.NodePositions{NodeID: id, At: now,
			StoredAt: coord.StoredOn[coord.InPositions](now.Add(-time.Duration(i+1) * time.Hour))})
	}
	want := []advisor.GoneNode{{Node: "node-c", Silent: 3 * time.Hour, Logs: 14, Member: true},
		{Node: "node-d", Silent: 2 * time.Hour, Member: true}, {Node: "node-e", Silent: time.Hour}, {Node: "node-g", Silent: 7 * time.Hour, Logs: 14}}
	removals := []coord.NodeRemoval{{Node: "node-f", Step: coord.RemovalLeaves}, {Node: "node-g", Step: coord.RemovalReturns}}
	if got := goneNodesOf(rows, coord.StoreNowOn[coord.InPositions](now),
		map[string]int{"node-a": 14, "node-b": 14, "node-c": 14, "node-f": 14, "node-g": 14}, view, removals); !reflect.DeepEqual(got, want) {
		t.Errorf("%+v are gone, want %+v", got, want)
	}

	unread := newBrokerFleet(t).node(t, member("node-a", placement.RoleData),
		&fakeMember{groupOK: errors.New("the raft group is wedged")})
	unread.backends.Fleet = coordmem.NewFleet()
	if got, err := unread.GoneNodes(t.Context()); err == nil || !strings.Contains(err.Error(), "wedged") {
		t.Errorf("with the group unread the node answers %+v (%v), want the group's own error", got, err)
	}
	if slices.ContainsFunc(want, func(n advisor.GoneNode) bool { return n.Member != view.Group.Counts(raftpeer.IDOf(n.Node)) }) {
		t.Error("the premise: the group counts both nodes, and no third")
	}
}
