package jetstream

import (
	"context"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
)

// MAIL HANDED BACK RUNS ONCE THE BROKER THAT TOOK IT IS BACK, one delivery
// spent: at the drain of a company's only node, whose broker stops with it, and
// where the seat's inbox stays held, so nobody fetches the message meanwhile.
//
// Mutation: hand back with the client's bare Nak, and the message stays
// outstanding for the ack window, half an hour, with nobody holding it.
func TestMailHandedBackRunsOnceItsBrokerIsBack(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		reason queue.DeferCause
		held   bool
	}{
		{name: "at a drain", reason: queue.DeferDraining},
		{name: "under a held inbox", reason: queue.DeferExecutorHolds, held: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, dir := t.Context(), brokertest.TempDir(t)
			open := func() *Queue {
				t.Helper()
				q, err := Open(ctx, Config{StoreDir: dir, StoreMaxBytes: brokertest.StoreMaxBytes})
				if err != nil {
					t.Fatalf("Open: %v", err)
				}
				t.Cleanup(func() { _ = q.Stop(context.WithoutCancel(ctx)) })
				return q
			}
			first := open()
			topic, group := seatInbox("bob"), seatGroup("bob")
			if _, err := first.EnsureSubscription(ctx, topic, group); err != nil {
				t.Fatalf("EnsureSubscription: %v", err)
			}
			at, err := first.Attachment(ctx, topic, group)
			if err != nil {
				t.Fatalf("Attachment: %v", err)
			}
			if err := first.Publish(ctx, topic, ev(1)); err != nil {
				t.Fatalf("Publish: %v", err)
			}
			left := make(chan int, 1)
			if err := first.Subscribe(ctx, topic, group, func(ctx context.Context, _ *events.Event) queue.Result {
				if tc.held {
					if err := first.PauseTopic(ctx, topic, group, at, "a run"); err != nil {
						t.Errorf("PauseTopic: %v", err)
					}
				}
				n, _ := queue.DeliveriesLeft(ctx)
				left <- n
				return queue.Defer(tc.reason, "not now")
			}); err != nil {
				t.Fatalf("Subscribe: %v", err)
			}
			before := <-left
			a := first.lookup(topic, group)[0]
			for deadline := time.Now().Add(10 * time.Second); !a.quiesced.Load(); {
				if time.Until(deadline) <= 0 { //fixedwait:measure a poll's own deadline
					t.Fatal("the deferral never landed")
				}
				time.Sleep(10 * time.Millisecond) //fixedwait:liveness
			}
			if err := first.Stop(ctx); err != nil {
				t.Fatalf("Stop: %v", err)
			}

			if err := open().Subscribe(ctx, topic, group, func(ctx context.Context, _ *events.Event) queue.Result {
				n, _ := queue.DeliveriesLeft(ctx)
				left <- n
				return queue.Ack()
			}); err != nil {
				t.Fatalf("Subscribe, the broker back: %v", err)
			}
			select {
			case after := <-left:
				if after != before-1 {
					t.Errorf("one hand-back took the deliveries left from %d to %d, want one fewer", before, after)
				}
			case <-time.After(30 * time.Second): //fixedwait:liveness
				t.Fatal("the message handed back never ran: the broker, back, holds it as outstanding")
			}
		})
	}
}
