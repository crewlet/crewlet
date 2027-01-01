package jetstream

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/queuetest"
)

// sized is ev(n) with a text of mib MiB.
func sized(n, mib int) *events.Event {
	e := ev(n)
	e.Payload = map[string]any{"text": strings.Repeat("x", mib<<20)}
	return e
}

// A READ THE BROKER ENDS AT ITS BYTES IS A FULL ONE, NEVER A FAILED ONE, and what did not
// fit is still the mailbox's next, unspent: the broker's own answer, not one written here.
//
// Mutations: read the ending as an empty mailbox's; as a refusal.
func TestAReadEndedAtItsBytesIsFull(t *testing.T) {
	t.Parallel()
	for name, wait := range map[string]time.Duration{"what is there now": 0, "a window's": time.Minute} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			q := newQueue(t)
			seat := largeMailOn(t, q)
			for n := range 3 {
				if err := q.Publish(t.Context(), seat.topic, sized(n+1, 3)); err != nil {
					t.Fatalf("Publish: %v", err)
				}
			}
			box, err := q.mailboxFor(seat.stream, seat.name)
			if err != nil {
				t.Fatalf("mailboxFor: %v", err)
			}
			for _, want := range []struct {
				seqs []uint64
				end  pullEnd
			}{{[]uint64{1, 2}, pullFull}, {[]uint64{3}, pullAnswered}} {
				n := len(want.seqs)
				if want.end == pullFull {
					n = 9
				}
				got, end, err := box.take(t.Context(), n, 7<<20, wait)
				var seqs []uint64
				for _, msg := range got {
					md, _ := msg.Metadata()
					seqs = append(seqs, md.Sequence.Stream)
					if md.NumDelivered != 1 {
						t.Errorf("message %d is on delivery %d, want its first", md.Sequence.Stream, md.NumDelivered)
					}
				}
				if !slices.Equal(seqs, want.seqs) || end != want.end || err != nil {
					t.Fatalf("the read brought %v and ended %v, %v; want %v and %v", seqs, end, err, want.seqs, want.end)
				}
			}
		})
	}
}

// A REDELIVERY IS NEVER TURNED AWAY FOR ITS SIZE: the broker puts one it could not fit
// into a pull behind every other it owes again, so a smaller one behind it would run first.
// No two of the first three fit one turn, whose events are put in order again.
//
// Mutation: hold every read of a drain to its bytes, and 3 runs before 2.
func TestARedeliveryIsNeverTurnedAwayForItsSize(t *testing.T) {
	t.Parallel()
	q := newQueue(t)
	seat := largeMailOn(t, q)
	for _, e := range []*events.Event{sized(1, 5), sized(2, 7), sized(3, 2), ev(4)} {
		if err := q.Publish(t.Context(), seat.topic, e); err != nil {
			t.Fatalf("Publish: %v", err)
		}
	}
	// Another holder's hand-backs, which this attachment knows nothing of.
	box, err := q.mailboxFor(seat.stream, seat.name)
	if err != nil {
		t.Fatalf("mailboxFor: %v", err)
	}
	handedBack, _, err := box.take(t.Context(), 3, 0, 0)
	if len(handedBack) != 3 || err != nil {
		t.Fatalf("the former holder read %d messages, %v; want 3", len(handedBack), err)
	}
	for _, msg := range handedBack {
		if err := msg.Nak(); err != nil {
			t.Fatalf("Nak: %v", err)
		}
	}
	left := ranInOrder(t, q, seat.topic, seat.group, 1, 2, 3, 4)
	if left[2] != left[1] || left[3] != left[1] || left[4] != left[1]+1 {
		t.Errorf("the messages had %v deliveries left, want as many for the first three, handed back "+
			"once alike, and one more for the new one: waiting for room spends none", left)
	}
}

