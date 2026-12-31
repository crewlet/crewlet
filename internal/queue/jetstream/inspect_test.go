package jetstream

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
)

// TestBacklogReportsMailThePublishAlreadyAcked is the READ-YOUR-OWN-WRITE
// requirement [queue.EventQueue.Backlog] states, asserted against the broker
// this backend actually runs.
//
// A NET, NOT A PROOF. A read sized from the group's consumer breaks the property
// only when the server's own accounting falls behind, under CPU contention and
// never on demand, so this case cannot fail reliably when it is broken; it never
// fails when it holds, costs nothing, and CI is the loaded machine where the
// violation lives. What defends the property is the reasoning at Backlog.
func TestBacklogReportsMailThePublishAlreadyAcked(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	q := openForTest(t, Config{})
	// Read through the SECOND client, as the conformance suite's capabilities
	// do: the consumer's count lags far more often seen from another
	// connection than from the publisher's own.
	reader := inspector(q)

	const rounds = 100
	var consumerWasBehind int
	for i := range rounds {
		topic := fmt.Sprintf("seat.sync%d", i)
		const group = "grp"
		if _, err := q.EnsureSubscription(ctx, topic, group); err != nil {
			t.Fatalf("EnsureSubscription: %v", err)
		}
		// Resolved BEFORE the publish so each read below is one round trip:
		// resolving them afterwards is delay enough to hide a lagging count.
		stream, err := reader.streamFor(ctx, topic)
		if err != nil {
			t.Fatalf("streamFor: %v", err)
		}
		cons, err := reader.js.Consumer(ctx, stream, consumerName(topic, group))
		if err != nil {
			t.Fatalf("Consumer: %v", err)
		}

		if err := q.Publish(ctx, topic, ev(i)); err != nil {
			t.Fatalf("Publish: %v", err)
		}

		info, err := cons.Info(ctx)
		if err != nil {
			t.Fatalf("Consumer Info: %v", err)
		}
		if int(info.NumPending)+info.NumAckPending == 0 {
			consumerWasBehind++
		}
		got, err := reader.Backlog(context.Background(), topic, group, 16)
		if err != nil {
			t.Fatalf("Backlog: %v", err)
		}
		if len(got) != 1 {
			t.Fatalf("round %d: Backlog(%s) returned %d events for a publish that had already "+
				"been acked, want 1 — an inspection that lags its own completed write reports "+
				"whatever runs next as the thing that changed the mail",
				i, topic, len(got))
		}
	}
	// Reported, not asserted: the gap depends on load, so a quiet machine
	// would fail it.
	t.Logf("the consumer's pending count was behind on %d of %d reads; the stream's on none",
		consumerWasBehind, rounds)
}

// TestBacklogNamesThisGroupsOwnMail pins the half that IS deterministic: a
// backlog is the mail this group still holds, not the oldest mail on the
// subject.
//
// Under interest retention a message stays on the subject until every group
// with interest has acked it, so one group's finished mail sits in front of
// the other's, and a count taken from the subject's head answers with
// somebody else's mail.
func TestBacklogNamesThisGroupsOwnMail(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	q := newQueue(t)
	const topic = "seat.shared"
	const mine, theirs = "mine", "theirs"

	// Both subscriptions exist before the publish, so the stream keeps every
	// message until BOTH have acked it.
	for _, g := range []string{mine, theirs} {
		if _, err := q.EnsureSubscription(ctx, topic, g); err != nil {
			t.Fatalf("EnsureSubscription(%s): %v", g, err)
		}
	}
	for n := 1; n <= 2; n++ {
		if err := q.Publish(ctx, topic, ev(n)); err != nil {
			t.Fatalf("Publish(%d): %v", n, err)
		}
	}

	// This group finishes with the first message and hands the second back,
	// which is the ordinary shape of a seat losing its lease mid-turn.
	var once sync.Once
	handed := make(chan struct{})
	if err := q.Subscribe(ctx, topic, mine, func(_ context.Context, e *events.Event) queue.Result {
		if p, _ := events.DataAs[*probe](e); p != nil && p.N == 1 {
			return queue.Ack()
		}
		once.Do(func() { close(handed) })
		return queue.Defer(queue.DeferSeatMoved, "seat lease moved")
	}); err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	select {
	case <-handed:
	case <-time.After(10 * time.Second): //fixedwait:liveness
		t.Fatal("the second event never reached the handler")
	}

	if got := settledBacklog(t, q, topic, mine, 1); len(got) != 1 || got[0] != 2 {
		t.Errorf("Backlog(%s, %s) = %v, want [2] — the first event is this group's finished "+
			"mail and is on the subject only because %q has not acked it",
			topic, mine, got, theirs)
	}
}

