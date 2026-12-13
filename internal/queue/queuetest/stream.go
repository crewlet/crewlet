package queuetest

import (
	"context"
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/queue"
)

// runStream covers broadcast delivery — the dashboard's fan-out. Unlike a
// consumer group, every stream subscriber receives every matching event, and
// nothing is redelivered: a stream handler's failure is the subscriber's
// problem, never the publisher's.
func (s *suite) runStream(t *testing.T) {
	ctx := t.Context()

	t.Run("stream_broadcasts_to_every_subscriber", func(t *testing.T) {
		t.Parallel()
		q := s.start(ctx, t)
		a, b := newJournal(), newJournal()
		streamTo(ctx, t, q, "crewlet.events.>", a)
		streamTo(ctx, t, q, "crewlet.events.>", b)

		publish(ctx, t, q, "crewlet.events.agent_phase_started", newEvent("agent_phase_started"))

		a.awaitLabels(t, "the first subscriber's copy", "crewlet.events.agent_phase_started/agent_phase_started")
		b.awaitLabels(t, "the second subscriber's copy", "crewlet.events.agent_phase_started/agent_phase_started")
	})

	t.Run("stream_filters_by_topic_pattern", func(t *testing.T) {
		t.Parallel()
		q := s.start(ctx, t)
		j := newJournal()
		streamTo(ctx, t, q, "crewlet.events.>", j)

		publish(ctx, t, q, "crewlet.events.agent_phase_started", newEvent("agent_phase_started"))
		publish(ctx, t, q, "crewlet.notifications.inbound", newEvent("raw_webhook"))

		// READ BEHIND A FENCE on the subscriber's own stream, published
		// after both. The non-matching subject lives on another stream on
		// the backend that ships, which the subscriber's consumer cannot
		// read at all, so nothing there could reach it behind the fence
		// that had not before it; the twin hands a feed its events inside
		// each Publish.
		//
		// Mutation: match every subject in the twin's stream dispatch, and
		// the webhook is in the journal ahead of the fence.
		j.fenced(ctx, t, q, "a non-matching subject reached a stream subscriber",
			"crewlet.events.fence", "crewlet.events.agent_phase_started/agent_phase_started")
	})

	t.Run("stream_star_matches_exactly_one_segment", func(t *testing.T) {
		t.Parallel()
		// `*` is one segment and `>` is the trailing remainder. A backend
		// that treats them alike turns the dashboard's per-domain filters
		// into a firehose, silently.
		q := s.start(ctx, t)
		j := newJournal()
		streamTo(ctx, t, q, "crewlet.events.*", j)

		publish(ctx, t, q, "crewlet.events.agent_phase_started", newEvent("match"))

		// The near-miss subjects are published WITHOUT requiring the
		// publish to succeed. They exist only to be rejected by the
		// pattern, and neither is a subject the engine's own grammar can
		// produce — topics.Event always appends exactly one segment. A
		// backend is entitled to refuse a subject it has no stream for
		// (measured: JetStream rejects a bare `crewlet.events` as
		// overlapping the `crewlet.events.>` stream), and a refusal
		// satisfies the property under test just as well as accepting it
		// and not matching: either way the subscriber must not see it.
		// Making these fatal tested the backend's subject topology, not
		// its wildcard matching.
		tryPublish(ctx, q, "crewlet.events.task.created", newEvent("too_deep"))
		tryPublish(ctx, q, "crewlet.events", newEvent("too_shallow"))

		// READ BEHIND A FENCE published after the near-misses, on the same
		// stream: the subscriber is handed that stream in its own order,
		// so a near-miss its pattern let through arrives ahead of the
		// fence, however late.
		//
		// Mutation: filter the feed's consumer on `crewlet.events.>`
		// rather than on its own pattern, and too_deep arrives ahead of
		// the fence.
		j.fenced(ctx, t, q, "`*` matched something other than exactly one segment",
			"crewlet.events.fence", "crewlet.events.agent_phase_started/match")
	})

	t.Run("stream_unsubscribe_stops_dispatch", func(t *testing.T) {
		t.Parallel()
		feeds := s.needStreamSubscriptions(t)
		q := s.start(ctx, t)
		j := newJournal()
		unsubscribe := streamTo(ctx, t, q, "crewlet.events.>", j)

		publish(ctx, t, q, "crewlet.events.agent_phase_started", newEvent("agent_phase_started"))
		j.awaitLabels(t, "the pre-unsubscribe event", "crewlet.events.agent_phase_started/agent_phase_started")

		// THE COUNT HAS TO HAVE MATCHED ITS SUBJECT before it is read as
		// gone: a backend that never counted this feed would read as one
		// whose unsubscribe worked.
		if got := feeds(q); got != 1 {
			t.Fatalf("StreamSubscriptions = %d with one feed open, want 1", got)
		}
		if err := unsubscribe(ctx); err != nil {
			t.Fatalf("unsubscribe: %v", err)
		}
		// WAITED UNTIL THE FEED HAS STOPPED CONSUMING, which on the
		// backend that ships comes after its Unsubscribe returns. A feed
		// is no consume loop Settle could wait out, and once it is gone
		// there is nothing to fence behind; what is left is that nothing
		// stands that could hand it anything. Bounded as liveness by
		// awaitState: a feed that never stops consuming is what fails it.
		awaitState(t, "the unsubscribed feed to stop consuming", func() bool { return feeds(q) == 0 })
		publish(ctx, t, q, "crewlet.events.turn.guard_breach", newEvent("turn.guard_breach"))
		// READ AT ONCE, with nothing to wait for: nothing that could
		// deliver it is left.
		//
		// Mutation: have the unsubscribe leave the feed's consumption
		// running, and it never stops.
		if got := j.all(); len(got) != 1 {
			t.Fatalf("an unsubscribed stream kept receiving: %v", got)
		}
	})

	t.Run("stream_handler_failure_does_not_break_publish", func(t *testing.T) {
		t.Parallel()
		q := s.start(ctx, t)
		healthy := newJournal()
		if _, err := q.SubscribeStream(ctx, "crewlet.events.>",
			func(context.Context, string, *events.Event) { panic("stream client crashed") }); err != nil {
			t.Fatalf("SubscribeStream: %v", err)
		}
		streamTo(ctx, t, q, "crewlet.events.>", healthy)

		// The publish itself must complete, and the healthy subscriber
		// must still be served: one browser tab closing mid-frame cannot
		// be allowed to take the publisher down with it.
		publish(ctx, t, q, "crewlet.events.agent_phase_started", newEvent("agent_phase_started"))
		healthy.awaitLabels(t, "the healthy subscriber's copy",
			"crewlet.events.agent_phase_started/agent_phase_started")
	})

	t.Run("stream_hands_every_subscriber_one_order", func(t *testing.T) {
		t.Parallel()
		// ONE ORDER, THE BROKER'S: a subscriber reading one entity's events
		// from several publishers applies them in arrival order, so a slow
		// subscriber holding the first event while a second is published
		// must not make another subscriber see the two the other way round.
		//
		// Mutation: hand the twin's stream events over on each publisher's
		// goroutine outside the broker's lock, or a subscriber's queue newest
		// first, and the fast subscriber sees the second event first.
		q := s.start(ctx, t)
		slow, fast := newJournal(), newJournal()
		slow.streamed, fast.streamed = true, true
		entered, secondArrived := make(chan struct{}), make(chan struct{})
		subscribeStream(ctx, t, q, func(topic string, ev *events.Event) {
			slow.record(topic + "/" + labelOf(ev))
			if labelOf(ev) != "first" {
				return
			}
			close(entered)
			select {
			case <-secondArrived:
			case <-time.After(stallFor): //fixedwait:liveness
				t.Errorf("the fast subscriber was never handed the second event while the slow one held the first")
			}
		})
		subscribeStream(ctx, t, q, func(topic string, ev *events.Event) {
			fast.record(topic + "/" + labelOf(ev))
			if labelOf(ev) == "second" {
				close(secondArrived)
			}
		})
		published := make(chan struct{})
		go func() {
			defer close(published)
			publish(ctx, t, q, "crewlet.events.order", newEvent("first"))
		}()
		select {
		case <-entered:
		case <-time.After(stallFor): //fixedwait:liveness
			t.Fatal("the slow subscriber was never handed the first event")
		}
		publish(ctx, t, q, "crewlet.events.order", newEvent("second"))
		<-published
		want := []string{"crewlet.events.order/first", "crewlet.events.order/second"}
		slow.awaitLabels(t, "both events at the slow subscriber", want...)
		fast.awaitLabels(t, "both events at the fast subscriber", want...)
	})

	t.Run("stream_handler_calls_never_overlap", func(t *testing.T) {
		t.Parallel()
		// ONE CALL AT A TIME: a subscriber's state needs no lock of its own
		// against its own feed, however many publishers feed it.
		//
		// Mutation: let the twin's publishers each call the handler as they
		// publish, and two calls overlap.
		q := s.start(ctx, t)
		var running, overlapped, seen atomic.Int64
		j := newJournal()
		j.streamed = true
		if _, err := q.SubscribeStream(ctx, "crewlet.events.>",
			func(_ context.Context, topic string, ev *events.Event) {
				if running.Add(1) > 1 {
					overlapped.Add(1)
				}
				runtime.Gosched()
				running.Add(-1)
				seen.Add(1)
				j.record(topic + "/" + labelOf(ev))
			}); err != nil {
			t.Fatalf("SubscribeStream: %v", err)
		}
		total := publishConcurrently(ctx, t, q)
		j.await(t, "every concurrent publish", func(seen []string) bool { return len(seen) >= total })
		if n := overlapped.Load(); n > 0 {
			t.Fatalf("%d of %d handler calls began while another was running", n, seen.Load())
		}
	})

	t.Run("stream_a_repeated_event_id_is_stored_once", func(t *testing.T) {
		t.Parallel()
		// A PRODUCER'S RETRY OF ONE SEALED EVENT IS ONE EVENT: published twice
		// on the event topics, it reaches a subscriber once.
		//
		// Mutation: publish without the event's id as the message id, and
		// the repeat is in the journal ahead of the fence.
		q := s.start(ctx, t)
		j := newJournal()
		streamTo(ctx, t, q, "crewlet.events.>", j)
		ev := newEvent("agent_turn_completed")
		publish(ctx, t, q, "crewlet.events.agent_turn_completed", ev)
		publish(ctx, t, q, "crewlet.events.agent_turn_completed", ev)
		j.fenced(ctx, t, q, "a repeated event id reached a stream subscriber twice",
			"crewlet.events.fence", "crewlet.events.agent_turn_completed/agent_turn_completed")
	})

	t.Run("stream_a_mailbox_republish_is_not_collapsed", func(t *testing.T) {
		t.Parallel()
		// ONLY THE EVENT TOPICS COLLAPSE A REPEAT: a mailbox's hand-back
		// publishes its event again on purpose, and must be delivered again.
		//
		// Mutation: collapse a repeated id on every topic, and the second
		// delivery never comes.
		q := s.start(ctx, t)
		j := newJournal()
		subscribe(ctx, t, q, "crewlet.notifications.inbound", "grp", recordingHandler(j))
		ev := newEvent("raw_webhook")
		publish(ctx, t, q, "crewlet.notifications.inbound", ev)
		publish(ctx, t, q, "crewlet.notifications.inbound", ev)
		j.awaitLabels(t, "both publishes of one event on a mailbox", "raw_webhook", "raw_webhook")
	})

	t.Run("stream_does_not_consume_from_durable_subscriptions", func(t *testing.T) {
		t.Parallel()
		// A broadcast subscriber is not a member of any group. If it took
		// deliveries from one, opening a dashboard would start stealing a
		// seat's mail.
		q := s.start(ctx, t)
		stream, durable := newJournal(), newJournal()
		streamTo(ctx, t, q, "crewlet.events.>", stream)
		subscribe(ctx, t, q, "crewlet.events.agent_phase_started", "grp", recordingHandler(durable))

		publish(ctx, t, q, "crewlet.events.agent_phase_started", newEvent("agent_phase_started"))

		stream.awaitLabels(t, "the stream copy", "crewlet.events.agent_phase_started/agent_phase_started")
		durable.awaitLabels(t, "the durable subscriber's copy", "agent_phase_started")
	})
}

