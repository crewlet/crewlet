package jetstream

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/jsapi/jsapitest"
	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/jetstream/externaltest"
	"github.com/crewlet/crewlet/internal/queue/jetstream/linktest"
	"github.com/crewlet/crewlet/internal/queue/topics"
)

// ownReader is one reader through a consumer nobody else reads.
type ownReader struct {
	name, stream string
	// kind is what its consumer's name says it is for.
	kind string
	// read makes the consumer and reads through it. One that goes on until it
	// is stopped is stopped before it answers.
	read func(ctx context.Context) error
}

// ownReaders is every one the queue has and gives up itself, over q's probe log and
// its events stream, each holding something to read.
func ownReaders(t *testing.T, q *Queue) []ownReader {
	t.Helper()
	ctx, spec := t.Context(), probeDomain()
	log, err := q.DomainLog(ctx, spec.Name)
	if err != nil {
		t.Fatalf("open the log: %v", err)
	}
	appendHeard(t, log, "crewlet.probe.log.repo.a")
	publishType(ctx, t, q, "own")
	return []ownReader{
		{name: "a read of a copy", stream: spec.Name, kind: "copy", read: func(ctx context.Context) error {
			_, drop, err := q.throwaway(ctx, spec.Name, jetstream.ConsumerConfig{FilterSubjects: spec.Subjects})
			if err == nil {
				drop()
			}
			return err
		}},
		{name: "a log's newest records", stream: spec.Name, kind: "newest", read: func(ctx context.Context) error {
			_, err := log.Newest(ctx)
			return err
		}},
		{name: "a watch on a log", stream: spec.Name, kind: "watch", read: func(ctx context.Context) error {
			w, err := log.Watch(ctx, watchFilter, WatchHandler{
				Subject: func(string, uint64) {}, Gap: func(uint64) {}})
			if err == nil {
				w.Stop()
			}
			return err
		}},
		{name: "a live feed", stream: streamEvents, kind: "feed", read: func(ctx context.Context) error {
			unsubscribe, err := q.SubscribeStream(ctx, "crewlet.events.>",
				func(context.Context, string, *events.Event) {}, queue.OnStreamGap(func(context.Context) {}))
			if err != nil {
				return err
			}
			return unsubscribe(ctx)
		}},
	}
}

// A READER WHOSE CONSUMER WAS LOST WITH A MEMBER ASKS FOR ANOTHER, under a name
// of its own, long before a metadata write is asked again (jsprovision.MakeOwn);
// and once it is done it GIVES UP EVERY ONE IT ASKED FOR, the lost one too, which
// its member makes once it is back, for nobody.
//
// Mutation: ask as a metadata write is asked, and no second create comes; name
// the consumer once, and the second asks for the first over; give up only one
// that was made, and the lost one is not; leave a feed's or a watch's to the
// broker's reaper, and the one it read is not.
func TestAReaderWhoseConsumerWasLostAsksForAnother(t *testing.T) {
	t.Parallel()
	ns, q := accountQueue(t, probeDomain())
	timing := q.provisioning()
	timing.OwnTerm, timing.ReAsk = 200*time.Millisecond, 50*time.Millisecond
	q.timing = timing
	for _, r := range ownReaders(t, q) {
		// ONE AT A TIME: two of them read the same stream, whose creates are held.
		t.Run(r.name, func(t *testing.T) {
			creates := jsapitest.Hold(t, ns, jsapitest.ConsumerCreate(r.stream), nats.Token(leaderReadsToken))
			removals := jsapitest.Hold(t, ns, jsapitest.ConsumerDelete(r.stream), nats.Token(leaderReadsToken))
			ctx, cancel := context.WithTimeout(t.Context(), timing.AskTerm-jsprovision.ReadTerm)
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- r.read(ctx) }()
			lost, err := creates.Next(ctx)
			if err != nil {
				t.Fatalf("the reader never asked for a consumer: %v", err)
			}
			again, err := creates.Next(ctx)
			if err != nil {
				t.Fatalf("a reader whose consumer nobody answered for asked for no other: %v", err)
			}
			if lost.Subject() == again.Subject() {
				t.Errorf("the second create asks for the first one's consumer over, on %s", again.Subject())
			}
			if err := again.Pass(); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Errorf("the reader given its second consumer = %v", err)
			}
			if err := removals.GivenUp(ctx, lost, again); err != nil {
				t.Errorf("the reader is done: %v", err)
			}
		})
	}
}

