package jetstream

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"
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

// clockedBox is a mailbox whose broker hands each message out at an instant of its own,
// for a case in a bubble.
// Anything it does not script panics on the nil embedded interface.
type clockedBox struct {
	mailbox
	t    *testing.T
	name string
	out  []dueAgain
	// stall is when the process stops for [returnLate]: a read standing then ends as it
	// goes on, with what it had.
	stall time.Time
	// fails is how every read that waits ends, nil for one that is answered.
	fails error
}

type dueAgain struct {
	at  time.Time
	msg mail
}

func (b *clockedBox) take(ctx context.Context, n, _ int, wait time.Duration) (got []mail, end pullEnd, err error) {
	if n < 1 {
		b.t.Errorf("the %s was asked for %d messages", b.name, n)
	}
	if b.fails != nil && wait > 0 {
		return nil, pullUnanswered, b.fails
	}
	for until := time.Now().Add(wait); ; {
		b.out = slices.DeleteFunc(b.out, func(o dueAgain) bool {
			due := len(got) < n && !o.at.After(time.Now()) //fixedwait:measure the broker played here hands out by the bubble's clock
			if due {
				got = append(got, o.msg)
			}
			return due
		})
		left := time.Until(until) //fixedwait:measure the broker played here hands out by the bubble's clock
		if len(got) == 0 && wait <= 0 {
			return nil, pullNone, nil
		}
		if len(got) == n || left <= 0 {
			return got, pullAnswered, nil
		}
		for _, o := range b.out {
			left = min(left, time.Until(o.at)) //fixedwait:measure the broker played here hands out by the bubble's clock
		}
		if stops := time.Until(b.stall); stops > 0 && stops <= left { //fixedwait:measure the broker played here hands out by the bubble's clock
			return got, pullAnswered, sleep(ctx, stops+returnLate)
		}
		if err := sleep(ctx, left); err != nil {
			return got, pullUnanswered, err
		}
	}
}

func (b *clockedBox) consumer() string       { return b.name }
func (*clockedBox) asked() uint64            { return 0 }
func (*clockedBox) emptiedAfter(uint64) bool { return false }
func (*clockedBox) emptySince() time.Time    { return time.Time{} }
func (*clockedBox) accounted(uint64)         {}
func (*clockedBox) neverArrived(context.Context, uint64) ([]returnedMail, error) {
	return nil, nil
}

// failedTogether is a seat's attachment that handed three messages back on one wait, and
// when that ends. The broker hands each out again at at past it, or never where at has
// none, the person's from the lane, and a new one ahead of them. The process stalls at
// stall past it, where that is not zero.
func failedTogether(t *testing.T, at map[string]time.Duration, stall time.Duration) (*attachment, time.Time) {
	t.Helper()
	inbox, lane := &clockedBox{t: t, name: "inbox"}, &clockedBox{t: t, name: "lane"}
	a := spacingAttachment(t, inbox)
	a.lane = lane
	given := func(label string, seq uint64, nth uint64) *answeredMsg {
		msg := conversationMsg(t, label, "one", seq, int(seq), label == "person")
		msg.md.NumDelivered, msg.md.Consumer = nth, "inbox"
		if label == "person" {
			msg.md.Consumer = "lane"
		}
		return msg
	}
	var items []delivery
	labels := []string{"first", "second", "person"}
	for i, label := range labels {
		d, ok := a.toDelivery(given(label, uint64(i+1), 1))
		if !ok {
			t.Fatalf("%s did not decode", label)
		}
		items = append(items, d)
	}
	a.nakPartition(t.Context(), "one", items, false)
	a.sendSpaced()
	due := a.waits["one"].due
	if stall > 0 {
		inbox.stall, lane.stall = due.Add(stall), due.Add(stall)
	}
	if after, comes := at["new"]; comes {
		inbox.out = append(inbox.out, dueAgain{due.Add(after), conversationMsg(t, "new", "one", 9, 9, false)})
	}
	for i, label := range labels {
		after, comes := at[label]
		if !comes {
			continue
		}
		box := inbox
		if label == "person" {
			box = lane
		}
		box.out = append(box.out, dueAgain{due.Add(after), given(label, uint64(i+1), 2)})
	}
	return a, due
}

