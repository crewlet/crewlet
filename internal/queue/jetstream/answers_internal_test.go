package jetstream

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
)

// unreadableNak is an answer the server warns of WHILE IT TAKES IT, holding the
// consumer, so a logger that does not return holds everything answered after.
const unreadableNak = "-NAK unreadable"

// behindOnAnswers is the logger of a broker that is behind on its answers: it
// holds each unreadableNak until let go, and once cut, a moment each, so what
// waits behind them is still waiting as the broker stops.
type behindOnAnswers struct {
	once               sync.Once
	holding, goOn, cut chan struct{}
}

func newBehindOnAnswers() *behindOnAnswers {
	return &behindOnAnswers{holding: make(chan struct{}), goOn: make(chan struct{}), cut: make(chan struct{})}
}

func (*behindOnAnswers) Noticef(string, ...any) {}
func (*behindOnAnswers) Fatalf(string, ...any)  {}
func (*behindOnAnswers) Errorf(string, ...any)  {}
func (*behindOnAnswers) Debugf(string, ...any)  {}
func (*behindOnAnswers) Tracef(string, ...any)  {}
func (b *behindOnAnswers) Warnf(format string, _ ...any) {
	if !strings.Contains(format, "bad NAK delay") {
		return
	}
	b.once.Do(func() { close(b.holding) })
	select {
	case <-b.goOn:
	case <-b.cut:
		time.Sleep(2 * time.Millisecond) //fixedwait:simulated a broker still working through its answers
	}
}

// deliveriesTo is the reply subject of every delivery that reaches q.
func deliveriesTo(t *testing.T, q *Queue) <-chan string {
	t.Helper()
	replies := make(chan string, 64)
	if _, err := q.nc.Subscribe(nats.InboxPrefix+">", func(m *nats.Msg) {
		if strings.HasPrefix(m.Reply, "$JS.ACK.") {
			replies <- m.Reply
		}
	}); err != nil {
		t.Fatalf("Subscribe to the deliveries: %v", err)
	}
	return replies
}

// answersOnTheWire is every answer the broker of srv is sent, in order, as
// another client sees it.
func answersOnTheWire(t *testing.T, srv testServer) <-chan *nats.Msg {
	t.Helper()
	watcher := clientUnderTest(t, srv, srv.Server)
	seen := make(chan *nats.Msg, 256)
	if _, err := watcher.nc.Subscribe("$JS.ACK.>", func(m *nats.Msg) { seen <- m }); err != nil {
		t.Fatalf("Subscribe to the answers: %v", err)
	}
	if err := watcher.nc.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	return seen
}

