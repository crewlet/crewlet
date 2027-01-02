package engine

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/meet"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// muteRoom is a queue that cannot say whether an inbox takes new mail.
type muteRoom struct{ queue.EventQueue }

func (muteRoom) TakesNew(context.Context, string, string) (bool, error) { return false, errSilent }

// A FREE SLOT IS NO ROOM WHERE THE INBOX TAKES NO NEW MAIL: with more aside than it keeps nobody
// reads the meet's message until something aside has gone, which may hang on a person for days, so
// the seat leaves at capacity and the others hear so at once. Up to there the dispatcher starts the
// turn, and while the queue cannot say, nothing is decided and the next read asks again.
//
// Mutations, each red: go by the free slot alone; count the last one the inbox keeps as one too
// many; take a queue that cannot say for one that takes no mail, or for one that does.
func TestAFreeSlotIsNoRoomWhereTheInboxTakesNoNewMail(t *testing.T) {
	t.Parallel()
	for backend, open := range unreadQueues {
		for name, tc := range map[string]struct {
			aside          int
			leaves, silent bool
		}{
			"as many aside as it keeps": {aside: queue.MaxAside},
			"one more":                  {aside: queue.MaxAside + 1, leaves: true},
			"nobody can say":            {silent: true},
		} {
			t.Run(backend+"/"+name, func(t *testing.T) {
				t.Parallel()
				q := newMutedRig(t, open(t))
				q.nodeHoldsSwe(t)
				m := q.in[0]
				var aside atomic.Int64
				ran := subscribeBeside(t, q.routerRig, countsAside(&aside))
				for i := range tc.aside {
					q.postFor(t, "lead", bob, "chat:C1", "and this", uint64(100+i))
				}
				waitFor(t, "the mail to wait aside", func() bool { return aside.Load() == int64(tc.aside) })
				if _, ok, err := q.store.DecideEnding(t.Context(), "run-1", sandbox.Decision{
					License: sandbox.License{WhileIn: sandbox.Active, Launch: sandbox.EveryLaunch}}); err != nil || !ok {
					t.Fatalf("DecideEnding = %v, %v", ok, err)
				}
				at := q.holdsInbox(t)
				said := q.says(t, m, 1, "look at the canary")
				if tc.silent {
					q.e.backends.Queue = muteRoom{q.q}
				}
				read := q.e.routeSeat(t.Context(), "swe", q.subject, q.group, q.e.seatRoute("swe"))
				now, err := q.e.meets.Get(t.Context(), m.ID)
				if err != nil {
					t.Fatal(err)
				}
				p, _ := now.Participant("swe")
				if read.failed != tc.silent || (p.State == meet.StateLeft) != tc.leaves ||
					tc.leaves && p.Reason != meet.ReasonAtCapacity {
					t.Fatalf("after the router's read (failed %t) swe is %+v, want it to have left at capacity: %t",
						read.failed, p, tc.leaves)
				}
				if tc.leaves || tc.silent {
					return
				}
				if err := q.q.ResumeTopic(t.Context(), q.subject, q.group, at, "the case's"); err != nil {
					t.Fatal(err)
				}
				waitFor(t, "a turn on the message", func() bool {
					return slices.Equal(slices.Concat(ran()...), []string{said.ID.String()})
				})
			})
		}
	}
}

// orderRig is a [mutedRig] whose inbox is held and read page by page, with no router but the case.
type orderRig struct {
	*mutedRig
	mail  *pagedReads
	route *seatRoute
}

func newOrderRig(t *testing.T, on parkQueue) *orderRig {
	t.Helper()
	q := &orderRig{mutedRig: newMutedRig(t, on)}
	q.nodeHoldsSwe(t)
	q.e.stopRouters()
	q.route = q.e.seatRoute("swe") // The stop forgets the one before it.
	q.mail = &pagedReads{EventQueue: q.q, hidden: map[uuid.UUID]bool{}, garbled: map[uuid.UUID]bool{}}
	q.e.backends.Queue = q.mail
	return q
}

// letters posts as many of another conversation, which no run takes.
func (q *orderRig) letters(t *testing.T, from, n int) {
	t.Helper()
	for i := range n {
		q.postFor(t, "lead", bob, "chat:C7", "something else", uint64(1000+from+i))
	}
}

