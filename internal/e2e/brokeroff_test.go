package e2e

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/nats-io/nats-server/v2/server"

	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/stoppedwrites"
)

// A NODE WHOSE BROKER SWITCHED ITS STREAMS OFF IS RESTARTED BY AN ORDINARY ORDER, given at another
// node: the restart is what cures it, so nothing about its own broker may hold it.
//
// Mutation: only a member that stepped aside by itself leaves the broker's cluster without asking.
func TestANodeWhoseBrokerIsOffGoesByOrder(t *testing.T) {
	noParallel(t)
	c := startCluster(t, fleetSize)
	for m, n := range c.nodes {
		waitFor(t, fmt.Sprintf("member %d to be hydrated and see every member live", m), c.whole(t, n))
	}
	const off = 2
	node := c.nodes[off]
	broker, ok := node.engine.Backends().Queue.(interface{ StoppedWrites() []stoppedwrites.Stop })
	if !ok {
		t.Fatal("the member has no embedded broker")
	}
	brokertest.FillDisk(t, c.boots[off].Stream.StoreDir)
	conn, looks := c.conn(t, 0), 0
	waitFor(t, "the member's broker to switch its streams off", func() bool {
		if looks++; looks%100 == 1 { // A new leader takes everybody's vote.
			ask := fmt.Sprintf(server.JSApiStreamLeaderStepDownT, "KV_crewlet_leases")
			if err := conn.PublishRequest(ask, conn.NewInbox(), nil); err != nil {
				t.Fatalf("ask the leader to step down: %v", err)
			}
		}
		return slices.ContainsFunc(broker.StoppedWrites(), func(s stoppedwrites.Stop) bool { return s.Scope == stoppedwrites.Broker })
	})

	by := iam.Actor{Name: "somebody", Kind: iam.ActorHuman, OperatorID: "somebody"}
	var refused error
	waitFor(t, "the member to take the order", func() bool {
		_, refused = c.nodes[0].engine.FleetNodes().Order(t.Context(), node.id, engine.NodeOrder{Op: engine.NodeRestart, By: by})
		return refused == nil
	}, func() string { return fmt.Sprint(refused) })
	node.engine.Drain(t.Context())
	ctx, cancel := context.WithTimeout(t.Context(), waitBudget)
	defer cancel()
	node.engine.AwaitSpared(ctx)
	if ctx.Err() != nil {
		away, err := c.nodes[0].engine.FleetNodes().Away(t.Context())
		t.Errorf("the drained node still waited after %s: %+v (%v)", waitBudget, away, err)
	}
}
