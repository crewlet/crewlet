package kv

import (
	"errors"
	"maps"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
)

// A PROCESS THAT RUNS NO ENGINE WRITES THE ONE RECORD THE ENGINES HAVE, by its store's clock,
// and opens nothing for it: a bucket made here would be one that no engine decided on.
//
// Mutation: open the fleet's store in place of finding the one bucket, or keep a record apart.
func TestTheNodesAwayAreFoundAndNeverMade(t *testing.T) {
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
	if _, err := FindNodesAway(ctx, js, elsewhere); !errors.Is(err, jetstream.ErrBucketNotFound) {
		t.Errorf("where no engine has opened a store there is %v, want no bucket", err)
	}
	alone, err := FindNodesAway(ctx, js, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if after := streams(); !maps.Equal(before, after) {
		t.Errorf("finding the record changed the broker's streams from %v to %v", before, after)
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

	if _, err := alone.StoreClock(ctx, coord.PositionsClock); err != nil {
		t.Errorf("the clock of the record's own bucket: %v", err)
	}
	if _, err := alone.StoreClock(ctx, coord.ClaimsClock); err == nil {
		t.Error("it answers a clock of a bucket it hasn't found")
	}
}
