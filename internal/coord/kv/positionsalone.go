package kv

import (
	"context"
	"fmt"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/jsprovision"
)

// PositionsAlone is the positions' bucket for a process that runs no engine, out of all that an engine opens ([OpenFleet]): the
// nodes away, whom somebody removed, and the fleet's keys, by which it knows an order from one of the nodes.
type PositionsAlone struct{ fleet *FleetStore }

var (
	_ coord.NodesAwayRecords = (*PositionsAlone)(nil)
	_ coord.FleetKeyRecords  = (*PositionsAlone)(nil)
	_ coord.StoreClocks      = (*PositionsAlone)(nil)
)

// FindPositions finds the bucket where cfg has it kept. NONE IS MADE: how one is kept
// is decided by the first engine that opens it, so before that there is none to find.
func FindPositions(ctx context.Context, js jetstream.JetStream, cfg FleetConfig) (*PositionsAlone, error) {
	fleet, err := lookUpPositions(ctx, js, cfg)
	if err != nil {
		return nil, err
	}
	return &PositionsAlone{fleet}, nil
}

// lookUpPositions is the bucket as a store with nothing else in it.
func lookUpPositions(ctx context.Context, js jetstream.JetStream, cfg FleetConfig) (*FleetStore, error) {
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
func (r *PositionsAlone) NodesAway(ctx context.Context) (coord.NodesAway, error) {
	return r.fleet.NodesAway(ctx)
}

// SetNodesAway writes the nodes away at the version they were read at.
func (r *PositionsAlone) SetNodesAway(ctx context.Context, a coord.NodesAway) (coord.NodesAway, bool, error) {
	return r.fleet.SetNodesAway(ctx, a)
}

// NodeRemoval reads node's removal.
func (r *PositionsAlone) NodeRemoval(ctx context.Context, node string) (coord.NodeRemoval, bool, error) {
	return r.fleet.NodeRemoval(ctx, node)
}

// FleetKeys reads each of the fleet's keys.
func (r *PositionsAlone) FleetKeys(ctx context.Context) ([]coord.FleetKey, error) {
	return r.fleet.FleetKeys(ctx)
}

// CreateFleetKey writes one that isn't there.
func (r *PositionsAlone) CreateFleetKey(ctx context.Context, k coord.FleetKey) (coord.FleetKey, bool, error) {
	return r.fleet.CreateFleetKey(ctx, k)
}

// UpdateFleetKey writes one at the version it was read at.
func (r *PositionsAlone) UpdateFleetKey(ctx context.Context, k coord.FleetKey) (coord.FleetKey, bool, error) {
	return r.fleet.UpdateFleetKey(ctx, k)
}

// WatchFleetKeys streams every one, the marker, then the writes.
func (r *PositionsAlone) WatchFleetKeys(ctx context.Context) (<-chan coord.FleetKeyUpdate, error) {
	return r.fleet.WatchFleetKeys(ctx)
}

// StoreClock reads the clock of the one bucket this has ([coord.StoreClocks]).
func (r *PositionsAlone) StoreClock(ctx context.Context, bucket coord.BucketClock) (time.Time, error) {
	if bucket != coord.PositionsClock {
		return time.Time{}, fmt.Errorf("coord/kv: the positions are kept by the %q clock, and not %q",
			coord.PositionsClock, bucket)
	}
	return r.fleet.StoreClock(ctx, bucket)
}
