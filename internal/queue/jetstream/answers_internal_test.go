package jetstream

import (
	"bytes"
	"context"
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

func isStopsAsk(m *nats.Msg) bool {
	subject, _ := noSuchDeliveryOf(m.Subject)
	return m.Subject == subject
}

// A STOP ENDS ONCE ITS BROKER TOOK WHAT THE NODE ANSWERED, whatever the answer
// was, on a company's only node, whose broker stops with it. The broker is held
// behind on its answers until the stop has asked, or has closed its connection
// without asking.
//
// Mutation: close the connection without the ask (awaitAnswers), and the broker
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

// THE ASK GOES OUT BEHIND THE CLIENT'S LAST ANSWER: a stop hands back what its
// loops still hold, here a message set aside, and an ask sent before that
// vouches for nothing after it.
//
// Mutation: ask before the attachments are stopped, and the hand-back follows it.
func TestAStopAsksBehindItsLastAnswer(t *testing.T) {
	t.Parallel()
	srv := startTestServer(t, testTimings(Config{AckWait: time.Minute}))
	ctx := t.Context()
	wire := answersOnTheWire(t, srv)
	q := clientUnderTest(t, srv, srv.Server)
	topic, group := seatInbox("ada"), seatGroup("ada")
	if _, err := q.EnsureSubscription(ctx, topic, group); err != nil {
		t.Fatalf("EnsureSubscription: %v", err)
	}
	handled, aside := ev(1), ev(2)
	for _, e := range []*events.Event{handled, aside} {
		if err := q.Publish(ctx, topic, e); err != nil {
			t.Fatalf("Publish: %v", err)
		}
	}
	took := make(chan struct{}, 2)
	if err := q.Subscribe(ctx, topic, group, func(_ context.Context, e *events.Event) queue.Result {
		defer func() { took <- struct{}{} }()
		if e.ID == aside.ID {
			return queue.Aside("a run", "its run works")
		}
		return queue.Ack()
	}); err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	<-took
	<-took
	if left, err := q.WaitForHandlers(ctx, 30*time.Second); left != 0 || err != nil {
		t.Fatalf("WaitForHandlers = %d, %v", left, err)
	}
	if err := q.Stop(ctx); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	handedBack, asked := false, false
	for !handedBack || !asked {
		select {
		case m := <-wire:
			switch {
			case isStopsAsk(m):
				asked = true
				if !handedBack {
					t.Fatal("the stop asked before it handed back what it held aside")
				}
			case bytes.HasPrefix(m.Data, server.AckNak):
				handedBack = true
			}
		case <-time.After(30 * time.Second): //fixedwait:liveness
			t.Fatalf("handed back %v, asked %v: want both", handedBack, asked)
		}
	}
}

// A BROKER THAT DOES NOT ANSWER COSTS A STOP ONE BOUND, however many consumers
// it answered: every one is asked before any reply is waited for, the stop ends
// though none comes, and one line counts them.
//
// Mutations: ask the consumers in turn, and the first keeps the rest unasked;
// wait without the bound, and the stop never ends.
func TestAStopAsksAllItsConsumersUnderOneBound(t *testing.T) {
	t.Parallel()
	srv := startTestServer(t, testTimings(Config{AckWait: time.Minute}))
	ctx := t.Context()
	wire := answersOnTheWire(t, srv)
	q := clientUnderTest(t, srv, srv.Server)
	var logged bytes.Buffer
	q.log = slog.New(slog.NewTextHandler(&logged, nil))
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
	for asked := 0; asked < len(seats); {
		select {
		case m := <-wire:
			if isStopsAsk(m) {
				asked++
			}
		case err := <-stopped:
			t.Fatalf("the stop ended (%v) having asked %d of %d consumers", err, asked, len(seats))
		}
	}
	select {
	case err := <-stopped:
		if err != nil {
			t.Fatalf("Stop: %v", err)
		}
	case <-time.After(30 * time.Second): //fixedwait:liveness
		t.Fatal("the stop still waits for a broker that does not answer")
	}
	if n := strings.Count(logged.String(), "answers_unconfirmed"); n != 1 ||
		!strings.Contains(logged.String(), "consumers=3 of=3") {
		t.Errorf("the stop logged %d lines about its unconfirmed answers, want one counting 3 of 3:\n%s", n, logged.String())
	}
}

// A CONSUMER THAT IS GONE IS NO FAILURE of a stop's ask: one another client
// deleted took every answer it will ever take.
//
// Mutation: count no responders as a failure, and the stop logs one.
func TestAStopAsksNothingOfADeletedConsumer(t *testing.T) {
	t.Parallel()
	srv := startTestServer(t, testTimings(Config{}))
	ctx := t.Context()
	q, peer := clientUnderTest(t, srv, srv.Server), clientUnderTest(t, srv, srv.Server)
	var logged bytes.Buffer
	q.log = slog.New(slog.NewTextHandler(&logged, nil))
	topic, group := seatInbox("ada"), seatGroup("ada")
	if _, err := q.EnsureSubscription(ctx, topic, group); err != nil {
		t.Fatalf("EnsureSubscription: %v", err)
	}
	if err := q.Publish(ctx, topic, ev(1)); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	took := make(chan struct{})
	if err := q.Subscribe(ctx, topic, group, func(context.Context, *events.Event) queue.Result {
		close(took)
		return queue.Ack()
	}); err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	<-took
	if left, err := q.WaitForHandlers(ctx, 30*time.Second); left != 0 || err != nil {
		t.Fatalf("WaitForHandlers = %d, %v", left, err)
	}
	if n := len(q.answered.subjects()); n != 1 {
		t.Fatalf("the client answered %d consumers, want 1", n)
	}
	if deleted, err := peer.DeleteSubscription(ctx, topic, group); err != nil || !deleted {
		t.Fatalf("DeleteSubscription = %v, %v", deleted, err)
	}
	if err := q.Stop(ctx); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if strings.Contains(logged.String(), "answers_unconfirmed") {
		t.Errorf("a deleted consumer counted as unconfirmed:\n%s", logged.String())
	}
}

// A STATE LOG'S GROUP IS ASKED TOO, whether its record was handled or handed
// back: an answer lost there leaves the record's wake unseen for the group's own
// ack window.
//
// Mutation: hand out either answer unrecorded, and its group is not asked.
func TestAStopAsksTheGroupsOfAStateLog(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	q, log := openDomain(t, "CREWLET_GROUP_ASKED", "crewlet.groupasked")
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
			t.Fatalf("answer: %v", err)
		}
		if !slices.ContainsFunc(q.answered.subjects(), func(subject string) bool {
			return strings.Contains(subject, "."+group.Name()+".")
		}) {
			t.Errorf("a stop would not ask the group whose record was %s: %v", name, q.answered.subjects())
		}
	}
}

