package jetstream

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/jsapi/jsapitest"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/jetstream/externaltest"
)

// MAIL THE BROKER LOADS SLOWER THAN A POLL IS HANDED OUT, to both kinds of reader: every
// poll ended before the broker looked at it, so the mailbox stood still for good and
// nothing said so. In the broker's own words, with every poll over by then
// ([jsapitest.SlowLoads]).
//
// Mutation: never ask without an expiry ([waitsInVain]), and neither reader gets a thing.
func TestMailThatLoadsSlowerThanAPollIsHandedOut(t *testing.T) {
	t.Parallel()
	for name, attach := range map[string]func(t *testing.T, q *Queue, topic, group string, got chan<- *events.Event) error{
		"one at a time": func(t *testing.T, q *Queue, topic, group string, got chan<- *events.Event) error {
			return q.Subscribe(t.Context(), topic, group, func(_ context.Context, e *events.Event) queue.Result {
				got <- e
				return queue.Ack()
			})
		},
		"a batch": func(t *testing.T, q *Queue, topic, group string, got chan<- *events.Event) error {
			return q.SubscribeBatch(t.Context(), topic, group, func(_ context.Context, evs []*events.Event) queue.Result {
				for _, e := range evs {
					got <- e
				}
				return queue.Ack()
			}, func(*events.Event) string { return "c1" }, nil)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv := externaltest.Start(t, queue.MaxPayloadBytes)
			q := newQueueWith(t, testTimings(Config{URL: srv.URL(), Token: externaltest.Token}))
			topic, group := seatInbox(name), seatGroup(name)
			if _, err := q.EnsureSubscription(t.Context(), topic, group); err != nil {
				t.Fatal(err)
			}
			jsapitest.SlowLoads(t, srv.NATS(), jsapitest.ConsumerNext(q.mustStream(t, topic)), nil, nats.Token(externaltest.Token))
			got := make(chan *events.Event, 8)
			if err := attach(t, q, topic, group, got); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			for n := range 3 {
				sent := ev(n)
				if err := q.Publish(t.Context(), topic, sent); err != nil {
					t.Fatal(err)
				}
				select {
				case e := <-got:
					if e.ID != sent.ID {
						t.Fatalf("message %d brought %s, want %s", n, e.ID, sent.ID)
					}
				case <-ctx.Done():
					t.Fatalf("message %d never came: the broker holds it and answers every poll with nothing", n)
				}
			}
		})
	}
}

