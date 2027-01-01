package engine

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
)

// turnsTap is an engine's queue that hands the turns made of one conversation to took, and
// every other to the engine.
type turnsTap struct {
	*jetstream.Queue
	conversation string
	took         func([]*events.Event)
}

func (q *turnsTap) SubscribeBatch(ctx context.Context, topic, group string, h queue.BatchHandler,
	key queue.BatchKeyFunc, opts *queue.BatchOptions) error {
	return q.Queue.SubscribeBatch(ctx, topic, group, func(ctx context.Context, evs []*events.Event) queue.Result {
		if evs[0].Payload[notify.PartitionField] != q.conversation {
			return h(ctx, evs)
		}
		q.took(evs)
		return queue.Ack()
	}, key, opts)
}

// A RUNNING ENGINE ASKS WHAT A TURN HOLDS before it makes one: six long messages that a seat
// has waiting come as turns that each fit a run's record, not as the one turn that doesn't.
// Every other test asks [Engine.wakesHeldBy] itself, and none would miss it here.
//
// Mutations, each red: hand the node no question ([node.Config.TurnHolds]); or have the node
// attach the seat's inbox without it.
func TestARunningEnginesInboxMakesOnlyTurnsThatFit(t *testing.T) {
	t.Parallel()
	const messages = 6
	var (
		e     *Engine
		mu    sync.Mutex
		turns [][]*events.Event
	)
	r := newDrainRig(t)
	r.broker = func(under *jetstream.Queue) queue.EventQueue {
		return &turnsTap{Queue: under, conversation: "one", took: func(evs []*events.Event) {
			mu.Lock()
			defer mu.Unlock()
			turns = append(turns, evs)
			// ONLY THE FIRST DRAIN WAITS for more, until it has them all.
			e.batch.Set(0, messages)
		}}
	}
	started := r.start(t)
	mu.Lock()
	e = started
	mu.Unlock()
	e.batch.Set(queue.MaxLingerSeconds, messages)
	for n := range messages {
		wake := wakeSaying(t, fmt.Sprint("text ", n, "\n")+strings.Repeat("a line of a long message\n", 300<<10/25))
		wake.Payload = map[string]any{notify.PartitionField: "one"}
		if err := e.backends.Queue.Publish(t.Context(), seatInbox(e, "swe"), wake); err != nil {
			t.Fatal(err)
		}
	}
	made := func() (sizes []int) {
		mu.Lock()
		defer mu.Unlock()
		for _, evs := range turns {
			sizes = append(sizes, len(evs))
		}
		return sizes
	}
	eventually(t, "every message to have its turn", func() bool {
		sum := 0
		for _, n := range made() {
			sum += n
		}
		return sum >= messages
	})
	if sizes := made(); len(sizes) < 2 || sizes[0] < 2 {
		t.Errorf("the messages came as turns of %v, want several, the first of more than one", sizes)
	}
	mu.Lock()
	defer mu.Unlock()
	for i, evs := range turns {
		if !e.wakesHeldBy("swe")(evs) {
			t.Errorf("turn %d has %d messages, more than its state holds", i, len(evs))
		}
	}
}
