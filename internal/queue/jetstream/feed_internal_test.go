package jetstream

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/queue"
)

// A LIVE FEED WHOSE CONSUMER THE BROKER STOPPED SERVING RESUMES WHERE IT
// STOPPED, AND TELLS NO GAP. The broker reaps a feed's consumer a minute after
// its client went away (deleted here through the broker, as the reap does). The
// feed begins again after the last event it delivered, so the events published
// while it was away (here from the restart count, after the loss and before the
// new consumer is asked for) are replayed: every one arrives, in order, once,
// and the subscriber is told of no gap, since nothing was lost.
//
// Mutations: begin the new consumer at the stream's end (DeliverNew), and the
// events published while away never arrive; tell a restart as a gap, and a gap
// is heard before them.
func TestALiveFeedWhoseConsumerTheBrokerStoppedServingResumesWhereItStopped(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	q := openForTest(t, Config{})
	told := countFeed(t, q, func() {
		publishFrom(ctx, t, q, "away-1")
		publishFrom(ctx, t, q, "away-2")
	})
	heard := make(chan string, 16)
	unsubscribe, err := q.SubscribeStream(ctx, "crewlet.events.>",
		func(_ context.Context, _ string, ev *events.Event) { heard <- ev.Type },
		queue.OnStreamGap(func(context.Context) { heard <- "gap" }))
	if err != nil {
		t.Fatalf("SubscribeStream: %v", err)
	}
	t.Cleanup(func() { _ = unsubscribe(context.WithoutCancel(ctx)) })

	publishType(ctx, t, q, "before")
	expectHeard(t, heard, "before")
	feeds := deleteFeedConsumer(ctx, t, q)
	expectHeard(t, heard, "away-1")
	expectHeard(t, heard, "away-2")
	publishType(ctx, t, q, "after")
	expectHeard(t, heard, "after")
	select {
	case got := <-heard:
		t.Errorf("the feed told %q after the last event, want each event once", got)
	default:
	}

	if now := feedConsumers(ctx, t, q); len(now) != 1 || now[0] == feeds[0] {
		t.Errorf("the feed's consumers after the loss are %v, want one in place of %s", now, feeds[0])
	}
	told.expect(t, []FeedRestart{FeedLost}, nil)
}

// A FEED WHOSE RESUME POINT THE STREAM NO LONGER HOLDS TELLS A GAP. While the
// feed's consumer is gone, an event is published and the stream purged past
// it: the broker starts the new consumer at its first sequence, past the resume
// point, and the subscriber is told of the gap (the projection's cue to read
// its seeds again) before the next event.
//
// Mutation: decide no gap at the create, and the purged event is lost unsaid.
func TestAFeedWhoseResumePointTheStreamNoLongerHoldsTellsAGap(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	q := openForTest(t, Config{})
	told := countFeed(t, q, func() {
		publishFrom(ctx, t, q, "purged")
		stream, err := q.js.Stream(ctx, streamEvents)
		if err == nil {
			err = stream.Purge(ctx)
		}
		if err != nil {
			t.Errorf("purge the events stream: %v", err)
		}
	})
	heard := make(chan string, 16)
	unsubscribe, err := q.SubscribeStream(ctx, "crewlet.events.>",
		func(_ context.Context, _ string, ev *events.Event) { heard <- ev.Type },
		queue.OnStreamGap(func(context.Context) { heard <- "gap" }))
	if err != nil {
		t.Fatalf("SubscribeStream: %v", err)
	}
	t.Cleanup(func() { _ = unsubscribe(context.WithoutCancel(ctx)) })

	publishType(ctx, t, q, "before")
	expectHeard(t, heard, "before")
	deleteFeedConsumer(ctx, t, q)
	expectHeard(t, heard, "gap")
	publishType(ctx, t, q, "after")
	expectHeard(t, heard, "after")
	told.expect(t, []FeedRestart{FeedLost}, []FeedGap{FeedPurged})
}

