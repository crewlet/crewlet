package jetstream

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/jetstream/linktest"
)

// latePullWait is how long each of the leaf's pulls stands at the member here:
// long enough that the publish lands inside the pull the loop has open there,
// on a loaded runner too.
const latePullWait = 3 * time.Second

// lateHandoutWithin bounds the wait for the handler's first call. LIVENESS,
// past the leaf run's ack window, so a handout lost to the link is seen as the
// redelivery it comes back as, one delivery short, not as a timeout.
const lateHandoutWithin = 3 * leafAckWait

// A HANDOUT THAT CROSSES BACK AFTER ITS FETCH STOPPED LISTENING REACHES THE
// HANDLER, AT THE DELIVERY IT WAS HANDED OUT AT.
//
// The member hands the message to the pull the leaf's loop has open, and the
// link then carries nothing until the loop has given that pull up: a member
// that stalls, or a link slower than the fetch's window. Each step is read off
// the member or the loop, never the clock.
//
// Mutation: fetch through nats.go's Fetch again, whose inbox is its own and
// ends a second past the expiry, and the handler's first call reports one
// delivery fewer, once the ack window has passed.
func TestAHandoutThatCrossesBackLateReachesTheHandlerAtItsCount(t *testing.T) {
	t.Parallel()
	verbs := map[string]func(*Queue, string, func(context.Context, *events.Event)) error{
		"Subscribe": func(q *Queue, topic string, saw func(context.Context, *events.Event)) error {
			return q.Subscribe(t.Context(), topic, "grp", func(ctx context.Context, ev *events.Event) queue.Result {
				saw(ctx, ev)
				return queue.Ack()
			})
		},
		"SubscribeBatch": func(q *Queue, topic string, saw func(context.Context, *events.Event)) error {
			return q.SubscribeBatch(t.Context(), topic, "grp", func(ctx context.Context, evs []*events.Event) queue.Result {
				for _, ev := range evs {
					saw(ctx, ev)
				}
				return queue.Ack()
			}, func(*events.Event) string { return "k" }, queue.DefaultBatchOptions())
		},
	}
	for name, subscribe := range verbs {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if left := lateHandout(t, subscribe); left != 2 {
				t.Fatalf("the handler's first call left %d deliveries, want 2 of 3: the "+
					"member's handout crossed back after the fetch stopped listening and "+
					"was lost, so the handler saw only its redelivery an ack window later",
					left)
			}
		})
	}
}

// lateHandout publishes one event under a budget of three while the loop's
// pull is open at the member, holds the link until the loop has given that
// pull up, mends it, and returns the deliveries left at the handler's first call.
func lateHandout(t *testing.T,
	subscribe func(*Queue, string, func(context.Context, *events.Event)) error) int {

	t.Helper()
	ctx := t.Context()
	topic := "late.handout"
	var link *linktest.Link
	q := openLeafAcross(t, Config{MaxDeliver: 3, FetchWait: latePullWait, AckWait: leafAckWait},
		func(member string) string {
			link = linktest.Slow(t, member, 1<<30)
			return link.Addr()
		})
	lefts := make(chan int, 4)
	if err := subscribe(q, topic, func(hctx context.Context, ev *events.Event) {
		left, ok := queue.DeliveriesLeftFor(hctx, ev.ID)
		if !ok {
			t.Errorf("the handler was not told how many deliveries %s has left", ev.Type)
		}
		lefts <- left
	}); err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	a := attachmentOf(t, q, topic)
	member := inspector(q)
	cons, err := member.js.Consumer(ctx, member.mustStream(t, topic), consumerName(topic, "grp"))
	if err != nil {
		t.Fatalf("Consumer: %v", err)
	}

	// THE LOOP'S PULL IS OPEN AT THE MEMBER, past an open top.
	var cycle uint64
	heldPullStep(t, "the loop's pull to be open at the member", func() ([]string, error) {
		l, err := loopOf(q, a)
		if err != nil {
			return nil, err
		}
		if l.Cycles == 0 || l.Parked {
			return []string{fmt.Sprintf("the loop at cycle %d, parked %v", l.Cycles, l.Parked)}, nil
		}
		info, err := cons.Info(ctx)
		if err != nil {
			return nil, fmt.Errorf("consumer info: %w", err)
		}
		if info.NumWaiting < 1 {
			return []string{"no pull waiting at the member"}, nil
		}
		cycle = l.Cycles
		return nil, nil
	})
	link.Blackhole(server.DEFAULT_GLOBAL_ACCOUNT)
	mend := sync.OnceFunc(func() { link.Mend(server.DEFAULT_GLOBAL_ACCOUNT) })
	t.Cleanup(mend)
	if err := member.Publish(ctx, topic, &events.Event{ID: uuid.New(), Type: "e1",
		Timestamp: time.Now().UTC(), Source: "late-handout"}); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	// THE MEMBER HANDED IT TO THAT PULL, a delivery counted, on the held link.
	heldPullStep(t, "the member to hand the event out", func() ([]string, error) {
		info, err := cons.Info(ctx)
		if err != nil {
			return nil, fmt.Errorf("consumer info: %w", err)
		}
		if info.NumAckPending < 1 {
			return []string{"nothing handed out"}, nil
		}
		return nil, nil
	})
	// THE LOOP GAVE THAT PULL UP: it has come round since, with nothing.
	heldPullStep(t, "the loop to give the pull up", func() ([]string, error) {
		l, err := loopOf(q, a)
		if err != nil {
			return nil, err
		}
		if l.Cycles <= cycle {
			return []string{fmt.Sprintf("the loop still at cycle %d", l.Cycles)}, nil
		}
		return nil, nil
	})
	mend()
	select {
	case left := <-lefts:
		return left
	case <-time.After(lateHandoutWithin): //fixedwait:liveness
		t.Fatalf("the handler was never called within %v", lateHandoutWithin)
		return 0
	}
}