// A CONSUMER ONE READER MAKES FOR ITSELF SAYS WHOSE IT IS, its node's and its
// process's: what the node's next process knows it by, should this one be killed
// ([jsapi.ClearLeft]).
//
// Mutation: name one by the ask alone, and nobody can tell it is left.
func TestAReadersOwnConsumerSaysWhoseItIs(t *testing.T) {
	t.Parallel()
	ns, q := accountQueue(t, probeDomain())
	letters := topics.DeadLetter("own.letters", "grp")
	if _, err := q.KeepDeadLetter(t.Context(), letters, "an entry", []byte(`{"v":1}`), []byte("frame")); err != nil {
		t.Fatalf("KeepDeadLetter: %v", err)
	}
	// Its consumer goes by itself, as every pass's does.
	listing := ownReader{name: "a listing of dead letters", stream: streamDeadLetter, kind: "pass",
		read: func(ctx context.Context) error {
			_, err := q.DeadLettersOn(ctx, letters)
			return err
		}}
	for _, r := range append(ownReaders(t, q), listing) {
		t.Run(r.name, func(t *testing.T) {
			creates := jsapitest.Hold(t, ns, jsapitest.ConsumerCreate(r.stream), nats.Token(leaderReadsToken))
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- r.read(ctx) }()
			create, err := creates.Next(ctx)
			if err != nil {
				t.Fatalf("the reader never asked for a consumer: %v", err)
			}
			whose := jsapi.Account().For(accountNode, accountProcess).OwnConsumer(r.kind, "")
			if name := create.Consumer(); !strings.HasPrefix(name, whose) || name == whose {
				t.Errorf("the reader asked for the consumer %q, want one of its own under %q", name, whose)
			}
			creates.Release()
			if err := create.Answer(); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Errorf("the reader = %v", err)
			}
		})
	}
}

// A READER IS DONE ONCE IT HAS WHAT IT CAME FOR, not once the broker has said its
// consumer is gone: the removal is a request to the metadata leader too, and one
// lost with a member that left held a reader that had read everything.
//
// Mutation: ask for the removal and wait, and the reader is still going when its
// removal is asked for and unanswered; ask for none, and nothing is.
func TestAReaderDoesNotWaitForItsConsumersRemoval(t *testing.T) {
	t.Parallel()
	ns, q := accountQueue(t, probeDomain())
	for _, r := range ownReaders(t, q) {
		t.Run(r.name, func(t *testing.T) {
			removals := jsapitest.Hold(t, ns, jsapitest.ConsumerDelete(r.stream), nats.Token(leaderReadsToken))
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- r.read(ctx) }()
			if _, err := removals.Next(ctx); err != nil {
				t.Fatalf("the reader never had its consumer removed: %v", err)
			}
			select {
			case err := <-done:
				if err != nil {
					t.Errorf("the reader = %v", err)
				}
			case <-time.After(jsprovision.ReadTerm * 5): //fixedwait:liveness
				t.Error("the reader has what it came for and still waits for its consumer's removal")
			}
		})
	}
}

// openFeed opens a live feed of every event on q, which hears nothing of them.
func openFeed(ctx context.Context, q *Queue) (queue.Unsubscribe, error) {
	return q.SubscribeStream(ctx, "crewlet.events.>", func(context.Context, string, *events.Event) {})
}

