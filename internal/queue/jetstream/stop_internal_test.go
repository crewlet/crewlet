package jetstream

import (
	"context"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/jetstream/externaltest"
	"github.com/crewlet/crewlet/internal/queue/jetstream/linktest"
	"github.com/crewlet/crewlet/internal/queue/topics"
)

// stopWaitingFor stops q beside the case: waiting is closed as the stop begins to
// wait for what, and stopped holds its answer once it returns.
func stopWaitingFor(q *Queue, what stopWait) (waiting <-chan struct{}, stopped <-chan error) {
	began, answer := make(chan struct{}), make(chan error, 1)
	begin := sync.OnceFunc(func() { close(began) })
	q.stopWaits = func(w stopWait) {
		if w == what {
			begin()
		}
	}
	go func() { answer <- q.Stop(context.Background()) }()
	return began, answer
}

// awaitConsumer waits until a mailbox's consumer, read through q, is as is says.
func awaitConsumer(t *testing.T, q *Queue, topic, group, what string, is func(*jetstream.ConsumerInfo) bool) {
	t.Helper()
	stream := q.mustStream(t, topic)
	heldPullStep(t, what, func() ([]string, error) {
		info, err := q.consumerInfo(t.Context(), stream, consumerName(topic, group))
		if err != nil {
			return nil, err
		}
		if !is(info) {
			return []string{"the consumer has something else"}, nil
		}
		return nil, nil
	})
}

func pullOpen(info *jetstream.ConsumerInfo) bool  { return info.NumWaiting > 0 }
func handedOut(info *jetstream.ConsumerInfo) bool { return info.NumAckPending > 0 }

// WHAT A LOOP LET GO OF HOLDS GOES BACK AS THE QUEUE STOPS, one delivery spent, and
// no later: a drain detaches a seat, and its loop, parked in its last fetch with a
// message aside, outlives the detach by up to a poll. Closing the connection under
// that loop left the message to its ack window, half an hour.
//
// Mutation: end only the loops still attached, and the message never comes back.
func TestAStopHandsBackWhatADetachedLoopHolds(t *testing.T) {
	t.Parallel()
	for name, open := range map[string]func(*testing.T) (stopping, next *Queue){
		"on this process's own broker": func(t *testing.T) (*Queue, *Queue) {
			q := openForTest(t, Config{FetchWait: time.Minute, AckWait: time.Hour})
			return q, inspector(q)
		},
		"on a cluster's": func(t *testing.T) (*Queue, *Queue) {
			srv := externaltest.Start(t, queue.MaxPayloadBytes)
			cfg := Config{URL: srv.URL(), Token: externaltest.Token, FetchWait: heldPullWindow}
			return newQueueWith(t, cfg), newQueueWith(t, cfg)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			q, next := open(t)
			topic, group := seatInbox("let-go"), seatGroup("let-go")
			left := make(chan int, 1)
			handler := func(res queue.Result) queue.Handler {
				return func(ctx context.Context, _ *events.Event) queue.Result {
					n, _ := queue.DeliveriesLeft(ctx)
					left <- n
					return res
				}
			}
			if err := q.Subscribe(ctx, topic, group, handler(queue.Aside("a run", "it waits for one"))); err != nil {
				t.Fatalf("Subscribe: %v", err)
			}
			if err := next.Publish(ctx, topic, ev(1)); err != nil {
				t.Fatalf("Publish: %v", err)
			}
			before := <-left
			awaitConsumer(t, next, topic, group, "the loop's next pull to be open", pullOpen)
			if _, err := q.Detach(ctx, topic, group); err != nil {
				t.Fatalf("Detach: %v", err)
			}
			if err := q.Stop(context.WithoutCancel(ctx)); err != nil {
				t.Fatalf("Stop: %v", err)
			}
			if err := next.Subscribe(ctx, topic, group, handler(queue.Ack())); err != nil {
				t.Fatalf("Subscribe, the next holder: %v", err)
			}
			select {
			case after := <-left:
				if after != before-1 {
					t.Errorf("one hand-back took the deliveries left from %d to %d, want one fewer", before, after)
				}
			case <-time.After(loopEndsWithin): //fixedwait:liveness
				t.Fatal("the message the detached loop held never came back: the broker holds it as outstanding")
			}
		})
	}
}

