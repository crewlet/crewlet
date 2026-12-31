package kv

import (
	"context"
	"errors"
	"maps"
	"reflect"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
)

// A PROCESS THAT RUNS NO ENGINE READS AND WRITES THE RECORDS THE ENGINES HAVE, by their store's clock,
// and opens nothing for it: a bucket made here would be one that no engine decided on.
//
// Mutation: open the fleet's store in place of finding the one bucket, or keep a record apart.
func TestThePositionsAreFoundAndNeverMade(t *testing.T) {
	t.Parallel()
	ctx, js := t.Context(), jsOf(embeddedNATS(t))
	streams := func() map[string]time.Duration {
		out := map[string]time.Duration{}
		for info := range js.ListStreams(ctx).Info() {
			out[info.Config.Name] = info.Config.MaxAge
		}
		return out
	}
	const prefix = "away-alone"
	var cfg FleetConfig
	fleet := openFleetOf(t, js, prefix, func(c *FleetConfig) { cfg = *c })

	elsewhere := cfg
	elsewhere.BucketPrefix = "nobody"
	before := streams()
	if _, err := FindPositions(ctx, js, elsewhere); !errors.Is(err, jetstream.ErrBucketNotFound) {
		t.Errorf("where no engine has opened a store there is %v, want no bucket", err)
	}
	alone, err := FindPositions(ctx, js, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if after := streams(); !maps.Equal(before, after) {
		t.Errorf("finding the bucket changed the broker's streams from %v to %v", before, after)
	}

	theirs := coord.NodeAway{Node: "node-a", Boot: "a:1", Reason: coord.AwayDrain, State: coord.AwayDraining,
		Until: fleettime.New(time.Now, nil).DeadlineIn(time.Minute)}
	if _, ok, err := fleet.SetNodesAway(ctx, coord.NodesAway{Nodes: []coord.NodeAway{theirs}}); err != nil || !ok {
		t.Fatalf("SetNodesAway by an engine = (%v, %v)", ok, err)
	}
	away, err := alone.NodesAway(ctx)
	if err != nil || len(away.Nodes) != 1 || away.Nodes[0].Node != "node-a" {
		t.Fatalf("beside no engine the record reads as %+v, %v; want what an engine wrote", away, err)
	}
	ours := theirs
	ours.Node, ours.Boot = "node-b", "b:1"
	away.Nodes = append(away.Nodes, ours)
	if _, ok, err := alone.SetNodesAway(ctx, away); err != nil || !ok {
		t.Fatalf("SetNodesAway beside no engine = (%v, %v)", ok, err)
	}
	if away, err = fleet.NodesAway(ctx); err != nil || len(away.Nodes) != 2 {
		t.Errorf("an engine reads %+v, %v; want both nodes", away, err)
	}

	gone := coord.NodeRemoval{Node: "node-b", By: "ada", ByKind: iam.ActorHuman, OperatorID: "op-1", At: time.Now().UTC(), OpID: "node-remove-1",
		Step: coord.RemovalMoves, Since: fleettime.New(time.Now, nil).Started()}
	if _, ok, err := fleet.SetNodeRemoval(ctx, gone); err != nil || !ok {
		t.Fatalf("SetNodeRemoval by an engine = (%v, %v)", ok, err)
	}
	for node, want := range map[string]bool{"node-a": false, "node-b": true} {
		if is, found, err := alone.NodeRemoval(ctx, node); err != nil || found != want || found && is.OpID != gone.OpID {
			t.Errorf("beside no engine the removal of %s reads as %+v, %v (%v); want one: %v", node, is, found, err, want)
		}
	}

	at := fleettime.New(nil, nil).Started()
	key := coord.FleetKey{ID: "0a1b2c3d4e5f", Rank: 1, MadeAt: at, By: "node-a", Sealed: []string{"sealed"}}
	made, ok, err := fleet.CreateFleetKey(ctx, key)
	if err != nil || !ok {
		t.Fatalf("CreateFleetKey by an engine = (%v, %v)", ok, err)
	}
	keys, err := alone.FleetKeys(ctx)
	if err != nil || len(keys) != 1 || !reflect.DeepEqual(keys[0], made) {
		t.Fatalf("beside no engine the fleet's keys read as %+v, %v; want %+v", keys, err, made)
	}
	watch, stop := context.WithCancel(ctx)
	defer stop()
	updates, err := alone.WatchFleetKeys(watch)
	if err != nil {
		t.Fatal(err)
	}
	if first, marker := <-updates, <-updates; first.Name != key.ID || !marker.Current {
		t.Errorf("beside no engine the watch begins with %+v and %+v, want the key and the marker", first, marker)
	}
	made.Sealed = append(made.Sealed, "sealed again")
	if _, ok, err := alone.UpdateFleetKey(ctx, made); err != nil || !ok {
		t.Fatalf("UpdateFleetKey beside no engine = (%v, %v)", ok, err)
	}
	if u := <-updates; u.Key == nil || len(u.Key.Sealed) != 2 {
		t.Errorf("beside no engine the watch goes on with %+v, want the key sealed again", u)
	}
	key.Use, key.UsedSince, key.Store = 1, at, "5107e5107e51"
	if _, ok, err := alone.CreateFleetKey(ctx, key); err != nil || !ok {
		t.Fatalf("CreateFleetKey beside no engine = (%v, %v)", ok, err)
	}
	if keys, err = fleet.FleetKeys(ctx); err != nil || len(keys) != 2 {
		t.Errorf("an engine reads the fleet's keys as %+v, %v; want the key and its use", keys, err)
	}

	if _, err := alone.StoreClock(ctx, coord.PositionsClock); err != nil {
		t.Errorf("the clock of the bucket: %v", err)
	}
	if _, err := alone.StoreClock(ctx, coord.ClaimsClock); err == nil {
		t.Error("it answers a clock of a bucket it hasn't found")
	}
}
