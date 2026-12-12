package jetstream

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/queuetest"
)

// THE LANE'S ORDER HOLDS THROUGH A READ THE BROKER DID NOT ANSWER: every Lane
// case passes with its queue's first read of one kind failed, as a broker
// silent for the read's whole bound fails it, on a member and through a leaf.
// The drain that read ended hands its mail to the next (lane.go in
// internal/queue). One kind a run, since a drain one failure ends never meets
// another; each is witnessed failed in some case.
//
// Mutation: dispatch past a failed read, at the drain's start, between
// partitions or at its tail, and a Lane case standing on that read fails.
func TestTheLaneHoldsThroughAFailedRead(t *testing.T) {
	t.Parallel()
	topologies := map[string]func(*testing.T, Config, ...queue.Option) *Queue{
		"member": openForTest,
		"leaf":   openLeafConformance,
	}
	for name, open := range topologies {
		for _, kind := range []drainRead{readLane, readLaneBetween, readTail} {
			t.Run(name+"/"+strings.ReplaceAll(string(kind), " ", "_"), func(t *testing.T) {
				t.Parallel()
				var failed atomic.Int32
				t.Cleanup(func() {
					if failed.Load() == 0 {
						t.Errorf("no case failed a %s read, so none certified a drain past one", kind)
					}
				})
				faulty := func(t *testing.T, cfg Config, opts ...queue.Option) *Queue {
					var once atomic.Bool
					cfg.readFault = func(read drainRead) error {
						if read != kind || once.Swap(true) {
							return nil
						}
						failed.Add(1)
						return fmt.Errorf("%w (injected: the %s read)", errUnanswered, read)
					}
					return open(t, cfg, opts...)
				}
				queuetest.RunLane(t, func(t *testing.T, opts ...queue.Option) queue.EventQueue {
					return faulty(t, Config{}, opts...)
				}, capabilitiesFor(func(t *testing.T, cfg Config) *Queue { return faulty(t, cfg) }))
			})
		}
	}
}

// A READ THE BROKER DID NOT ANSWER SPENDS NO DELIVERY OF WHAT ITS DRAIN HELD:
// a drain it ends keeps its mail for the next, renewed rather than returned. A
// Nak would spend one each time, and a slow stretch of more failed reads than
// the budget dead-letters healthy mail, or past the broker's backstop drops it.
// Twice the backstop's deliveries of failed tail reads here, and the message
// reaches its handler on its first delivery.
//
// Mutation: Nak what a failed read's drain held (keepPastFailedRead), and the
// message arrives spent, or never.
func TestAFailedReadSpendsNoDeliveryOfWhatItsDrainHeld(t *testing.T) {
	t.Parallel()
	const budget = 2
	failures := int32(2 * backstopFor(Config{MaxDeliver: budget}))
	var tails atomic.Int32
	q := openForTest(t, Config{MaxDeliver: budget, readFault: func(read drainRead) error {
		if read == readTail && tails.Add(1) <= failures {
			return fmt.Errorf("%w (injected)", errUnanswered)
		}
		return nil
	}})
	ctx := t.Context()
	topic, group := "failed.reads", "grp"
	if _, err := q.EnsureSubscription(ctx, topic, group); err != nil {
		t.Fatalf("EnsureSubscription: %v", err)
	}
	if err := q.Publish(ctx, topic, ev(1)); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	var mu sync.Mutex
	var lefts []int
	if err := q.SubscribeBatch(ctx, topic, group, func(hctx context.Context, evs []*events.Event) queue.Result {
		left, ok := queue.DeliveriesLeftFor(hctx, evs[0].ID)
		if !ok {
			left = -1
		}
		mu.Lock()
		lefts = append(lefts, left)
		mu.Unlock()
		return queue.Ack()
	}, func(*events.Event) string { return "k" }, queue.NewBatchOptions(0, 4)); err != nil {
		t.Fatalf("SubscribeBatch: %v", err)
	}
	waitUntil(t, "the message's handler to run", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(lefts) > 0
	})
	if n := tails.Load(); n <= failures {
		t.Fatalf("the handler ran after %d tail reads, %d of them failed: the drain dispatched "+
			"past a failed read", n, min(n, failures))
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(lefts, []int{budget - 1}) {
		t.Fatalf("the handler ran with %v deliveries left, want [%d]: its first delivery, "+
			"after %d failed reads", lefts, budget-1, failures)
	}
}
