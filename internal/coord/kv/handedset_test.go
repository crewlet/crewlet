package kv

import (
	"fmt"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/sandboxtest"
)

// The run store's suite runs over the twin; this case of it is about nodes that write at
// once, so it runs over the fleet's own store too, from two of them.
//
// Mutation: have a part's write answer without the compare-and-swap, and it goes red.
func TestAJobsSetGrownFromTwoNodesHoldsBoth(t *testing.T) {
	t.Parallel()
	srv, nc := embeddedServer(t)
	prefix := fmt.Sprintf("f%d", bucketSeq.Add(1))
	dropAtEnd(t, jsOf(nc), prefix)
	node := func() sandbox.PendingStore {
		nc, err := nats.Connect("", nats.InProcessServer(srv))
		if err != nil {
			t.Fatalf("connect a node: %v", err)
		}
		t.Cleanup(nc.Close)
		return sandbox.NewCoordStore(openFleetForTest(t, nc, prefix), unmeasuredFleet)
	}
	sandboxtest.AJobsSetGrowsForItsJobAlone(t, node(), node())
}
