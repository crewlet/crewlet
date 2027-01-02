package memory

import (
	"context"
	"errors"
	"maps"
	"slices"

	"github.com/crewlet/crewlet/internal/coord"
)

var errNoJoin = errors.New("coord/memory: a node's join needs its code's id")

// NodeJoins reads every join there is, by id.
func (f *Fleet) NodeJoins(context.Context) ([]coord.NodeJoin, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]coord.NodeJoin, 0, len(f.joins))
	for _, id := range slices.Sorted(maps.Keys(f.joins)) {
		out = append(out, f.joins[id].Clone())
	}
	return out, nil
}

// NodeJoin reads the one whose code has id.
func (f *Fleet) NodeJoin(_ context.Context, id string) (coord.NodeJoin, bool, error) {
	if id == "" {
		return coord.NodeJoin{}, false, errNoJoin
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	j, found := f.joins[id]
	return j.Clone(), found, nil
}

// SetNodeJoin writes one at the version it was read at.
func (f *Fleet) SetNodeJoin(_ context.Context, j coord.NodeJoin) (coord.NodeJoin, bool, error) {
	if err := j.Validate(); err != nil {
		return coord.NodeJoin{}, false, err
	}
	if err := holdRecord(coord.NodeJoinKey(j.ID), j, coord.SmallValueBytes); err != nil {
		return coord.NodeJoin{}, false, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if j.Version != f.joins[j.ID].Version {
		return coord.NodeJoin{}, false, nil
	}
	if f.joins == nil {
		f.joins = map[string]coord.NodeJoin{}
	}
	f.version++
	j = j.UTC().Clone()
	j.Version = f.version
	f.joins[j.ID] = j
	return j.Clone(), true, nil
}

// DropNodeJoin removes one at the version it was read at.
func (f *Fleet) DropNodeJoin(_ context.Context, id string, version uint64) (bool, error) {
	if id == "" {
		return false, errNoJoin
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if held, found := f.joins[id]; !found || version == 0 || held.Version != version {
		return false, nil
	}
	delete(f.joins, id)
	f.version++
	return true, nil
}