// A DRAIN WAITS FOR THE MESSAGES ITS NODE HANDED BACK TOGETHER, as long as one is still
// out and no longer: not past the bound, which runs from the moment they were due, not for
// what it has no room for or another wait holds, and not once it may start no turn. The
// bound over, it takes what is there by then, however long the process stood still.
//
// Mutations, each red: wait for none; look at the first message alone; read the inbox
// alone; run the bound from the drain's start; pass the cap by; wait for every hand-back;
// read on with the gate shut, or with the loop told to end; leave out the last look, or
// look for as many as are missing.
func TestADrainWaitsForWhatItsNodeHandedBackTogether(t *testing.T) {
	t.Parallel()
	const ms = time.Millisecond
	at := func(first, second, person time.Duration) map[string]time.Duration {
		return map[string]time.Duration{"first": first, "second": second, "person": person}
	}
	never := map[string]time.Duration{"first": 0, "second": 0}
	for name, tc := range map[string]struct {
		at        map[string]time.Duration
		other     bool          // another key's message is out on a wait of its own
		own       bool          // a message of theirs is out on a longer wait of its own
		room      int           // the drain's cap, where not the default
		begins    time.Duration // the drain, past the moment they were due
		stall     time.Duration // the process stands still from here on, for the bound's length
		meanwhile func(a *attachment, endLoop func())
		want      int
		took      time.Duration
	}{
		"all at once":                     {at: at(0, 0, 0), want: 3},
		"one late on the inbox":           {at: at(0, 300*ms, 0), want: 3, took: 300 * ms},
		"one late on the lane":            {at: at(0, 0, 300*ms), want: 3, took: 300 * ms},
		"each later than the last":        {at: at(0, 120*ms, 700*ms), want: 3, took: 700 * ms},
		"a new message came first":        {at: map[string]time.Duration{"new": 0, "first": 0, "second": 0, "person": 300 * ms}, want: 4, took: 300 * ms},
		"one never comes":                 {at: never, want: 2, took: returnLate},
		"a drain that began late":         {at: never, begins: 1500 * ms, want: 2, took: returnLate - 1500*ms},
		"a drain that began past it":      {at: never, begins: returnLate, want: 2},
		"past it with no room":            {at: never, begins: returnLate, room: 2, want: 2},
		"one came in a stall":             {at: at(0, 1930*ms, 0), stall: 1910 * ms, want: 3, took: 1910*ms + returnLate},
		"one came to the lane in a stall": {at: at(0, 0, 1930*ms), stall: 1910 * ms, want: 3, took: 1910*ms + returnLate},
		"a new one came ahead in a stall": {at: map[string]time.Duration{"first": 0, "person": 0, "new": 1920 * ms, "second": 1930 * ms},
			stall: 1910 * ms, want: 4, took: 1910*ms + returnLate},
		"a hold lands in a stall": {at: at(0, 130*ms, 0), stall: 105 * ms, want: 2, took: 105*ms + returnLate,
			meanwhile: func(a *attachment, _ func()) { a.paused.Store(true) }},
		"the loop is told to end in one": {at: at(0, 130*ms, 0), stall: 105 * ms, want: 2, took: 105*ms + returnLate,
			meanwhile: func(_ *attachment, endLoop func()) { endLoop() }},
		"no room for the late one":        {at: at(0, 0, 300*ms), room: 2, want: 2},
		"another key's is still out":      {at: at(0, 0, 0), other: true, want: 3},
		"one on its own wait is out":      {at: at(0, 0, 0), own: true, want: 3},
		"a hold lands":                    {at: never, meanwhile: func(a *attachment, _ func()) { a.paused.Store(true) }, want: 2, took: 150 * ms},
		"the node stops reading the seat": {at: never, meanwhile: func(a *attachment, _ func()) { a.quiesced.Store(true) }, want: 2, took: 150 * ms},
		"the seat is let go":              {at: never, meanwhile: func(a *attachment, _ func()) { a.detached.Store(true) }, want: 2, took: 150 * ms},
		"the loop is told to end":         {at: never, meanwhile: func(_ *attachment, endLoop func()) { endLoop() }, want: 2, took: 150 * ms},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				a, due := failedTogether(t, tc.at, tc.stall)
				onInbox := func(label, conv string, seq uint64) delivery {
					msg := conversationMsg(t, label, conv, seq, int(seq), false)
					msg.md.Consumer = "inbox"
					d, _ := a.toDelivery(msg)
					return d
				}
				if tc.other {
					a.nakPartition(t.Context(), "two", []delivery{onInbox("other", "two", 7)}, false)
				}
				if tc.own {
					d := onInbox("own", "one", 8)
					a.returnMsg(t.Context(), d.msg, d.ev, time.Minute, queue.OutcomeNak, "", false)
				}
				a.sendSpaced()
				ctx, endLoop := context.WithCancel(t.Context())
				defer endLoop()
				if tc.meanwhile != nil {
					time.AfterFunc(time.Until(due.Add(110*ms)), func() { tc.meanwhile(a, endLoop) })
				}
				opts := queue.DefaultBatchOptions()
				if tc.room > 0 {
					opts = queue.NewBatchOptions(0, tc.room)
				}
				time.Sleep(time.Until(due.Add(tc.begins)))
				began := time.Now()
				held := a.drain(ctx, opts)
				if len(held) != tc.want {
					t.Errorf("the drain held %d messages, want %d", len(held), tc.want)
				}
				if took := time.Since(began); took != tc.took {
					t.Errorf("the drain took %v, want %v", took, tc.took)
				}
			})
		})
	}
}

