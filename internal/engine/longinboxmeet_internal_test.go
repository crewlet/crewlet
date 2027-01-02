package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/meet"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// A RUN PARKED IN A MEET HEARS IT HOWEVER MANY LETTERS LIE BEFORE ITS MESSAGE, with the list full
// behind that very run: nobody works them off until it is over, so nothing but reading on past them
// brings the meet's message nearer. So it is for the next message and for the closing word.
//
// Mutation: read the oldest letters alone.
func TestARunParkedInAMeetHearsItPastALongInbox(t *testing.T) {
	t.Parallel()
	for backend, open := range unreadQueues {
		for _, ahead := range []int{routeReadLimit, 200} {
			for _, closes := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%d ahead/closes %t", backend, ahead, closes), func(t *testing.T) {
					t.Parallel()
					r, _ := inboxMeetRigOf(t, newRouterRigOn(t, open(t), "lead", "chat:C1"), 2)
					m := r.meetOf(t, "run-1")
					var aside atomic.Int64
					ran := subscribeBeside(t, r, countsAside(&aside))
					for i := range queue.MaxAside + 1 {
						r.postFor(t, "lead", bob, "chat:C1", "and this", uint64(100+i))
					}
					waitFor(t, "the list to be full", func() bool { return aside.Load() > queue.MaxAside })
					r.parksIn(t, "run-1", m)
					for i := range ahead {
						r.postFor(t, "lead", bob, "chat:C7", "something else", uint64(1000+i))
					}
					from, kind := "lead", types.MeetMessageKind("")
					if closes {
						from, kind = "", types.MeetKindClosing
					}
					r.says(t, m, 2, from, "The API is ready.", kind)
					waitFor(t, "the meet's message to carry the run on", func() bool {
						wait := mustRow(t, r.store, "run-1").MeetWait
						return wait != nil && wait.Heard != nil && wait.Heard.ID == meetWakeID(m, 2, "swe")
					})
					if got := ran(); len(got) != 0 {
						t.Errorf("%d turns ran though the list is full", len(got))
					}
				})
			}
		}
	}
}

// A LETTER THAT DOESN'T DECODE HIDES NOTHING BEHIND IT EITHER: the inbox drops such a one as it
// fetches it, and with the list full it fetches none until the run is over, which waits for a
// message behind that letter. Once the list has room the letter is gone.
//
// Mutations, each red: fail the read as a whole, of the oldest letters or of those past them; go by
// the letters that decoded for whether there is more.
func TestARunParkedInAMeetHearsItPastALetterThatDoesNotDecode(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ ahead, behind int }{
		"among the oldest":                     {ahead: 2, behind: 2},
		"among the oldest, the message beyond": {ahead: 2, behind: lettersAhead},
		"past the oldest":                      {ahead: lettersAhead, behind: 2},
		"past the oldest, the message beyond":  {ahead: lettersAhead, behind: lettersAhead},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			broker := unreadQueues["jetstream"](t)
			r, _ := inboxMeetRigOf(t, newRouterRigOn(t, broker, "lead", "chat:C1"), 2)
			m := r.meetOf(t, "run-1")
			var aside atomic.Int64
			ran := subscribeBeside(t, r, countsAside(&aside))
			for i := range queue.MaxAside + 1 {
				r.postFor(t, "lead", bob, "chat:C1", "and this", uint64(100+i))
			}
			waitFor(t, "the list to be full", func() bool { return aside.Load() > queue.MaxAside })
			r.parksIn(t, "run-1", m)
			for i := range tc.ahead + tc.behind {
				if i == tc.ahead {
					if _, err := broker.(*jetstream.Queue).JetStream().Publish(t.Context(), r.subject, []byte("no event")); err != nil {
						t.Fatal(err)
					}
				}
				r.postFor(t, "lead", bob, "chat:C7", "something else", uint64(1000+i))
			}
			r.says(t, m, 2, "lead", "The API is ready.", "")
			waitFor(t, "the meet's message to carry the run on", func() bool { return r.carried(t, "run-1") })
			var undecoded *queue.UndecodedError
			if _, err := r.q.Backlog(t.Context(), r.subject, r.group, 2*lettersAhead+8); !errors.As(err, &undecoded) {
				t.Errorf("the inbox reads with %v, want the letter that doesn't decode still on it", err)
			}
			r.runEnds(t, "run-1")
			waitFor(t, "what waited on the run to run", func() bool { return len(ran()) > 0 })
			waitFor(t, "the letter that doesn't decode to be gone", func() bool {
				_, err := r.q.Backlog(t.Context(), r.subject, r.group, 2*lettersAhead+8)
				return err == nil
			})
		})
	}
}