// THE ASK CHANGES NOTHING ON THE PINNED SERVER, which replies to it: it settles
// and creates no delivery, on a consumer whose acknowledgements are cumulative
// too, and restarts no ack window, since every delivery of a consumer that is
// asked all along is still redelivered.
//
// Mutations: ask on a delivery the consumer holds, and its window never ends;
// ask with an acknowledgement, and the broker does not reply.
func TestAStopsAskChangesNoConsumer(t *testing.T) {
	t.Parallel()
	srv := startTestServer(t, testTimings(Config{}))
	for _, policy := range []jetstream.AckPolicy{jetstream.AckExplicitPolicy, jetstream.AckAllPolicy} {
		t.Run(policy.String(), func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			q := clientUnderTest(t, srv, srv.Server)
			name := "asked-" + policy.String()
			stream, err := q.js.CreateStream(ctx, jetstream.StreamConfig{Name: name, Subjects: []string{name},
				MaxBytes: 1 << 20, Storage: jetstream.MemoryStorage})
			if err != nil {
				t.Fatalf("CreateStream: %v", err)
			}
			consumer, err := stream.CreateConsumer(ctx, jetstream.ConsumerConfig{Durable: name,
				AckPolicy: policy, AckWait: 2 * time.Second})
			if err != nil {
				t.Fatalf("CreateConsumer: %v", err)
			}
			const sent = 3
			for range sent {
				if _, err := q.js.Publish(ctx, name, []byte("mail")); err != nil {
					t.Fatalf("Publish: %v", err)
				}
			}
			batch, err := consumer.Fetch(sent)
			if err != nil {
				t.Fatalf("Fetch: %v", err)
			}
			var ask string
			for msg := range batch.Messages() {
				var ok bool
				if ask, ok = noSuchDeliveryOf(msg.Reply()); !ok {
					t.Fatalf("no ask can be made of the reply subject %q", msg.Reply())
				}
			}
			reply := func() {
				t.Helper()
				if _, err := q.nc.Request(ask, changesNothing, 30*time.Second); err != nil {
					t.Fatalf("the broker did not reply to the ask: %v", err)
				}
			}
			before, err := consumer.Info(ctx)
			if err != nil {
				t.Fatalf("Info: %v", err)
			}
			reply()
			after, err := consumer.Info(ctx)
			if err != nil {
				t.Fatalf("Info: %v", err)
			}
			if after.NumAckPending != sent || after.NumAckPending != before.NumAckPending ||
				after.AckFloor.Stream != before.AckFloor.Stream || after.AckFloor.Consumer != before.AckFloor.Consumer ||
				after.Delivered.Stream != before.Delivered.Stream || after.Delivered.Consumer != before.Delivered.Consumer {
				t.Errorf("the ask took the consumer from %+v to %+v, want it unchanged", before, after)
			}
			back := map[uint64]bool{}
			for deadline := time.Now().Add(30 * time.Second); len(back) < sent; {
				reply()
				again, err := consumer.FetchNoWait(sent)
				if err != nil {
					t.Fatalf("FetchNoWait: %v", err)
				}
				for msg := range again.Messages() {
					md, err := msg.Metadata()
					if err != nil {
						t.Fatalf("Metadata: %v", err)
					}
					back[md.Sequence.Stream] = true
				}
				if time.Until(deadline) <= 0 { //fixedwait:measure a poll's own deadline
					t.Fatalf("%d of %d deliveries nobody answered are redelivered while their consumer is asked", len(back), sent)
				}
			}
		})
	}
}

// THE ASK NAMES ITS CONSUMER in both forms of a reply subject, and a subject of
// neither form is not asked on.
func TestAnAskNamesTheConsumerAnswered(t *testing.T) {
	t.Parallel()
	for reply, want := range map[string]string{
		"$JS.ACK.CREWLET.ada.1.7.4.1798.0":                 "$JS.ACK.CREWLET.ada.1.9223372036854775807.4.1798.0",
		"$JS.ACK.hub.HASH.CREWLET.ada.1.7.4.1798.0":        "$JS.ACK.hub.HASH.CREWLET.ada.1.9223372036854775807.4.1798.0",
		"$JS.ACK.hub.HASH.CREWLET.ada.1.7.4.1798.0.random": "$JS.ACK.hub.HASH.CREWLET.ada.1.9223372036854775807.4.1798.0.random",
		"_INBOX.abc": "",
	} {
		if got, ok := noSuchDeliveryOf(reply); got != want || ok != (want != "") {
			t.Errorf("noSuchDeliveryOf(%q) = %q, %v; want %q", reply, got, ok, want)
		}
	}
}
