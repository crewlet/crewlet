package engine

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/backup"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/kv"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/seat"
	"github.com/crewlet/crewlet/internal/statelog"
)

// A RESTORED COMPANY HAS THE NODES THAT CAN BE THERE: with data, on servers with a broker of their own, those that the restore is onto; beside
// somebody else's, everybody, since each may start again; and wherever it is each one without data. A node that is restored under another name has
// no old one, and what the new one stood for before is gone with the node that had it.
//
// Mutations: leave nobody out; leave the others out beside an external broker, or as a dry run meets nobody; leave one without data out; keep the
// old name, or what the new one stood for; name the node that restores among them, or none whose row can't be read.
func TestARestoredCompanyHasTheNodesThatCanBeThere(t *testing.T) {
	t.Parallel()
	const cluster, external = "acme", "nats://broker.example:4222"
	rows := map[string]coord.NodePositions{}
	for _, node := range []string{"node-0", "node-1", "node-2"} {
		rows[coord.PositionKey(node)] = coord.NodePositions{NodeID: node}
	}
	taken := backup.Manifest{NodeID: "node-0", Positions: rows, PositionsUnread: []string{"node-3"}}
	every := []string{"node-0", "node-1", "node-2", "node-3", "node-9"}
	for name, tc := range map[string]struct {
		onto, cluster, url string
		there              []string
		out, says          []string // of every
	}{
		"one server":                         {onto: "node-0", out: every[1:], says: every[1:4]},
		"one server, renamed":                {onto: "node-9", out: every, says: every[1:4]},
		"one server, by the name of another": {onto: "node-2", out: every, says: []string{"node-1", "node-3"}},
		"three servers": {onto: "node-0", cluster: cluster, there: []string{"node-2", "node-9"},
			out: []string{"node-1", "node-3"}, says: []string{"node-1", "node-3"}},
		"a dry run on three, which meets nobody":    {onto: "node-0", cluster: cluster},
		"an external broker":                        {onto: "node-0", url: external},
		"an external broker, renamed":               {onto: "node-9", url: external, out: []string{"node-0", "node-9"}},
		"an external broker, by another one's name": {onto: "node-2", url: external, out: []string{"node-0", "node-2"}},
	} {
		b := testBootstrap(t)
		b.Node.ID, b.Stream.Cluster.Name, b.Stream.URL = tc.onto, tc.cluster, tc.url
		r, err := nodesRestored(&b, taken, tc.there)
		if err != nil {
			t.Fatal(err)
		}
		out := slices.DeleteFunc(slices.Clone(every), func(node string) bool { return !r.out(node, true) })
		for _, node := range every {
			if renamed := tc.onto != taken.NodeID && (node == tc.onto || node == taken.NodeID); r.out(node, false) != renamed {
				t.Errorf("%s: %s, if it holds no data, is out: %t, want %t", name, node, !renamed, renamed)
			}
		}
		if says := r.leftOut(taken); !slices.Equal(out, tc.out) || !slices.Equal(says, tc.says) {
			t.Errorf("%s: %q are out and it says %q, want %q and %q", name, out, says, tc.out, tc.says)
		}
	}
}

// seatWasOn has node give up the agent called handle, so that its lease last names that node.
func seatWasOn(t *testing.T, e *Engine, handle, node string) {
	t.Helper()
	at := coord.ClassSeat.Resource(handle)
	was, _, err := e.backends.Coord.TryAcquire(t.Context(), at, coord.AcquireOptions{Owner: node + ":1", Preferred: node,
		TTL: seat.SeatLeaseTTL, Ungated: true})
	if err != nil || was == nil {
		t.Fatalf("give %s to %s: %v", handle, node, err)
	}
	if _, err = e.backends.Coord.Release(t.Context(), at, was.Owner, was.Epoch); err != nil {
		t.Fatal(err)
	}
}

// WHAT A LOST SERVER LEFT IN THE RECORDS ISN'T RESTORED ONTO A SERVER ALONE, whose trim would wait for it for good, as would an agent that was
// on it and that nobody is signed in for. One without data comes back as it is, and its agents wait for it. NOBODY REMOVES THE SERVER
// THAT THE BACKUP IS RESTORED ONTO, though somebody had asked for that before.
//
// Mutations: restore every row; leave the removal; leave the agents where they were, or take each from where it was.
func TestARestoreOntoOneServerWaitsForNoOther(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	e := mixedNode(t)
	fleet := e.backends.Fleet
	lost := coord.NodePositions{NodeID: "lost-node", Domains: map[string]coord.DomainPosition{"iam": {Seq: 1}}}
	if err := fleet.PutPositions(ctx, lost); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := fleet.SetNodeRemoval(ctx, coord.NodeRemoval{Node: e.Node().ID(), By: "ada", ByKind: iam.ActorHuman, OperatorID: "op-1",
		At: time.Now().UTC(), OpID: "node-remove-1", Step: coord.RemovalMoves, Since: clockHere().Started()}); err != nil || !ok {
		t.Fatalf("SetNodeRemoval = (%v, %v)", ok, err)
	}
	seatWasOn(t, e, "lost", "lost-node")
	seatWasOn(t, e, "kept", "node-without-data")
	dir, m := backUp(t, e)
	if _, had := m.Positions[coord.PositionKey("lost-node")]; !had {
		t.Fatalf("the premise: the backup has no row of the lost node in %+v", m.Positions)
	}
	boot := *e.boot
	e.Stop(context.Background())

	target := restoreTarget(t, boot)
	report, err := Restore(ctx, target, RestoreOptions{From: dir})
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	if !slices.Equal(report.LeftOut, []string{"lost-node"}) {
		t.Errorf("it says that %q are left out, want the lost node", report.LeftOut)
	}
	restored, _ := bootNode(t, target, directoryConfig(t))
	rows, unread, err := restored.backends.Fleet.ReadablePositions(ctx)
	if err != nil || len(rows) != 1 || rows[0].NodeID != boot.Node.ID || len(unread) > 0 {
		t.Errorf("the register has %+v, and %q can't be read (%v): want the restored node's row alone", rows, unread, err)
	}
	last, err := restored.backends.Coord.PreferredNodes(ctx, coord.ClassSeat)
	if lost, on := last[coord.ClassSeat.Resource("lost")]; err != nil || on || last[coord.ClassSeat.Resource("kept")] != "node-without-data" {
		t.Errorf("the agents were on %v (%v), want none on %s, and that of the node without data on it", last, err, cmp.Or(lost, "the lost one"))
	}
	if is, found, err := restored.backends.Fleet.NodeRemoval(ctx, boot.Node.ID); err != nil || found {
		t.Errorf("the restored node is still being removed: %+v (%v)", is, err)
	}
}

