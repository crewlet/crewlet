package statelog_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	js "github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/statelog"
)

// A STRICT LOG'S READER GOES BACK TO ITS CHECKPOINT WHEN A FETCH FAILS, for a record the
// broker counts as delivered and the node never had: at the hole it leaves, the node's
// rows stand still, its own writes unanswered, until the broker's 30 s ack window ends.
// Where the broker lost the consumer they stand still for good.
//
// Mutations: the reader left where it is, and the first two cases wait out the ack window
// on the consumer they began with, and the third never ends; only a delivery known to be
// lost sending it back, and the last two do.
func TestAStrictReaderGoesBackForWhatNeverArrived(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		// failing is the node's own fetch, by its number, that fails; zero is none.
		failing int64
		// arrange leaves a's reader without a record the log holds, and has a running.
		arrange func(t *testing.T, q *js.Queue, a, b *wiredNode)
	}{
		"a delivery lost, and one after it": {
			arrange: func(t *testing.T, q *js.Queue, a, b *wiredNode) {
				b.mustWrite(t, "lost")
				loseNext(t, q, a)
				b.mustWrite(t, "after")
				a.start()
			},
		},
		// NOTHING ELSE SHOWS IT: only the pull's own end, as a consumer's leader moves.
		"the log's last delivery lost, and a fetch that fails": {
			failing: 2,
			arrange: func(t *testing.T, q *js.Queue, a, b *wiredNode) {
				b.mustWrite(t, "lost")
				loseNext(t, q, a)
				a.start()
			},
		},
		"the broker lost the consumer": {
			arrange: func(t *testing.T, q *js.Queue, a, b *wiredNode) {
				a.start()
				before := b.mustWrite(t, "before")
				until(t, "the write before the loss", func() bool {
					return a.runner.Committed().Seq >= before.Seq
				})
				if err := q.JetStream().DeleteConsumer(t.Context(), a.spec.Name, a.consumer.Name()); err != nil {
					t.Fatalf("delete the consumer: %v", err)
				}
				b.mustWrite(t, "after")
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			q := soloBroker(t, js.Config{})
			a := newWiredNodeWith(t, q, "node-a", wiredOptions{
				reader: func(f statelog.Fetcher) statelog.Fetcher {
					return &failingOnce{Fetcher: f, nth: tc.failing}
				},
			})
			b := running(newWiredNode(t, q, "node-b"))
			placed := consumerCreated(t, q, a)
			tc.arrange(t, q, a, b)

			_, last, err := a.log.Bounds(t.Context())
			if err != nil {
				t.Fatalf("read the log's end: %v", err)
			}
			until(t, "the rows at the log's end", func() bool { return a.runner.Committed().Seq >= last })
			if again := consumerCreated(t, q, a); again.Equal(placed) {
				t.Fatalf("the rows reached %d on the consumer that lost the delivery: they waited out "+
					"its ack window", last)
			}
		})
	}
}

// failingOnce fails its nth fetch, as a pull whose consumer's leader moved ends, taking
// nothing the broker delivered.
type failingOnce struct {
	statelog.Fetcher
	nth, fetches int64
}

func (f *failingOnce) Fetch(ctx context.Context, maxMessages, maxBytes int, wait time.Duration) ([]statelog.Message, error) {
	if atomic.AddInt64(&f.fetches, 1) == f.nth {
		return nil, errors.New("the pull ended with its consumer's leader")
	}
	return f.Fetcher.Fetch(ctx, maxMessages, maxBytes, wait)
}

// mustWrite writes the object id on n.
func (n *wiredNode) mustWrite(t *testing.T, id string) statelog.Position {
	t.Helper()
	res, err := n.write(t.Context(), probeSubject(id), statelog.Position{})
	if err != nil {
		t.Fatalf("write %s: %v", id, err)
	}
	return res.Position
}

// loseNext has the broker deliver the next record of n's consumer, and n never get it.
func loseNext(t *testing.T, q *js.Queue, n *wiredNode) {
	t.Helper()
	cons, err := q.JetStream().Consumer(t.Context(), n.spec.Name, n.consumer.Name())
	if err != nil {
		t.Fatalf("look up the node's consumer: %v", err)
	}
	if _, err := cons.Next(jetstream.FetchMaxWait(heldBudget)); err != nil {
		t.Fatalf("take the delivery to lose: %v", err)
	}
}

// consumerCreated is when the broker made the consumer n reads now.
func consumerCreated(t *testing.T, q *js.Queue, n *wiredNode) time.Time {
	t.Helper()
	cons, err := q.JetStream().Consumer(t.Context(), n.spec.Name, n.consumer.Name())
	if err != nil {
		t.Fatalf("look up the node's consumer: %v", err)
	}
	return cons.CachedInfo().Created
}
