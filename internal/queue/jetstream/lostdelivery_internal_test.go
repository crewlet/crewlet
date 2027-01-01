package jetstream

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/topics"
)

// WHAT WAS LOST LIES BEHIND WHAT CAME BEFORE THE SIGN, never behind the arrival that
// shows it, and what comes after the sign is told from it. A seat just taken counts from
// what the broker had given out by then.
//
// Mutations, each red: begin behind the arrival that shows a gap; begin again at a later
// sign; keep no note of what came since; count from nothing at the start; let the start
// undo an arrival; count a listed one that was only late as listed on; count one that was
// handed back as only late; count below none.
func TestWhatNeverArrivedLiesBehindWhatCameBeforeTheSign(t *testing.T) {
	t.Parallel()
	given := func(count, seq uint64) *jetstream.ConsumerInfo {
		return &jetstream.ConsumerInfo{Delivered: jetstream.SequenceInfo{Consumer: count, Stream: seq}}
	}
	for name, tc := range map[string]struct {
		does  func(*tally)
		given uint64 // the leader's count as it is asked
		lost  uint64
		from  uint64
		came  []uint64
		calm  bool // no sign stands
	}{
		"everything came": {does: func(s *tally) { s.arrived(5, 21, 1); s.arrived(6, 22, 1) }, given: 6, calm: true},
		"the next one shows it": {does: func(s *tally) { s.arrived(5, 21, 1); s.arrived(7, 25, 1) },
			given: 7, lost: 1, from: 21, came: []uint64{25}},
		"the next one shows it before the read that lost it ends": {
			does:  func(s *tally) { s.arrived(5, 21, 1); s.arrived(7, 25, 1); s.doubted(); s.arrived(8, 26, 1) },
			given: 8, lost: 1, from: 21, came: []uint64{25, 26}},
		"two reads lost theirs": {does: func(s *tally) { s.arrived(6, 23, 1); s.arrived(8, 27, 1); s.doubted() },
			given: 9, lost: 3, from: 20, came: []uint64{23, 27}},
		"a read without an answer": {does: func(s *tally) { s.arrived(5, 21, 1); s.doubted() }, given: 6, lost: 1, from: 21},
		"an answer lost alone":     {does: func(s *tally) { s.arrived(5, 21, 1); s.doubted() }, given: 5, from: 21},
		"it was only late": {does: func(s *tally) { s.arrived(6, 23, 1); s.arrived(5, 21, 1) },
			given: 6, from: 20, came: []uint64{21, 23}},
		"it came again since": {does: func(s *tally) { s.arrived(6, 21, 3); s.accounted(1) },
			given: 6, from: 20, came: []uint64{21}},
		"one that was listed was only late": {
			does:  func(s *tally) { s.arrived(5, 21, 1); s.doubted(); s.list(22); s.arrived(6, 22, 1) },
			given: 7, lost: 1, from: 21, came: []uint64{22}},
		"one that was listed was only late, behind a newer one": {
			does:  func(s *tally) { s.arrived(5, 21, 1); s.arrived(8, 25, 1); s.list(22); s.arrived(6, 22, 1) },
			given: 8, lost: 1, from: 21, came: []uint64{22, 25}},
		"one that was listed came as it was handed back": {
			does:  func(s *tally) { s.arrived(5, 21, 1); s.doubted(); s.list(22); s.arrived(8, 22, 2) },
			given: 8, lost: 1, from: 21, came: []uint64{22}},
		"a consumer made again gives one out as its first": {
			does:  func(s *tally) { s.arrived(5, 21, 1); s.arrived(7, 25, 1); s.arrived(1, 25, 1); s.doubted() },
			given: 8, lost: 1, from: 21, came: []uint64{25}},
		"a seat just taken": {does: func(s *tally) { s.doubted() }, given: 5, lost: 1, from: 20},
		"an arrival before the start": {does: func(s *tally) { s.arrived(5, 21, 1); s.start(given(4, 20)); s.arrived(6, 22, 1) },
			given: 6, calm: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var s tally
			s.start(given(4, 20))
			tc.does(&s)
			if s.doubt.IsZero() != tc.calm {
				t.Errorf("a sign stands: %v, want %v", !s.doubt.IsZero(), !tc.calm)
			}
			if lost := s.lost(tc.given); lost != tc.lost || s.from != tc.from {
				t.Errorf("%d lost behind %d, want %d behind %d", lost, s.from, tc.lost, tc.from)
			}
			var came []uint64
			for seq := range s.known {
				came = append(came, seq)
			}
			if slices.Sort(came); !slices.Equal(came, tc.came) {
				t.Errorf("came since: %v, want %v", came, tc.came)
			}
		})
	}
}