// BESIDE A BROKER THAT SOMEBODY ELSE RUNS THE OTHERS MAY START AGAIN, so their records are restored, and only what the restored node was called goes.
// But none is away by what it said as the backup was taken, for which the next restore would wait. And an agent waits for the one it was on, as long
// as that isn't what the restored node was called, nor what it is called now.
//
// Mutations: leave the others out here too; restore who was away; leave the agents of the old name, or of the new one.
func TestARestoreOntoAnExternalBrokerKeepsTheOthers(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	e := mixedNode(t)
	other := coord.NodePositions{NodeID: "other-node", Domains: map[string]coord.DomainPosition{"iam": {Seq: 1}}}
	if err := e.backends.Fleet.PutPositions(ctx, other); err != nil {
		t.Fatal(err)
	}
	writesAway(ctx, t, e.backends.Fleet, isAway("other-node", coord.AwayDrained))
	seatWasOn(t, e, "theirs", "other-node")
	seatWasOn(t, e, "ours", e.Node().ID())
	seatWasOn(t, e, "before", "renamed-node") // Which had that name then, and no data.
	dir, _ := backUp(t, e)
	target := externalTarget(t, *e.boot)
	e.Stop(context.Background())

	target.Node.ID = "renamed-node"
	report, err := Restore(ctx, target, RestoreOptions{From: dir, RenameNode: true})
	if err != nil || len(report.LeftOut) > 0 {
		t.Fatalf("restore onto the external broker: %v, leaving out %q", err, report.LeftOut)
	}
	broker, err := openRestoreBroker(ctx, target, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(broker.Close)
	fleet, err := openRestoredFleet(ctx, target, broker)
	if err != nil {
		t.Fatal(err)
	}
	if rows, _, err := fleet.ReadablePositions(ctx); err != nil || len(rows) != 1 || rows[0].NodeID != "other-node" {
		t.Errorf("the register has %+v (%v), want the other node's row, and none of what the restored one was called", rows, err)
	}
	of, on := coordinationStoresOf(target).fleet, map[string]bool{}
	if err := kv.ForgetPlacements(ctx, broker.JetStream(), of.BucketPrefix, of.Clustered, func(node string) bool {
		on[node] = true // It is only asked who there is.
		return false
	}); err != nil || !maps.Equal(on, map[string]bool{"other-node": true}) {
		t.Errorf("the agents were on %v (%v), want the other node alone", on, err)
	}
	if _, err := Restore(ctx, target, RestoreOptions{From: dir, RenameNode: true, DryRun: true}); !errors.Is(err, ErrNotEmpty) {
		t.Errorf("another restore onto it: %v, want ErrNotEmpty", err)
	}
}

// NO BACKUP IS RESTORED UNDER AN ID THAT THE COMPANY'S LOGS HAVE EVICTED, as they do with a server that is removed: each drops what a node under it
// writes, and on a server alone nobody could have it back. It is refused with nothing written, and goes onto the same node under another id.
//
// Mutations: name nobody in the manifest; ask it of a node that isn't renamed alone.
func TestNoBackupIsRestoredUnderAnIDThatTheLogsEvicted(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	e := mixedNode(t)
	if res, err := e.NodeGate().Evict(ctx, GateRequest{Node: "removed-node", OpID: statelog.NewOpID(time.Now(), "out"), By: gateOperator,
		Force: true}); err != nil || !res.Complete() {
		t.Fatalf("evict an absent node = %+v, %v, want every log to hold it", res, err)
	}
	dir, m := backUp(t, e)
	if !slices.Equal(m.Evicted, []string{"removed-node"}) {
		t.Fatalf("the manifest names %q as evicted, want removed-node", m.Evicted)
	}
	target := restoreTarget(t, *e.boot)
	e.Stop(context.Background())
	target.Node.ID = "removed-node"
	if _, err := Restore(ctx, target, RestoreOptions{From: dir, RenameNode: true}); !errors.Is(err, ErrRestoreTarget) ||
		!strings.Contains(err.Error(), "Set node.id to another one") {
		t.Errorf("under an evicted id: %v, want it refused, and to set another", err)
	}
	if left := storesHeld(target, m); len(left) > 0 {
		t.Errorf("the restore that was refused left %q on the node", left)
	}
	target.Node.ID = "new-node"
	if err := sameNode(target, m, true); err != nil {
		t.Errorf("under an id of its own: %v, want nothing against it", err)
	}
	m.NodeID = "removed-node" // As though it had been taken on that node.
	target.Node.ID = "removed-node"
	if err := sameNode(target, m, false); !errors.Is(err, ErrRestoreTarget) {
		t.Errorf("onto the evicted node itself: %v, want ErrRestoreTarget", err)
	}
}