// A STOP ENDS ONCE ITS BROKER TOOK WHAT THE NODE ANSWERED, whatever the answer
// was, on a company's only node, whose broker stops with it. The broker is held
// behind on its answers until the stop waits for them, or has closed its connection.
//
// Mutation: close the connection without waiting (awaitAnswers), and the broker
// stops with the answer still queued: back, it holds the message as outstanding.
func TestAStopEndsOnceItsBrokerTookWhatTheNodeAnswered(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		answer queue.Result
		held   bool
	}{
		{name: "mail handed back at a drain", answer: queue.Defer(queue.DeferDraining, "not now")},
		{name: "mail handed back under a held inbox", answer: queue.Defer(queue.DeferExecutorHolds, "not now"), held: true},
		{name: "mail handled", answer: queue.Ack()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, dir := t.Context(), brokertest.TempDir(t)
			open := func() *Queue {
				t.Helper()
				q, err := Open(ctx, Config{StoreDir: dir, StoreMaxBytes: brokertest.StoreMaxBytes})
				if err != nil {
					t.Fatalf("Open: %v", err)
				}
				t.Cleanup(func() { _ = q.Stop(context.WithoutCancel(ctx)) })
				return q
			}
			first := open()
			topic, group := seatInbox("bob"), seatGroup("bob")
			if _, err := first.EnsureSubscription(ctx, topic, group); err != nil {
				t.Fatalf("EnsureSubscription: %v", err)
			}
			at, err := first.Attachment(ctx, topic, group)
			if err != nil {
				t.Fatalf("Attachment: %v", err)
			}
			broker := newBehindOnAnswers()
			first.stopWaits = func(what stopWait) {
				if what == waitForAnswers {
					close(broker.goOn)
				}
			}
			first.embedded.ns.SetLogger(broker, false, false)
			closed := first.nc.StatusChanged(nats.CLOSED)
			go func() {
				for range closed {
					close(broker.cut)
					return
				}
			}()
			deliveries := deliveriesTo(t, first)
			if err := first.Publish(ctx, topic, ev(1)); err != nil {
				t.Fatalf("Publish: %v", err)
			}
			if err := first.Subscribe(ctx, topic, group, func(ctx context.Context, _ *events.Event) queue.Result {
				if tc.held {
					if err := first.PauseTopic(ctx, topic, group, at, "a run"); err != nil {
						t.Errorf("PauseTopic: %v", err)
					}
				}
				reply := <-deliveries
				for range 50 {
					if err := first.nc.Publish(reply, []byte(unreadableNak)); err != nil {
						t.Errorf("Publish: %v", err)
					}
				}
				<-broker.holding
				return tc.answer
			}); err != nil {
				t.Fatalf("Subscribe: %v", err)
			}
			<-broker.holding
			if left, err := first.WaitForHandlers(ctx, 30*time.Second); left != 0 || err != nil {
				t.Fatalf("WaitForHandlers = %d, %v", left, err)
			}
			if err := first.Stop(ctx); err != nil {
				t.Fatalf("Stop: %v", err)
			}

			back := open()
			if tc.answer.Outcome == queue.OutcomeAck {
				stream, err := back.streamFor(ctx, topic)
				if err != nil {
					t.Fatalf("streamFor: %v", err)
				}
				consumer, err := back.js.Consumer(ctx, stream, consumerName(topic, group))
				if err != nil {
					t.Fatalf("Consumer: %v", err)
				}
				if n := consumer.CachedInfo().NumAckPending; n != 0 {
					t.Errorf("the broker, back, holds %d handled messages as outstanding, want none", n)
				}
				return
			}
			ran := make(chan struct{}, 1)
			if err := back.Subscribe(ctx, topic, group, func(context.Context, *events.Event) queue.Result {
				ran <- struct{}{}
				return queue.Ack()
			}); err != nil {
				t.Fatalf("Subscribe, the broker back: %v", err)
			}
			select {
			case <-ran:
			case <-time.After(30 * time.Second): //fixedwait:liveness
				t.Fatal("the message handed back never ran: the broker, back, holds it as outstanding")
			}
		})
	}
}

// A BROKER THAT DOES NOT ANSWER COSTS A STOP ONE BOUND, however many consumers it
// answered: the stop ends though none replies, and one line counts them.
//
// Mutations: wait without the bound, and the stop never ends; leave the answers be
// (stop), and one is sent again.
func TestAStopWaitsForAllItsConsumersUnderOneBound(t *testing.T) {
	t.Parallel()
	srv := startTestServer(t, testTimings(Config{AckWait: time.Minute}))
	ctx := t.Context()
	wire := answersOnTheWire(t, srv)
	q := clientUnderTest(t, srv, srv.Server)
	logged := answersLog(q)
	broker := newBehindOnAnswers()
	t.Cleanup(func() { close(broker.goOn) })
	srv.embedded.ns.SetLogger(broker, false, false)

	seats := []string{"ada", "bob", "cy"}
	deliveries := deliveriesTo(t, q)
	for _, seat := range seats {
		topic, group := seatInbox(seat), seatGroup(seat)
		if _, err := q.EnsureSubscription(ctx, topic, group); err != nil {
			t.Fatalf("EnsureSubscription: %v", err)
		}
		if err := q.Publish(ctx, topic, ev(1)); err != nil {
			t.Fatalf("Publish: %v", err)
		}
		if err := q.Subscribe(ctx, topic, group, func(context.Context, *events.Event) queue.Result {
			if err := q.nc.Publish(<-deliveries, []byte(unreadableNak)); err != nil {
				t.Errorf("Publish: %v", err)
			}
			return queue.Ack()
		}); err != nil {
			t.Fatalf("Subscribe: %v", err)
		}
	}
	for acked := 0; acked < len(seats); {
		select {
		case m := <-wire:
			if bytes.Equal(m.Data, server.AckAck) {
				acked++
			}
		case <-time.After(30 * time.Second): //fixedwait:liveness
			t.Fatalf("%d of %d seats answered", acked, len(seats))
		}
	}
	if left, err := q.WaitForHandlers(ctx, 30*time.Second); left != 0 || err != nil {
		t.Fatalf("WaitForHandlers = %d, %v", left, err)
	}

	stopped := make(chan error, 1)
	go func() { stopped <- q.Stop(ctx) }()
	select {
	case err := <-stopped:
		if err != nil {
			t.Fatalf("Stop: %v", err)
		}
	case <-time.After(30 * time.Second): //fixedwait:liveness
		t.Fatal("the stop still waits for a broker that does not answer")
	}
	if n := strings.Count(logged(), "answers_unconfirmed"); n != 1 ||
		!strings.Contains(logged(), "answers=3 consumers=3") {
		t.Errorf("the stop logged %d lines about its unconfirmed answers, want one counting 3 to 3 consumers:\n%s", n, logged())
	}
	q.answers.mu.Lock()
	defer q.answers.mu.Unlock()
	for _, ans := range q.answers.open {
		if ans.timer.Stop() {
			t.Error("the stop left an answer to be sent again over a closed connection")
		}
	}
}