// A LETTER THAT DOESN'T DECODE IS LOGGED ONCE by a router, however often it reads the inbox, and
// the next of its mailbox is too.
//
// Not parallel: it reads the process's log.
//
// Mutation: log each at every read.
func TestALetterThatDoesNotDecodeIsLoggedOnce(t *testing.T) {
	logs, memo := captureLogs(t), newRouteMemo()
	read := func(places ...uint64) error {
		err := &queue.UndecodedError{}
		for _, at := range places {
			err.Letters = append(err.Letters, queue.UndecodedLetter{Subject: "inbox", Place: at, Err: errSilent})
		}
		return err
	}
	for _, err := range []error{read(7), read(7), read(7, 9), read(7, 9)} {
		if _, ok := memo.undecoded(t.Context(), "swe", err); !ok {
			t.Errorf("a read beside %v counts as none", err)
		}
	}
	var at []any
	for _, line := range logs.records(t) {
		if line["msg"] == "seat_mail_undecoded" {
			at = append(at, line["sequence"])
		}
	}
	if !slices.Equal(at, []any{7.0, 9.0}) {
		t.Errorf("logged at %v, want 7 and 9, once each", at)
	}
}

// pagedReads is a queue that hides letters from its reads, or reads them as garbled, and counts
// those read from a place on, and the looks at the oldest.
type pagedReads struct {
	queue.EventQueue
	mu              sync.Mutex
	hidden, garbled map[uuid.UUID]bool
	read, looks     int
}

func (q *pagedReads) seen(evs []*events.Event, err error) ([]*events.Event, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	var undecoded queue.UndecodedError
	evs = slices.DeleteFunc(evs, func(ev *events.Event) bool {
		if q.garbled[ev.ID] {
			undecoded.Letters = append(undecoded.Letters, queue.UndecodedLetter{Subject: "inbox", Place: 1, Err: errSilent})
		}
		return q.hidden[ev.ID] || q.garbled[ev.ID]
	})
	if err == nil && len(undecoded.Letters) > 0 {
		err = &undecoded
	}
	return evs, err
}

func (q *pagedReads) Backlog(ctx context.Context, topic, group string, limit int) ([]*events.Event, error) {
	q.mu.Lock()
	q.looks++
	q.mu.Unlock()
	return q.seen(q.EventQueue.Backlog(ctx, topic, group, limit))
}

func (q *pagedReads) BacklogFrom(ctx context.Context, topic, group string, from queue.MailPlace, limit int) (
	[]*events.Event, queue.MailPlace, error) {
	evs, next, err := q.EventQueue.BacklogFrom(ctx, topic, group, from, limit)
	evs, err = q.seen(evs, err)
	q.mu.Lock()
	defer q.mu.Unlock()
	q.read += len(evs)
	return evs, next, err
}

// longInboxRig is swe's run-1, parked in a meet, and letters of another conversation on the
// seat's inbox, which nothing reads but a pass of the case's.
type longInboxRig struct {
	*routerRig
	mail  *pagedReads
	route *seatRoute
	now   time.Time
}

const lettersAhead = routeReadLimit + 6

func newLongInboxRig(t *testing.T, r *routerRig, limit, letters int) *longInboxRig {
	t.Helper()
	l := &longInboxRig{routerRig: r, route: newSeatRoute(), now: time.Now(),
		mail: &pagedReads{EventQueue: r.q, hidden: map[uuid.UUID]bool{},
			garbled: map[uuid.UUID]bool{}}}
	inboxMeetRigOf(t, r, limit)
	r.e.clock = func() time.Time { return l.now }
	r.e.stopRouters()
	r.e.backends.Queue = l.mail
	for i := range letters {
		r.postFor(t, "lead", bob, "chat:C7", "something else", uint64(1000+i))
	}
	return l
}

