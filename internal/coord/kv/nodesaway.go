package kv

import (
	"context"
	"fmt"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/jsprovision"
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

// NodesAwayAlone is the record for a process that runs no engine: the one bucket it is
// kept in, out of all that an engine opens ([OpenFleet]), which says too whom somebody removed.
type NodesAwayAlone struct{ fleet *FleetStore }

var (
	_ coord.NodesAwayRecords = (*NodesAwayAlone)(nil)
	_ coord.StoreClocks      = (*NodesAwayAlone)(nil)
)

// FindNodesAway finds the record where cfg has it kept. NO BUCKET IS MADE: how one is kept
// is decided by the first engine that opens it, so before that there is none to find.
func FindNodesAway(ctx context.Context, js jetstream.JetStream, cfg FleetConfig) (*NodesAwayAlone, error) {
	fleet, err := findPositions(ctx, js, cfg)
	if err != nil {
		return nil, err
	}
	return &NodesAwayAlone{fleet}, nil
}

// findPositions finds the positions' bucket where cfg has it kept, as a store with nothing else in it.
func findPositions(ctx context.Context, js jetstream.JetStream, cfg FleetConfig) (*FleetStore, error) {
	if js == nil {
		return nil, errNoJetStream
	}
	if err := cfg.normalize(); err != nil {
		return nil, err
	}
	name := cfg.BucketPrefix + positionsSuffix
	found, err := jsprovision.LookupBucket(ctx, js, name)
	if err != nil {
		return nil, fmt.Errorf("coord/kv: look up %s: %w", name, err)
	}
	return &FleetStore{js: js, reach: cfg.Reach, now: time.Now,
		positions: settled(js, found, cfg.Reach, cfg.Clustered, positionsHolding)}, nil
}

// NodesAway reads the nodes away.
func (r *NodesAwayAlone) NodesAway(ctx context.Context) (coord.NodesAway, error) {
	return r.fleet.NodesAway(ctx)
}

// SetNodesAway writes the nodes away at the version they were read at.
func (r *NodesAwayAlone) SetNodesAway(ctx context.Context, a coord.NodesAway) (coord.NodesAway, bool, error) {
	return r.fleet.SetNodesAway(ctx, a)
}

// NodeRemoval reads node's removal.
func (r *NodesAwayAlone) NodeRemoval(ctx context.Context, node string) (coord.NodeRemoval, bool, error) {
	return r.fleet.NodeRemoval(ctx, node)
}

// StoreClock reads the clock of the one bucket this has ([coord.StoreClocks]).
func (r *NodesAwayAlone) StoreClock(ctx context.Context, bucket coord.BucketClock) (time.Time, error) {
	if bucket != coord.PositionsClock {
		return time.Time{}, fmt.Errorf("coord/kv: the nodes away are kept by the %q clock, and not %q",
			coord.PositionsClock, bucket)
	}
	return r.fleet.StoreClock(ctx, bucket)
}
