package jetstream

import (
	"context"
	"testing"

	"github.com/nats-io/nats-server/v2/server"

	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/jetstream/linktest"
	"github.com/crewlet/crewlet/internal/queue/topics"
)

// A BACKLOG OF LARGE MESSAGES DOES NOT CUT THE CONNECTION IT IS READ OVER. The broker
// closes one that leaves more unsent than it keeps (64 MiB by default, 16 here), and
// every message on its way is then lost at one delivery each: a drain asks for no more
// at a time than a link slower than the broker can carry.
//
// Mutation: ask for the drain's whole count with no byte bound, and the link is cut.
func TestABacklogOfLargeMessagesKeepsItsConnection(t *testing.T) {
	t.Parallel()
	ns := accountBroker(t, func(o *server.Options) { o.MaxPending = 2 * queue.MaxDrainBytes })
	near, err := Open(t.Context(), Config{URL: ns.ClientURL(), Token: leaderReadsToken})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = near.Stop(context.WithoutCancel(t.Context())) })
	const topic, group = topics.CustodyRecords, "keepers" // The mailbox whose letters may be this large.
	if _, err := near.EnsureSubscription(t.Context(), topic, group); err != nil {
		t.Fatalf("EnsureSubscription: %v", err)
	}
	want := []int{1, 2, 3, 4, 5, 6}
	for _, n := range want {
		if err := near.Publish(t.Context(), topic, sized(n, 5)); err != nil {
			t.Fatalf("Publish: %v", err)
		}
	}
	link := linktest.SlowEachWay(t, ns.Addr().String(), 32<<20)
	far, err := Open(t.Context(), Config{URL: "nats://" + link.Addr(), Token: leaderReadsToken})
	if err != nil {
		t.Fatalf("Open over the link: %v", err)
	}
	t.Cleanup(func() { _ = far.Stop(context.WithoutCancel(t.Context())) })

	ranInOrder(t, far, topic, group, want...)
	if cut := far.nc.Stats().Reconnects; cut != 0 {
		t.Errorf("the connection was cut %d times, want none", cut)
	}
}
