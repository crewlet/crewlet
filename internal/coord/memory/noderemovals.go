package memory

import (
	"context"
	"errors"
	"maps"
	"slices"

	"github.com/crewlet/crewlet/internal/coord"
)

// NodeRemovals reads every removal there is, by node.
func (f *Fleet) NodeRemovals(context.Context) ([]coord.NodeRemoval, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.sortedRemovalsLocked(), nil
}

func (f *Fleet) sortedRemovalsLocked() []coord.NodeRemoval {
	out := make([]coord.NodeRemoval, 0, len(f.removals))
	for _, node := range slices.Sorted(maps.Keys(f.removals)) {
		out = append(out, copyOfRemoval(f.removals[node]))
	}
	return out
}

// NodeRemoval reads node's.
func (f *Fleet) NodeRemoval(_ context.Context, node string) (coord.NodeRemoval, bool, error) {
	if node == "" {
		return coord.NodeRemoval{}, false, errors.New("coord/memory: a node's removal needs the node")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	r, found := f.removals[node]
	return copyOfRemoval(r), found, nil
}

// SetNodeRemoval writes a node's at the version it was read at.
func (f *Fleet) SetNodeRemoval(_ context.Context, r coord.NodeRemoval) (coord.NodeRemoval, bool, error) {
	if err := r.Validate(); err != nil {
		return coord.NodeRemoval{}, false, err
	}
	if err := holdRecord(coord.NodeRemovalKey(r.Node), r, coord.SmallValueBytes); err != nil {
		return coord.NodeRemoval{}, false, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Version != f.removals[r.Node].Version {
		return coord.NodeRemoval{}, false, nil
	}
	if f.removals == nil {
		f.removals = map[string]coord.NodeRemoval{}
	}
	f.version++
	r = copyOfRemoval(r.UTC())
	r.Version, r.StoredAt = f.version, stamp[coord.InPositions](f)
	f.removals[r.Node] = r
	for w := range f.removalWatchers {
		c := copyOfRemoval(r)
		w.push(coord.NodeRemovalUpdate{Node: r.Node, Removal: &c})
	}
	r = copyOfRemoval(r)
	r.StoredAt = coord.Stored[coord.InPositions]{} // Only a read has it.
	return r, true, nil
}

// DropNodeRemoval takes node's back at the version it was read at.
func (f *Fleet) DropNodeRemoval(_ context.Context, node string, version uint64) (bool, error) {
	if node == "" {
		return false, errors.New("coord/memory: a node's removal needs the node")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if held, found := f.removals[node]; !found || version == 0 || held.Version != version {
		return false, nil
	}
	delete(f.removals, node)
	f.version++
	for w := range f.removalWatchers {
		w.push(coord.NodeRemovalUpdate{Node: node})
	}
	return true, nil
}

// WatchNodeRemovals streams every removal, the marker, then each change, taken under the same lock as the
// registration, as [Fleet.WatchSeatPauses] does.
func (f *Fleet) WatchNodeRemovals(ctx context.Context) (<-chan coord.NodeRemovalUpdate, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var current []coord.NodeRemovalUpdate
	for _, r := range f.sortedRemovalsLocked() {
		current = append(current, coord.NodeRemovalUpdate{Node: r.Node, Removal: &r})
	}
	w := newWatcher(append(current, coord.NodeRemovalUpdate{Current: true})...)
	if f.removalWatchers == nil {
		f.removalWatchers = map[*watcher[coord.NodeRemovalUpdate]]struct{}{}
	}
	f.removalWatchers[w] = struct{}{}
	return w.serve(ctx, func() {
		f.mu.Lock()
		delete(f.removalWatchers, w)
		f.mu.Unlock()
	}), nil
}

// copyOfRemoval is r with a map of its own, so that nobody changes what the twin keeps.
func copyOfRemoval(r coord.NodeRemoval) coord.NodeRemoval {
	r.Extra = maps.Clone(r.Extra)
	return r
}