// seatMail is one seat's inbox, and a former holder that is given its mail and keeps it.
type seatMail struct {
	topic, group string
	stream, name string
	// give hands the next message to the former holder, or to a link that loses it: the
	// broker counts the two the same.
	give func()
}

func seatMailOn(t *testing.T, q *Queue) seatMail {
	t.Helper()
	seat := uuid.New() // only a seat's own inbox carries a lane
	return mailOn(t, q, topics.AgentInbox(seat), topics.AgentInboxGroup(seat))
}

// largeMailOn is [seatMailOn] for the mailbox whose letters may each fill most of a
// drain ([queue.LargestMessage]): a seat's hold a quarter of one.
func largeMailOn(t *testing.T, q *Queue) seatMail {
	t.Helper()
	return mailOn(t, q, topics.CustodyRecords, "keepers")
}

// mailOn is topic's mailbox on q, read by group.
func mailOn(t *testing.T, q *Queue, topic, group string) seatMail {
	t.Helper()
	m := seatMail{topic: topic, group: group}
	if _, err := q.EnsureSubscription(t.Context(), m.topic, m.group); err != nil {
		t.Fatalf("EnsureSubscription: %v", err)
	}
	m.stream, m.name = q.mustStream(t, m.topic), consumerName(m.topic, m.group)
	got := make(chan *nats.Msg, 8)
	inbox := q.nc.NewInbox()
	if _, err := q.nc.ChanSubscribe(inbox, got); err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	m.give = func() {
		t.Helper()
		if err := q.nc.PublishRequest("$JS.API.CONSUMER.MSG.NEXT."+m.stream+"."+m.name, inbox, []byte(`1`)); err != nil {
			t.Fatalf("PublishRequest: %v", err)
		}
		select {
		case msg := <-got:
			if !strings.HasPrefix(msg.Reply, "$JS.ACK.") {
				t.Fatalf("the broker gave no message: %v", msg.Header)
			}
		case <-time.After(10 * time.Second): //fixedwait:liveness
			t.Fatal("the broker answered nothing")
		}
	}
	return m
}

func (m seatMail) publish(t *testing.T, q *Queue, n int) {
	t.Helper()
	if err := q.Publish(t.Context(), m.topic, ev(n)); err != nil {
		t.Fatalf("Publish: %v", err)
	}
}

// A MESSAGE LOST ON ITS FIRST WAY COMES BACK BY ITSELF, long before its ack window ends,
// and without what a former holder of the seat still has.
//
// Mutations, each red: look for nothing; count from the stream's beginning at the start,
// and the former holder's comes too.
func TestMailLostOnItsFirstWayComesBack(t *testing.T) {
	t.Parallel()
	const former, before, lost, after = 1, 2, 3, 4
	q := newQueue(t)
	mail := seatMailOn(t, q)
	mail.publish(t, q, former)
	mail.give()

	var mu sync.Mutex
	runs := map[int]int{}
	begun, goOn, back := make(chan struct{}), make(chan struct{}), make(chan struct{})
	if err := q.SubscribeBatch(t.Context(), mail.topic, mail.group, func(_ context.Context, evs []*events.Event) queue.Result {
		for _, e := range evs {
			n := e.Data.(*probe).N
			mu.Lock()
			runs[n]++
			first := runs[n] == 1
			mu.Unlock()
			switch {
			case n == before && first:
				// No read stands while a handler runs, so the next message is given
				// to nobody else.
				close(begun)
				<-goOn
			case n == lost && first:
				close(back)
			}
		}
		return queue.Ack()
	}, nil, nil); err != nil {
		t.Fatalf("SubscribeBatch: %v", err)
	}
	// On the lane, so nothing arrived on the inbox yet to tell where it stood.
	if err := q.Publish(t.Context(), queue.LaneOf(mail.topic), ev(before)); err != nil {
		t.Fatalf("Publish on the lane: %v", err)
	}
	<-begun
	awaitConsumer(t, q, mail.topic, mail.group, "no read to stand",
		func(info *jetstream.ConsumerInfo) bool { return info.NumWaiting == 0 })
	mail.publish(t, q, lost)
	mail.give()
	mail.publish(t, q, after)
	close(goOn)
	select {
	case <-back:
	case <-time.After(time.Minute): //fixedwait:liveness
		t.Fatal("the message lost on its way did not come back: the broker still holds it as this node's")
	}
	awaitConsumer(t, q, mail.topic, mail.group, "everything but the former holder's to be settled",
		func(info *jetstream.ConsumerInfo) bool { return info.NumAckPending == 1 })
	mu.Lock()
	defer mu.Unlock()
	if want := map[int]int{before: 1, lost: 1, after: 1}; fmt.Sprint(runs) != fmt.Sprint(want) {
		t.Errorf("the messages ran %v times, want %v: the first is still its former holder's", runs, want)
	}
}