// A FEED WHOSE STREAM WAS REPLACED TELLS A GAP AND BEGINS AT ITS END. While
// the feed's consumer is gone the events stream is deleted and created again,
// its sequences restarting, then given fewer events than the feed's resume
// point or more. Resumed by sequence, the feed would wait silently for the
// first case to pass its resume point and skip the second's first events. It
// tells a gap before anything else, and hands over every event published
// after it, in order, once each.
//
// Mutation: drop the stream identity check, and the feed tells no gap: it hears
// nothing (fewer) or the new stream's events from the old resume point (more).
// Keep the consumer it replaces, and the new stream has two.
func TestAFeedWhoseStreamWasReplacedTellsAGapAndBeginsAtItsEnd(t *testing.T) {
	t.Parallel()
	for name, published := range map[string]int{"fewer": 1, "more": 6} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			q := openForTest(t, Config{})
			told := countFeed(t, q, func() { replaceEventsStream(ctx, t, q, published) })
			heard := make(chan string, 16)
			unsubscribe, err := q.SubscribeStream(ctx, "crewlet.events.>",
				func(_ context.Context, _ string, ev *events.Event) { heard <- ev.Type },
				queue.OnStreamGap(func(context.Context) { heard <- "gap" }))
			if err != nil {
				t.Fatalf("SubscribeStream: %v", err)
			}
			t.Cleanup(func() { _ = unsubscribe(context.WithoutCancel(ctx)) })

			for _, kind := range []string{"before-1", "before-2", "before-3"} {
				publishType(ctx, t, q, kind)
				expectHeard(t, heard, kind)
			}
			deleteFeedConsumer(ctx, t, q)
			expectHeard(t, heard, "gap")
			publishType(ctx, t, q, "after-1")
			publishType(ctx, t, q, "after-2")
			expectHeard(t, heard, "after-1")
			expectHeard(t, heard, "after-2")
			select {
			case got := <-heard:
				t.Errorf("the feed told %q after the last event, want each event once", got)
			default:
			}
			told.expect(t, []FeedRestart{FeedLost}, []FeedGap{FeedReplaced})
			waitUntil(t, "the consumer made at the old resume point to be removed", func() bool {
				return len(feedConsumers(ctx, t, q)) == 1
			})
		})
	}
}

// replaceEventsStream deletes the events stream and creates it again, as an
// operator's `stream rm` and a booting node's ensure do, then publishes n
// events to the new one. Called off the test's goroutine: failures are reported.
func replaceEventsStream(ctx context.Context, t *testing.T, q *Queue, n int) {
	spec, err := specForPattern("crewlet.events.>", q.cfg.EventRetention)
	if err == nil {
		err = q.js.DeleteStream(ctx, spec.name)
	}
	if err != nil {
		t.Errorf("delete the events stream: %v", err)
		return
	}
	q.mu.Lock()
	delete(q.streams, spec.name)
	q.mu.Unlock()
	if err = q.ensureStream(ctx, spec); err != nil {
		t.Errorf("create the events stream again: %v", err)
		return
	}
	for i := range n {
		publishFrom(ctx, t, q, fmt.Sprint("new-", i+1))
	}
}

// A DELIVERY JUMP IS REPLAYED, NOT TOLD AS A GAP. The consumer counted a
// delivery this client never received: the one in hand is dropped and the feed
// begins again after the last it took, so the stream replays both in order. An
// event taken before the jump is not handed over again, and one published as
// the feed restarts arrives once.
//
// Mutations: tell a jump as a gap, and a gap is heard; hand over the delivery
// in hand, and the dropped event is heard.
func TestADeliveryJumpIsReplayedNotToldAsAGap(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	q := openForTest(t, Config{})
	told := countFeed(t, q, nil)
	spec, err := specForPattern("crewlet.events.>", q.cfg.EventRetention)
	if err != nil {
		t.Fatalf("the events stream's spec: %v", err)
	}
	if err = q.ensureStream(ctx, spec); err != nil {
		t.Fatalf("ensure the events stream: %v", err)
	}
	heard := make(chan string, 16)
	f := q.newFeed(spec.name, "crewlet.events.>",
		func(_ context.Context, _ string, ev *events.Event) { heard <- ev.Type },
		queue.ResolveStream(queue.OnStreamGap(func(context.Context) { heard <- "gap" })))
	if err = f.begin(ctx, 1); err != nil {
		t.Fatalf("begin the feed: %v", err)
	}
	go f.supervise()
	t.Cleanup(func() {
		_ = f.unsubscribe(context.WithoutCancel(ctx))
		<-f.ended
	})

	publishType(ctx, t, q, "first")
	expectHeard(t, heard, "first")
	publishType(ctx, t, q, "second")
	expectHeard(t, heard, "second")
	f.mu.Lock()
	gen, delivered, resume := f.gen, f.delivered, f.resume
	f.mu.Unlock()
	body, err := json.Marshal(eventOfType("dropped"))
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	f.take(gen, jumpedMsg{body: body, seq: jetstream.SequencePair{Consumer: delivered + 2, Stream: resume + 2}})
	publishType(ctx, t, q, "third")
	expectHeard(t, heard, "third")
	select {
	case got := <-heard:
		t.Errorf("the feed told %q after the replay, want each event once", got)
	default:
	}
	told.expect(t, []FeedRestart{FeedMissed}, nil)
}

// jumpedMsg is a delivery whose consumer count skipped one: only what
// [feed.take] reads is answered.
type jumpedMsg struct {
	jetstream.Msg
	body []byte
	seq  jetstream.SequencePair
}

func (m jumpedMsg) Metadata() (*jetstream.MsgMetadata, error) {
	return &jetstream.MsgMetadata{Sequence: m.seq}, nil
}
func (m jumpedMsg) Data() []byte    { return m.body }
func (m jumpedMsg) Subject() string { return "crewlet.events.dropped" }

// feedCounts is what a queue's feeds counted: restarts and gaps.
type feedCounts struct {
	mu       sync.Mutex
	restarts []FeedRestart
	gaps     []FeedGap
}

