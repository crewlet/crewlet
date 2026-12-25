package jetstream

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/queue"
)

// failedAttachment is an attachment with no broker, on the production spacing.
func failedAttachment() *attachment {
	return &attachment{
		q:   &Queue{cfg: Config{NakDelay: time.Second, NakCeiling: 30 * time.Second}},
		log: slog.New(slog.DiscardHandler),
	}
}

// failing is a delivery of message seq, a person's where asked.
func failing(seq uint64, person bool) (delivery, *answeredMsg) {
	msg := &answeredMsg{md: &jetstream.MsgMetadata{NumDelivered: 1, Sequence: jetstream.SequencePair{Stream: seq}}}
	event := ev(int(seq)) //nolint:gosec // a case's own small number
	if person {
		queue.Prioritize(event)
	}
	return delivery{msg: msg, ev: event, seq: seq}, msg
}

// lastWait is the wait of msg's latest return.
func lastWait(t *testing.T, msg *answeredMsg) time.Duration {
	t.Helper()
	if len(msg.delays) == 0 {
		t.Fatal("the message was not returned")
	}
	return msg.delays[len(msg.delays)-1]
}

// waitsFailure holds got to the nth spacing and its jitter.
func waitsFailure(t *testing.T, a *attachment, what string, got time.Duration, n uint64) {
	t.Helper()
	spacing := a.q.nakSpacing(n)
	if low, high := spacing-spacing/5, spacing+spacing/5; got < low || got > high {
		t.Errorf("%s waits %v, want the spacing of failure %d, %v within a fifth", what, got, n, spacing)
	}
}

// fail returns items as one failed partition and sends what is owed.
func fail(t *testing.T, a *attachment, items ...delivery) {
	t.Helper()
	a.applyPartition(t.Context(), "c1", items, queue.NakNode(errors.New("the provider is down")))
	a.sendSpaced()
}

// A FAILED PARTITION'S MESSAGES WAIT ONE WAIT, drawn once, by the one that has
// failed most.
//
// Mutation: draw each message's own, and they part; count the fewest, and a new
// message starts the batch's spacing over.
func TestAFailedPartitionWaitsOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) { // one instant, so what is left of one wait is one figure
		a := failedAttachment()
		one, oneMsg := failing(1, false)
		two, twoMsg := failing(2, false)
		for n := uint64(1); n <= 4; n++ {
			a.waits = nil // the wait before is over
			fail(t, a, one)
		}
		a.waits = nil
		fail(t, a, one, two)
		if lastWait(t, oneMsg) != lastWait(t, twoMsg) {
			t.Errorf("messages that failed together wait %v and %v, want one wait",
				lastWait(t, oneMsg), lastWait(t, twoMsg))
		}
		waitsFailure(t, a, "a partition whose oldest failed five times", lastWait(t, oneMsg), 5)
	})
}

// MAIL THAT FAILS WHILE THE BATCH WAITS COMES BACK WITH IT, and a person's keeps
// a schedule of its own until that has grown to the batch's.
//
// Mutation: give the newcomer a wait of its own, and it returns a turn of its
// own; have a person's message join at once, and its second try is the batch's.
func TestMailThatFailsMeanwhileComesBackWithTheBatch(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		a := failedAttachment()
		old, oldMsg := failing(1, false)
		for range 5 {
			a.waits = nil
			fail(t, a, old)
		}
		due := time.Now().Add(lastWait(t, oldMsg)) // the fifth wait, about 16 s

		time.Sleep(3 * time.Second)
		background, backgroundMsg := failing(2, false)
		fail(t, a, background)
		if got := time.Now().Add(lastWait(t, backgroundMsg)); !got.Equal(due) {
			t.Errorf("the newcomer is due %v from the batch, want with it", got.Sub(due))
		}

		person, personMsg := failing(3, true)
		fail(t, a, person)
		waitsFailure(t, a, "a person's first failure", lastWait(t, personMsg), 1)
		time.Sleep(lastWait(t, personMsg))
		fail(t, a, person)
		waitsFailure(t, a, "a person's second failure", lastWait(t, personMsg), 2)
		time.Sleep(lastWait(t, personMsg))
		fail(t, a, person)
		waitsFailure(t, a, "a person's third failure", lastWait(t, personMsg), 3)
		time.Sleep(time.Until(due) - time.Second)
		fail(t, a, person) // its own fourth wait, 6.4 s at least, ends past the batch's
		if got := time.Now().Add(lastWait(t, personMsg)); !got.Equal(due) {
			t.Errorf("a person's message whose own wait has outgrown the batch's is due %v from it, "+
				"want with it", got.Sub(due))
		}
	})
}