func (q *orderRig) front(t *testing.T) routeRead {
	t.Helper()
	return q.e.routeSeat(t.Context(), "swe", q.subject, q.group, q.route)
}

func (q *orderRig) further(t *testing.T) routeRead {
	t.Helper()
	return q.e.routeFurther(t.Context(), "swe", q.subject, q.group, q.route)
}

// hearsInOrder passes over the inbox until the run has both, and fails where second came first.
func (q *orderRig) hearsInOrder(t *testing.T, first, second *events.Event) {
	t.Helper()
	for range 3 {
		for at := q.front(t); at.further; {
			at = q.further(t)
		}
	}
	ids := q.idsOn(t, "run-1")
	if i, j := slices.Index(ids, first.ID.String()), slices.Index(ids, second.ID.String()); i < 0 || j < i {
		t.Errorf("the run was handed %v, want %s and then %s", ids, first.ID, second.ID)
	}
}

// A MESSAGE LEFT UNDECIDED HOLDS BACK THE LATER ONES OF ITS MEET ON EVERY PAGE OF THE INBOX, not on
// its own alone: its record answers again while the router reads on, and the later one would reach
// the run first. So it is for one among the oldest letters, for one further on, and for one handed
// back behind the place the router reads on from.
//
// Mutations, each red: forget at each page what the pages before it left; or what the oldest
// letters' did.
func TestAMessageLeftUndecidedHoldsBackTheLaterOnesOnEveryPage(t *testing.T) {
	t.Parallel()
	for _, ahead := range []int{0, routeReadLimit} {
		t.Run(strconv.Itoa(ahead)+" ahead", func(t *testing.T) {
			t.Parallel()
			q := newOrderRig(t, unreadQueues["memory"](t))
			m := q.in[0]
			q.letters(t, 0, ahead)
			first := q.says(t, m, 1, "stop the canary")
			q.letters(t, ahead, routeReadLimit)
			second := q.says(t, m, 2, "start it again")
			q.meets.only(m.ID)
			if at := q.front(t); !at.further {
				t.Fatalf("premise: the oldest letters' read answered %+v, want more to read", at)
			}
			for page := range ahead/routeReadLimit + 1 {
				if at := q.further(t); at.failed != (page == ahead/routeReadLimit) || !at.further {
					t.Fatalf("premise: page %d answered %+v, want only the first message's undecided, and more", page, at)
				}
			}
			q.meets.only()
			if q.further(t); q.hears(t, second) {
				t.Error("the run was handed the second message with the first undecided on a page before")
			}
			q.hearsInOrder(t, first, second)
		})
	}
	t.Run("behind the router's place", func(t *testing.T) {
		t.Parallel()
		q := newOrderRig(t, unreadQueues["memory"](t))
		m := q.in[0]
		first := q.says(t, m, 1, "stop the canary")
		q.mail.hidden[first.ID] = true // A handler runs on it.
		q.letters(t, 0, 2*routeReadLimit)
		for at := q.front(t); at.further; {
			at = q.further(t)
		}
		q.mail.hidden[first.ID] = false
		second := q.says(t, m, 2, "start it again")
		q.meets.only(m.ID)
		if at := q.front(t); !at.failed || !at.further {
			t.Fatalf("premise: the oldest letters' read answered %+v, want the first message undecided and more", at)
		}
		q.meets.only()
		if q.further(t); q.hears(t, second) {
			t.Error("the run was handed the second message with the first undecided among the oldest letters")
		}
		q.hearsInOrder(t, first, second)
	})
}