// pass reads the inbox as its router does on one nudge, page after page, and answers how many
// letters it read on from its place, and whether one was left undecided.
func (l *longInboxRig) pass(t *testing.T) (read int, failed bool) {
	t.Helper()
	l.mail.read = 0
	at := l.e.routeSeat(t.Context(), "swe", l.subject, l.group, l.route)
	failed = at.failed
	for at.further {
		at = l.e.routeFurther(t.Context(), "swe", l.subject, l.group, l.route)
		failed = failed || at.failed
	}
	return l.mail.read, failed
}

// A LETTER HANDED BACK BEHIND A ROUTER'S PLACE IS READ AT THE NEXT BACKSTOP: a handler ran on it as
// its page was read, and with the list full nobody fetches it again. Until then a pass reads none of
// the letters before its place.
//
// Mutations, each red: keep the place for good; begin every pass at the front.
func TestALetterHandedBackBehindARoutersPlaceIsReadAtTheNextBackstop(t *testing.T) {
	t.Parallel()
	l := newLongInboxRig(t, newRouterRig(t), 2, lettersAhead)
	m := l.meetOf(t, "run-1")
	l.parksIn(t, "run-1", m)
	l.says(t, m, 2, "lead", "The API is ready.", "")
	id := uuid.MustParse(meetWakeID(m, 2, "swe"))
	l.mail.hidden[id] = true
	if read, failed := l.pass(t); read != lettersAhead || failed || l.carried(t, "run-1") {
		t.Fatalf("the first pass read %d letters, failed %t; want all %d and the run waiting", read, failed, lettersAhead)
	}
	l.mail.hidden[id] = false
	if read, failed := l.pass(t); read != 0 || failed {
		t.Errorf("the next pass read %d letters again, failed %t; want none", read, failed)
	}
	l.now = l.now.Add(routeBackstop)
	if _, failed := l.pass(t); failed || !l.carried(t, "run-1") {
		t.Errorf("a backstop later the run is not carried on, failed %t", failed)
	}
}

// A ROUTER'S PLACE STAYS BEFORE A LETTER THAT COULDN'T BE DECIDED, and the next pass reads it again.
//
// Mutation: move the place past each page read.
func TestARoutersPlaceStaysBeforeALetterNotDecided(t *testing.T) {
	t.Parallel()
	r := newRouterRig(t)
	r.runs.store = &lostMark{PendingStore: r.runs.store}
	l := newLongInboxRig(t, r, 2, lettersAhead)
	m := l.meetOf(t, "run-1")
	l.parksIn(t, "run-1", m)
	l.says(t, m, 2, "lead", "The API is ready.", "")
	if _, failed := l.pass(t); !failed || l.carried(t, "run-1") {
		t.Fatalf("the pass whose write has no answer failed %t, want it to, and the run waiting", failed)
	}
	if read, failed := l.pass(t); read != lettersAhead+1-routeReadLimit || failed || !l.carried(t, "run-1") {
		t.Errorf("the next pass read %d letters, failed %t; want the page left undecided alone, and the run carried on",
			read, failed)
	}
}

// A SEAT THAT HAS ROOM AGAIN IS READ FROM THE FRONT: at its cap no mail carries a parked run on, as
// it would get no slot, so what was passed over then is read once there is one.
//
// Mutation: begin again only where the runs in meets changed.
func TestAnInboxPassedAtTheSeatsCapIsReadAgainOnceItHasRoom(t *testing.T) {
	t.Parallel()
	l := newLongInboxRig(t, newChartRig(t), 1, lettersAhead)
	l.parksIn(t, "run-1", l.meetOf(t, "run-1"))
	l.startRun(t, "run-2", "chat:C2")
	l.recount(t, "run-2")
	l.post(t, "boss", "chat:C1", "stop the release", 7)
	if _, failed := l.pass(t); failed || l.carried(t, "run-1") {
		t.Fatalf("at the seat's cap the pass failed %t, want the run waiting", failed)
	}
	l.runEnds(t, "run-2")
	if _, failed := l.pass(t); failed || !l.carried(t, "run-1") {
		t.Errorf("with a slot free the mail did not carry the run on, failed %t", failed)
	}
}