// AN ANSWER TO A CONSUMER THAT IS NO MORE IS FORGOTTEN: deleted by another client
// while its message was handled, it will never take one, and that is no failure.
//
// Mutation: send on without looking (look), and the answer stays open.
func TestAnAnswerToADeletedConsumerIsForgotten(t *testing.T) {
	t.Parallel()
	srv := startTestServer(t, testTimings(Config{AckWait: time.Hour}))
	ctx := t.Context()
	q, peer := clientUnderTest(t, srv, srv.Server), clientUnderTest(t, srv, srv.Server)
	logged := answersLog(q)
	topic, group := seatInbox("ada"), seatGroup("ada")
	if _, err := q.EnsureSubscription(ctx, topic, group); err != nil {
		t.Fatalf("EnsureSubscription: %v", err)
	}
	if err := q.Publish(ctx, topic, ev(1)); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if err := q.Subscribe(ctx, topic, group, func(context.Context, *events.Event) queue.Result {
		if deleted, err := peer.DeleteSubscription(ctx, topic, group); err != nil || !deleted {
			t.Errorf("DeleteSubscription = %v, %v", deleted, err)
		}
		return queue.Ack()
	}); err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	until(t, "the answer to be sent and forgotten", func() bool {
		open, _, settled := q.answers.waiting()
		return settled != nil && open == 0
	})
	if strings.Contains(logged(), "unconfirmed") {
		t.Errorf("a deleted consumer counted as unconfirmed:\n%s", logged())
	}
}

// ONE THIS CLIENT DELETES TAKES ITS ANSWERS WITH IT, and nobody else's.
//
// Mutation: forget none as the pulls end (dropPulls), or forget all.
func TestADeletedConsumersAnswersEndWithItsPulls(t *testing.T) {
	t.Parallel()
	q := answering(t)
	ends := time.Now().Add(time.Hour)
	for _, consumer := range []string{"grp", "else"} {
		if err := q.answers.settle(pullKey{"nobody", consumer}, ends, nobodysDelivery, server.AckAck); err != nil {
			t.Fatalf("settle: %v", err)
		}
	}
	q.dropPulls("nobody", "grp")
	if open, _, _ := q.answers.waiting(); open != 1 {
		t.Errorf("%d answers are open past the deletion, want the other consumer's alone", open)
	}
}

