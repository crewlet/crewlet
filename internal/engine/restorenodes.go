package engine

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/crewlet/crewlet/internal/backup"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/kv"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
)

// WHICH NODES A RESTORED COMPANY KNOWS.
//
// A backup's records name every data node that its fleet had, and one comes off them by its removal alone. Until then the trim of every log
// waits for it: for what it has read, and for a snapshot on two of them, where a company on one node needs none. Where all data nodes are
// servers of one broker, one that the restore isn't onto can give neither, so it is left out, as though the company had never had it: nor
// does an agent that was on it wait for it, as it would where nobody is signed in for its model ([placement.Plan.Waits]). NOT REMOVED: that
// is somebody's word that its id is to stay out ([coord.NodeRemoval]), and a server that comes later may well be called what a lost one was.

// restoredNodes is what tells which of a backup's nodes the restored company has.
type restoredNodes struct {
	id  string // the node that restores
	was string // what it was called as the backup was taken

	// data is every data node that the restored company has. Nil is that nobody knows: beside a broker that somebody else runs
	// any of the others may start again.
	data []string
}

// nodesRestored is that of a restore of m onto b, together with there, the other servers of its cluster.
func nodesRestored(b *config.Bootstrap, m backup.Manifest, there []string) (restoredNodes, error) {
	id, err := config.ResolveNodeID(b, nil)
	if err != nil {
		return restoredNodes{}, fmt.Errorf("engine: %w", err)
	}
	r := restoredNodes{id: id, was: m.NodeID}
	if b.Stream.URL == "" && (!ontoCluster(b) || len(there) > 0) { // A dry run meets none of a cluster's others.
		r.data = append([]string{id}, there...)
	}
	return r, nil
}

// out reports whether the restored company doesn't have the node called node, which holds data or doesn't. ONE WITHOUT MAY COME BACK, as it has
// nothing of the company as it was. ONE THAT IS RESTORED UNDER ANOTHER NAME HAS NO OLD ONE: what stands under that is of the node it is now,
// and what stands under the new name is of another database, whose node is gone.
func (r restoredNodes) out(node string, data bool) bool {
	return data && r.data != nil && !slices.Contains(r.data, node) || r.id != r.was && (node == r.id || node == r.was)
}

// leftOut is every data node of m's fleet that is out, in order, but for what the restored one was called.
func (r restoredNodes) leftOut(m backup.Manifest) []string {
	nodes := slices.Clone(m.PositionsUnread)
	for _, row := range m.Positions {
		nodes = append(nodes, row.NodeID)
	}
	nodes = slices.DeleteFunc(nodes, func(node string) bool { return node == r.id || node == r.was || !r.out(node, true) })
	slices.Sort(nodes)
	return nodes
}

// restoreNodes makes the restored records say where every node of r stood before the backup's first copy ([backup.Manifest.Positions]),
// and nothing of the others, nor who was away then ([kv.FleetStore.ForgetNodes]), nor which agents were on one of them
// ([kv.ForgetPlacements]). NOBODY REMOVES THE NODE THAT RESTORES, though that had begun as the backup was taken: no log has evicted it by
// then ([sameNode]), so nothing else is to be undone. Another server of its cluster stays removed, and says how it comes back as it starts.
func restoreNodes(ctx context.Context, b *config.Bootstrap, broker *jetstream.Coordination, m backup.Manifest, r restoredNodes) error {
	fleet, err := openRestoredFleet(ctx, b, broker)
	if err != nil {
		return err
	}
	gone, err := fleet.ForgetNodes(ctx, r.out)
	if err != nil {
		return fmt.Errorf("engine: leave out the nodes that the restore isn't onto: %w", err)
	}
	of := coordinationStoresOf(b).fleet
	if err = kv.ForgetPlacements(ctx, broker.JetStream(), of.BucketPrefix, of.Clustered, func(node string) bool {
		return slices.Contains(gone, node) || r.out(node, false) // One that has no row holds no data.
	}); err != nil {
		return fmt.Errorf("engine: have no agent wait for a node that the restore isn't onto: %w", err)
	}
	rows, unread := maps.Clone(m.Positions), slices.Clone(m.PositionsUnread)
	maps.DeleteFunc(rows, func(_ string, row coord.NodePositions) bool { return r.out(row.NodeID, true) })
	unread = slices.DeleteFunc(unread, func(node string) bool { return r.out(node, true) })
	if _, err = fleet.RestorePositions(ctx, rows, unread); err != nil {
		return fmt.Errorf("engine: put back where every node stood: %w", err)
	}
	is, found, err := fleet.NodeRemoval(ctx, r.id)
	if err == nil && found {
		_, err = fleet.DropNodeRemoval(ctx, r.id, is.Version)
	}
	if err != nil {
		return fmt.Errorf("engine: take back the removal of %s, which the backup is restored onto: %w", r.id, err)
	}
	return nil
}