// A CONSUMER REPLACED WHILE THE BROKER STILL HOLDS IT IS GIVEN UP: one a feed or a
// watch took for lost, on silence from its member, serves nobody any longer.
//
// Mutation: leave the one before it to the broker's reaper, and the stream holds two.
func TestAConsumerTakenForLostIsGivenUp(t *testing.T) {
	t.Parallel()
	ctx, spec := t.Context(), probeDomain()
	q := domainQueue(t, spec)
	silent := jetstream.ErrNoHeartbeat

	unsubscribe, err := openFeed(ctx, q)
	if err != nil {
		t.Fatalf("SubscribeStream: %v", err)
	}
	t.Cleanup(func() { _ = unsubscribe(context.WithoutCancel(ctx)) })
	q.mu.Lock()
	f := q.feeds[0]
	q.mu.Unlock()
	feed := madeFor(ctx, t, q, streamEvents, "feed")
	f.lose(1, silent, false)
	waitUntil(t, "the feed's next consumer to stand alone", func() bool {
		now := madeFor(ctx, t, q, streamEvents, "feed")
		return len(now) == 1 && !slices.Equal(now, feed)
	})

	log, err := q.DomainLog(ctx, spec.Name)
	if err != nil {
		t.Fatalf("open the log: %v", err)
	}
	w, _ := watchLog(t, log)
	watch := madeFor(ctx, t, q, spec.Name, "watch")
	w.failed(1, silent)
	waitUntil(t, "the watch's next consumer to stand alone", func() bool {
		now := madeFor(ctx, t, q, spec.Name, "watch")
		return len(now) == 1 && !slices.Equal(now, watch)
	})
}

// A FEED THAT COULD NOT BEGIN GIVES UP THE CONSUMER IT MADE, which nobody else
// knows of: its caller asks again, and each failure would leave one more.
//
// Mutation: answer the failure alone, and nothing asks for its removal.
func TestAFeedThatCouldNotBeginGivesUpItsConsumer(t *testing.T) {
	t.Parallel()
	ns, q := accountQueue(t, probeDomain())
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	publishType(ctx, t, q, "own")
	hold := func(subject string) *jsapitest.Held {
		return jsapitest.Hold(t, ns, subject, nats.Token(leaderReadsToken))
	}
	creates, removals := hold(jsapitest.ConsumerCreate(streamEvents)), hold(jsapitest.ConsumerDelete(streamEvents))
	began := make(chan error, 1)
	go func() {
		_, err := openFeed(ctx, q)
		began <- err
	}()
	create, err := creates.Next(ctx)
	if err != nil {
		t.Fatalf("the feed never asked for a consumer: %v", err)
	}
	// THE READ AFTER THE CREATE, which says whether the stream is still the one the feed began on.
	born := hold(jsapitest.StreamInfo(streamEvents))
	if err := create.Pass(); err != nil {
		t.Fatal(err)
	}
	read, err := born.Next(ctx)
	if err != nil {
		t.Fatalf("the feed never read its stream again: %v", err)
	}
	if err := read.Refuse(server.NewJSInsufficientResourcesError()); err != nil {
		t.Fatal(err)
	}
	if err := <-began; err == nil {
		t.Error("a feed whose stream could not be read began all the same")
	}
	if err := removals.GivenUp(ctx, create); err != nil {
		t.Errorf("the feed did not begin: %v", err)
	}
}

// A FEED THAT BEGAN AS ITS QUEUE STOPPED IS ENDED, and its caller told: the stop may
// have ended the open ones already, and closes the connection next.
//
// Mutation: hand it over, and the caller holds a feed of a queue that is gone.
func TestAFeedThatBeganAsItsQueueStoppedIsEnded(t *testing.T) {
	t.Parallel()
	ns, q := accountQueue(t, probeDomain())
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	publishType(ctx, t, q, "own")
	creates := jsapitest.Hold(t, ns, jsapitest.ConsumerCreate(streamEvents), nats.Token(leaderReadsToken))
	removals := jsapitest.Hold(t, ns, jsapitest.ConsumerDelete(streamEvents), nats.Token(leaderReadsToken))
	began := make(chan error, 1)
	go func() {
		_, err := openFeed(ctx, q)
		began <- err
	}()
	create, err := creates.Next(ctx)
	if err != nil {
		t.Fatalf("the feed never asked for a consumer: %v", err)
	}
	// THE STOP IS HELD at a dead letter it waits for, its connection still open.
	q.keeping.Begin()
	stopping := make(chan struct{})
	begun := sync.OnceFunc(func() { close(stopping) })
	q.stopWaits = func(what stopWait) {
		if what == waitForKeeps {
			begun()
		}
	}
	stopped := make(chan error, 1)
	go func() { stopped <- q.Stop(ctx) }()
	<-stopping
	if err := create.Pass(); err != nil {
		t.Fatal(err)
	}
	if err := <-began; !errors.Is(err, ErrClosed) {
		t.Errorf("the feed that began as its queue stopped = %v, want %v", err, ErrClosed)
	}
	if err := removals.GivenUp(ctx, create); err != nil {
		t.Errorf("the feed was never ended: %v", err)
	}
	q.keeping.End()
	if err := <-stopped; err != nil {
		t.Errorf("Stop: %v", err)
	}
}

