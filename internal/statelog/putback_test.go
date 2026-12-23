package statelog_test

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	js "github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
)

// A STRICT LOG'S READER GOES BACK TO ITS CHECKPOINT WHEN A FETCH FAILS, for a record the
// broker counts as delivered and the node never had: at the hole it leaves, the node's
// rows stand still, its own writes unanswered, until the broker's 30 s ack window ends.
// Where the broker lost the consumer they stand still for good.
//
// The consumer's own count tells which it was: it starts anew where the reader is put back,
// and counts a record that waited out the ack window twice.
//
// Mutations: the reader left where it is, and the lost consumer's case never ends while the
// others wait out the ack window; put back only for a delivery known to be lost, and the
// second and third cases do.
func TestAStrictReaderGoesBackForWhatNeverArrived(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		// failing is the node's own fetch, by its number, that fails; zero is none.
		failing int64
		// arrange leaves a's reader without a record the log holds, and has a running.
		arrange func(t *testing.T, q *js.Queue, a, b *wiredNode, hold *storetest.CommitHold)
	}{
		"a delivery lost, and one after it": {
			arrange: func(t *testing.T, q *js.Queue, a, b *wiredNode, _ *storetest.CommitHold) {
				b.mustWrite(t, "lost")
				loseNext(t, q, a)
				b.mustWrite(t, "after")
				a.start()
			},
		},
		// NOTHING ELSE SHOWS IT: only the pull's own end, as a consumer's leader moves.
		"the log's last delivery lost, and a fetch that fails": {
			failing: 2,
			arrange: func(t *testing.T, q *js.Queue, a, b *wiredNode, _ *storetest.CommitHold) {
				b.mustWrite(t, "lost")
				loseNext(t, q, a)
				a.start()
			},
		},
		"the broker lost the consumer": {
			arrange: func(t *testing.T, q *js.Queue, a, b *wiredNode, _ *storetest.CommitHold) {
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
		// A REJOIN THAT FOUND NO DONOR runs the same runner again on the same reader.
		"the loop ended with a write at its commit, and runs again": {
			arrange: endAtACommit(func(t *testing.T, b *wiredNode) { b.mustWrite(t, "held") }),
		},
		// WHOSE CHECKPOINT COMMITS BESIDE THE LOOP.
		"the loop ended with a barrier at its commit, and runs again": {
			arrange: endAtACommit(func(t *testing.T, b *wiredNode) {
				if _, err := b.barrier(t.Context()); err != nil {
					t.Fatalf("barrier: %v", err)
				}
			}),
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			q := soloBroker(t, js.Config{})
			hold := storetest.HoldCommits(t)
			a := newWiredNodeWith(t, q, "node-a", wiredOptions{
				store: store.Options{WrapDriver: hold.Wrap},
				reader: func(f statelog.Fetcher) statelog.Fetcher {
					return &failingFetches{Fetcher: f, nth: tc.failing}
				},
			})
			b := running(newWiredNode(t, q, "node-b"))
			tc.arrange(t, q, a, b, hold)

			_, last, err := a.log.Bounds(t.Context())
			if err != nil {
				t.Fatalf("read the log's end: %v", err)
			}
			until(t, "the rows at the log's end", func() bool { return a.runner.Committed().Seq >= last })
			if by := consumerDelivered(t, q, a); by.Consumer > by.Stream {
				t.Fatalf("the rows reached %d by a consumer that counts %d deliveries of %d records: they "+
					"waited out its ack window", last, by.Consumer, by.Stream)
			}
		})
	}
}

// endAtACommit ends a's loop with the record that held writes at its commit and one more
// behind it, and runs it again.
func endAtACommit(held func(t *testing.T, b *wiredNode)) func(*testing.T, *js.Queue, *wiredNode,
	*wiredNode, *storetest.CommitHold) {

	return func(t *testing.T, _ *js.Queue, a, b *wiredNode, hold *storetest.CommitHold) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		ended := make(chan error, 1)
		go func() { ended <- a.runner.Run(ctx) }()
		before := b.mustWrite(t, "before")
		until(t, "the write before", func() bool { return a.runner.Committed().Seq >= before.Seq })
		hold.Arm()
		held(t, b)
		if err := hold.AwaitHeld(t.Context(), 1); err != nil {
			t.Fatalf("the record never reached its commit: %v", err)
		}
		b.mustWrite(t, "behind")
		cancel()
		hold.ReleaseFailing(errors.New("the loop ended before the commit returned"))
		if err := <-ended; !errors.Is(err, context.Canceled) {
			t.Fatalf("the first loop ended with %v", err)
		}
		a.start()
	}
}

