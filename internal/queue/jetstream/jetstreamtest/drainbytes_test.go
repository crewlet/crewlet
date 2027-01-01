package jetstreamtest

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/queue"
	js "github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/topics"
)

// ON A REPLICATED MAILBOX TOO, what does not fit a drain keeps its place, on its first
// delivery and on a later one, whichever member leads the mailbox. No two of the first
// three fit one turn, whose events are put in order again.
//
// Mutation: hold every read of a drain to its bytes, and the redelivered 3 runs before 2.
func TestAFleetsMailKeepsItsOrderPastADrainsBytes(t *testing.T) {
	t.Parallel()
	c := StartCluster(t, 3, js.Config{})
	q, ctx := c.Client(t, 0), t.Context()
	const topic, group = topics.CustodyRecords, "keepers" // The mailbox whose letters may be this large.
	if _, err := q.EnsureSubscription(ctx, topic, group); err != nil {
		t.Fatalf("EnsureSubscription: %v", err)
	}
	publish := func(n, mib int) {
		t.Helper()
		ev := events.New(handedBack{N: n}, events.TraceContext{})
		ev.Timestamp = time.Unix(int64(n), 0).UTC()
		ev.Payload = map[string]any{"text": strings.Repeat("x", mib<<20)}
		if err := q.Publish(ctx, topic, ev); err != nil {
			t.Fatalf("Publish: %v", err)
		}
	}
	for n, mib := range []int{5, 7, 2, 5, 5, 0} {
		publish(n+1, mib)
	}
	nc, err := c.Servers[1].Conn()
	if err != nil {
		t.Fatalf("conn: %v", err)
	}
	t.Cleanup(nc.Close)
	held := awaitMailbox(t, nc, topic, func(i *jetstream.ConsumerInfo) bool { return i.NumPending == 6 })
	api, err := jetstream.New(nc)
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	mailbox, err := api.Consumer(ctx, held.Stream, held.Name)
	if err != nil {
		t.Fatalf("open the mailbox: %v", err)
	}
	batch, err := mailbox.Fetch(3, jetstream.FetchMaxWait(30*time.Second))
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	var first []jetstream.Msg
	for msg := range batch.Messages() {
		first = append(first, msg)
	}
	if len(first) != 3 {
		t.Fatalf("a former holder has %d messages to hand back, want 3", len(first))
	}
	await := takenBack(t, nc)
	for _, msg := range first {
		if err := msg.Nak(); err != nil {
			t.Fatalf("Nak: %v", err)
		}
	}
	// BEFORE THE NEXT HOLDER READS: a read that comes first finds 4 the oldest.
	await(3)

	var mu sync.Mutex
	var ran []int
	if err := q.SubscribeBatch(ctx, topic, group, func(_ context.Context, evs []*events.Event) queue.Result {
		mu.Lock()
		defer mu.Unlock()
		for _, ev := range evs {
			ran = append(ran, ev.Data.(*handedBack).N)
		}
		return queue.Ack()
	}, func(*events.Event) string { return "one" }, queue.DefaultBatchOptions()); err != nil {
		t.Fatalf("SubscribeBatch: %v", err)
	}
	for deadline := time.Now().Add(30 * time.Second); ; {
		mu.Lock()
		got := slices.Clone(ran)
		mu.Unlock()
		if len(got) >= 6 || time.Now().After(deadline) { //fixedwait:measure a poll's own deadline
			if !slices.Equal(got, []int{1, 2, 3, 4, 5, 6}) {
				t.Errorf("the messages ran as %v, want them in their order", got)
			}
			return
		}
		time.Sleep(10 * time.Millisecond) //fixedwait:liveness
	}
}