// streamTo subscribes j to every event matching pattern, labelled by the
// subject it arrived on, and returns the subscription's Unsubscribe.
//
// It marks j as a stream subscriber's, which staysAt refuses: a feed is no
// consume loop, so Settle does not wait it out. Read one behind a fence
// (journal.fenced) instead.
func streamTo(ctx context.Context, t *testing.T, q queue.EventQueue, pattern string, j *journal) queue.Unsubscribe {
	t.Helper()
	j.streamed = true
	unsubscribe, err := q.SubscribeStream(ctx, pattern,
		func(_ context.Context, topic string, ev *events.Event) {
			j.record(topic + "/" + labelOf(ev))
		})
	if err != nil {
		t.Fatalf("SubscribeStream(%s): %v", pattern, err)
	}
	return unsubscribe
}

// streamPublishers and streamPublishes are how many goroutines publish at once
// and how many events each publishes, in [publishConcurrently]: enough that a
// backend calling a handler on each publisher's goroutine overlaps two calls.
const (
	streamPublishers = 8
	streamPublishes  = 25
)

// publishConcurrently publishes from [streamPublishers] goroutines at once,
// each its own events in its own order, labelled `p<publisher>-<n>`, and
// returns how many it published.
func publishConcurrently(ctx context.Context, t *testing.T, q queue.EventQueue) int {
	t.Helper()
	var wg sync.WaitGroup
	for p := range streamPublishers {
		wg.Go(func() {
			for n := range streamPublishes {
				label := fmt.Sprintf("p%d-%d", p, n)
				if err := q.Publish(ctx, "crewlet.events.order", newEvent(label)); err != nil {
					t.Errorf("Publish(%s): %v", label, err)
					return
				}
			}
		})
	}
	wg.Wait()
	return streamPublishers * streamPublishes
}

// subscribeStream subscribes h to every event topic for the case's life.
func subscribeStream(ctx context.Context, t *testing.T, q queue.EventQueue, h func(topic string, ev *events.Event)) {
	t.Helper()
	if _, err := q.SubscribeStream(ctx, "crewlet.events.>",
		func(_ context.Context, topic string, ev *events.Event) { h(topic, ev) }); err != nil {
		t.Fatalf("SubscribeStream: %v", err)
	}
}
