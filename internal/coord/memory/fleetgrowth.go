package memory

import (
	"context"
	"maps"

	"github.com/crewlet/crewlet/internal/coord"
)

// FleetGrowth reads the last growth.
func (f *Fleet) FleetGrowth(context.Context) (coord.FleetGrowth, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return copyOfFleetGrowth(f.growth), f.growth.Version != 0, nil
}

// SetFleetGrowth writes it at the version it was read at.
func (f *Fleet) SetFleetGrowth(_ context.Context, g coord.FleetGrowth) (coord.FleetGrowth, bool, error) {
	if err := g.Validate(); err != nil {
		return coord.FleetGrowth{}, false, err
	}
	if err := holdRecord(coord.FleetGrowthKey(), g, coord.SmallValueBytes); err != nil {
		return coord.FleetGrowth{}, false, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if g.Version != f.growth.Version {
		return coord.FleetGrowth{}, false, nil
	}
	f.version++
	f.growth = copyOfFleetGrowth(g)
	f.growth.Version = f.version
	for w := range f.growWatchers {
		c := copyOfFleetGrowth(f.growth)
		w.push(coord.FleetGrowthUpdate{Growth: &c})
	}
	return copyOfFleetGrowth(f.growth), true, nil
}

// WatchFleetGrowth streams it, the marker, then every write, taken under the same lock as the registration, as
// [Fleet.WatchSeatPauses] does.
func (f *Fleet) WatchFleetGrowth(ctx context.Context) (<-chan coord.FleetGrowthUpdate, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var current []coord.FleetGrowthUpdate
	if f.growth.Version != 0 {
		c := copyOfFleetGrowth(f.growth)
		current = append(current, coord.FleetGrowthUpdate{Growth: &c})
	}
	w := newWatcher(append(current, coord.FleetGrowthUpdate{Current: true})...)
	if f.growWatchers == nil {
		f.growWatchers = map[*watcher[coord.FleetGrowthUpdate]]struct{}{}
	}
	f.growWatchers[w] = struct{}{}
	return w.serve(ctx, func() {
		f.mu.Lock()
		delete(f.growWatchers, w)
		f.mu.Unlock()
	}), nil
}

// copyOfFleetGrowth is g with servers and a map of its own, so that nobody changes what the twin keeps.
func copyOfFleetGrowth(g coord.FleetGrowth) coord.FleetGrowth {
	g = g.UTC()
	g.Extra = maps.Clone(g.Extra)
	return g
}