// A MEET'S MESSAGE HANDED BACK IS READ AHEAD OF A LATER ONE wherever it lies in the inbox: with more
// of people's mail before it than one read takes it is not among the oldest letters read, and the
// router's place may be past it already, which would leave it to the next backstop.
//
// Mutations, each red: read on from the place whatever was handed back; or hand back unsaid.
func TestAMeetsMessageHandedBackIsReadAheadOfALaterOne(t *testing.T) {
	t.Parallel()
	for backend, open := range unreadQueues {
		for _, before := range []int{0, lettersAhead} {
			t.Run(backend+"/"+strconv.Itoa(before)+" of people's mail", func(t *testing.T) {
				t.Parallel()
				q := newOrderRig(t, open(t))
				m := q.in[0]
				q.meets.only(m.ID)
				subscribeBeside(t, q.routerRig, q.routes)
				first := q.says(t, m, 1, "stop the canary")
				q.waits(t)
				waitFor(t, "the first message to wait aside", func() bool { return q.asides.Load() == 1 })
				q.holdsInbox(t)
				for i := range before {
					ev := messageIn("ceo", "chat:P"+strconv.Itoa(i), "now", uint64(5000+i), true)
					queue.Prioritize(ev)
					if err := q.q.Publish(t.Context(), q.subject, ev); err != nil {
						t.Fatal(err)
					}
				}
				q.letters(t, 0, lettersAhead)
				pass := func() (on int) {
					for at := q.front(t); at.further; on++ {
						at = q.further(t)
					}
					return on
				}
				q.meets.only()
				if on := pass(); on == 0 {
					t.Fatal("premise: nothing was read past the oldest letters")
				}
				second := q.says(t, m, 2, "start it again")
				if pass(); q.hears(t, second) {
					t.Error("the run was handed the second message with the first still aside")
				}
				q.looks.fire(t)
				pass()
				ids := q.idsOn(t, "run-1")
				if i, j := slices.Index(ids, first.ID.String()), slices.Index(ids, second.ID.String()); i < 0 || j < i {
					t.Errorf("one pass after the hand-back the run has %v, want %s and then %s", ids, first.ID, second.ID)
				}
			})
		}
	}
}

// A MESSAGE THAT WAITS FOR THE SEAT'S PAUSE TO BE READ HOLDS BACK THE LATER ONES OF ITS MEET TOO: the
// pause is read between the two, and the run would hear the later one alone.
//
// Mutation: hold back behind a silent store alone.
func TestAMessageBeforeThePauseIsReadHoldsBackTheLaterOne(t *testing.T) {
	t.Parallel()
	q := newOrderRig(t, unreadQueues["memory"](t))
	known := func(known bool) {
		q.e.pauses.mu.Lock()
		defer q.e.pauses.mu.Unlock()
		q.e.pauses.known = known
	}
	first, second := q.says(t, q.in[0], 1, "stop the canary"), q.says(t, q.in[0], 2, "start it again")
	decided := 0
	q.e.runSteers.completions = &workedThen{Completions: q.e.runSteers.completions, then: func() {
		if decided++; decided == 2 { // As the second is looked at.
			known(true)
		}
	}}
	known(false)
	if q.front(t); q.hears(t, second) {
		t.Error("the run was handed the second message with the first undecided")
	}
	if decided < 2 {
		t.Fatalf("premise: the ledger was asked %d times, want once for each message", decided)
	}
	q.hearsInOrder(t, first, second)
}

// SO DOES ONE PAST THE OLDEST LETTERS, for the router's next pass too: the pause is read before its
// page ends, and the later message arrives once that pass is over.
//
// Mutations, each red: take it for one left to the dispatcher, and the router's place moves past it;
// hold back the rest of the page with it.
func TestAMessageBeforeThePauseIsReadKeepsTheRoutersPlace(t *testing.T) {
	t.Parallel()
	q := newOrderRig(t, unreadQueues["memory"](t))
	known := func(known bool) {
		q.e.pauses.mu.Lock()
		defer q.e.pauses.mu.Unlock()
		q.e.pauses.known = known
	}
	q.letters(t, 0, routeReadLimit)
	first := q.says(t, q.in[0], 1, "stop the canary")
	other := q.says(t, q.in[1], 1, "the notes are out")
	if at := q.front(t); !at.further {
		t.Fatalf("premise: the oldest letters' read answered %+v, want more to read", at)
	}
	decided := 0
	q.e.runSteers.completions = &workedThen{Completions: q.e.runSteers.completions, then: func() {
		decided++
		known(decided > 1) // Unread for the first message alone.
	}}
	if at := q.further(t); !at.further || decided != 0 {
		t.Fatalf("premise: the pass's first page answered %+v after %d messages, want the letters alone", at, decided)
	}
	if at := q.further(t); at.further || decided < 2 || q.hears(t, first) {
		t.Fatalf("premise: the pass answered %+v after %d messages, want it over with the first undecided", at, decided)
	}
	if !q.hears(t, other) {
		t.Error("the other meet's message on the page was held back too")
	}
	second := q.says(t, q.in[0], 2, "start it again")
	for at := q.front(t); at.further; {
		at = q.further(t)
	}
	if ids := q.idsOn(t, "run-1"); slices.Contains(ids, second.ID.String()) && !slices.Contains(ids, first.ID.String()) {
		t.Error("the run was handed the second message with the first undecided in the pass before")
	}
	q.hearsInOrder(t, first, second)
}

