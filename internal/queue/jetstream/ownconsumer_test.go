package jetstream

import (
	"context"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/jsapi/jsapitest"
	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/topics"
)

// ownReader is one reader through a consumer nobody else reads.
type ownReader struct {
	name, stream string
	// read makes the consumer and reads through it. One that goes on until it
	// is stopped is stopped before it answers.
	read func(ctx context.Context) error
	// standing is a reader that leaves its consumer behind to be reaped, since
	// it is stopped by whoever reads it and never has all it came for.
	standing bool
}

// ownReaders is every one the queue has, over q's probe log, its events stream
// and its dead letters, each holding something to read.
func ownReaders(t *testing.T, q *Queue) []ownReader {
	t.Helper()
	ctx, spec := t.Context(), probeDomain()
	log, err := q.DomainLog(ctx, spec.Name)
	if err != nil {
		t.Fatalf("open the log: %v", err)
	}
	appendHeard(t, log, "crewlet.probe.log.repo.a")
	publishType(ctx, t, q, "own")
	letters := topics.DeadLetter("own.letters", "grp")
	if _, err := q.KeepDeadLetter(ctx, letters, "an entry", []byte(`{"v":1}`), []byte("frame")); err != nil {
		t.Fatalf("KeepDeadLetter: %v", err)
	}
	return []ownReader{
		{name: "a peek", stream: spec.Name, read: func(ctx context.Context) error {
			_, err := q.peek(ctx, spec.Name, spec.Subjects, 1, 1)
			return err
		}},
		{name: "a listing of dead letters", stream: streamDeadLetter, read: func(ctx context.Context) error {
			_, err := q.DeadLettersOn(ctx, letters)
			return err
		}},
		{name: "a log's newest records", stream: spec.Name, read: func(ctx context.Context) error {
			_, err := log.Newest(ctx)
			return err
		}},
		{name: "a watch on a log", stream: spec.Name, standing: true, read: func(ctx context.Context) error {
			w, err := log.Watch(ctx, watchFilter, WatchHandler{
				Subject: func(string, uint64) {}, Gap: func(uint64) {}})
			if err == nil {
				w.Stop()
			}
			return err
		}},
		{name: "a live feed", stream: streamEvents, standing: true, read: func(ctx context.Context) error {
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
// of its own, long before a metadata write is asked again: the create is a
// request to the metadata leader, and one it had when it left is answered by
// nobody. Asked for under the first one's name, the second stays with the member
// the first was placed on (jsprovision.MakeOwn), so a watch heard nothing until
// that member was back.
//
// Mutation: ask as a metadata write is asked, and no second create comes; name
// a reader's consumer once, and the second asks for the first over.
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
		if r.standing {
			continue
		}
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