// A HOLE THE LOG WILL NEVER FILL IS WAITED AT WHERE THE READER STANDS, its consumer holding
// what came after it in flight: the reader goes back to the checkpoint once for a fetch that
// fails, as for any other, and not at each turn of the wait. Put back at each, it would be a
// replicated write twice a second from every node that lacks the record.
//
// Mutation: the reader put back at each turn, and the count grows with the fetches.
func TestAHoleIsWaitedAtWhereTheReaderStands(t *testing.T) {
	t.Parallel()
	q := soloBroker(t, js.Config{})
	var fetches *failingFetches
	a := newWiredNodeWith(t, q, "node-a", wiredOptions{reader: func(f statelog.Fetcher) statelog.Fetcher {
		fetches = &failingFetches{Fetcher: f}
		return fetches
	}})
	b := running(newWiredNode(t, q, "node-b"))
	before := b.mustWrite(t, "before")
	fetches.missing = b.mustWrite(t, "gone").Seq
	b.mustWrite(t, "after")
	a.start()
	until(t, "the rows up to the hole", func() bool { return a.runner.Committed().Seq >= before.Seq })

	opened := fetches.putBack.Load()
	fetches.awaitTurns(t, 4)
	if n := fetches.putBack.Load() - opened; n != 0 {
		t.Fatalf("the reader was put back %d time(s) while the loop waited at the hole and no fetch failed", n)
	}
	fetches.next.Store(true)
	until(t, "the reader put back once a fetch failed", func() bool { return fetches.putBack.Load() > opened })
	fetches.awaitTurns(t, 4)
	if n := fetches.putBack.Load() - opened; n != 1 {
		t.Errorf("the reader was put back %d time(s) for one fetch that failed", n)
	}
	if at := a.runner.Committed(); at.Seq != before.Seq {
		t.Errorf("the checkpoint is %d, want %d: a strict log's loop applied past a hole", at.Seq, before.Seq)
	}
}

// failingFetches counts the fetches of a node's reader and the times it was put back, and
// fails the fetches a case names, as a pull whose consumer's leader moved ends, taking
// nothing the broker delivered.
type failingFetches struct {
	statelog.Fetcher

	// nth is the fetch, by its number, that fails; zero is none.
	nth     int64
	fetches atomic.Int64
	putBack atomic.Int64

	// next has the next fetch to begin fail, once.
	next atomic.Bool

	// missing is a record no fetch hands over, as if the log had lost it; zero is none.
	missing uint64
}

func (f *failingFetches) Fetch(ctx context.Context, maxMessages, maxBytes int, wait time.Duration) ([]statelog.Message, error) {
	if f.fetches.Add(1) == f.nth || f.next.CompareAndSwap(true, false) {
		return nil, errors.New("the pull ended with its consumer's leader")
	}
	got, err := f.Fetcher.Fetch(ctx, maxMessages, maxBytes, wait)
	return slices.DeleteFunc(got, func(m statelog.Message) bool { return m.Seq == f.missing }), err
}

func (f *failingFetches) ResumeAt(ctx context.Context, after uint64) error {
	err := f.Fetcher.ResumeAt(ctx, after)
	if err == nil {
		f.putBack.Add(1)
	}
	return err
}

// awaitTurns waits until the loop has begun n more fetches than when it is called.
func (f *failingFetches) awaitTurns(t *testing.T, n int64) {
	t.Helper()
	from := f.fetches.Load()
	until(t, "the loop's next fetches", func() bool { return f.fetches.Load() >= from+n })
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

// consumerDelivered is what the consumer n reads has delivered: its own count of them, and
// the newest one's place on the log.
func consumerDelivered(t *testing.T, q *js.Queue, n *wiredNode) jetstream.SequenceInfo {
	t.Helper()
	cons, err := q.JetStream().Consumer(t.Context(), n.spec.Name, n.consumer.Name())
	if err != nil {
		t.Fatalf("look up the node's consumer: %v", err)
	}
	return cons.CachedInfo().Delivered
}