// EVERY ANSWER IS A REQUEST, AND A DELIVERY HAS ONE: a state log's group's too,
// whose record left outstanding holds back the wake it carries.
//
// Mutations: publish an answer without a reply, or let a second one through.
func TestAGroupsRecordIsAnsweredOnceAsARequest(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	q, log := openDomain(t, "CREWLET_GROUP_ASKED", "crewlet.groupasked")
	wire := make(chan *nats.Msg, 16)
	if _, err := q.nc.ChanSubscribe("$JS.ACK.CREWLET_GROUP_ASKED.>", wire); err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	if _, _, err := log.Append(ctx, "crewlet.groupasked.task.a", "", nil, []byte(`{}`)); err != nil {
		t.Fatalf("Append: %v", err)
	}
	for name, answer := range map[string]func(*DomainDelivery) error{
		"handled":     func(d *DomainDelivery) error { return d.Ack() },
		"handed-back": func(d *DomainDelivery) error { return d.Nak(time.Minute) },
	} {
		group, _, err := log.Group(ctx, name, 0)
		if err != nil {
			t.Fatalf("Group: %v", err)
		}
		t.Cleanup(func() { _ = group.Stop() })
		d, err := group.Next(ctx)
		if err != nil || d == nil {
			t.Fatalf("Next = %v, %v", d, err)
		}
		if err := answer(d); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if err := d.Nak(0); !errors.Is(err, nats.ErrMsgAlreadyAckd) {
			t.Errorf("%s: a second answer = %v, want it refused", name, err)
		}
		until(t, "the broker to confirm it", func() bool { open, _, _ := q.answers.waiting(); return open == 0 })
		if len(wire) != 1 {
			t.Fatalf("%s: %d answers were sent, want 1", name, len(wire))
		}
		if m := <-wire; m.Reply == "" {
			t.Errorf("%s: %q was sent without asking for the broker's word", name, m.Data)
		}
	}
}

// nobodysDelivery is the reply subject of a delivery no consumer is behind, so an answer
// to it meets nobody, or whoever the test puts there.
const nobodysDelivery = "$JS.ACK.nobody.grp.1.7.4.1798.0"

var nobody = pullKey{"nobody", "grp"}

// AN ANSWER NOBODY WAS THERE FOR IS SENT AGAIN until somebody is, each whole and in
// its order: a consumer has no leader for a moment as its lead moves (#3416).
//
// Mutations: give up on no responders; send a hand-back's messages the other way
// round.
func TestAnAnswerNobodyWasThereForIsSentAgain(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		send func(*answers, time.Time) error
		want []string
	}{
		"handled": {want: []string{"+ACK"}, send: func(a *answers, until time.Time) error {
			return a.settle(nobody, until, nobodysDelivery, server.AckAck)
		}},
		"handed back": {want: []string{`-NAK {"delay": 1000000000}`, "-NAK"}, send: func(a *answers, until time.Time) error {
			return a.handBack(nobody, until, nobodysDelivery, nakAfter(time.Second), server.AckNak)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			q := answering(t)
			if err := tc.send(&q.answers, time.Now().Add(time.Hour)); err != nil {
				t.Fatalf("send: %v", err)
			}
			until(t, "the answer to have met nobody twice", func() bool { return roundOf(&q.answers) >= 2 })
			came := make(chan string, 16)
			if _, err := q.nc.Subscribe(nobodysDelivery, func(m *nats.Msg) {
				came <- string(m.Data)
				_ = m.Respond([]byte("+OK"))
			}); err != nil {
				t.Fatalf("Subscribe: %v", err)
			}
			until(t, "the answer to be confirmed", func() bool { open, _, _ := q.answers.waiting(); return open == 0 })
			var got []string
			for len(came) > 0 {
				got = append(got, <-came)
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("the consumer was told %q, want %q", got, tc.want)
			}
		})
	}
}

// AN ANSWER THE BROKER DOES NOT CONFIRM IS SENT AGAIN IF IT SETTLES THE MESSAGE,
// since a leader still catching up drops one without a word; A HAND-BACK IS NOT,
// since the message may be somebody else's by now ([TestASecondHandBackTakesTheMessage]).
//
// Mutations: leave an unheard acknowledgement; send an unheard hand-back again.
func TestAnUnheardAnswerIsSentAgainUnlessItHandsBack(t *testing.T) {
	t.Parallel()
	q := answering(t)
	logged := answersLog(q)
	const back = "$JS.ACK.nobody.back.1.7.4.1798.0"
	acks, naks := make(chan *nats.Msg, 16), make(chan *nats.Msg, 16)
	for subject, to := range map[string]chan *nats.Msg{nobodysDelivery: acks, back: naks} {
		if _, err := q.nc.ChanSubscribe(subject, to); err != nil {
			t.Fatalf("Subscribe: %v", err)
		}
	}
	ends := time.Now().Add(time.Hour)
	if err := q.answers.handBack(pullKey{"nobody", "back"}, ends, back, nakAfter(time.Second), server.AckNak); err != nil {
		t.Fatalf("handBack: %v", err)
	}
	if err := q.answers.settle(nobody, ends, nobodysDelivery, server.AckAck); err != nil {
		t.Fatalf("settle: %v", err)
	}
	<-acks
	select {
	case again := <-acks:
		_ = again.Respond([]byte("+OK"))
	case <-time.After(30 * time.Second): //fixedwait:liveness
		t.Fatal("an acknowledgement nobody confirmed was not sent again")
	}
	until(t, "both to be done with", func() bool { open, _, _ := q.answers.waiting(); return open == 0 })
	if err := q.nc.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	if len(naks) != 2 {
		t.Errorf("%d messages handed the delivery back, want the pair once", len(naks))
	}
	if n := strings.Count(logged(), "return_unconfirmed"); n != 1 {
		t.Errorf("%d lines about the unconfirmed hand-back, want 1:\n%s", n, logged())
	}
}