// ONE THAT CAN'T COME COSTS ITS BATCH THE BOUND ONCE: a message purged with the rest is
// remembered as handed back for as long as an ack window, and no later drain waits for it.
//
// Mutation: run the bound from each drain's start.
func TestAMessageThatNeverComesIsWaitedForOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const second = returnLate + 500*time.Millisecond
		a, due := failedTogether(t, map[string]time.Duration{"first": 0, "second": second}, 0)
		for i, ends := range []time.Duration{returnLate, second} {
			held := a.drain(t.Context(), queue.DefaultBatchOptions())
			for len(held) == 0 { // an idle poll
				held = a.drain(t.Context(), queue.DefaultBatchOptions())
			}
			if after := time.Since(due); len(held) != 1 || after != ends {
				t.Errorf("drain %d held %d messages %v past the moment they were due, want 1 after %v",
					i+1, len(held), after, ends)
			}
		}
	})
}

// A READ FOR A FAILED BATCH THAT THE BROKER DOES NOT ANSWER ENDS THE DRAIN AS ITS OTHERS
// DO, the last look or one that waits, since it may have stood for a third of the ack
// window: what is held waits for the next, unspent. One it refuses costs nothing, and the
// turn goes ahead with what there is.
//
// Mutations: go ahead after an unanswered one, of either kind; end the drain on a refusal.
func TestAFailedBatchsReadTheBrokerDoesNotAnswerKeepsTheMail(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		look, waits error
		held, kept  int
	}{
		"the last look not answered":  {look: errUnanswered, kept: 2},
		"the last look refused":       {look: errors.New("refused"), held: 2},
		"one that waits not answered": {waits: errUnanswered, kept: 2},
		"one that waits refused":      {waits: errors.New("refused"), held: 2},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				a, _ := failedTogether(t, map[string]time.Duration{"first": 0, "second": 0}, 0)
				a.q.cfg.readFault = func(read drainRead) error {
					if read == readLate {
						return tc.look
					}
					return nil
				}
				a.lane.(*clockedBox).fails = tc.waits
				held := a.drain(t.Context(), queue.DefaultBatchOptions())
				for len(held)+len(a.readmitted) == 0 { // an idle poll
					held = a.drain(t.Context(), queue.DefaultBatchOptions())
				}
				if len(held) != tc.held || len(a.readmitted) != tc.kept {
					t.Errorf("the drain held %d messages and kept %d for the next, want %d and %d",
						len(held), len(a.readmitted), tc.held, tc.kept)
				}
			})
		})
	}
}

// THE LAST LOOK READS THE GATE BEFORE EACH BOX, as every read of a drain does: what lands
// during the inbox's leaves the lane unread.
//
// Mutations: look at the lane with the gate shut, or with the loop told to end.
func TestALastLookStopsAtAShutGate(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		during func(a *attachment, endLoop func())
		looks  int
	}{
		"nothing lands":           {during: func(*attachment, func()) {}, looks: 2},
		"a hold lands":            {during: func(a *attachment, _ func()) { a.paused.Store(true) }, looks: 1},
		"the loop is told to end": {during: func(_ *attachment, endLoop func()) { endLoop() }, looks: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				a, due := failedTogether(t, map[string]time.Duration{"first": 0}, 0)
				ctx, endLoop := context.WithCancel(t.Context())
				defer endLoop()
				looks := 0
				a.q.cfg.readFault = func(read drainRead) error {
					if read == readLate {
						looks++
						tc.during(a, endLoop)
					}
					return nil
				}
				time.Sleep(time.Until(due))
				held := a.drain(ctx, queue.DefaultBatchOptions())
				if len(held) != 1 || looks != tc.looks {
					t.Errorf("the drain held %d messages after %d last looks, want 1 after %d", len(held), looks, tc.looks)
				}
			})
		})
	}
}