// AN INBOX IS NOT READ FOR A RUN WHOSE END IS DECIDED, which nothing in a meet carries on any more: its
// record can stand for hours, until its session is saved, and names the meet all the while. With no other
// run there nothing of the inbox is read, and beside one at work nothing past its oldest letters.
//
// Mutations: count a run whose end is decided in waitsInMeet, and the inbox is read for it alone; or in
// inAMeet, and it is read on beside the other.
func TestAnInboxIsNotReadOnForAnEndedRunInAMeet(t *testing.T) {
	t.Parallel()
	for name, looks := range map[string]int{"alone": 0, "beside a run at work": 1} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l := newLongInboxRig(t, newRouterRig(t), 3, lettersAhead)
			l.parksIn(t, "run-1", l.meetOf(t, "run-1"))
			if looks > 0 {
				l.startRun(t, "run-2", "chat:C2")
				l.recount(t, "run-2")
			}
			if read, failed := l.pass(t); read == 0 || failed {
				t.Fatalf("premise: for the run in a meet the pass read on over %d letters, failed %t", read, failed)
			}
			if _, ok, err := l.store.DecideEnding(t.Context(), "run-1", sandbox.Decision{
				License: sandbox.License{WhileIn: sandbox.Active, Launch: sandbox.EveryLaunch}}); err != nil || !ok {
				t.Fatalf("DecideEnding = %v, %v", ok, err)
			}
			l.now, l.mail.looks = l.now.Add(routeBackstop), 0
			if read, failed := l.pass(t); read != 0 || failed || l.mail.looks != looks {
				t.Errorf("for the ended run the pass looked at the oldest letters %d times and read on over %d, "+
					"failed %t; want %d looks and none read on", l.mail.looks, read, failed, looks)
			}
		})
	}
}

// A PASS OVER AN INBOX THAT TAKES LONGER THAN THE BACKSTOP COMES TO ITS END: it does not begin again
// on the way.
//
// Mutation: begin at the front whenever the last beginning is a backstop ago.
func TestALongPassOverAnInboxComesToItsEnd(t *testing.T) {
	t.Parallel()
	l := newLongInboxRig(t, newRouterRig(t), 2, lettersAhead)
	m := l.meetOf(t, "run-1")
	l.parksIn(t, "run-1", m)
	l.says(t, m, 2, "lead", "The API is ready.", "")
	l.e.clock = func() time.Time { // Every look at the clock is a backstop after the last.
		l.now = l.now.Add(routeBackstop)
		return l.now
	}
	at := l.e.routeSeat(t.Context(), "swe", l.subject, l.group, l.route)
	for range 3 {
		if at.further {
			at = l.e.routeFurther(t.Context(), "swe", l.subject, l.group, l.route)
		}
	}
	if at.further || !l.carried(t, "run-1") {
		t.Error("three pages on, a pass of two has not come to the meet's message")
	}
}

// unreadMeet is a fleet's meets, of which the record silent names is not read.
type unreadMeet struct {
	coord.Meets
	silent atomic.Pointer[uuid.UUID]
}

func (s *unreadMeet) Meet(ctx context.Context, id uuid.UUID) (coord.Meet, bool, error) {
	if silent := s.silent.Load(); silent != nil && *silent == id {
		return coord.Meet{}, false, errSilent
	}
	return s.Meets.Meet(ctx, id)
}