// A SEAT WHOSE MAIL ARRIVES ASKS NOTHING: every empty read would be two questions a second
// from each idle seat.
//
// Mutation: ask at every empty read, and the broker is asked.
func TestASeatThatLostNothingAsksNothing(t *testing.T) {
	t.Parallel()
	q := newQueueWith(t, testTimings(Config{}))
	mail := seatMailOn(t, q)
	ran := make(chan struct{}, 8)
	if err := q.SubscribeBatch(t.Context(), mail.topic, mail.group, func(context.Context, []*events.Event) queue.Result {
		ran <- struct{}{}
		return queue.Ack()
	}, nil, nil); err != nil {
		t.Fatalf("SubscribeBatch: %v", err)
	}
	reads, asked := make(chan *nats.Msg, 4096), make(chan *nats.Msg, 4096)
	for subject, ch := range map[string]chan *nats.Msg{
		"$JS.API.CONSUMER.MSG.NEXT." + mail.stream + "." + mail.name: reads,
		"$JS.API.CONSUMER.INFO." + mail.stream + "." + mail.name:     asked,
	} {
		if _, err := q.nc.ChanSubscribe(subject, ch); err != nil {
			t.Fatalf("Subscribe: %v", err)
		}
	}
	for n := range 3 {
		mail.publish(t, q, n)
		<-ran
	}
	for range 20 {
		<-reads
	}
	if n := len(asked); n > 0 {
		t.Errorf("asked %d times, want none", n)
	}
}

// A LINK THAT BREAKS HAS NO MORE THAN A FEW SEATS ASK AT ONCE, and nobody asks before a
// read shows that the leader answers.
//
// Mutations, each red: ask whatever is open; ask at the sign; drop the sign of a mailbox
// that found no room.
func TestFewMailboxesAskAtOnce(t *testing.T) {
	t.Parallel()
	q := newQueue(t)
	mail := seatMailOn(t, q)
	box, err := q.mailboxFor(mail.stream, mail.name)
	if err != nil {
		t.Fatalf("mailbox: %v", err)
	}
	asked := make(chan *nats.Msg, 8)
	if _, err := q.nc.ChanSubscribe("$JS.API.CONSUMER.INFO."+mail.stream+"."+mail.name, asked); err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	p := box.(standingMailbox).p
	p.mu.Lock()
	p.tally.start(&jetstream.ConsumerInfo{})
	p.tally.doubted()
	p.mu.Unlock()
	look := func(when string, want int) {
		t.Helper()
		if _, err := box.neverArrived(t.Context(), 0); err != nil {
			t.Fatalf("%s: %v", when, err)
		}
		if err := q.nc.Flush(); err != nil {
			t.Fatalf("Flush: %v", err)
		}
		if n := len(asked); n != want {
			t.Errorf("%s: asked %d times so far, want %d", when, n, want)
		}
	}
	look("no read answered since", 0)
	p.mu.Lock()
	p.empty = p.tally.doubt.Add(1)
	p.mu.Unlock()
	q.looking.Store(mostLooks)
	look("as many ask as may", 0)
	q.looking.Store(mostLooks - 1)
	look("one of them is through, and this one's sign still stands", 1)
	look("nothing was missing", 1)
	if n := q.looking.Load(); n != mostLooks-1 {
		t.Errorf("%d count as asking, want %d", n, mostLooks-1)
	}
}