// roomOnce is a queue whose inbox takes new mail the first time it is asked, and none after.
type roomOnce struct {
	queue.EventQueue
	asked atomic.Int64
}

func (q *roomOnce) TakesNew(context.Context, string, string) (bool, error) {
	return q.asked.Add(1) == 1, nil
}

// A MESSAGE LEFT TO THE DISPATCHER HOLDS BACK THE LATER ONES FOR ITS PARTICIPANT: the inbox fills up
// between the two, and the seat would leave the meet over the later one with the first still to run.
//
// Mutation: hold nothing back behind it.
func TestAMessageLeftToTheDispatcherHoldsBackALaterOne(t *testing.T) {
	t.Parallel()
	q := newMutedRig(t, unreadQueues["memory"](t))
	q.nodeHoldsSwe(t)
	m := q.in[0]
	if _, ok, err := q.store.DecideEnding(t.Context(), "run-1", sandbox.Decision{
		License: sandbox.License{WhileIn: sandbox.Active, Launch: sandbox.EveryLaunch}}); err != nil || !ok {
		t.Fatalf("DecideEnding = %v, %v", ok, err)
	}
	q.holdsInbox(t)
	q.says(t, m, 1, "look at the canary")
	q.says(t, m, 2, "and at the notes")
	room := &roomOnce{EventQueue: q.q}
	q.e.backends.Queue = room
	q.e.routeSeat(t.Context(), "swe", q.subject, q.group, q.e.seatRoute("swe"))
	now, err := q.e.meets.Get(t.Context(), m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if p, _ := now.Participant("swe"); p.State == meet.StateLeft || room.asked.Load() == 0 {
		t.Errorf("swe is %+v after %d questions for room, want it in the meet for its first message", p, room.asked.Load())
	}
}

// A MESSAGE LEFT TO THE DISPATCHER HOLDS BACK NO OTHER PARTICIPANT'S: one for the seat's own place in
// the meet, whose run is gone, waits for a turn, while the run called into it beside waits there for
// the next, and nobody but the router may read the inbox to it.
//
// Mutation: hold back the whole meet.
func TestAMessageLeftToTheDispatcherHoldsBackNoOtherParticipant(t *testing.T) {
	t.Parallel()
	r, _ := inboxMeetRigOf(t, newRouterRig(t), 2)
	now := time.Now().UTC()
	m, _, err := meet.Open(uuid.New(), meet.Call{Caller: meet.Caller{Seat: "swe", TurnID: "swe-caller"},
		Summary: "the release plan"}, []meet.Participant{{Seat: "swe", Run: "run-1", State: meet.StateCalled},
		{Seat: "lead", State: meet.StateCalled}}, now)
	if err == nil {
		m, _, err = m.Join("swe/run-1", meet.HowRun, mustRow(t, r.store, "run-1").LaunchID, "run-1", now)
	}
	err = errors.Join(err, r.e.meets.Create(t.Context(), m))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.store.FileWake(t.Context(), "run-1", sandbox.WakeFiling{Launch: r.job, Room: sandbox.RoomMeet,
		Wake: sandbox.SealedWake{ID: "joins", Sealed: []byte("sealed"), Units: 1},
		Meet: sandbox.MeetMove{ID: m.ID, Join: true}}); err != nil {
		t.Fatal(err)
	}
	r.parksIn(t, "run-1", m)
	r.tells(t, "swe", m.Message(1, "lead", "", nil, "what is left of it?", true, ""))
	r.tells(t, "swe/run-1", m.Message(2, "lead", "", nil, "the API is ready", true, ""))
	r.e.routeSeat(t.Context(), "swe", r.subject, r.group, r.e.seatRoute("swe"))
	if !r.carried(t, "run-1") {
		t.Errorf("the run was not carried on by the message for it: %+v", mustRow(t, r.store, "run-1").MeetWait)
	}
}
