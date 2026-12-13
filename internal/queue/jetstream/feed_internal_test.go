package jetstream

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/queue"
)

// A LIVE FEED WHOSE CONSUMER THE BROKER STOPPED SERVING RESUMES, AND SAYS SO.
//
// The broker reaps a feed's consumer a minute after its client went away, and
// a feed that kept pulling from the reaped one was silent for the rest of the
// process, its subscriber never told. Deleted here through the broker, as the
// reap does, rather than waited out: the feed must begin a consumer of its own
// again, tell its subscriber of the gap before any event after it, and count
// the gap.
//
// Mutation: have the feed's supervisor end at a loss instead of replacing the
// consumer, and neither the gap nor the event after it ever arrives.
func TestALiveFeedWhoseConsumerTheBrokerStoppedServingResumesAndSaysSo(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	q := openForTest(t, Config{})
	var mu sync.Mutex
	var counted []FeedGap
	q.OnFeedGap(func(why FeedGap) {
		mu.Lock()
		counted = append(counted, why)
		mu.Unlock()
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

	feeds := feedConsumers(ctx, t, q)
	if len(feeds) != 1 {
		t.Fatalf("the events stream holds feed consumers %v, want the one this case opened", feeds)
	}
	if err = q.js.DeleteConsumer(ctx, streamEvents, feeds[0]); err != nil {
		t.Fatalf("delete the feed's consumer: %v", err)
	}
	expectHeard(t, heard, "gap")
	publishType(ctx, t, q, "after")
	expectHeard(t, heard, "after")

	if now := feedConsumers(ctx, t, q); len(now) != 1 || now[0] == feeds[0] {
		t.Errorf("the feed's consumers after the loss are %v, want one in place of %s", now, feeds[0])
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(counted, []FeedGap{FeedLost}) {
		t.Errorf("the gaps counted are %v, want the one loss", counted)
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