// EVERY STANDING PULL HAS ONE OWNER AND ONE END: an attachment while it reads,
// its queue between attachments, and an end at its consumer's deletion here or
// its connection's close. Counted off the connection's own subscriptions; the
// deleted consumer's loop is held in its handler until the deletion is done,
// so it gives its pulls back after it.
//
// Mutation: unsubscribe a pull when its attachment ends, and the detached pair
// counts none; keep a returned pull whatever its consumer (drop the deletion
// count), and the deleted consumer's pulls outlive it.
func TestEveryStandingPullHasOneOwnerAndOneEnd(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	q := newQueue(t)
	topic, group := seatInbox("ends"), seatGroup("ends")
	before := q.nc.NumSubscriptions()
	inHandler, release := make(chan struct{}, 1), make(chan struct{})
	attach := func() *attachment {
		t.Helper()
		if err := q.Subscribe(ctx, topic, group, func(context.Context, *events.Event) queue.Result {
			inHandler <- struct{}{}
			<-release
			return queue.Ack()
		}); err != nil {
			t.Fatalf("Subscribe: %v", err)
		}
		atts := q.lookup(topic, group)
		if len(atts) != 1 {
			t.Fatalf("%d attachments, want 1", len(atts))
		}
		return atts[0]
	}
	count := func(when string, want int) {
		t.Helper()
		if got := q.nc.NumSubscriptions() - before; got != want {
			t.Errorf("%s: the connection holds %d more subscriptions, want %d", when, got, want)
		}
	}

	first := attach()
	pulls := len(first.mailboxes())
	if pulls != 2 {
		t.Fatalf("a seat's inbox reads %d mailboxes, want its topic's and its lane's", pulls)
	}
	count("attached", pulls)
	if _, err := q.Detach(ctx, topic, group); err != nil {
		t.Fatalf("Detach: %v", err)
	}
	awaitLoopEnded(t, first)
	count("detached, the pulls kept by the queue", pulls)
	second := attach()
	count("attached again, the kept pulls lent", pulls)
	if err := q.Publish(ctx, topic, ev(1)); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	select {
	case <-inHandler:
	case <-time.After(loopEndsWithin): //fixedwait:liveness
		t.Fatal("the handler was never called")
	}
	if _, err := q.DeleteSubscription(ctx, topic, group); err != nil {
		t.Fatalf("DeleteSubscription: %v", err)
	}
	close(release)
	awaitLoopEnded(t, second)
	count("the consumer deleted, its loop ended after", 0)

	other, otherGroup := seatInbox("ends-stop"), seatGroup("ends-stop")
	if err := q.Subscribe(ctx, other, otherGroup,
		func(context.Context, *events.Event) queue.Result { return queue.Ack() }); err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	var subs []*nats.Subscription
	for _, box := range q.lookup(other, otherGroup)[0].mailboxes() {
		subs = append(subs, box.(standingMailbox).p.sub)
	}
	if err := q.Stop(context.WithoutCancel(ctx)); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	for _, sub := range subs {
		if sub.IsValid() {
			t.Errorf("a standing pull's subscription %s is still valid after Stop", sub.Subject)
		}
	}
}

// A LATE ANSWER WAITS FOR ONE TAKE AT MOST, AND PAST THAT IS HANDED BACK,
// never dropped: the buffer holds what the next take hands over, and every
// record past it goes to the hand-back of the attachment holding the pull.
//
// Mutation: buffer every record whatever the room, and the buffer holds both.
func TestALateAnswerPastOneTakeIsHandedBack(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	q := newQueue(t)
	topic, group := "late.bound", "grp"
	if _, err := q.EnsureSubscription(ctx, topic, group); err != nil {
		t.Fatalf("EnsureSubscription: %v", err)
	}
	box, err := q.mailboxFor(q.mustStream(t, topic), consumerName(topic, group))
	if err != nil {
		t.Fatalf("mailbox: %v", err)
	}
	var mu sync.Mutex
	var handedBack []mail
	box.lend(func(m mail) {
		mu.Lock()
		defer mu.Unlock()
		handedBack = append(handedBack, m)
		_ = m.Nak()
	})
	// ONE TAKE OF ONE, which sizes the room, then two requests the client
	// has given up on: each is answered, late, with an event.
	if got, _, err := box.take(ctx, 1, 10*time.Millisecond); err != nil || len(got) != 0 {
		t.Fatalf("a take of an empty mailbox returned %d deliveries, %v", len(got), err)
	}
	p := box.(standingMailbox).p
	p.mu.Lock()
	for range 2 {
		if _, err := p.request(1, 0, time.Minute); err != nil {
			p.mu.Unlock()
			t.Fatalf("request: %v", err)
		}
	}
	p.requests = nil
	p.mu.Unlock()
	for i := range 2 {
		if err := q.Publish(ctx, topic, ev(i)); err != nil {
			t.Fatalf("Publish: %v", err)
		}
	}
	waitUntil(t, "both late answers to reach the mailbox", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(box.held())+len(handedBack) == 2
	})
	mu.Lock()
	defer mu.Unlock()
	if held := len(box.held()); held != 1 || len(handedBack) != 1 {
		t.Fatalf("the mailbox holds %d late answers and handed back %d, want 1 and 1: "+
			"one take hands over one", held, len(handedBack))
	}
}
