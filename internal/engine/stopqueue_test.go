package engine_test

import (
	"context"
	"path/filepath"
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/queue/topics"
)

// A STOPPED NODE LEAVES ITS QUEUE NO CONSUMER TO END. The queue's own stop, last of
// all, lets the last fetch of each consumer it ends run out; one ended earlier has it
// run out beside the rest of the stop, inside the grace a supervisor is asked for
// (docs/concepts/agent-runtime.md, "Graceful shutdown").
//
// Mutation: leave the inbound group to the queue ([notify.Service.Stop]), and it is
// still attached.
func TestAStoppedNodeLeavesItsQueueNoConsumerToEnd(t *testing.T) {
	t.Parallel()
	b := bootstrap(t, func(b *config.Bootstrap) {
		brokertest.StoreIn(&b.Stream, filepath.Join(brokertest.TempDir(t), "stream"))
	})
	back, err := openBackends(t, b)
	if err != nil {
		t.Fatalf("OpenBackends: %v", err)
	}
	t.Cleanup(func() { back.Close(context.Background()) })
	q, ok := back.Queue.(*jetstream.Queue)
	if !ok {
		t.Fatalf("the stream is %T, not the JetStream backend", back.Queue)
	}
	e := newEngine(t, engine.Options{Bootstrap: b, Backends: back})
	inbound := [2]string{topics.NotificationsInbound, notify.InboundGroup}
	if got := q.Attachments(); !slices.Contains(got, inbound) {
		t.Fatalf("the running node is attached to %q, want the inbound group among them", got)
	}
	e.Stop(context.Background())
	if left := q.Attachments(); len(left) != 0 {
		t.Errorf("the stopped node left its queue these consumers to end: %q", left)
	}
}