// A HAND-BACK IS TAKEN WITH ITS LAST MESSAGE, the bare one that brings the mail back
// at once: a fetch that went ahead on the first would be served newer mail.
//
// Mutation: close one on its first message.
func TestAHandBackIsTakenWithItsLastMessage(t *testing.T) {
	t.Parallel()
	q := answering(t)
	bare := make(chan *nats.Msg, 1)
	if _, err := q.nc.Subscribe(nobodysDelivery, func(m *nats.Msg) {
		if bytes.Equal(m.Data, server.AckNak) {
			bare <- m
			return
		}
		_ = m.Respond([]byte("+OK"))
	}); err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	if err := q.answers.handBack(nobody, time.Now().Add(time.Hour), nobodysDelivery,
		nakAfter(time.Second), server.AckNak); err != nil {
		t.Fatalf("handBack: %v", err)
	}
	last := <-bare
	q.answers.mu.Lock()
	for _, ans := range q.answers.open {
		ans.timer.Stop() // the wait for the broker's word is not this case's subject
	}
	q.answers.mu.Unlock()
	taken := q.answers.returned(nobody)
	if len(taken) != 1 {
		t.Fatalf("a fetch waits for %d hand-backs, want 1", len(taken))
	}
	until(t, "the first message to be confirmed", func() bool {
		q.answers.mu.Lock()
		defer q.answers.mu.Unlock()
		for _, ans := range q.answers.open {
			return ans.taken
		}
		return true
	})
	select {
	case <-taken[0]:
		t.Fatal("the hand-back was taken for confirmed on its first message")
	default:
	}
	if err := last.Respond([]byte("+OK")); err != nil {
		t.Fatalf("Respond: %v", err)
	}
	select {
	case <-taken[0]:
	case <-time.After(30 * time.Second): //fixedwait:liveness
		t.Fatal("the hand-back was never taken for confirmed")
	}
}

// AN ANSWER IS NOT SENT PAST THE DELIVERY'S WINDOW, when the message is somebody
// else's, and its loss is said.
//
// Mutation: send on past it, and the answer stays open.
func TestAnAnswerEndsWithItsDeliverysWindow(t *testing.T) {
	t.Parallel()
	q := answering(t)
	logged := answersLog(q)
	if err := q.answers.handBack(nobody, time.Now(), nobodysDelivery, server.AckNak); err != nil {
		t.Fatalf("handBack: %v", err)
	}
	until(t, "the answer to be given up", func() bool { open, _, _ := q.answers.waiting(); return open == 0 })
	if !strings.Contains(logged(), "answer_unconfirmed") {
		t.Errorf("a lost answer was not logged:\n%s", logged())
	}
}

