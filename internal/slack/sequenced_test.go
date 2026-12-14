package slack_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/slack"
)

// TWO REPLIES OF ONE THREAD ARE READ IN SLACK'S ORDER, whichever node received
// each: the first reached a node whose fleet time reads three seconds ahead,
// the second one reading half a second ahead, so their receipts invert them,
// while each wake takes its message's ts and the seat's inbox dispatches them
// as Slack ordered them (ADR-0203, "An event's instant").
//
// Mutation: wake under the receipt again (drop Routed.Sequenced from the
// parser, or read the receipt first in Sequenced.Received), and the second
// reply is read first.
func TestTwoRepliesOfOneThreadAreReadInSlacksOrder(t *testing.T) {
	t.Parallel()
	o := &org.Organization{Name: "nimbus", Roles: []*org.Role{{Name: "SWE", DeclaredHandle: "swe"}}}
	o.Normalize()
	id, ok := o.AgentIDFor(o.AgentSeatByHandle("swe"))
	if !ok {
		t.Fatal("no agent id for swe")
	}
	q := memory.New()
	if err := q.Start(t.Context()); err != nil {
		t.Fatalf("start the queue: %v", err)
	}
	var (
		mu    sync.Mutex
		woken []*events.Event
	)
	if err := q.Subscribe(t.Context(), topics.AgentInbox(id), "collect",
		func(_ context.Context, ev *events.Event) queue.Result {
			mu.Lock()
			woken = append(woken, ev)
			mu.Unlock()
			return queue.Ack()
		}); err != nil {
		t.Fatalf("collect the inbox: %v", err)
	}
	reg := notify.NewRegistry(o, nil)
	svc, err := notify.New(notify.Options{
		Queue: q, Registry: func() *notify.Registry { return reg },
		Prompts: notify.NewPrompts(slack.Prompt()), Parsers: []notify.Parser{parser(t, nil)},
	})
	if err != nil {
		t.Fatalf("notify.New: %v", err)
	}

	first, second := time.Unix(1700000001, 100_000).UTC(), time.Unix(1700000002, 100_000).UTC()
	reply := func(ts string, receipt time.Time) *events.Event {
		w := event("message", map[string]any{"ts": ts, "thread_ts": "1700000000.000100"})
		ev := events.New(w, events.NewTrace())
		ev.Source, ev.Timestamp = slack.Backend, receipt
		return ev
	}
	// THE SECOND ARRIVES FIRST, received earlier by the node reading behind.
	late := reply("1700000002.000100", second.Add(500*time.Millisecond))
	early := reply("1700000001.000100", first.Add(3*time.Second))
	for _, ev := range []*events.Event{late, early} {
		if got := svc.Handle(t.Context(), ev); got.Outcome != queue.OutcomeAck {
			t.Fatalf("the reply was not handled: %+v", got)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(woken) != 2 {
		t.Fatalf("swe was woken %d times, want once per reply", len(woken))
	}
	parts := queue.OrderForDispatch([]queue.Partition[*events.Event]{{Key: "thread", Items: woken}},
		func(ev *events.Event) *events.Event { return ev })
	got := parts[0].Items
	if got[0].ID != notify.DeliveryWakeID(early.ID, "swe") || got[1].ID != notify.DeliveryWakeID(late.ID, "swe") {
		t.Fatalf("the replies dispatch as %v at %v, want the one Slack stamped first, then the second",
			[]any{got[0].ID, got[1].ID}, []time.Time{got[0].Timestamp, got[1].Timestamp})
	}
	if !got[0].Timestamp.Equal(first) || !got[1].Timestamp.Equal(second) {
		t.Errorf("the wakes are stamped %v and %v, want their messages' ts %v and %v",
			got[0].Timestamp, got[1].Timestamp, first, second)
	}
}