// A STOPPED QUEUE LEAVES NOTHING IT MADE FOR ITSELF: not a feed nobody unsubscribed,
// nor one unsubscribed, or a watch stopped, just before. What a stop leaves, the
// broker keeps for a minute counted from its member's own start.
//
// Mutation: close the connection over the open feeds, and theirs stay.
func TestAStoppedQueueLeavesNoConsumerOfItsOwn(t *testing.T) {
	t.Parallel()
	ctx, spec := t.Context(), probeDomain()
	q := domainQueue(t, spec)
	node, err := q.Peer(ctx)
	if err != nil {
		t.Fatalf("open a second node on the broker: %v", err)
	}
	stop := sync.OnceValue(func() error { return node.Stop(context.WithoutCancel(ctx)) })
	t.Cleanup(func() { _ = stop() })
	var last queue.Unsubscribe
	for range 3 {
		if last, err = openFeed(ctx, node); err != nil {
			t.Fatalf("SubscribeStream: %v", err)
		}
	}
	log, err := node.DomainLog(ctx, spec.Name)
	if err != nil {
		t.Fatalf("open the log: %v", err)
	}
	w, _ := watchLog(t, log)
	if feeds, watches := madeFor(ctx, t, q, streamEvents, "feed"), madeFor(ctx, t, q, spec.Name, "watch"); len(feeds) != 3 ||
		len(watches) != 1 {
		t.Fatalf("the node made the feeds %q and the watches %q, want three and one", feeds, watches)
	}
	if err := last(ctx); err != nil {
		t.Errorf("unsubscribe: %v", err)
	}
	w.Stop()
	if err := stop(); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	waitUntil(t, "what the stopped node made for itself to be gone", func() bool {
		return len(madeFor(ctx, t, q, streamEvents, "feed")) == 0 && len(madeFor(ctx, t, q, spec.Name, "watch")) == 0
	})
}

// A STOP RETURNS ONCE THE BROKER HAS TAKEN WHAT IT GAVE UP, however far away it is: an
// embedded one ends right after, and a removal still on its way would be lost with it.
//
// Mutation: close the connection right behind the last removal, and a look as the stop
// returns still finds its consumer.
func TestAStopReturnsOnceTheBrokerTookItsRemovals(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	srv := externaltest.Start(t, queue.MaxPayloadBytes)
	link := linktest.Lagging(t, srv.HostPort())
	q := newQueueWith(t, Config{URL: "nats://" + link.Addr(), Token: externaltest.Token})
	near := newQueueWith(t, Config{URL: srv.URL(), Token: externaltest.Token})
	if _, err := openFeed(ctx, q); err != nil {
		t.Fatalf("SubscribeStream: %v", err)
	}
	if made := madeFor(ctx, t, near, streamEvents, "feed"); len(made) != 1 {
		t.Fatalf("the broker holds the feeds %q, want one", made)
	}
	link.Lag(leafLag)
	if err := q.Stop(ctx); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if left := madeFor(ctx, t, near, streamEvents, "feed"); len(left) != 0 {
		t.Errorf("the queue has stopped, and the broker still holds its feed %q", left)
	}
}

// madeFor is every consumer of stream a client made for itself, for what kind says.
func madeFor(ctx context.Context, t *testing.T, q *Queue, stream, kind string) []string {
	t.Helper()
	var out []string
	meta, err := jsapi.NewMeta(q.js)
	if err == nil {
		err = meta.ConsumerNames(ctx, stream, func(name string) error {
			if strings.HasPrefix(name, kind+"_") {
				out = append(out, name)
			}
			return nil
		})
	}
	if err != nil {
		t.Fatalf("list the consumers of %s: %v", stream, err)
	}
	return out
}