// ranInOrder attaches q to topic's one conversation, holds what runs to want, and is
// how many deliveries each had left.
func ranInOrder(t *testing.T, q *Queue, topic, group string, want ...int) map[int]int {
	t.Helper()
	ran, left := make(chan [2]int, 8*len(want)), map[int]int{}
	if err := q.SubscribeBatch(t.Context(), topic, group, func(ctx context.Context, evs []*events.Event) queue.Result {
		for _, e := range evs {
			n, _ := queue.DeliveriesLeftFor(ctx, e.ID)
			ran <- [2]int{e.Data.(*probe).N, n}
		}
		return queue.Ack()
	}, func(*events.Event) string { return "one" }, queue.DefaultBatchOptions()); err != nil {
		t.Fatalf("SubscribeBatch: %v", err)
	}
	var got []int
	for range want {
		select {
		case one := <-ran:
			got = append(got, one[0])
			left[one[0]] = one[1]
		case <-time.After(30 * time.Second): //fixedwait:liveness
			t.Fatalf("only %v ran, want %v", got, want)
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("the messages ran as %v, want them in their order", got)
	}
	return left
}

// A FULL DRAIN DOES NOT WAIT OUT ITS WINDOW: nothing that comes could join it.
//
// Mutation: read on past an answer that the next message does not fit, and the drain
// asks again for as long as the window is open, which here is for ever.
func TestAFullDrainEndsItsWindow(t *testing.T) {
	t.Parallel()
	q := newQueueWith(t, Config{clock: &queuetest.Clock{}})
	seat := largeMailOn(t, q)
	for n := range 2 {
		if err := q.Publish(t.Context(), seat.topic, sized(n+1, 5)); err != nil {
			t.Fatalf("Publish: %v", err)
		}
	}
	turns := make(chan int, 2)
	if err := q.SubscribeBatch(t.Context(), seat.topic, seat.group, func(_ context.Context, evs []*events.Event) queue.Result {
		turns <- len(evs)
		return queue.Ack()
	}, func(*events.Event) string { return "one" }, queue.NewBatchOptions(queue.MaxLingerSeconds, 20)); err != nil {
		t.Fatalf("SubscribeBatch: %v", err)
	}
	select {
	case n := <-turns:
		if n != 1 {
			t.Errorf("the turn holds %d messages, want the one that fits", n)
		}
	case <-time.After(30 * time.Second): //fixedwait:liveness
		t.Fatal("no turn ran: the full drain is still in its window")
	}
}

// LANE MAIL THAT CANNOT JOIN WHAT A DRAIN HOLDS STAYS AT THE BROKER but for its first
// message, which waits in hand: read all the same, a person's backlog would pile up here
// for as long as the drain's turns take.
//
// Mutation: read the lane between turns with a drain's whole room.
func TestLaneMailThatCannotJoinStaysAtTheBroker(t *testing.T) {
	t.Parallel()
	q := newQueue(t)
	seat := seatMailOn(t, q)
	publish := func(e *events.Event) {
		t.Helper()
		if err := q.Publish(t.Context(), seat.topic, e); err != nil {
			t.Fatalf("Publish: %v", err)
		}
	}
	person := func(n int) *events.Event {
		e := sized(n, 1)
		queue.Prioritize(e)
		return e
	}
	unread := func(box string) int {
		t.Helper()
		info, err := q.consumerInfo(t.Context(), seat.stream, consumerName(box, seat.group))
		if err != nil {
			t.Fatalf("read %s: %v", box, err)
		}
		return int(info.NumPending)
	}
	// SEVEN OF A MEBIBYTE and what frames them leave no room for an eighth.
	publish(ev(1))
	held := []int{2, 3, 4, 5, 6, 7, 8}
	for _, n := range held {
		publish(sized(n, 1))
	}
	waitUntil(t, "the topic to count them all, for one drain to hold them", func() bool { return unread(seat.topic) == 8 })
	turns, goOn := make(chan []int, 4), make(chan struct{})
	t.Cleanup(sync.OnceFunc(func() { close(goOn) }))
	if err := q.SubscribeBatch(t.Context(), seat.topic, seat.group, func(ctx context.Context, evs []*events.Event) queue.Result {
		var turn []int
		for _, e := range evs {
			turn = append(turn, e.Data.(*probe).N)
		}
		turns <- turn
		select {
		case <-goOn:
		case <-ctx.Done():
		}
		return queue.Ack()
	}, func(e *events.Event) string {
		if e.Data.(*probe).N == 1 {
			return "another"
		}
		return "one"
	}, queue.DefaultBatchOptions()); err != nil {
		t.Fatalf("SubscribeBatch: %v", err)
	}
	next := func(want ...int) {
		t.Helper()
		select {
		case got := <-turns:
			if !slices.Equal(got, want) {
				t.Fatalf("the turn holds %v, want %v", got, want)
			}
		case <-time.After(30 * time.Second): //fixedwait:liveness
			t.Fatalf("no turn ran, want one of %v", want)
		}
	}
	next(1)
	publish(person(9))
	publish(person(10))
	waitUntil(t, "the lane to count both", func() bool { return unread(queue.LaneOf(seat.topic)) == 2 })
	goOn <- struct{}{}
	next(held...)
	if got := unread(queue.LaneOf(seat.topic)); got != 1 {
		t.Errorf("the broker still holds %d of the person's two messages, want 1", got)
	}
	goOn <- struct{}{}
	next(9, 10)
}

// A FAILED BATCH KEEPS ITS ROOM, whichever of it and a newer message comes first: the
// newer one, taken first, puts the batch off whole, and taken after waits itself.
//
// Mutations, each red: keep no room for what is owed; stop gathering once the drain is full.
func TestAFailedBatchIsNotSplitByNewerMail(t *testing.T) {
	t.Parallel()
	const ms = time.Millisecond
	for name, tc := range map[string]struct {
		newer time.Duration // past the moment the batch is due
		want  [][]string
	}{
		"the newer one first":   {0, [][]string{{"newer"}, {"first", "second"}}},
		"the newer one between": {10 * ms, [][]string{{"first", "second"}, {"newer"}}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				inbox, lane := &clockedBox{t: t, name: "inbox"}, &clockedBox{t: t, name: "lane"}
				a := spacingAttachment(t, inbox)
				a.lane = lane
				given := func(label string, seq, nth uint64) *answeredMsg {
					msg := largeMsg(t, label, seq, 3)
					msg.md.NumDelivered, msg.md.Consumer = nth, "inbox"
					return msg
				}
				var items []delivery
				for i, label := range []string{"first", "second"} {
					d, _ := a.toDelivery(given(label, uint64(i+1), 1))
					items = append(items, d)
				}
				a.nakPartition(t.Context(), "one", items, false)
				a.sendSpaced()
				due := a.waits["one"].due
				newer := dueAgain{due.Add(tc.newer), given("newer", 9, 1)}
				first, second := dueAgain{due, given("first", 1, 2)}, dueAgain{due.Add(20 * ms), given("second", 2, 2)}
				inbox.out = []dueAgain{newer, first, second}
				if tc.newer > 0 {
					inbox.out = []dueAgain{first, newer, second}
				}
				time.Sleep(time.Until(due))
				var turns [][]string
				for range tc.want {
					var turn []string
					for _, d := range a.drain(t.Context(), queue.DefaultBatchOptions()) {
						turn = append(turn, d.ev.Type)
					}
					turns = append(turns, turn)
				}
				if !slices.EqualFunc(turns, tc.want, slices.Equal[[]string]) {
					t.Errorf("the drains held %v, want %v", turns, tc.want)
				}
			})
		})
	}
}