// NOTHING IS SAID OF A DELIVERY PAST ITS ANSWER, also while the broker has not
// confirmed that yet: a progress report would restart the window of whoever has the
// message by then. One before it puts the window's end off.
//
// Mutation: report progress unguarded, and the broker is told so.
func TestNoProgressIsReportedPastAnAnswer(t *testing.T) {
	t.Parallel()
	q := answering(t)
	told := make(chan *nats.Msg, 16)
	sub, err := q.nc.ChanSubscribe(nobodysDelivery, told)
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	msg := &record{Msg: &nats.Msg{Subject: "mail", Reply: nobodysDelivery, Sub: sub}, answered: deliveredFor(time.Hour)}
	first := msg.answered.until
	// Two of one delivery, as the loop and the keep behind it hold it.
	loops, keeps := inboxMail{msg: msg, key: nobody, answers: &q.answers}, inboxMail{msg: msg, key: nobody, answers: &q.answers}
	if err := keeps.InProgress(); err != nil {
		t.Fatalf("InProgress: %v", err)
	}
	if !msg.answered.until.After(first) { //fixedwait:measure the later of two ends
		t.Error("a progress report left the window's end where it was")
	}
	if err := loops.Ack(); err != nil {
		t.Fatalf("Ack: %v", err)
	}
	for what, say := range map[string]func() error{"progress": keeps.InProgress, "a hand-back": keeps.Nak, "an end": loops.Term} {
		if err := say(); !errors.Is(err, nats.ErrMsgAlreadyAckd) {
			t.Errorf("%s past the answer = %v, want it refused", what, err)
		}
	}
	if err := q.nc.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	var got []string
	for len(told) > 0 {
		got = append(got, string((<-told).Data))
	}
	if want := []string{"+WPI", "+ACK"}; !slices.Equal(got, want) {
		t.Errorf("the broker was told %q, want %q", got, want)
	}
}

// A SECOND HAND-BACK TAKES THE MESSAGE FROM WHOEVER HAS IT on the pinned server,
// which finds one by its message and not by its delivery. It is why an unheard
// hand-back is never sent again ([answers]); a server that refuses the second lets
// it be.
func TestASecondHandBackTakesTheMessage(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	srv := startTestServer(t, testTimings(Config{}))
	q := clientUnderTest(t, srv, srv.Server)
	stream, err := q.js.CreateStream(ctx, jetstream.StreamConfig{Name: "twice", Subjects: []string{"twice"},
		MaxBytes: 1 << 20, Storage: jetstream.MemoryStorage})
	if err != nil {
		t.Fatalf("CreateStream: %v", err)
	}
	consumer, err := stream.CreateConsumer(ctx, jetstream.ConsumerConfig{Durable: "twice",
		AckPolicy: jetstream.AckExplicitPolicy, AckWait: time.Hour})
	if err != nil {
		t.Fatalf("CreateConsumer: %v", err)
	}
	if _, err := q.js.Publish(ctx, "twice", []byte("mail")); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	take := func(whose string, delivery uint64) (reply string) {
		t.Helper()
		msg, err := consumer.Next(jetstream.FetchMaxWait(30 * time.Second))
		if err != nil {
			t.Fatalf("%s never got the message: %v", whose, err)
		}
		if md, err := msg.Metadata(); err != nil || md.NumDelivered != delivery {
			t.Fatalf("%s got delivery %+v (%v), want %d", whose, md, err, delivery)
		}
		return msg.Reply()
	}
	handBack := func(reply string) {
		t.Helper()
		if _, err := q.nc.Request(reply, server.AckNak, 30*time.Second); err != nil {
			t.Fatalf("hand back: %v", err)
		}
	}
	first := take("the first reader", 1)
	handBack(first)
	take("the second reader", 2)
	handBack(first)
	take("a third, the second still working on it", 3)
}

// answering is a queue that can answer, with nothing read yet.
func answering(t *testing.T) *Queue {
	t.Helper()
	q := openForTest(t, Config{})
	if err := q.hearAnswers(); err != nil {
		t.Fatalf("hearAnswers: %v", err)
	}
	return q
}

// answersLog has q log its answers to a buffer, which the function returned reads.
func answersLog(q *Queue) func() string {
	var mu sync.Mutex
	var logged bytes.Buffer
	to := slog.New(slog.NewTextHandler(writerFunc(func(p []byte) (int, error) {
		mu.Lock()
		defer mu.Unlock()
		return logged.Write(p)
	}), nil))
	q.log = to
	q.answers.mu.Lock()
	defer q.answers.mu.Unlock()
	if q.answers.log != nil {
		q.answers.log = to
	}
	return func() string {
		mu.Lock()
		defer mu.Unlock()
		return logged.String()
	}
}

type writerFunc func([]byte) (int, error)

func (w writerFunc) Write(p []byte) (int, error) { return w(p) }

// roundOf is how often the one open answer was sent again.
func roundOf(a *answers) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, ans := range a.open {
		return ans.round
	}
	return 0
}