// A LETTER THAT CAN'T BE DECIDED HIDES NOTHING BEHIND IT: the run hears its meet pages on, though
// the record of another meet, whose message lies before it, does not read, be it for good. Each
// pass begins at that letter's page, so it is decided once its record reads.
//
// Mutations, each red: end the pass at the page; move the place past it, or past a later page.
func TestALetterNotDecidedHidesNothingBehindIt(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		before int // letters before the one not decided
		again  int // pages before it, read once
	}{
		"on the first page":  {},
		"on the second page": {before: lettersAhead, again: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l := newLongInboxRig(t, newRouterRig(t), 2, 0)
			meets := &unreadMeet{Meets: coordmem.NewFleet()}
			l.e.meets = meet.NewStore(meets)
			l.startRun(t, "run-2", "chat:C2")
			l.recount(t, "run-2")
			m, other := l.meetOf(t, "run-1"), l.meetOf(t, "run-2")
			l.parksIn(t, "run-1", m)
			l.parksIn(t, "run-2", other)
			meets.silent.Store(&other.ID)
			const all = 2*routeReadLimit + 8 // The run's own is the last, on the third page.
			for i := range all - 1 {
				if i == tc.before {
					l.says(t, other, 2, "lead", "The date is set.", "")
				} else {
					l.postFor(t, "lead", bob, "chat:C7", "something else", uint64(3000+i))
				}
			}
			l.says(t, m, 2, "lead", "The API is ready.", "")
			if read, failed := l.pass(t); read != all || !failed || !l.carried(t, "run-1") || l.carried(t, "run-2") {
				t.Fatalf("the pass read %d letters, failed %t; want %d, the one not decided, and run-1 alone carried on",
					read, failed, all)
			}
			left := all - tc.again*routeReadLimit
			if read, failed := l.pass(t); read != left || !failed {
				t.Errorf("the next pass read %d letters, failed %t; want the %d from the page not decided on", read, failed, left)
			}
			meets.silent.Store(nil)
			if read, failed := l.pass(t); read != left || failed || !l.carried(t, "run-2") {
				t.Errorf("the record read again, the pass read %d letters, failed %t; want the %d, and run-2 carried on",
					read, failed, left)
			}
		})
	}
}

// A LETTER THAT DOESN'T DECODE IS NOT TRIED AGAIN: there is nothing in it to decide, so the pass
// over it has answered, and the next one reads none of its page. Beside one that couldn't be
// decided, that one's page is read again all the same.
//
// Mutations, each red: count it as undecided, among the oldest or on the page read on; take its
// page for decided whatever else is on it.
func TestALetterThatDoesNotDecodeIsNotTriedAgain(t *testing.T) {
	t.Parallel()
	for name, undecided := range map[string]bool{"alone": false, "beside one not decided": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l := newLongInboxRig(t, newRouterRig(t), 2, 0)
			meets := &unreadMeet{Meets: coordmem.NewFleet()}
			l.e.meets = meet.NewStore(meets)
			m := l.meetOf(t, "run-1")
			l.parksIn(t, "run-1", m)
			const all = 2*routeReadLimit + 8
			for i := range all {
				if undecided && i == 5 {
					l.says(t, m, 2, "lead", "The API is ready.", "")
					continue
				}
				ev := l.postFor(t, "lead", bob, "chat:C7", "something else", uint64(3000+i))
				l.mail.garbled[ev.ID] = i == 3
			}
			again := 0
			if undecided {
				meets.silent.Store(&m.ID)
				again = all - 1
			}
			if read, failed := l.pass(t); read != all-1 || failed != undecided {
				t.Errorf("the pass read %d letters, failed %t; want the %d that decode, failed %t", read, failed, all-1, undecided)
			}
			if read, failed := l.pass(t); read != again || failed != undecided {
				t.Errorf("the next pass read %d letters, failed %t; want %d, failed %t", read, failed, again, undecided)
			}
		})
	}
}

// unmarkedRuns is a store that carries no run on while it is down, and counts what it refused.
type unmarkedRuns struct {
	sandbox.PendingStore
	down    atomic.Bool
	refused atomic.Int64
}

func (s *unmarkedRuns) HearInMeet(ctx context.Context, turn string, h sandbox.Hearing) (sandbox.HeardOutcome, error) {
	if s.down.Load() {
		s.refused.Add(1)
		return "", errSilent
	}
	return s.PendingStore.HearInMeet(ctx, turn, h)
}

