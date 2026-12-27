package jetstream

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/queuetest"
	"github.com/crewlet/crewlet/internal/queue/topics"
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

// MAIL KEPT PAST A FAILED READ STAYS AHEAD OF ITS CONVERSATION'S LANE MAIL, however many
// drains take it and are ended again, and is not counted up. Here a hold keeps three,
// more than one drain takes; twice over the lane read before their first turn fails, with
// a person's message of the same conversation waiting there.
//
// Mutation: run that turn past the failed read, or run the lane's mail ahead of what is
// kept, and the person's message is not last; hand back what was kept already as a read
// fails, rather than keep it again, and it has spent a delivery.
func TestMailKeptPastFailedReadsKeepsItsPlace(t *testing.T) {
	t.Parallel()
	const budget, failures = 5, 2
	var between atomic.Int32
	var mu sync.Mutex
	// happened is every read and every turn in the order they came, which a failure shows.
	var happened []string
	note := func(what string) {
		mu.Lock()
		defer mu.Unlock()
		happened = append(happened, what)
	}
	t.Cleanup(func() {
		mu.Lock()
		defer mu.Unlock()
		if t.Failed() {
			t.Logf("in order:\n%s", strings.Join(happened, "\n"))
		}
	})
	q := openForTest(t, Config{MaxDeliver: budget, readFault: func(read drainRead) error {
		if read == readLaneBetween && between.Add(1) <= failures {
			note("read the " + string(read) + ", failed")
			return fmt.Errorf("%w (injected)", errUnanswered)
		}
		note("read the " + string(read))
		return nil
	}})
	ctx := t.Context()
	topic, group := topics.AgentInbox(uuid.New()), "grp"
	if _, err := q.EnsureSubscription(ctx, topic, group); err != nil {
		t.Fatalf("EnsureSubscription: %v", err)
	}
	var ran []string
	seen, lefts := map[string]bool{}, map[string]int{}
	handler := func(hctx context.Context, evs []*events.Event) queue.Result {
		mu.Lock()
		defer mu.Unlock()
		aside, turn := false, "a turn of"
		for _, ev := range evs {
			label, _ := ev.Payload["label"].(string)
			turn += " " + label
			if label != "person" && !seen[label] {
				seen[label], aside = true, true
				continue
			}
			left, _ := queue.DeliveriesLeftFor(hctx, ev.ID)
			ran, lefts[label] = append(ran, label), left
		}
		happened = append(happened, turn)
		if aside {
			return queue.Aside("k", "the case sets it aside")
		}
		return queue.Ack()
	}
	message := func(n int, label string) *events.Event {
		e := ev(n)
		e.Payload = map[string]any{"label": label}
		return e
	}
	for n, label := range []string{"a", "b", "c"} {
		if err := q.Publish(ctx, topic, message(n+1, label)); err != nil {
			t.Fatalf("Publish: %v", err)
		}
	}
	if err := q.SubscribeBatch(ctx, topic, group, handler, func(*events.Event) string { return "k" },
		queue.NewBatchOptions(0, 2)); err != nil {
		t.Fatalf("SubscribeBatch: %v", err)
	}
	waitUntil(t, "all three to be set aside", func() bool { return heldAside(q.lookup(topic, group)[0]) == 3 })
	between.Store(0)
	at, err := q.Attachment(ctx, topic, group)
	if err != nil {
		t.Fatalf("Attachment: %v", err)
	}
	if err := q.PauseTopic(ctx, topic, group, at, "case"); err != nil {
		t.Fatalf("PauseTopic: %v", err)
	}
	// THE DRAIN THAT TAKES THE THREE HAS TO FIND THE PERSON'S MESSAGE IN THE LANE, or it
	// runs a turn before any read fails: so no drain is under way as it is published, and
	// the lane's consumer counts it before one begins.
	parking, cancel := context.WithTimeout(ctx, heldPullStepWithin)
	defer cancel()
	if err := parkedLoops(parking, t, q, topic, group); err != nil {
		t.Fatalf("the loop never parked behind the hold: %v", err)
	}
	person := message(4, "person")
	queue.Prioritize(person)
	if err := q.Publish(ctx, topic, person); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	awaitConsumer(t, q, queue.LaneOf(topic), group, "the lane to count the person's message",
		func(info *jetstream.ConsumerInfo) bool { return info.NumPending == 1 })
	if n, err := q.Readmit(ctx, topic, group, "k"); err != nil || n != 3 {
		t.Fatalf("Readmit = %d, %v, want 3 and no error", n, err)
	}
	note("resumed")
	if err := q.ResumeTopic(ctx, topic, group, at, "case"); err != nil {
		t.Fatalf("ResumeTopic: %v", err)
	}
	waitUntil(t, "everything to run", func() bool { mu.Lock(); defer mu.Unlock(); return len(ran) == 4 })
	if n := between.Load(); n <= failures {
		t.Fatalf("the lane was read %d times before a turn, want more than the %d that failed", n, failures)
	}
	mu.Lock()
	defer mu.Unlock()
	if want := []string{"a", "b", "c", "person"}; !slices.Equal(ran, want) {
		t.Errorf("they ran as %v, want %v", ran, want)
	}
	for label, left := range lefts {
		if left != budget-1 {
			t.Errorf("%s ran with %d deliveries left, want %d: its first", label, left, budget-1)
		}
	}
}
