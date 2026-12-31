package kv

import (
	"context"
	"errors"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/coord"
)

// ---- the nodes that were removed -------------------------------------------- //

// The records of internal/coord's noderemoval.go, a positions-register class over [entryClass], by node.

var nodeRemovalClass = entryClass[coord.NodeRemoval]{
	name:   "the removed nodes",
	filter: coord.DocumentFilter(coord.NodeRemovalClass),
	key:    coord.NodeRemovalKey,
	entry:  coord.NodeRemovalNode,
	stored: func(r coord.NodeRemoval, node string, version uint64) coord.NodeRemoval {
		r = r.UTC()
		r.Node, r.Version, r.StoredAt = node, version, coord.Stored[coord.InPositions]{}
		return r
	},
	took: func(r coord.NodeRemoval, at coord.Stored[coord.InPositions]) coord.NodeRemoval {
		r.StoredAt = at
		return r
	},
}

// NodeRemovals reads every removal there is, by node.
func (f *FleetStore) NodeRemovals(ctx context.Context) ([]coord.NodeRemoval, error) {
	return nodeRemovalClass.list(ctx, f)
}

// NodeRemoval reads node's.
func (f *FleetStore) NodeRemoval(ctx context.Context, node string) (coord.NodeRemoval, bool, error) {
	return nodeRemovalClass.read(ctx, f, node)
}

// FindNodeRemoval reads node's for that node as it starts, which has opened none of its stores yet and is not to
// where it was removed. NO BUCKET IS MADE: where there is none, nobody has removed anything.
func FindNodeRemoval(ctx context.Context, js jetstream.JetStream, cfg FleetConfig, node string) (coord.NodeRemoval,
	bool, error) {

	fleet, err := lookUpPositions(ctx, js, cfg)
	if errors.Is(err, jetstream.ErrBucketNotFound) {
		return coord.NodeRemoval{}, false, nil
	}
	if err != nil {
		return coord.NodeRemoval{}, false, err
	}
	return fleet.NodeRemoval(ctx, node)
}

// SetNodeRemoval writes a node's at the version it was read at.
func (f *FleetStore) SetNodeRemoval(ctx context.Context, r coord.NodeRemoval) (coord.NodeRemoval, bool, error) {
	if err := r.Validate(); err != nil {
		return coord.NodeRemoval{}, false, err
	}
	if r.Version == 0 {
		return nodeRemovalClass.create(ctx, f, r.Node, r)
	}
	return nodeRemovalClass.update(ctx, f, r.Node, r, r.Version)
}

// DropNodeRemoval takes node's back at the version it was read at.
func (f *FleetStore) DropNodeRemoval(ctx context.Context, node string, version uint64) (bool, error) {
	return nodeRemovalClass.remove(ctx, f, node, version)
}

// WatchNodeRemovals streams every removal, the marker, then each change.
func (f *FleetStore) WatchNodeRemovals(ctx context.Context) (<-chan coord.NodeRemovalUpdate, error) {
	return watchEntries(ctx, f, nodeRemovalClass,
		func(v *coord.NodeRemoval, node string, current bool) coord.NodeRemovalUpdate {
			return coord.NodeRemovalUpdate{Node: node, Removal: v, Current: current}
		})
}