// MAIL ON ITS WAY TO A STOPPING NODE'S LAST FETCH GOES BACK, one delivery spent. The
// broker cannot be told to forget the fetch, and what it hands it across a cluster
// is dropped on the way once the node's inbox is gone; so the stop lets the fetch run
// out. Here the broker has handed the message out and the node's link holds it as
// the stop begins.
//
// Mutation: end the fetch at once on a cluster's broker too, and the stop never waits
// for it.
func TestAStopHandsBackMailOnItsWayToAFetch(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	srv := externaltest.Start(t, queue.MaxPayloadBytes)
	link, own := linktest.Lagging(t, srv.HostPort()), linktest.Client("crewlet")
	// AN HOUR, so the fetch ends on what comes, never on the clock.
	q := newQueueWith(t, Config{URL: "nats://" + link.Addr(), Token: externaltest.Token, FetchWait: time.Hour})
	next := newQueueWith(t, Config{URL: srv.URL(), Token: externaltest.Token})
	topic, group := seatInbox("on-its-way"), seatGroup("on-its-way")
	if err := q.Subscribe(ctx, topic, group, func(context.Context, *events.Event) queue.Result {
		t.Error("a handler ran on a node that was stopping")
		return queue.Ack()
	}); err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	awaitConsumer(t, next, topic, group, "the loop's pull to be open", pullOpen)
	link.Blackhole(own)
	if err := next.Publish(ctx, topic, ev(1)); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	awaitConsumer(t, next, topic, group, "the message to be handed out", handedOut)

	waiting, stopped := stopWaitingFor(q, waitForFetches)
	select {
	case <-waiting:
	case err := <-stopped:
		t.Fatalf("the stop returned (%v) with mail still on its way to the node", err)
	}
	link.Mend(own)
	if err := <-stopped; err != nil {
		t.Fatalf("Stop: %v", err)
	}
	left := make(chan int, 1)
	if err := next.Subscribe(ctx, topic, group, func(ctx context.Context, _ *events.Event) queue.Result {
		n, _ := queue.DeliveriesLeft(ctx)
		left <- n
		return queue.Ack()
	}); err != nil {
		t.Fatalf("Subscribe, the next holder: %v", err)
	}
	select {
	case got := <-left:
		if want := budgetFor(next.cfg) - 2; got != want {
			t.Errorf("the next holder is handed the message with %d deliveries left, want %d: one spent on its way", got, want)
		}
	case <-time.After(loopEndsWithin): //fixedwait:liveness
		t.Fatal("the message on its way to the stopped node never came back: the broker holds it as outstanding")
	}
}

// A PULL THE STOP ENDED HANDS BACK WHAT IT HELD, once the broker is told that nobody
// reads there, AND WHAT WAS ON ITS WAY TO IT, which is what lets a node on its own
// broker end its fetches at once. The link holds the second message until the stop
// waits for the pull.
//
// Mutations: hand back before the pull ends, and the broker may hand it the message
// again; unsubscribe the pull rather than drain it, and the one on its way is dropped
// unread; wait for no pull, and the stop goes on without it.
func TestAPullAStopEndedHandsBackWhatWasOnItsWay(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	srv := externaltest.Start(t, queue.MaxPayloadBytes)
	link, own := linktest.Lagging(t, srv.HostPort()), linktest.Client("crewlet")
	q := newQueueWith(t, Config{URL: "nats://" + link.Addr(), Token: externaltest.Token})
	next := newQueueWith(t, Config{URL: srv.URL(), Token: externaltest.Token})
	topic, group, behind := topics.Event("ended_pull"), "grp", "behind" // A log's topic, for its two groups.
	for _, g := range []string{group, behind} {
		if _, err := next.EnsureSubscription(ctx, topic, g); err != nil {
			t.Fatalf("EnsureSubscription: %v", err)
		}
	}
	box, err := q.mailboxFor(q.mustStream(t, topic), consumerName(topic, group))
	if err != nil {
		t.Fatalf("mailbox: %v", err)
	}
	box.lend(func(mail) {})
	p := box.(standingMailbox).p
	p.mu.Lock()
	_, err = p.request(2, 0, time.Minute)
	p.mu.Unlock()
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	awaitConsumer(t, next, topic, group, "the pull to be open", pullOpen)
	if err := next.Publish(ctx, topic, ev(1)); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	waitUntil(t, "the first message to reach the pull", func() bool { return len(box.held()) == 1 })
	link.Blackhole(own)
	if err := next.Publish(ctx, topic, ev(2)); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	awaitConsumer(t, next, topic, group, "the second message to be handed out", func(info *jetstream.ConsumerInfo) bool {
		return info.NumAckPending == 2
	})
	// HANDED OUT IS NOT WRITTEN YET: the broker counts a delivery first, and one it comes
	// to write once nobody reads there goes to the next reader instead. It writes a
	// stream's deliveries in order, so what another group is given now came behind it.
	came := make(chan struct{}, 2)
	if err := next.Subscribe(ctx, topic, behind, func(context.Context, *events.Event) queue.Result {
		came <- struct{}{}
		return queue.Ack()
	}); err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	waitUntil(t, "the second message to be written to the link", func() bool { return len(came) == 2 })

	handedBack := make(chan uint64, 8)
	taken := func() (seqs []uint64) {
		for len(handedBack) > 0 {
			seqs = append(seqs, <-handedBack)
		}
		return seqs
	}
	box.end(func(m mail) {
		if !p.sub.IsDraining() {
			t.Error("a message was handed back before the broker was told that nobody reads the pull")
		}
		handedBack <- streamSeqOf(t, m)
	})
	if got := taken(); !slices.Equal(got, []uint64{1}) {
		t.Errorf("ending the pull handed back %v, want the message it held, 1", got)
	}
	q.stopWaits = func(what stopWait) {
		if what == waitForPulls {
			link.Mend(own)
		}
	}
	q.endPulls(ctx)
	if got := taken(); !slices.Equal(got, []uint64{2}) {
		t.Errorf("the stop went on with %v handed back, want the message on its way to the pull it ended, 2", got)
	}
}