// TestBacklogExcludesMailThisGroupHasAcked is the guard on the other side of
// the same arithmetic: reading from the stream must not start reporting mail
// this group is done with just because another group still holds it.
//
// Sizing the read from the stream makes it read-your-own-write, but alone it
// would answer with every message the subject still carries, so the window's
// bottom is this group's own ack floor.
func TestBacklogExcludesMailThisGroupHasAcked(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	q := newQueue(t)
	const topic = "seat.finished"
	const mine, theirs = "mine", "theirs"

	for _, g := range []string{mine, theirs} {
		if _, err := q.EnsureSubscription(ctx, topic, g); err != nil {
			t.Fatalf("EnsureSubscription(%s): %v", g, err)
		}
	}
	if err := q.Publish(ctx, topic, ev(1)); err != nil {
		t.Fatalf("Publish: %v", err)
	}

	acked := make(chan struct{})
	var once sync.Once
	if err := q.Subscribe(ctx, topic, mine, func(context.Context, *events.Event) queue.Result {
		once.Do(func() { close(acked) })
		return queue.Ack()
	}); err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	select {
	case <-acked:
	case <-time.After(10 * time.Second): //fixedwait:liveness
		t.Fatal("the event never reached the handler")
	}

	if got := settledBacklog(t, q, topic, mine, 0); len(got) != 0 {
		t.Errorf("Backlog(%s, %s) = %v, want none — this group acked it, and it is on the "+
			"subject only because %q has not", topic, mine, got, theirs)
	}
}

// A READ OF THE MAIL MAKES NO CONSUMER, on a member's own connection and an
// external broker's client: every router reads its seat's held inbox over and
// over, and a consumer made for each read is two writes to the metadata group
// that every stream and mailbox of the fleet shares. The stream's leader hands
// over one after the other, the lane's first, as many as are asked for, and says
// itself where they end.
//
// Mutation: read through a consumer ([Queue.peek]) → each read makes some; start
// each question at the same sequence → the first letter comes over and over.
func TestAReadOfTheMailMakesNoConsumer(t *testing.T) {
	t.Parallel()
	_, external := accountQueue(t, probeDomain())
	for _, c := range []struct {
		name string
		q    *Queue
	}{
		{"a member's own connection", newQueue(t)},
		{"a client of a broker somebody else runs", external},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ctx, topic, group := t.Context(), seatInbox("read"), seatGroup("read")
			if _, err := c.q.EnsureSubscription(ctx, topic, group); err != nil {
				t.Fatalf("EnsureSubscription: %v", err)
			}
			for n := 1; n <= 4; n++ {
				e := ev(n)
				if n == 4 {
					queue.Prioritize(e)
				}
				if err := c.q.Publish(ctx, topic, e); err != nil {
					t.Fatalf("Publish(%d): %v", n, err)
				}
			}
			before := c.q.ConsumerProposals()
			for limit, want := range map[int][]int{1: {4}, 3: {4, 1, 2}, 16: {4, 1, 2, 3}} {
				evs, err := c.q.Backlog(ctx, topic, group, limit)
				if err != nil {
					t.Fatalf("Backlog with limit %d: %v", limit, err)
				}
				if got := probesOf(evs); !slices.Equal(got, want) {
					t.Errorf("Backlog with limit %d = %v, want %v", limit, got, want)
				}
			}
			if made := c.q.ConsumerProposals() - before; made != 0 {
				t.Errorf("the reads made %d consumers, want none: the leader hands the mail over", made)
			}
		})
	}
}

