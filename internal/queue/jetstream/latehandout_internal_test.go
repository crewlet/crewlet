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
const lateHandoutWithin = 3 * conformanceAckWait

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
	link := linktest.Slow(t, "", 1<<30)
	q := openLeafAcross(t, Config{MaxDeliver: 3, FetchWait: latePullWait, AckWait: conformanceAckWait}, link)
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
	member := inspector(q)
	mend := stallPull(t, q, attachmentOf(t, q, topic), topic, link, func() {
		if err := member.Publish(ctx, topic, &events.Event{ID: uuid.New(), Type: "e1",
			Timestamp: time.Now().UTC(), Source: "late-handout"}); err != nil {
			t.Fatalf("Publish: %v", err)
		}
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

// stallPull holds link over the pull a's loop has open at the member: publish
// runs with the link held, and stallPull returns once the member has handed
// out what it published and the loop has sent its next pull into the held
// link, having given the first up: the member, mended, answers that pull with
// what it holds next. The func it returns mends the link, as the test's
// cleanup does.
func stallPull(t *testing.T, q *Queue, a *attachment, topic string, link *linktest.Link,
	publish func()) func() {

	t.Helper()
	ctx := t.Context()
	member := inspector(q)
	cons, err := member.js.Consumer(ctx, member.mustStream(t, topic), consumerName(topic, "grp"))
	if err != nil {
		t.Fatalf("Consumer: %v", err)
	}

	// THE LOOP'S PULL IS OPEN AT THE MEMBER, past an open top.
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
		return nil, nil
	})
	sentOpen := pullsSent(t, a)
	link.Blackhole(server.DEFAULT_GLOBAL_ACCOUNT)
	mend := sync.OnceFunc(func() { link.Mend(server.DEFAULT_GLOBAL_ACCOUNT) })
	t.Cleanup(mend)
	publish()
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
	// THE LOOP GAVE THAT PULL UP AND SENT ITS NEXT INTO THE HELD LINK: a
	// pull is sent only once none the member may still serve stands
	// ([puller.ask]). Read off the pull, never the loop's tops, which say
	// nothing of whether a take sent one.
	heldPullStep(t, "the loop to send its next pull into the held link", func() ([]string, error) {
		if sent := pullsSent(t, a); sent <= sentOpen {
			return []string{fmt.Sprintf("%d pulls sent, the one open at the hold among them", sent)}, nil
		}
		return nil, nil
	})
	return mend
}