// A STOPPED LOOP'S PULL ENDS BEFORE WHAT IT HELD ASIDE GOES BACK: the request it left
// open would be handed the message, which then goes back at a second delivery's cost.
//
// Mutation: hand the aside back first (the order of run's defers).
func TestAStoppedLoopsPullEndsBeforeWhatItHeldGoesBack(t *testing.T) {
	t.Parallel()
	var did []string
	a := spacingAttachment(t, endedMailbox{scriptedConsumer: &scriptedConsumer{t: t}, did: &did})
	a.aside = []asideDelivery{{key: "a run", delivery: delivery{seq: 7, ev: &events.Event{Type: "test.aside"},
		msg: returnedMsg{answeredMsg: deliveredEvent("test.aside", 7), did: &did}}}}
	fetching, abandon := context.WithCancel(t.Context())
	a.fetching, a.abandon, a.done = fetching, abandon, make(chan struct{})
	a.run(t.Context(), func(context.Context, *attachment) { abandon() })
	if want := []string{"pull ended", "message handed back"}; !slices.Equal(did, want) {
		t.Errorf("the loop ended with %q, want %q", did, want)
	}
}

// endedMailbox and returnedMsg note, in order, a pull's end and a message's return.
type endedMailbox struct {
	*scriptedConsumer
	did *[]string
}

func (b endedMailbox) end(func(mail)) { *b.did = append(*b.did, "pull ended") }

type returnedMsg struct {
	*answeredMsg
	did *[]string
}

func (m returnedMsg) Nak() error { *m.did = append(*m.did, "message handed back"); return nil }

// A STOP WAITS FOR EACH THING IN TURN, since each can leave the next to do: a loop
// keeping a dead letter still holds the rest of its batch; a loop that returns ends
// its pull; what was on its way to a pull can spend its budget, and is kept; and every
// return is an answer the broker has to take. The connection stays open through them
// all.
//
// Mutations: wait for the loops once, or for the keeps before the pulls alone, or for
// the answers before either, and the one that began behind is closed under.
func TestAStopWaitsForEachThingTheOneBeforeLeft(t *testing.T) {
	t.Parallel()
	q := answering(t)
	a := &attachment{q: q, done: make(chan struct{})}
	q.mu.Lock()
	q.retired[a] = struct{}{}
	q.mu.Unlock()
	q.keeping.Begin()
	var waits []stopWait
	q.stopWaits = func(what stopWait) {
		if q.nc.IsClosed() {
			t.Errorf("the connection is closed as the stop waits for %s", what)
		}
		switch waits = append(waits, what); len(waits) {
		case 2:
			q.keeping.End()
		case 3:
			q.ending.Begin()
			close(a.done)
		case 4:
			q.keeping.Begin()
			q.ending.End()
		case 5:
			if err := q.answers.settle(nobody, time.Now().Add(time.Hour), nobodysDelivery, server.AckAck); err != nil {
				t.Errorf("settle: %v", err)
			}
			q.keeping.End()
		}
	}
	// AN ALLOWANCE, so a stop that asks for something else fails rather than hang.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), loopEndsWithin)
	defer cancel()
	if err := q.Stop(ctx); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	want := []stopWait{waitForLoops, waitForKeeps, waitForLoops, waitForPulls, waitForKeeps, waitForFeeds, waitForAnswers}
	if !slices.Equal(waits, want) {
		t.Errorf("the stop waited for %q, want %q", waits, want)
	}
	if !q.nc.IsClosed() {
		t.Error("the stop returned with its connection open")
	}
}

// A LOOP THAT NEVER RETURNS HOLDS A STOP NO LONGER THAN ITS LAST FETCH COULD STAND,
// AND THE GRACE; the grace alone on this process's own broker, or once the stop's
// allowance is spent.
func TestALoopThatNeverReturnsHoldsAStopNoLongerThanItsBounds(t *testing.T) {
	t.Parallel()
	const fetch = 3 * time.Second
	own, cluster := Config{FetchWait: fetch}, Config{FetchWait: fetch, URL: "nats://broker.example.com:4222"}
	for _, tc := range []struct {
		name  string
		cfg   Config
		spent bool
		want  time.Duration
	}{
		{name: "on this process's own broker", cfg: own, want: stopGrace},
		{name: "on a cluster's", cfg: cluster, want: fetch + lateEnd + stopGrace},
		{name: "on a cluster's, the allowance spent", cfg: cluster, spent: true, want: stopGrace},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				if tc.spent {
					cancel()
				}
				q := &Queue{cfg: tc.cfg}
				start := time.Now()
				q.endLoops(ctx, []*attachment{{q: q, done: make(chan struct{})}})
				if took := time.Since(start); took != tc.want {
					t.Errorf("the stop gave up on it after %v, want %v", took, tc.want)
				}
			})
		})
	}
}