// A RETURN GOES BACK BEHIND MAIL THAT LOADS SLOWER THAN A POLL, as behind any other that
// waits: a poll that ran out is no word that none does ([jsapi.RanOut]). One message at a
// time, so that no drain holds both.
//
// READ OFF THE WIRE, in the order the broker is told: sent too early, the return comes due
// a moment later, and whether it then beats the next read is a race.
//
// Mutation: send what is owed once a poll ran out, and it is out as the next read comes.
func TestAReturnGoesBackBehindMailThatLoadsSlowerThanAPoll(t *testing.T) {
	t.Parallel()
	for name, attach := range map[string]func(q *Queue, topic string, h queue.Handler) error{
		"one at a time": func(q *Queue, topic string, h queue.Handler) error {
			return q.Subscribe(t.Context(), topic, "g", h)
		},
		"a batch": func(q *Queue, topic string, h queue.Handler) error {
			return q.SubscribeBatch(t.Context(), topic, "g", func(ctx context.Context, evs []*events.Event) queue.Result {
				return h(ctx, evs[0])
			}, func(*events.Event) string { return "c" }, queue.NewBatchOptions(0, 1))
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			const topic = "returns.slow"
			srv := externaltest.Start(t, queue.MaxPayloadBytes)
			cfg := testTimings(Config{URL: srv.URL(), Token: externaltest.Token})
			cfg.NakDelay, cfg.NakCeiling = time.Millisecond, time.Millisecond
			q := newQueueWith(t, cfg)
			if _, err := q.EnsureSubscription(t.Context(), topic, "g"); err != nil {
				t.Fatal(err)
			}
			wire, err := nats.Connect(srv.URL(), nats.Token(externaltest.Token))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(wire.Close)
			answers, err := wire.SubscribeSync("$JS.ACK.>")
			if err != nil {
				t.Fatal(err)
			}
			if err := wire.Flush(); err != nil {
				t.Fatal(err)
			}
			var seen atomic.Int32
			returned := func() bool {
				// What the broker was told before this read has arrived once this is answered.
				if wire.Flush() != nil {
					return false // the case is over
				}
				for {
					m, none := answers.NextMsg(time.Nanosecond)
					if none != nil {
						return false
					}
					if strings.HasPrefix(string(m.Data), "-NAK") {
						return true
					}
				}
			}
			jsapitest.SlowLoads(t, srv.NATS(), jsapitest.ConsumerNext(q.mustStream(t, topic)), func() {
				if seen.Load() == 1 && returned() {
					t.Error("the return was sent while the other message waited: a poll that ran out was taken for none waiting")
				}
			}, nats.Token(externaltest.Token))
			passed, waiting := ev(1), ev(2)
			if err := q.Publish(t.Context(), topic, passed); err != nil {
				t.Fatal(err)
			}
			ran := make(chan *events.Event, 8)
			published, counted := make(chan struct{}), make(chan struct{})
			if err := attach(q, topic, func(ctx context.Context, e *events.Event) queue.Result {
				first := seen.Add(1) == 1
				if first {
					if err := q.Publish(ctx, topic, waiting); err != nil {
						t.Errorf("publish the one that waits: %v", err)
					}
					close(published)
					select {
					case <-counted:
					case <-ctx.Done():
					}
				}
				ran <- e
				if first {
					return queue.Pass("newer_record", errors.New("a peer reads it"))
				}
				return queue.Ack()
			}); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			// Every poll here is over at once, so it gives the broker no time to count the message: "none waits"
			// would be its true word until it has.
			select {
			case <-published:
			case <-ctx.Done():
				t.Fatal("the first message never ran")
			}
			awaitConsumer(t, q, topic, "g", "the consumer to count the one that waits", func(info *jetstream.ConsumerInfo) bool {
				return int(info.NumPending)+info.NumAckPending == 2
			})
			close(counted)
			for i, want := range []*events.Event{passed, waiting, passed} {
				select {
				case e := <-ran:
					if e.ID != want.ID {
						t.Fatalf("message %d to run was %s, want %s: what was passed goes back behind what waited", i+1, e.ID, want.ID)
					}
				case <-ctx.Done():
					t.Fatalf("message %d never ran", i+1)
				}
			}
		})
	}
}

// ONLY THE BROKER'S WORD COUNTS A PULL: that it ran out brings the one with no expiry
// nearer, and has it next where that word came a whole wait late; a message or "none" puts
// it off by all ten. What ended otherwise does neither, or a reader that is stopped or
// refused now and then would never come to it; and one with no expiry that ended so is
// owed again, behind one more wait.
//
// Mutations, each red: count every pull sent; count one that came late as any other, or
// not at all once it was given up; take any late one for ten; begin again at a stop, or at
// a refusal; leave the count at a message, or at "none"; forget the one owed once it is
// sent; send it again at once.
func TestOnlyTheBrokersWordCountsAPullThatRanOut(t *testing.T) {
	t.Parallel()
	const wait = pullGrace / 2 // so one a whole wait late is still counted
	stopped := func(_ *lossyPull, _ sentPull, stop func()) { stop() }
	refused := func(p *lossyPull, to sentPull, _ func()) { p.status(to, "408", "Requests Pending") }
	late := func(after time.Duration) func(*lossyPull, sentPull, func()) {
		return func(p *lossyPull, to sentPull, _ func()) {
			time.Sleep(after) //fixedwait:simulated the load outlasts the pull
			p.ranOut(to)
		}
	}
	for name, c := range map[string]struct {
		before int
		ends   func(p *lossyPull, to sentPull, stop func())
		// more is how many pulls state a wait from there to the next that states none.
		more int
	}{
		"a stop":            {5, stopped, 5},
		"another one stood": {5, refused, 5},
		"the lead moved": {5, func(p *lossyPull, to sentPull, _ func()) {
			p.status(to, "409", "Leadership Change")
		}, 5},
		"ran out hardly late":           {5, late(2*wait - time.Nanosecond), 4},
		"a whole wait late":             {5, late(2 * wait), 0},
		"after it was given up":         {5, late(wait + 2*pullGrace), 0},
		"a message":                     {5, func(p *lossyPull, to sentPull, _ func()) { p.mail(to) }, 10},
		"none held":                     {10, func(p *lossyPull, to sentPull, _ func()) { p.nothing(to) }, 10},
		"a stop, with no expiry":        {10, stopped, 1},
		"another stood, with no expiry": {10, refused, 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				p := newLossyPull(t, func(context.Context, int) bool { return false })
				one := func(ends func(*lossyPull, sentPull, func())) (stated time.Duration) {
					ctx, stop := context.WithCancel(t.Context())
					defer stop()
					done := make(chan struct{})
					go func() {
						defer close(done)
						_, _, _ = p.ask(ctx, 1, 0, wait, time.Hour)
					}()
					to := <-p.sent
					ends(p, to, stop)
					<-done
					return to.wait
				}
				ranOut := func(p *lossyPull, to sentPull, _ func()) { p.ranOut(to) }
				for n := range c.before {
					if one(ranOut) != wait {
						t.Fatalf("pull %d stated no wait, with %d run out before it", n+1, n)
					}
				}
				if stated := one(c.ends); (stated == 0) != (c.before == waitsInVain) {
					t.Fatalf("the pull after %d that ran out stated a wait of %v", c.before, stated)
				}
				more := 0
				for more <= c.more && one(ranOut) != 0 {
					more++
				}
				if more != c.more {
					t.Fatalf("%d pulls stated a wait after it, want %d and then one that states none", more, c.more)
				}
			})
		})
	}
}