// ONE THAT FAILED FIRST IN A DRAIN DOES NOT SHORTEN THE BATCH'S WAIT: the two are
// owed together, and wait what the one that failed most does.
//
// Mutation: keep the first wait drawn, and the batch comes back after a second.
func TestANewcomersWaitNeverShortensTheBatchs(t *testing.T) {
	t.Parallel()
	a := failedAttachment()
	old, oldMsg := failing(1, false)
	for range 4 {
		a.waits = nil
		fail(t, a, old)
	}
	a.waits = nil
	fresh, freshMsg := failing(2, false)
	down := queue.NakNode(errors.New("the provider is down"))
	a.applyPartition(t.Context(), "c1", []delivery{fresh}, down)
	a.applyPartition(t.Context(), "c1", []delivery{old}, down)
	a.sendSpaced()
	waitsFailure(t, a, "the batch", lastWait(t, oldMsg), 5)
	if diff := (lastWait(t, oldMsg) - lastWait(t, freshMsg)).Abs(); diff > gatherReturns {
		t.Errorf("the newcomer waits %v and the batch %v, want one wait",
			lastWait(t, freshMsg), lastWait(t, oldMsg))
	}
}

// A WAIT NO MESSAGE IS ON IS OVER: one drawn for a message whose place a newer
// delivery took holds back nothing that fails after it.
//
// Mutation: keep a wait until it has been started and has passed, and a new
// message's first failure waits the old one's ceiling.
func TestAWaitNoReturnIsOwedOnHoldsNothingBack(t *testing.T) {
	t.Parallel()
	a := failedAttachment()
	old, _ := failing(1, false)
	down := queue.NakNode(errors.New("the provider is down"))
	for range 5 {
		a.waits, a.spaced = nil, nil
		a.applyPartition(t.Context(), "c1", []delivery{old}, down)
	}
	a.spaced = nil // never sent: superseded, as a dead letter is never owed
	fresh, freshMsg := failing(2, false)
	fail(t, a, fresh)
	waitsFailure(t, a, "a new message's first failure", lastWait(t, freshMsg), 1)
}

// ANOTHER KEY'S FAILURES WAIT THEIR OWN.
func TestAKeysWaitIsItsOwn(t *testing.T) {
	t.Parallel()
	a := failedAttachment()
	old, _ := failing(1, false)
	for range 5 {
		a.waits = nil
		fail(t, a, old)
	}
	other, otherMsg := failing(2, false)
	a.applyPartition(t.Context(), "c2", []delivery{other}, queue.NakNode(errors.New("the provider is down")))
	a.sendSpaced()
	waitsFailure(t, a, "another conversation's first failure", lastWait(t, otherMsg), 1)
}

