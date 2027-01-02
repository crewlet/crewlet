package jetstream

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/queue/topics"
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

// TestBacklogNamesTheMailThatIsLeft pins the half that IS deterministic: a
// backlog is the mail its group hasn't finished with, one handed back included.
func TestBacklogNamesTheMailThatIsLeft(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	q := newQueue(t)
	const topic, group = "seat.left", "grp"
	if _, err := q.EnsureSubscription(ctx, topic, group); err != nil {
		t.Fatalf("EnsureSubscription: %v", err)
	}
	for n := 1; n <= 2; n++ {
		if err := q.Publish(ctx, topic, ev(n)); err != nil {
			t.Fatalf("Publish(%d): %v", n, err)
		}
	}

	// The group finishes with the first message and hands the second back, which
	// is the ordinary shape of a seat losing its lease mid-turn.
	var once sync.Once
	handed := make(chan struct{})
	if err := q.Subscribe(ctx, topic, group, func(_ context.Context, e *events.Event) queue.Result {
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

	if got := settledBacklog(t, q, topic, group, 1); len(got) != 1 || got[0] != 2 {
		t.Errorf("Backlog(%s, %s) = %v, want [2]: the first event is finished with", topic, group, got)
	}
}

// A READ OF THE MAIL MAKES NO CONSUMER, on a member's own connection, across a
// leaf's link and on an external broker's client: every router reads its seat's
// held inbox over and over, a consumer made for each read is two writes to the
// metadata group that every stream and mailbox of the fleet shares, and a mailbox
// refuses a second one. A look for mail lost on its way ([Queue.placesOf]) reads
// the same way. The stream's leader hands
// over one after the other, the lane's first, as many as are asked for, and says
// itself where they end.
//
// Mutation: read through a consumer ([Queue.throwaway]) → each read makes some; start
// each question at the same sequence → the first letter comes over and over.
func TestAReadOfTheMailMakesNoConsumer(t *testing.T) {
	t.Parallel()
	_, external := accountQueue(t, probeDomain())
	_, leaf := leafReading(t)
	for _, c := range []struct {
		name string
		q    *Queue
	}{
		{"a member's own connection", newQueue(t)},
		{"a leaf's", leaf},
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
			at, whole, err := c.q.placesOf(ctx, c.q.mustStream(t, topic), topic, 2, 9)
			if err != nil || !whole || !slices.Equal(at, []uint64{2, 3}) {
				t.Errorf("placesOf from 2 to 9 = %v, whole %t, %v; want 2 and 3, and that these are all", at, whole, err)
			}
			if made := c.q.ConsumerProposals() - before; made != 0 {
				t.Errorf("the reads made %d consumers, want none: the leader hands the mail over", made)
			}
		})
	}
}

// A DELIVERY MAY BE AS LARGE AS ITS LEADER CAN HAND OVER in one answer, and no
// larger; a wake is smaller by far.
func TestAMailboxTakesWhatItsLeaderCanHandOver(t *testing.T) {
	t.Parallel()
	if got := jsapi.MaxReadable(queue.MaxPayloadBytes); queue.MaxInboundBytes != got || queue.MaxWakeBytes > got/2 {
		t.Errorf("a delivery may take %d bytes and a wake %d, and the largest message a leader's answer carries is %d",
			queue.MaxInboundBytes, queue.MaxWakeBytes, got)
	}
}

// THE LARGEST LETTER A MAILBOX TAKES IS READ THROUGH A LEAF, AND THE LEAF'S LINK
// STAYS UP: the leader's reply to it is a third larger, and a leaf's server closes
// the whole link on one past the transport's ceiling, cutting off every mailbox
// the node holds across it. (That one byte more is refused, the suite holds.)
//
// Mutation: let a mailbox take what the transport carries → the read fails, and
// the link is another connection.
func TestTheLargestMailIsReadThroughALeafItsLinkUp(t *testing.T) {
	t.Parallel()
	member, q := leafReading(t)
	ctx, topic, group := t.Context(), topics.NotificationsInbound, "router"
	if _, err := q.EnsureSubscription(ctx, topic, group); err != nil {
		t.Fatalf("EnsureSubscription: %v", err)
	}
	largest := eventAtTheCeiling(t, q, topic)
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

// A LETTER IS READ GIVEN WHAT THE LARGEST ONE TAKES TO ARRIVE: nothing says how
// large the next is, and one asked for again while it still crosses the slowest link
// a leaf may have crosses it twice.
//
// Mutation: read the mail through the plain leader, or at no pace.
func TestMailIsReadGivenWhatTheLargestLetterTakesToArrive(t *testing.T) {
	t.Parallel()
	_, leaf := leafReading(t)
	member := newQueue(t)
	for name, q := range map[string]*Queue{"a member": member, "a leaf": leaf} {
		leader, err := q.mailLeader(streamNotifications, queue.LargestMessage(topics.NotificationsInbound))
		if err != nil {
			t.Fatalf("mailLeader: %v", err)
		}
		want := jsprovision.ReadTerm + jsapi.Handling(queue.MaxInboundBytes) + jsapi.Crossing(queue.MaxInboundBytes, q.link.pace)
		if got := leader.Term(); got != want {
			t.Errorf("%s reads a letter at a term of %v, want %v", name, got, want)
		}
	}
	if leaf.link.pace <= member.link.pace {
		t.Errorf("a leaf's link is given %v a mebibyte and a member's own %v, so this case proves nothing", leaf.link.pace, member.link.pace)
	}
}

// MAIL THIS BUILD CANNOT READ IS AN ERROR, NEVER AN EMPTY MAILBOX, whichever way
// it was read: whoever asks what a mailbox holds takes "nothing" for an answer.
// A read whose limit ends before it never comes to it, and it hides none behind it.
//
// Mutations, each red: pass over one that does not decode and say nothing; read on past the limit;
// answer the error alone; keep the place before it.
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
	if err := q.Publish(ctx, topic, ev(2)); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	garbled := func(err error) bool {
		var undecoded *queue.UndecodedError
		return errors.As(err, &undecoded) && len(undecoded.Letters) == 1 && undecoded.Letters[0].Subject == topic
	}
	for _, leaf := range []bool{false, true} {
		q.link.leaf = leaf
		if evs, err := q.Backlog(ctx, topic, group, 1); err != nil || !slices.Equal(probesOf(evs), []int{1}) {
			t.Errorf("across a leaf's link %t: Backlog with limit 1 = %v, %v, want [1]", leaf, probesOf(evs), err)
		}
		if evs, err := q.Backlog(ctx, topic, group, 16); !garbled(err) || !slices.Equal(probesOf(evs), []int{1, 2}) {
			t.Errorf("across a leaf's link %t: Backlog = %v, %v, want [1 2] and the one between that does not decode",
				leaf, probesOf(evs), err)
		}
		evs, at, err := q.BacklogFrom(ctx, topic, group, queue.MailPlace{}, 2)
		if !garbled(err) || !slices.Equal(probesOf(evs), []int{1}) {
			t.Errorf("across a leaf's link %t: BacklogFrom with limit 2 = %v, %v, want [1] and the one behind it",
				leaf, probesOf(evs), err)
		}
		if evs, _, err = q.BacklogFrom(ctx, topic, group, at, 2); err != nil || !slices.Equal(probesOf(evs), []int{2}) {
			t.Errorf("across a leaf's link %t: BacklogFrom its place = %v, %v, want [2]", leaf, probesOf(evs), err)
		}
	}
}