// A PULL WITH NO EXPIRY MAY BE LOST LIKE ANY OTHER, and no end of the broker's own comes to
// it: a mailbox's is found lost and sent again, still with none, and the state log's
// reader waits no longer for it than for one that had a wait, and asks so again.
//
// Mutations, each red: leave the mailbox's unlooked after; state the wait on the second
// one; have the state log's reader stand by one that is lost.
func TestAPullWithNoExpiryThatIsLostIsSentAgain(t *testing.T) {
	t.Parallel()
	inVain := func(t *testing.T, lost bool) *lossyPull {
		p := newLossyPull(t, func(context.Context, int) bool { return lost })
		p.vain = waitsInVain
		return p
	}
	t.Run("a mailbox's", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			p := inVain(t, true)
			done := make(chan error, 1)
			go func() {
				got, _, err := p.ask(t.Context(), 1, 0, time.Second, time.Hour)
				if err == nil && len(got) != 1 {
					err = fmt.Errorf("it brought %d messages, want 1", len(got))
				}
				done <- err
			}()
			first, again := <-p.sent, <-p.sent
			if first.wait != 0 || again.wait != 0 {
				t.Errorf("the pulls stated waits of %v and %v, want none", first.wait, again.wait)
			}
			p.mail(again)
			if err := <-done; err != nil {
				t.Errorf("the read whose pull was lost: %v", err)
			}
		})
	})
	t.Run("the state log's", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			const wait = 500 * time.Millisecond
			p := inVain(t, false)
			begun := time.Now()
			if got, err := p.fetch(t.Context(), 1, 0, wait); len(got) != 0 || err != nil {
				t.Fatalf("a fetch whose pull was lost returned %d records, %v", len(got), err)
			}
			if took := time.Since(begun); took > wait+pullGrace {
				t.Errorf("it took %v, want %v at most", took, wait+pullGrace)
			}
			if lost := <-p.sent; lost.wait != 0 {
				t.Errorf("the pull stated a wait of %v, want none", lost.wait)
			}
			for _, stated := range []bool{true, false} {
				done := make(chan int, 1)
				go func() {
					got, _ := p.fetch(t.Context(), 1, 0, wait)
					done <- len(got)
				}()
				to := <-p.sent
				if (to.wait != 0) != stated {
					t.Fatalf("a pull after the lost one stated a wait of %v, want one stated: %v", to.wait, stated)
				}
				if stated {
					time.Sleep(wait)
					p.ranOut(to)
				} else {
					p.mail(to)
				}
				if got, want := <-done, map[bool]int{false: 1}[stated]; got != want {
					t.Errorf("the fetch returned %d records, want %d", got, want)
				}
			}
		})
	})
}