// MAIL AT THE TRANSPORT'S CEILING IS READ THROUGH A LEAF, AND THE LEAF'S LINK
// STAYS UP: the leader's reply to it is a third larger, and a leaf's server closes
// the whole link on that, cutting off every mailbox the node holds across it.
//
// Mutation: ask the leader for it whatever the connection → the read fails, and
// the link is another connection.
func TestMailAtTheTransportsCeilingIsReadThroughALeafItsLinkUp(t *testing.T) {
	t.Parallel()
	member, q := leafReading(t)
	ctx, topic, group := t.Context(), seatInbox("far"), seatGroup("far")
	if _, err := q.EnsureSubscription(ctx, topic, group); err != nil {
		t.Fatalf("EnsureSubscription: %v", err)
	}
	largest := eventAtTheCeiling(t, q)
	for _, e := range []*events.Event{largest, ev(2)} {
		if err := q.Publish(ctx, topic, e); err != nil {
			t.Fatalf("Publish: %v", err)
		}
	}
	before := leafLink(t, member)
	// BOUNDED, or a read whose link was closed under it goes on for as long as eight
	// mebibytes may take across the slowest link.
	evs, err := q.Backlog(brokertest.LargeWrite(t), topic, group, 16)
	if err != nil {
		t.Fatalf("Backlog through the leaf: %v", err)
	}
	if got := probesOf(evs); !slices.Equal(got, []int{1, 2}) {
		t.Fatalf("Backlog through the leaf = %v, want [1 2]", got)
	}
	if got, want := len(evs[0].Extra["blob"]), len(largest.Extra["blob"]); got != want {
		t.Errorf("the event at the ceiling was read back with %d bytes of its bulk, want %d", got, want)
	}
	if after := leafLink(t, member); after.ID != before.ID {
		t.Errorf("the member's link to the leaf is connection %d, was %d: the read closed the link", after.ID, before.ID)
	}
}

// MAIL THIS BUILD CANNOT READ IS AN ERROR, NEVER AN EMPTY MAILBOX, whichever way
// it was read: whoever asks what a mailbox holds takes "nothing" for an answer.
// A read whose limit ends before it never comes to it.
//
// Mutation: pass over one that does not decode, and the read answers the other
// alone; read on past the limit, and a read of the first one fails.
func TestMailThatDoesNotDecodeIsReportedNotPassedOver(t *testing.T) {
	t.Parallel()
	q := newQueue(t)
	ctx, topic, group := t.Context(), seatInbox("garbled"), seatGroup("garbled")
	if _, err := q.EnsureSubscription(ctx, topic, group); err != nil {
		t.Fatalf("EnsureSubscription: %v", err)
	}
	if err := q.Publish(ctx, topic, ev(1)); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if _, err := q.js.Publish(ctx, topic, []byte("no event")); err != nil {
		t.Fatalf("publish the garbled one: %v", err)
	}
	for _, leaf := range []bool{false, true} {
		q.link.leaf = leaf
		if evs, err := q.Backlog(ctx, topic, group, 1); err != nil || !slices.Equal(probesOf(evs), []int{1}) {
			t.Errorf("across a leaf's link %t: Backlog with limit 1 = %v, %v, want [1]", leaf, probesOf(evs), err)
		}
		if evs, err := q.Backlog(ctx, topic, group, 16); err == nil {
			t.Errorf("across a leaf's link %t: Backlog = %v and no error, want the one that does not decode reported",
				leaf, probesOf(evs))
		}
	}
}

// probesOf is each event's probe number.
func probesOf(evs []*events.Event) []int {
	var out []int
	for _, e := range evs {
		if p, _ := events.DataAs[*probe](e); p != nil {
			out = append(out, p.N)
		}
	}
	return out
}

// settledBacklog reads a backlog until it holds want events, and returns each
// one's probe number.
//
// Retried because an ack is in flight: the cases assert WHICH events a
// settled backlog names, never how quickly an ack lands.
func settledBacklog(t *testing.T, q *Queue, topic, group string, want int) []int {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		evs, err := q.Backlog(context.Background(), topic, group, 16)
		if err != nil {
			t.Fatalf("Backlog: %v", err)
		}
		got := probesOf(evs)
		if len(got) == want || time.Until(deadline) <= 0 { //fixedwait:measure a poll's own deadline
			return got
		}
		time.Sleep(20 * time.Millisecond) //fixedwait:liveness
	}
}