// A FAILED BATCH IS ONE TURN AGAIN HOWEVER LATE THE BROKER HANDS OUT ONE OF IT. The case
// holds one up as a slow broker does: it sets the message's return off again for later,
// before it is due.
//
// Mutation: give what was handed back together [gatherReturns] alone, and the late one is
// a turn of its own.
func TestAFailedBatchIsOneTurnThoughOneComesLate(t *testing.T) {
	t.Parallel()
	const spacing, late, held = 2 * time.Second, 200 * time.Millisecond, 2
	q := newQueueWith(t, testTimings(Config{AckWait: time.Minute, NakDelay: spacing, NakCeiling: spacing}))
	mail := seatMailOn(t, q)
	for n := range 3 {
		mail.publish(t, q, n+1)
	}
	awaitConsumer(t, q, mail.topic, mail.group, "the consumer to count all three",
		func(info *jetstream.ConsumerInfo) bool { return info.NumPending == 3 })

	set := make(chan error, 1)
	var once sync.Once
	if _, err := q.nc.Subscribe("$JS.ACK."+mail.stream+"."+mail.name+".>", func(msg *nats.Msg) {
		at := strings.Split(msg.Subject, ".")
		body, back := strings.CutPrefix(string(msg.Data), "-NAK ")
		if !back || at[len(at)-4] != strconv.Itoa(held) {
			return
		}
		once.Do(func() {
			var asked struct {
				Delay time.Duration `json:"delay"`
			}
			err := json.Unmarshal([]byte(body), &asked)
			if err == nil {
				err = q.nc.Publish(msg.Subject, fmt.Appendf(nil, `-NAK {"delay": %d}`, asked.Delay+late))
			}
			set <- err
		})
	}); err != nil {
		t.Fatalf("Subscribe: %v", err)
	}

	turns := make(chan int, 8)
	failed := false
	if err := q.SubscribeBatch(t.Context(), mail.topic, mail.group, func(_ context.Context, evs []*events.Event) queue.Result {
		turns <- len(evs)
		if !failed {
			failed = true
			return queue.Nak(errors.New("the provider is down"))
		}
		return queue.Ack()
	}, func(*events.Event) string { return "one" }, nil); err != nil {
		t.Fatalf("SubscribeBatch: %v", err)
	}
	for _, turn := range []string{"first", "second"} {
		select {
		case n := <-turns:
			if n != 3 {
				t.Fatalf("the %s turn held %d of the batch's 3 messages", turn, n)
			}
		case <-time.After(time.Minute): //fixedwait:liveness
			t.Fatalf("no %s turn", turn)
		}
	}
	select {
	case err := <-set:
		if err != nil {
			t.Fatalf("holding one up: %v", err)
		}
	default:
		t.Fatal("none was held up, so the case shows nothing")
	}
}

// WHAT A DEAD NODE HAD FETCHED AND NOT ANSWERED REACHES THE NEXT ONE, every message once.
// In however many turns: they come back as far apart as the dead node was handed them
// ([gatherReturns]).
//
// Mutation: answer a message as it is fetched, and the next node gets none.
func TestADeadNodesMailReachesTheNextNode(t *testing.T) {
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
	came := map[int]int{}
	done := make(chan struct{})
	if err := next.SubscribeBatch(ctx, topic, group, func(_ context.Context, evs []*events.Event) queue.Result {
		mu.Lock()
		defer mu.Unlock()
		for _, e := range evs {
			came[e.Data.(*probe).N]++
			if len(came) == 6 && came[e.Data.(*probe).N] == 1 {
				close(done)
			}
		}
		return queue.Ack()
	}, func(*events.Event) string { return "one" }, queue.DefaultBatchOptions()); err != nil {
		t.Fatalf("SubscribeBatch: %v", err)
	}
	select {
	case <-done:
	case <-time.After(30 * time.Second): //fixedwait:liveness
		mu.Lock()
		defer mu.Unlock()
		t.Fatalf("of the dead node's six messages %v came back", came)
	}
	awaitConsumer(t, next, topic, group, "all six to be settled", func(info *jetstream.ConsumerInfo) bool {
		return info.NumAckPending == 0
	})
	mu.Lock()
	defer mu.Unlock()
	for n, times := range came {
		if times != 1 {
			t.Errorf("message %d came %d times, want once", n, times)
		}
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