// countFeed counts q's feed restarts and gaps, calling away (nil for nothing)
// at the first restart, before its new consumer is asked for.
func countFeed(t *testing.T, q *Queue, away func()) *feedCounts {
	t.Helper()
	c := &feedCounts{}
	q.OnFeedGap(func(why FeedGap) {
		c.mu.Lock()
		c.gaps = append(c.gaps, why)
		c.mu.Unlock()
	})
	q.OnFeedRestart(func(why FeedRestart) {
		c.mu.Lock()
		first := len(c.restarts) == 0
		c.restarts = append(c.restarts, why)
		c.mu.Unlock()
		if first && away != nil {
			away()
		}
	})
	return c
}

// expect fails unless exactly these restarts and gaps were counted.
func (c *feedCounts) expect(t *testing.T, restarts []FeedRestart, gaps []FeedGap) {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	if !slices.Equal(c.restarts, restarts) {
		t.Errorf("the restarts counted are %v, want %v", c.restarts, restarts)
	}
	if !slices.Equal(c.gaps, gaps) {
		t.Errorf("the gaps counted are %v, want %v", c.gaps, gaps)
	}
}

// deleteFeedConsumer deletes the one live feed consumer on the events stream,
// as the broker's reap does, and returns its name in a slice.
func deleteFeedConsumer(ctx context.Context, t *testing.T, q *Queue) []string {
	t.Helper()
	feeds := feedConsumers(ctx, t, q)
	if len(feeds) != 1 {
		t.Fatalf("the events stream holds feed consumers %v, want the one this case opened", feeds)
	}
	if err := q.js.DeleteConsumer(ctx, streamEvents, feeds[0]); err != nil {
		t.Fatalf("delete the feed's consumer: %v", err)
	}
	return feeds
}

// publishFrom is [publishType] for a goroutine other than the test's own,
// where a failure is reported, not fatal.
func publishFrom(ctx context.Context, t *testing.T, q *Queue, kind string) {
	if err := q.Publish(ctx, "crewlet.events."+kind, eventOfType(kind)); err != nil {
		t.Errorf("Publish(%s): %v", kind, err)
	}
}

// A REPEATED EVENT ID IS STORED ONCE BY THE EVENTS STREAM, which carries the
// contract's window as its duplicate window.
//
// A producer retries one sealed event with its id and instant, and every
// reader of the stream was handed both. The event's id travels as the message
// id, so the broker stores the repeat as nothing.
//
// Mutation: publish without the message id, and the stream holds two.
func TestTheEventsStreamStoresARepeatedEventIDOnce(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	q := openForTest(t, Config{})
	ev := eventOfType("agent_turn_completed")
	for range 2 {
		if err := q.Publish(ctx, "crewlet.events.agent_turn_completed", ev); err != nil {
			t.Fatalf("Publish: %v", err)
		}
	}
	stream, err := q.js.Stream(ctx, streamEvents)
	if err != nil {
		t.Fatalf("read the events stream: %v", err)
	}
	info := stream.CachedInfo()
	if info.Config.Duplicates != queue.EventRepeatWindow {
		t.Errorf("the events stream's duplicate window is %v, want the contract's %v",
			info.Config.Duplicates, queue.EventRepeatWindow)
	}
	if info.State.Msgs != 1 {
		t.Errorf("the events stream holds %d messages after one event published twice, want 1",
			info.State.Msgs)
	}
}

// publishType publishes an event of type kind on the event topics.
func publishType(ctx context.Context, t *testing.T, q *Queue, kind string) {
	t.Helper()
	if err := q.Publish(ctx, "crewlet.events."+kind, eventOfType(kind)); err != nil {
		t.Fatalf("Publish(%s): %v", kind, err)
	}
}

// eventOfType is a fresh event of type kind, with an id of its own.
func eventOfType(kind string) *events.Event {
	return &events.Event{ID: uuid.New(), Type: kind, Timestamp: time.Now().UTC(), Source: "feedtest"}
}

// expectHeard waits for the next thing the feed told, and fails unless it is
// want. Bounded as liveness: a feed that went silent is what fails it.
func expectHeard(t *testing.T, heard <-chan string, want string) {
	t.Helper()
	select {
	case got := <-heard:
		if got != want {
			t.Fatalf("the feed told %q, want %q", got, want)
		}
	case <-time.After(time.Minute): //fixedwait:liveness
		t.Fatalf("the feed told nothing in a minute, want %q", want)
	}
}

// feedConsumers is every live feed's consumer on the events stream.
func feedConsumers(ctx context.Context, t *testing.T, q *Queue) []string {
	t.Helper()
	stream, err := q.js.Stream(ctx, streamEvents)
	if err != nil {
		t.Fatalf("read the events stream: %v", err)
	}
	var out []string
	names := stream.ConsumerNames(ctx)
	for name := range names.Name() {
		if strings.HasPrefix(name, "feed_") {
			out = append(out, name)
		}
	}
	if err := names.Err(); err != nil {
		t.Fatalf("list the events stream's consumers: %v", err)
	}
	slices.Sort(out)
	return out
}