// A HAND-BACK BY A MESSAGE'S PLACE ALONE is taken for one its node never saw, does nothing
// to one already acknowledged, and takes one from the node that runs it, which costs that
// message a delivery and nothing else: why only what never arrived is handed back so.
func TestAHandBackByPlace(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		settle func(*Queue, *nats.Msg) error
		again  bool
	}{
		"never seen":           {again: true},
		"acknowledged already": {settle: func(q *Queue, m *nats.Msg) error { return m.AckSync() }},
		"waiting for its turn": {settle: func(q *Queue, m *nats.Msg) error { return m.NakWithDelay(time.Hour) }, again: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			q := newQueue(t)
			mail := seatMailOn(t, q)
			mail.publish(t, q, 1)
			sub, err := q.nc.SubscribeSync(q.nc.NewInbox())
			if err != nil {
				t.Fatalf("Subscribe: %v", err)
			}
			next := func(wait string) (*nats.Msg, error) {
				if err := q.nc.PublishRequest("$JS.API.CONSUMER.MSG.NEXT."+mail.stream+"."+mail.name, sub.Subject,
					[]byte(wait)); err != nil {
					return nil, err
				}
				msg, err := sub.NextMsg(20 * time.Second)
				if err == nil && msg.Reply == "" {
					return nil, errors.New(msg.Header.Get("Description"))
				}
				return msg, err
			}
			msg, err := next(`1`)
			if err != nil {
				t.Fatalf("the first delivery: %v", err)
			}
			md, err := msg.Metadata()
			if err != nil {
				t.Fatalf("Metadata: %v", err)
			}
			if tc.settle != nil {
				if err := tc.settle(q, msg); err != nil {
					t.Fatalf("settle: %v", err)
				}
			}
			if _, err := q.nc.Request(fmt.Sprintf("$JS.ACK.%s.%s.1.%d.%d.0.0", mail.stream, mail.name,
				md.Sequence.Stream, md.Sequence.Consumer), []byte("-NAK"), 20*time.Second); err != nil {
				t.Fatalf("the hand-back was not confirmed: %v", err)
			}
			again, err := next(`{"batch":1,"no_wait":true}`)
			if tc.again != (err == nil) {
				t.Fatalf("given out again: %v (%v), want %v", err == nil, err, tc.again)
			}
			if !tc.again {
				return
			}
			if md, err = again.Metadata(); err != nil || md.NumDelivered != 2 {
				t.Errorf("came as delivery %+v (%v), want the second", md, err)
			}
		})
	}
}

// WHAT ONE LOOK LEAVES THE NEXT ONE FINDS, for as long as each finds something, and a copy
// behind the leader's is given a few looks more. A redelivery that is lost is never found,
// and is not looked for without end: the log says how many.
//
// Mutations, each red: count every look against the few; list again what was listed; count
// what was listed as missing; end the search at the first look that finds nothing; look for
// what is missing until it is found; say nothing of it.
func TestALookGoesOnWhereTheLastOneEnded(t *testing.T) {
	t.Parallel()
	const pages, rest = emptyLooks, 4
	const lost = pages*lookedFor + rest
	q := newQueue(t)
	mail := seatMailOn(t, q)
	box, err := q.mailboxFor(mail.stream, mail.name)
	if err != nil {
		t.Fatalf("mailbox: %v", err)
	}
	p := box.(standingMailbox).p
	p.mu.Lock()
	p.tally.start(&jetstream.ConsumerInfo{})
	p.tally.doubted()
	p.mu.Unlock()
	for n := range lost {
		mail.publish(t, q, n)
		mail.give()
	}
	look := func() int {
		t.Helper()
		p.mu.Lock()
		p.empty = p.tally.doubt.Add(1)
		p.mu.Unlock()
		found, err := box.neverArrived(t.Context(), 0)
		if err != nil {
			t.Fatalf("neverArrived: %v", err)
		}
		return len(found)
	}
	for page := range pages {
		if n := look(); n != lookedFor {
			t.Errorf("look %d listed %d, want %d", page+1, n, lookedFor)
		}
	}
	if n := look(); n != rest {
		t.Errorf("the last look listed %d, want the %d left", n, rest)
	}
	p.mu.Lock()
	if !p.tally.doubt.IsZero() {
		t.Error("the search goes on with everything listed")
	}
	p.mu.Unlock()

	// Two deliveries missing behind which no message lies.
	asked := make(chan *nats.Msg, 16)
	var logged bytes.Buffer
	p.mu.Lock()
	p.log = slog.New(slog.NewTextHandler(&logged, nil))
	p.tally.settle(&jetstream.ConsumerInfo{Delivered: jetstream.SequenceInfo{Consumer: lost, Stream: p.tally.from + lost}})
	p.tally.arrived(lost+3, 1, 4)
	p.mu.Unlock()
	if _, err := q.nc.ChanSubscribe("$JS.API.CONSUMER.INFO."+mail.stream+"."+mail.name, asked); err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	for range 2 * emptyLooks {
		if n := look(); n != 0 {
			t.Errorf("listed %d messages, want none", n)
		}
	}
	if err := q.nc.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	if n := len(asked); n != emptyLooks {
		t.Errorf("asked %d times for what no look finds, want %d", n, emptyLooks)
	}
	if n := strings.Count(logged.String(), "msg=delivery_not_found consumer="+mail.name+" missing=2 "); n != 1 {
		t.Errorf("the log says %d times how many were not found, want once:\n%s", n, &logged)
	}
}