// pullsSent is how many pulls a's topic mailbox has sent.
func pullsSent(t *testing.T, a *attachment) uint64 {
	t.Helper()
	box, ok := a.cons.(standingMailbox)
	if !ok {
		t.Fatalf("the attachment reads %T, not a standing pull", a.cons)
	}
	box.p.mu.Lock()
	defer box.p.mu.Unlock()
	return box.p.sent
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
	if err := q.hearAnswers(); err != nil { // the connection's own, whatever it reads
		t.Fatalf("hearAnswers: %v", err)
	}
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
	// ONE WHOLE CYCLE, so each pull has asked once: a pull that never asked
	// can be answered nothing, and ends as it comes back.
	heldPullStep(t, "the loop to ask both mailboxes", func() ([]string, error) {
		l, err := loopOf(q, first)
		if err != nil {
			return nil, err
		}
		if l.Cycles < 2 {
			return []string{fmt.Sprintf("the loop at cycle %d", l.Cycles)}, nil
		}
		return nil, nil
	})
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
	if _, err := q.DeleteSubscription(ctx, topic, group, 0); err != nil {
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
	if got, _, err := box.take(ctx, 1, 0, 10*time.Millisecond); err != nil || len(got) != 0 {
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

// THE RECORD A WAITING TAKE IS WOKEN FOR IS THAT TAKE'S, NOT A LATER ONE'S: a
// late answer right behind it waits in the buffer for the next take, even one
// that reaches the buffer's lock before the woken take does (#2486). A pull given up and the
// take's own cross a mended link back to back, and the first record ends the
// take's request here, since a record names none.
//
// Mutation: leave the standing take out of the room (deliver), and the answer
// behind it is handed back, a delivery spent, while the take is still waking.
func TestALateAnswerBehindAWaitingTakesRecordWaitsForTheNextTake(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	q := newQueue(t)
	topic, group := "late.standing", "grp"
	if _, err := q.EnsureSubscription(ctx, topic, group); err != nil {
		t.Fatalf("EnsureSubscription: %v", err)
	}
	stream, consumer := q.mustStream(t, topic), consumerName(topic, group)
	box, err := q.mailboxFor(stream, consumer)
	if err != nil {
		t.Fatalf("mailbox: %v", err)
	}
	var mu sync.Mutex
	var handedBack []mail
	box.lend(func(m mail) {
		mu.Lock()
		defer mu.Unlock()
		handedBack = append(handedBack, m)
	})
	type taken struct {
		got []mail
		err error
	}
	// HELD AS IT WAKES, before it takes the buffer's lock, until the second
	// record is in: the interleaving that handed the second back.
	p := box.(standingMailbox).p
	woken, resume := make(chan struct{}, 1), make(chan struct{})
	p.mu.Lock()
	p.woken = func() {
		select {
		case woken <- struct{}{}:
		default:
		}
		<-resume
	}
	p.mu.Unlock()
	done := make(chan taken, 1)
	go func() {
		got, _, err := box.take(ctx, 1, 0, time.Minute)
		done <- taken{got, err}
	}()
	waitUntil(t, "the take's request to stand", func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return len(p.requests) == 1
	})
	record := func(seq, pending uint64) *nats.Msg {
		return &nats.Msg{Subject: p.sub.Subject, Sub: p.sub, Data: []byte("{}"), Reply: fmt.Sprintf(
			"$JS.ACK.%s.%s.1.%d.%d.0.%d", stream, consumer, seq, seq, pending)}
	}
	p.deliver(record(1, 1))
	select {
	case <-woken:
	case <-time.After(lateHandoutWithin): //fixedwait:liveness
		t.Fatalf("the take was not woken by the record that ended its request within %v", lateHandoutWithin)
	}
	p.deliver(record(2, 0))
	close(resume)
	var res taken
	select {
	case res = <-done:
	case <-time.After(lateHandoutWithin): //fixedwait:liveness
		t.Fatalf("the take did not return within %v of its resuming", lateHandoutWithin)
	}
	if res.err != nil || len(res.got) != 1 || streamSeqOf(t, res.got[0]) != 1 {
		t.Fatalf("the take returned %d records (%v), want the first alone", len(res.got), res.err)
	}
	mu.Lock()
	defer mu.Unlock()
	if held := box.held(); len(handedBack) != 0 || len(held) != 1 || streamSeqOf(t, held[0]) != 2 {
		t.Fatalf("the mailbox holds %d late answers and handed back %d, want the second "+
			"held: the waiting take's record left it no room", len(held), len(handedBack))
	}
}

// streamSeqOf is m's stream sequence.
func streamSeqOf(t *testing.T, m mail) uint64 {
	t.Helper()
	md, err := m.Metadata()
	if err != nil {
		t.Fatalf("metadata: %v", err)
	}
	return md.Sequence.Stream
}

// AN IDLE PULL ENDS AN ACK WINDOW PAST ITS NEWEST REQUEST, whoever deleted its
// consumer: by then the broker has redelivered any handout to it, and it holds
// the attachment that gave it back no longer. Read at chosen instants
// ([Queue.expirePulls]), never by waiting the window out.
//
// Mutation: keep an idle pull whatever its age, and it is still subscribed,
// holding its attachment, past the window.
func TestAnIdlePullEndsAnAckWindowPastItsNewestRequest(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	q := newQueueWith(t, Config{AckWait: time.Hour})
	topic, group := "idle.pull", "grp"
	if _, err := q.EnsureSubscription(ctx, topic, group); err != nil {
		t.Fatalf("EnsureSubscription: %v", err)
	}
	box, err := q.mailboxFor(q.mustStream(t, topic), consumerName(topic, group))
	if err != nil {
		t.Fatalf("mailbox: %v", err)
	}
	box.lend(func(mail) {})
	if _, _, err := box.take(ctx, 1, 0, 10*time.Millisecond); err != nil {
		t.Fatalf("take: %v", err)
	}
	box.release(func(mail) {})
	p := box.(standingMailbox).p
	p.mu.Lock()
	ends := p.lastSent.Add(q.ackWait())
	p.mu.Unlock()

	q.expirePulls(ends.Add(-time.Millisecond))
	if !p.sub.IsValid() {
		t.Fatal("an idle pull ended inside the ack window past its newest request")
	}
	q.expirePulls(ends)
	p.mu.Lock()
	held := p.owner != nil
	p.mu.Unlock()
	if p.sub.IsValid() || held {
		t.Fatalf("an idle pull an ack window past its newest request is subscribed %v and "+
			"holds its attachment %v, want neither", p.sub.IsValid(), held)
	}
	q.idlePulls.mu.Lock()
	kept := len(q.idlePulls.byKey)
	q.idlePulls.mu.Unlock()
	if kept != 0 {
		t.Errorf("the queue still keeps %d consumers' idle pulls", kept)
	}
}

// A STOPPED ATTACHMENT'S OWN PULL TAKES NONE OF THE ASIDE MAIL IT HANDS BACK:
// its pulls end before what it held goes back, so the next reader is handed it
// at one delivery. Stopped alone on a queue that stays open, as Stop stops each
// attachment, so the hand-back always meets the pull that stood a minute open.
//
// Mutation: keep a stopping attachment's pulls for the next attachment, and its
// standing request takes the event back, at a second delivery.
func TestAStoppedAttachmentsPullTakesNoneOfWhatItHandsBack(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	q := openForTest(t, Config{FetchWait: time.Minute})
	const topic = "aside.stop"
	lefts := make(chan int, 4)
	byKey := func(*events.Event) string { return "k" }
	subscribe := func(res queue.Result) {
		t.Helper()
		if err := q.SubscribeBatch(ctx, topic, "grp", func(hctx context.Context, evs []*events.Event) queue.Result {
			left, _ := queue.DeliveriesLeftFor(hctx, evs[0].ID)
			lefts <- left
			return res
		}, byKey, queue.DefaultBatchOptions()); err != nil {
			t.Fatalf("SubscribeBatch: %v", err)
		}
	}
	next := func(what string) int {
		t.Helper()
		select {
		case left := <-lefts:
			return left
		case <-time.After(heldPullStepWithin): //fixedwait:liveness
			t.Fatalf("%s: the handler was never called", what)
			return 0
		}
	}
	subscribe(queue.Aside("k", "held by the attachment that stops"))
	if err := q.Publish(ctx, topic, ev(1)); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	was := next("set aside")
	cons, err := q.js.Consumer(ctx, q.mustStream(t, topic), consumerName(topic, "grp"))
	if err != nil {
		t.Fatalf("Consumer: %v", err)
	}
	heldPullStep(t, "the attachment's next pull to be open", func() ([]string, error) {
		info, err := cons.Info(ctx)
		if err != nil {
			return nil, fmt.Errorf("consumer info: %w", err)
		}
		if info.NumWaiting < 1 {
			return []string{"no pull waiting"}, nil
		}
		return nil, nil
	})
	a := attachmentOf(t, q, topic)
	a.stop()
	awaitLoopEnded(t, a)
	if _, err := q.Detach(ctx, topic, "grp"); err != nil {
		t.Fatalf("Detach: %v", err)
	}
	subscribe(queue.Ack())
	if now := next("handed back"); now != was-1 {
		t.Fatalf("the event had %d deliveries left aside and %d after the stop, want one fewer: "+
			"the stopped attachment's own pull took back what it handed back", was, now)
	}
	info, err := cons.Info(ctx)
	if err != nil {
		t.Fatalf("consumer info: %v", err)
	}
	if info.Delivered.Consumer != 2 {
		t.Errorf("the consumer made %d deliveries, want 2: the one set aside and the next reader's",
			info.Delivered.Consumer)
	}
}