// ONE THAT DOES NOT DECODE COUNTS TOWARDS THE LIMIT OVER BOTH MAILBOXES: a read that answers more than it was asked
// for is no full page to whoever reads on by that, and the mail behind it is left unread. Where the lane alone fills
// the page, nothing of the topic's own is answered, nor its place moved, so the next read begins there.
//
// Mutation: leave those of the lane out of the room for the topic's own.
func TestMailThatDoesNotDecodeTakesRoomFromTheOtherMailbox(t *testing.T) {
	t.Parallel()
	q := newQueue(t)
	for name, tc := range map[string]struct {
		lane        []int // in the lane behind the one that does not decode
		first, next []int
		own         bool // whether the first read comes to the topic's own mailbox
	}{
		"room for one more":           {nil, []int{1}, []int{2}, true},
		"the lane alone fills a page": {[]int{3}, []int{3}, []int{1, 2}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, topic, group := t.Context(), seatInbox(name), seatGroup(name)
			if _, err := q.EnsureSubscription(ctx, topic, group); err != nil {
				t.Fatalf("EnsureSubscription: %v", err)
			}
			if _, err := q.js.Publish(ctx, queue.LaneOf(topic), []byte("no event")); err != nil {
				t.Fatalf("publish the garbled one: %v", err)
			}
			for _, n := range append([]int{1, 2}, tc.lane...) {
				e := ev(n)
				if slices.Contains(tc.lane, n) {
					queue.Prioritize(e)
				}
				if err := q.Publish(ctx, topic, e); err != nil {
					t.Fatalf("Publish: %v", err)
				}
			}
			evs, at, err := q.BacklogFrom(ctx, topic, group, queue.MailPlace{}, 2)
			var undecoded *queue.UndecodedError
			if !errors.As(err, &undecoded) || len(undecoded.Letters) != 1 || !slices.Equal(probesOf(evs), tc.first) {
				t.Errorf("BacklogFrom with limit 2 = %v, %v, want %v and the lane's one that does not decode", probesOf(evs), err, tc.first)
			}
			if (at.Own != 0) != tc.own {
				t.Errorf("its place in the topic's own mailbox is %d, want it moved: %v", at.Own, tc.own)
			}
			if evs, _, err = q.BacklogFrom(ctx, topic, group, at, 2); err != nil || !slices.Equal(probesOf(evs), tc.next) {
				t.Errorf("BacklogFrom its place = %v, %v, want %v", probesOf(evs), err, tc.next)
			}
		})
	}
}

// A PLACE PAST ALL A STREAM HOLDS IS OF THE STREAM IT WAS BEFORE A RESTORE, which counts from
// lower again: the mail is read from its front, or the letters up to there would be read by nobody.
//
// Mutation: hold a read to the place whatever the stream's last sequence is.
func TestAPlacePastTheStreamsEndReadsFromTheFront(t *testing.T) {
	t.Parallel()
	q := newQueue(t)
	ctx, topic, group := t.Context(), seatInbox("restored"), seatGroup("restored")
	if _, err := q.EnsureSubscription(ctx, topic, group); err != nil {
		t.Fatalf("EnsureSubscription: %v", err)
	}
	for n := range 2 {
		if err := q.Publish(ctx, topic, ev(n+1)); err != nil {
			t.Fatalf("Publish: %v", err)
		}
	}
	evs, at, err := q.BacklogFrom(ctx, topic, group, queue.MailPlace{Lane: 900, Own: 900}, 16)
	if err != nil || !slices.Equal(probesOf(evs), []int{1, 2}) {
		t.Fatalf("BacklogFrom a place past the end = %v, %v; want both letters", probesOf(evs), err)
	}
	if evs, _, err := q.BacklogFrom(ctx, topic, group, at, 16); err != nil || len(evs) != 0 {
		t.Errorf("BacklogFrom the place it answered = %v, %v; want nothing more", probesOf(evs), err)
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