// WHAT ARRIVED SINCE THE SIGN IS READ PAST, however much it is: a look that saw nothing
// else hasn't reached the end, where the lost one lies, and is not one that found nothing.
//
// Mutation: count it as one, and the search ends before it is there.
func TestALookGoesOnPastWhatArrived(t *testing.T) {
	t.Parallel()
	const came = emptyLooks * lookedFor
	q := newQueue(t)
	mail := seatMailOn(t, q)
	look := lookingFor(t, q, mail)
	for n := range came + 1 {
		mail.publish(t, q, n)
		mail.give()
	}
	look.p.mu.Lock()
	for n := range uint64(came) {
		look.p.tally.arrived(n+1, n+1, 1)
	}
	look.p.mu.Unlock()
	for range emptyLooks {
		if got := look.places(); len(got) != 0 {
			t.Fatalf("a look lists %v, want nothing: what it read arrived", got)
		}
	}
	if got := look.places(); !slices.Equal(got, []uint64{came + 1}) {
		t.Errorf("the look at the mailbox's end lists %v, want the letter that is lost, %d", got, came+1)
	}
}

// MAIL NOBODY WAS GIVEN YET IS NOT LOST: a look ends at the last place given out, also
// where the letter of that place is gone.
//
// Mutation: list the next letter there is, whichever place it has.
func TestALookEndsAtWhatWasGivenOut(t *testing.T) {
	t.Parallel()
	q := newQueue(t)
	mail := seatMailOn(t, q)
	look := lookingFor(t, q, mail)
	for n := range 3 {
		mail.publish(t, q, n)
		mail.give()
	}
	leader, err := jsapi.NewLeader(q.js, mail.stream)
	if err != nil {
		t.Fatalf("NewLeader: %v", err)
	}
	if _, err := leader.Purge(t.Context(), q.provisioning(), mail.topic, 0); err != nil {
		t.Fatalf("remove the letters given out: %v", err)
	}
	mail.publish(t, q, 3)
	if got := look.places(); len(got) != 0 {
		t.Errorf("a look lists %v, want nothing: the letters given out are gone, and the last one was given to nobody", got)
	}
}

// WHAT A LOOK FOUND BEFORE A READ FAILED COUNTS, or over a link that keeps failing every look
// starts at the same letters again.
//
// Mutation: answer with the failure alone, and the letters read before it are lost to the look.
func TestALookKeepsWhatItFoundBeforeAReadFailed(t *testing.T) {
	t.Parallel()
	q := newQueue(t)
	mail := seatMailOn(t, q)
	for n := range lookedFor + 1 {
		mail.publish(t, q, n)
	}
	reading, fail := context.WithCancel(t.Context())
	defer fail()
	// AT THE THIRD READ, so two were answered: one more may be before it is cut off.
	var asked atomic.Int64
	if _, err := q.nc.Subscribe("$JS.API.STREAM.MSG.GET."+mail.stream, func(*nats.Msg) {
		if asked.Add(1) == 3 {
			fail()
		}
	}); err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	places, whole, err := q.placesOf(reading, mail.stream, mail.topic, 1, lookedFor+1)
	if err != nil || whole || len(places) < 2 {
		t.Errorf("a look cut off at its third read answers %v, whole %v, %v; want the letters it read before, "+
			"and that they aren't all", places, whole, err)
	}
}