// A LETTER LEFT UNDECIDED IS TRIED AGAIN AS SOON AS EVER, though more letters were read after it.
//
// Mutation: go by the last page read alone, and it waits for the backstop.
func TestALetterUndecidedBeforeALongInboxIsTriedAgainSoon(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRouterRig(t)
		store := &unmarkedRuns{PendingStore: r.runs.store}
		r.runs.store = store // Before the seat's router reads it.
		inboxMeetRigOf(t, r, 2)
		m := r.meetOf(t, "run-1")
		r.parksIn(t, "run-1", m)
		store.down.Store(true)
		r.says(t, m, 2, "lead", "The API is ready.", "")
		for i := range lettersAhead {
			r.postFor(t, "lead", bob, "chat:C7", "something else", uint64(1000+i))
		}
		synctest.Wait()
		store.down.Store(false)
		if r.carried(t, "run-1") {
			t.Fatal("the run is carried on though its store took no write")
		}
		time.Sleep(routeRetryBase * 3 / 2)
		synctest.Wait()
		if !r.carried(t, "run-1") {
			t.Error("the meet's message was not tried again by the first retry")
		}
	})
}

// cutPass is a store that carries no run on while it is down. Once cut, it refuses one such write
// more and, after it, one listing of the seat's runs.
type cutPass struct {
	sandbox.PendingStore
	down, cut, unlisted atomic.Bool
}

func (s *cutPass) HearInMeet(ctx context.Context, turn string, h sandbox.Hearing) (sandbox.HeardOutcome, error) {
	if !s.down.Load() {
		return s.PendingStore.HearInMeet(ctx, turn, h)
	}
	if s.cut.Load() {
		s.down.Store(false)
		s.unlisted.Store(true)
	}
	return "", errSilent
}

func (s *cutPass) ListActiveForSeat(ctx context.Context, seat string) ([]sandbox.PendingRun, error) {
	if s.unlisted.Swap(false) {
		return nil, errSilent
	}
	return s.PendingStore.ListActiveForSeat(ctx, seat)
}

// A PASS CUT SHORT AFTER A LETTER IT COULDN'T DECIDE HAS NOT ANSWERED IT: the next read goes on
// behind that letter and finds nothing amiss there, and the letter is tried again soon all the same.
//
// Mutation: go by the last page read alone, and it waits for the backstop.
func TestALetterUndecidedInAPassCutShortIsTriedAgainSoon(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRouterRig(t)
		store := &cutPass{PendingStore: r.runs.store}
		r.runs.store = store // Before the seat's router reads it.
		inboxMeetRigOf(t, r, 2)
		m := r.meetOf(t, "run-1")
		r.parksIn(t, "run-1", m)
		store.down.Store(true)
		for i := range 2 * lettersAhead { // A page and more on either side of the meet's message.
			if i == lettersAhead {
				r.says(t, m, 2, "lead", "The API is ready.", "")
			}
			r.postFor(t, "lead", bob, "chat:C7", "something else", uint64(1000+i))
		}
		synctest.Wait()
		store.cut.Store(true)
		time.Sleep(routeBackstop / 2) // Three retries, and no backstop.
		synctest.Wait()
		if store.down.Load() || store.unlisted.Load() {
			t.Fatal("no pass was cut short after the meet's message")
		}
		if !r.carried(t, "run-1") {
			t.Error("the meet's message was not tried again before the backstop")
		}
	})
}

// A LETTER PAST THE OLDEST IS TRIED LESS AND LESS OFTEN while the store takes no write for it,
// as one among them is: the oldest being decided is no answer to it.
//
// Mutation: begin the retries anew at every page that is decided.
func TestALetterPastALongInboxIsTriedLessAndLessOften(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRouterRig(t)
		store := &unmarkedRuns{PendingStore: r.runs.store}
		r.runs.store = store // Before the seat's router reads it.
		inboxMeetRigOf(t, r, 2)
		m := r.meetOf(t, "run-1")
		r.parksIn(t, "run-1", m)
		store.down.Store(true)
		for i := range lettersAhead {
			r.postFor(t, "lead", bob, "chat:C7", "something else", uint64(1000+i))
		}
		r.says(t, m, 2, "lead", "The API is ready.", "")
		synctest.Wait()
		store.refused.Store(0)
		time.Sleep(10 * time.Minute)
		synctest.Wait()
		if got := store.refused.Load(); got < 3 || got > 10 {
			t.Errorf("the meet's message was tried %d times in ten minutes, want it tried on, further and further apart", got)
		}
	})
}