// A FAILED TURN IS TAKEN AS ONE, FIRST, ahead of an older message its drain holds too: where a
// turn holds two, the older one waits, and doesn't part the two that failed together.
//
// Mutation: name no wait of a delivery's ([delivery.failedWith]), and the older one goes first.
func TestAFailedTurnGoesAheadOfAnOlderMessage(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		inbox := &clockedBox{t: t, name: "inbox"}
		a := spacingAttachment(t, inbox)
		a.lane = &clockedBox{t: t, name: "lane"}
		given := func(label string, seq, nth uint64, at int) *answeredMsg {
			msg := conversationMsg(t, label, "one", seq, at, false)
			msg.md.NumDelivered, msg.md.Consumer = nth, "inbox"
			return msg
		}
		var failed []delivery
		for i, label := range []string{"first", "second"} {
			d, _ := a.toDelivery(given(label, uint64(i+1), 1, i+1))
			failed = append(failed, d)
		}
		a.nakPartition(t.Context(), "one", failed, false)
		a.sendSpaced()
		due := a.waits["one"].due
		inbox.out = []dueAgain{{due, given("older", 9, 1, 0)}, {due, given("first", 1, 2, 1)}, {due, given("second", 2, 2, 2)}}
		time.Sleep(time.Until(due))
		drain := a.drain(t.Context(), queue.DefaultBatchOptions())
		if len(drain) != 3 {
			t.Fatalf("the drain holds %d messages, want all three", len(drain))
		}
		left := queue.NewDispatch(drain, func(*events.Event) string { return "one" }, a.mailbag(),
			func(evs []*events.Event) bool { return len(evs) <= 2 }, &a.tried)
		_, later := left.Gather(nil, queue.DefaultBatchOptions().EffectiveMaxBatch())
		labels := func(of []delivery) (out []string) {
			for _, d := range of {
				out = append(out, d.ev.Type)
			}
			return out
		}
		if got, want := labels(left.Rest()), []string{"first", "second"}; !slices.Equal(got, want) {
			t.Errorf("the turn holds %v, want %v", got, want)
		}
		if got, want := labels(later), []string{"older"}; !slices.Equal(got, want) {
			t.Errorf("what waits is %v, want %v", got, want)
		}
	})
}

// largeMsg is [conversationMsg] of one conversation with a text of mib MiB.
func largeMsg(t *testing.T, typ string, seq uint64, mib int) *answeredMsg {
	t.Helper()
	msg := conversationMsg(t, typ, "one", seq, int(seq), false)
	msg.data = []byte(strings.Replace(string(msg.data), `"conversation":`,
		`"text":"`+strings.Repeat("x", mib<<20)+`","conversation":`, 1))
	return msg
}