// aLook is a mailbox with a sign of a loss, looked at once a call.
type aLook struct {
	p      *puller
	places func() []uint64
}

func lookingFor(t *testing.T, q *Queue, mail seatMail) aLook {
	t.Helper()
	box, err := q.mailboxFor(mail.stream, mail.name)
	if err != nil {
		t.Fatalf("mailbox: %v", err)
	}
	p := box.(standingMailbox).p
	p.mu.Lock()
	defer p.mu.Unlock()
	p.tally.start(&jetstream.ConsumerInfo{})
	p.tally.doubted()
	return aLook{p: p, places: func() []uint64 {
		t.Helper()
		p.mu.Lock()
		p.empty = p.tally.doubt.Add(1)
		p.mu.Unlock()
		found, err := box.neverArrived(t.Context(), 0)
		if err != nil {
			t.Fatalf("neverArrived: %v", err)
		}
		var at []uint64
		for _, r := range found {
			at = append(at, r.seq)
		}
		return at
	}}
}

// lateBox is a mailbox that keeps what it is told of lost deliveries.
type lateBox struct {
	emptyBox
	owed, told uint64
}

func (b *lateBox) neverArrived(_ context.Context, owed uint64) ([]returnedMail, error) {
	b.owed = owed
	return nil, nil
}
func (b *lateBox) accounted(n uint64) { b.told += n }

// A LOST REDELIVERY OF WHAT THE NODE HANDED BACK IS NOT REPORTED AS MISSING: while the
// message is overdue its mailbox is told of it, and as it comes, how many deliveries of
// it were lost meanwhile.
//
// Mutations, each red: tell of nothing overdue; of what is not due yet; of what was listed
// and not handed back; tell nothing as it comes; count the one that came.
func TestALostRedeliveryIsNotReportedAsMissing(t *testing.T) {
	t.Parallel()
	given := func(n uint64) *answeredMsg {
		return &answeredMsg{md: &jetstream.MsgMetadata{Consumer: "topic", NumDelivered: n,
			Sequence: jetstream.SequencePair{Stream: 7}}}
	}
	for name, tc := range map[string]struct {
		returned returnedMail
		again    uint64
		owed     uint64
		told     uint64
	}{
		"its redelivery was lost":         {returned: returnedMail{due: time.Now().Add(-time.Second)}, again: 3, owed: 1, told: 1},
		"its hand-back was lost":          {returned: returnedMail{due: time.Now().Add(-time.Second)}, again: 2, owed: 1},
		"it is not due yet":               {returned: returnedMail{due: time.Now().Add(time.Hour)}, again: 2},
		"it was listed as never arrived":  {returned: returnedMail{due: time.Now().Add(-time.Second), never: true}, again: 2},
		"it never arrived, and not again": {returned: returnedMail{due: time.Now().Add(-time.Second), never: true, repeated: true}, again: 3, owed: 1, told: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			box, lane := &lateBox{emptyBox: emptyBox{name: "topic"}}, &lateBox{emptyBox: emptyBox{name: "lane"}}
			a := &attachment{q: &Queue{}, cons: box, lane: lane, log: slog.New(slog.DiscardHandler)}
			tc.returned.msg, tc.returned.seq, tc.returned.consumer = given(1), 7, "topic"
			a.returned = []returnedMail{tc.returned}
			a.awaitLost(box)
			a.awaitLost(lane)
			a.supersede(delivery{seq: 7, msg: given(tc.again)})
			if box.owed != tc.owed || box.told != tc.told {
				t.Errorf("told of %d overdue and %d lost, want %d and %d", box.owed, box.told, tc.owed, tc.told)
			}
			if lane.owed != 0 || lane.told != 0 {
				t.Errorf("the lane was told of %d overdue and %d lost", lane.owed, lane.told)
			}
		})
	}
}