// A BATCH WHOSE NODE DIES IN THE TURN IS ONE TURN AGAIN on the next: its messages
// were kept in progress together, so their windows lapse together.
//
// Mutation: collect nothing more once a redelivery is in hand
// ([gatherReturns]), and the first to lapse can be a turn of its own.
func TestABatchWhoseNodeDiedComesBackAsOneTurn(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	srv := startTestServer(t, testTimings(Config{}))
	dies, next := clientUnderTest(t, srv, srv.Server), clientUnderTest(t, srv, srv.Server)
	topic, group := seatInbox("died"), seatGroup("died")
	if _, err := dies.EnsureSubscription(ctx, topic, group); err != nil {
		t.Fatalf("EnsureSubscription: %v", err)
	}
	for n := range 6 {
		if err := dies.Publish(ctx, topic, ev(n)); err != nil {
			t.Fatalf("Publish: %v", err)
		}
	}
	// THE BROKER ACKNOWLEDGES A MESSAGE BEFORE IT TELLS THE CONSUMER, and one
	// drain is to hold all six.
	awaitConsumer(t, dies, topic, group, "the consumer to count all six", func(info *jetstream.ConsumerInfo) bool {
		return info.NumPending == 6
	})
	cons, err := dies.mailboxFor(dies.mustStream(t, topic), consumerName(topic, group))
	if err != nil {
		t.Fatalf("mailbox: %v", err)
	}
	// A DEAD NODE'S ATTACHMENT: what it fetched is never answered.
	dead := &attachment{q: dies, cons: cons, log: slog.New(slog.DiscardHandler), fetching: ctx}
	held := dead.drain(ctx, queue.DefaultBatchOptions())
	if len(held) != 6 {
		t.Fatalf("the dying node's drain held %d messages, want 6", len(held))
	}

	var mu sync.Mutex
	var turns []int
	done := make(chan struct{})
	if err := next.SubscribeBatch(ctx, topic, group, func(_ context.Context, evs []*events.Event) queue.Result {
		mu.Lock()
		defer mu.Unlock()
		turns = append(turns, len(evs))
		total := 0
		for _, n := range turns {
			total += n
		}
		if total == 6 {
			close(done)
		}
		return queue.Ack()
	}, func(*events.Event) string { return "one" }, queue.DefaultBatchOptions()); err != nil {
		t.Fatalf("SubscribeBatch: %v", err)
	}
	select {
	case <-done:
	case <-time.After(30 * time.Second): //fixedwait:liveness
		t.Fatal("the dead node's mail never came back")
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(turns, []int{6}) {
		t.Fatalf("the dead node's batch came back as turns of %v, want one of 6", turns)
	}
}

// A REDELIVERY IS GIVEN A MOMENT FOR THOSE THAT FAILED WITH IT: they come due
// together and are handed out some milliseconds apart, the lane's by a consumer
// of its own. New mail waits for nothing.
//
// Mutation: read the rest at once, or leave out the lane's second read, and what
// failed together is two turns.
func TestADrainGivesARedeliverysFellowsAMomentToComeDue(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		nth   uint64
		waits time.Duration
		want  int
	}{
		"a redelivery": {nth: 2, waits: gatherReturns, want: 3},
		"new mail":     {nth: 1, waits: 0, want: 2},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				first := conversationMsg(t, "first", "one", 1, 0, false)
				second := conversationMsg(t, "second", "one", 2, 0, false)
				person := conversationMsg(t, "person", "one", 3, 0, true)
				for _, msg := range []*answeredMsg{first, second, person} {
					msg.md.NumDelivered = tc.nth
				}
				topic := &scriptedConsumer{t: t, answers: []pullAnswer{{delivered: []mail{first}}, {delivered: []mail{second}}, {}}}
				a := spacingAttachment(t, topic)
				a.lane = &scriptedConsumer{t: t, answers: []pullAnswer{{}, {delivered: []mail{person}}, {}}}
				held := a.drain(t.Context(), queue.DefaultBatchOptions())
				if len(held) != tc.want {
					t.Errorf("the drain held %d messages, want %d", len(held), tc.want)
				}
				if got := topic.fetches[1].Sub(topic.fetches[0]); got != tc.waits {
					t.Errorf("the rest was read %v after the first, want %v", got, tc.waits)
				}
			})
		})
	}
}

// WHAT WAITS FOR ITS TURN IN A DRAIN KEEPS ITS ACK WINDOW, however long the turns
// before it take: lapsed, each window costs the message a delivery it never had a
// turn on, and a trial is up to a drain's cap of turns in a row.
//
// Mutation: renew only what is owed or held aside, and the second is never renewed.
func TestADrainKeepsTheWindowOfWhatItHasNotDispatched(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) { // the keeper's cadence and the turn on one clock
		a := failedAttachment()
		a.done = make(chan struct{})
		first, firstMsg := failing(1, false)
		second, secondMsg := failing(2, false)
		var ended sync.WaitGroup
		ended.Go(a.keepHeld)
		waited, atItsTurn := 0, 0
		progressed := func() int {
			a.undispatchedMu.Lock()
			defer a.undispatchedMu.Unlock()
			return secondMsg.progressed
		}
		a.dispatchBatch(t.Context(), []delivery{first, second},
			func(_ context.Context, evs []*events.Event) queue.Result {
				if evs[0].ID == first.ev.ID {
					time.Sleep(a.q.ackWait())
					waited = progressed()
					return queue.Ack()
				}
				atItsTurn = progressed()
				time.Sleep(a.q.ackWait()) // its handler's to keep from here on
				return queue.Ack()
			}, func(e *events.Event) string { return e.ID.String() }, queue.DefaultBatchOptions())
		close(a.done)
		ended.Wait()
		if waited < 2 {
			t.Errorf("a delivery that waited an ack window for its turn was renewed %d times, want one "+
				"every third of it", waited)
		}
		if firstMsg.progressed != 0 || secondMsg.progressed != atItsTurn {
			t.Errorf("the drain renewed a delivery whose handler had begun: %d and %d times, want 0 and %d",
				firstMsg.progressed, secondMsg.progressed, atItsTurn)
		}
	})
}
