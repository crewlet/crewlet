package memory

import (
	"context"
	"slices"

	"github.com/crewlet/crewlet/internal/coord"
)

// NodesAway reads the nodes away.
func (f *Fleet) NodesAway(context.Context) (coord.NodesAway, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return copyOfAway(f.nodesAway), nil
}

// SetNodesAway writes the nodes away at the version they were read at.
func (f *Fleet) SetNodesAway(_ context.Context, a coord.NodesAway) (coord.NodesAway, bool, error) {
	if err := a.Validate(); err != nil {
		return coord.NodesAway{}, false, err
	}
	if err := holdRecord(coord.NodesAwayKey(), a, coord.MaxNodesAwayBytes); err != nil {
		return coord.NodesAway{}, false, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if a.Version != f.nodesAway.Version {
		return coord.NodesAway{}, false, nil
	}
	f.version++
	a = copyOfAway(a)
	a.Version = f.version
	f.nodesAway = a
	return copyOfAway(a), true, nil
}

// copyOfAway keeps a caller's entries apart from the store's.
func copyOfAway(a coord.NodesAway) coord.NodesAway {
	a.Nodes = slices.Clone(a.Nodes)
	return a
}
