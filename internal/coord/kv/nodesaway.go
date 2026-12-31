package kv

import (
	"context"

	"github.com/crewlet/crewlet/internal/coord"
)

// ---- nodes away ------------------------------------------------------------ //

// The fleet's one record of the nodes away, a positions-register class of its own
// (internal/coord's nodesaway.go), over [entryClass] with its one entry.

var nodesAwayClass = entryClass[coord.NodesAway]{
	name:   "the nodes away",
	filter: coord.DocumentFilter(coord.NodesAwayClass),
	key:    coord.NodesAwayEntryKey,
	entry:  coord.NodesAwayEntryOf,
	stored: func(a coord.NodesAway, _ string, version uint64) coord.NodesAway {
		a.Version = version
		return a
	},
}

// nodesAwayEntry is the class's one entry, as its key names it.
func nodesAwayEntry() string {
	entry, _ := coord.NodesAwayEntryOf(coord.NodesAwayKey())
	return entry
}

// NodesAway reads the nodes away, ALSO WHILE THEIR LEADER REFUSES IT ([getThoughRefused]): one whose
// list of streams stopped does until it restarts, and no node is told to restart without this
// record. An old answer lets nobody go, since a claim is written at the version it was read at.
func (f *FleetStore) NodesAway(ctx context.Context) (coord.NodesAway, error) {
	away, _, err := nodesAwayClass.readBy(ctx, f, nodesAwayEntry(), getThoughRefused)
	return away, err
}

// SetNodesAway writes the nodes away at the version they were read at.
func (f *FleetStore) SetNodesAway(ctx context.Context, a coord.NodesAway) (coord.NodesAway, bool, error) {
	if err := a.Validate(); err != nil {
		return coord.NodesAway{}, false, err
	}
	if a.Version == 0 {
		return nodesAwayClass.create(ctx, f, nodesAwayEntry(), a)
	}
	return nodesAwayClass.update(ctx, f, nodesAwayEntry(), a, a.Version)
}
