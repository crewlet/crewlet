package kv

import (
	"context"

	"github.com/crewlet/crewlet/internal/coord"
)

// ---- the machines that may become nodes -------------------------------------- //

// The records of internal/coord's nodejoin.go, a positions-register class over [entryClass], by the code's id.

var nodeJoinClass = entryClass[coord.NodeJoin]{
	name:   "the joins",
	filter: coord.DocumentFilter(coord.NodeJoinClass),
	key:    coord.NodeJoinKey,
	entry:  coord.NodeJoinID,
	stored: func(j coord.NodeJoin, id string, version uint64) coord.NodeJoin {
		j = j.UTC()
		j.ID, j.Version = id, version
		return j
	},
}

// NodeJoins reads every join there is, by id.
func (f *FleetStore) NodeJoins(ctx context.Context) ([]coord.NodeJoin, error) {
	return nodeJoinClass.list(ctx, f)
}

// NodeJoin reads the one whose code has id.
func (f *FleetStore) NodeJoin(ctx context.Context, id string) (coord.NodeJoin, bool, error) {
	return nodeJoinClass.read(ctx, f, id)
}

// SetNodeJoin writes one at the version it was read at.
func (f *FleetStore) SetNodeJoin(ctx context.Context, j coord.NodeJoin) (coord.NodeJoin, bool, error) {
	if err := j.Validate(); err != nil {
		return coord.NodeJoin{}, false, err
	}
	if j.Version == 0 {
		return nodeJoinClass.create(ctx, f, j.ID, j)
	}
	return nodeJoinClass.update(ctx, f, j.ID, j, j.Version)
}

// DropNodeJoin removes one at the version it was read at.
func (f *FleetStore) DropNodeJoin(ctx context.Context, id string, version uint64) (bool, error) {
	return nodeJoinClass.remove(ctx, f, id, version)
}
