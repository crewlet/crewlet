package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/inbox"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/meet"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// mutedMeets is a fleet's meets, those named quiet unanswered.
type mutedMeets struct {
	coord.Meets
	mu    sync.Mutex
	quiet map[uuid.UUID]bool
	// garbled has every record there and not to be decoded.
	garbled bool
}

func (s *mutedMeets) Meet(ctx context.Context, id uuid.UUID) (coord.Meet, bool, error) {
	s.mu.Lock()
	quiet, garbled := s.quiet[id], s.garbled
	s.mu.Unlock()
	if garbled {
		return coord.Meet{}, false, fmt.Errorf("%w: %w", coord.ErrUnavailable, coord.ErrMeetUnreadable)
	}
	if quiet {
		return coord.Meet{}, false, errors.New("the fleet's store is unreachable")
	}
	return s.Meets.Meet(ctx, id)
}

// garble has every record undecodable.
func (s *mutedMeets) garble() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.garbled = true
}

// only has the meets named stay quiet, and every other answer.
func (s *mutedMeets) only(ids ...uuid.UUID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.quiet = map[uuid.UUID]bool{}
	for _, id := range ids {
		s.quiet[id] = true
	}
}

// mutedRig is swe's run-1 joined in two meets ops called, its inbox dispatched, whose
// records go quiet and whose coordinator's alarms the case fires.
type mutedRig struct {
	*routerRig
	meets *mutedMeets
	in    [2]meet.Meet
	looks *looks
	// asides counts the meets' messages the dispatch had wait.
	asides atomic.Int64
	// spent is the most deliveries one of them had spent as it was handed over.
	spent atomic.Int64
}

// routes is [routesMeets], counting.
func (q *mutedRig) routes(r *routerRig, d *Dispatcher) {
	routesMeets(r, d)
	decides := d.Meet
	d.Meet = func(ctx context.Context, seat string, evs []*events.Event, c inbox.Conditions,
		s inbox.Screening) (*sandbox.RoomClaim, queue.Result, bool) {

		if left, known := queue.DeliveriesLeft(ctx); known {
			q.spent.Store(max(q.spent.Load(), int64(unreadAttempts-1-left)))
		}
		room, result, decided := decides(ctx, seat, evs, c, s)
		if result.Outcome == queue.OutcomeAside {
			q.asides.Add(1)
		}
		return room, result, decided
	}
}

// left is how many of the seat's messages are not settled.
func (q *mutedRig) left(t *testing.T) int {
	t.Helper()
	w, err := q.q.Waiting(t.Context(), q.subject, q.group)
	if err != nil {
		t.Fatalf("Waiting: %v", err)
	}
	return w.Total()
}

func newMutedRig(t *testing.T, on parkQueue) *mutedRig {
	t.Helper()
	ctx := t.Context()
	q := &mutedRig{looks: &looks{}, routerRig: newRouterRigOn(t, on, "lead", "chat:C1")}
	besideRigOf(t, q.routerRig, 2, func(_ *routerRig, o *sandbox.CoordinatorOptions) { o.After = q.looks.after })
	chart := &org.Organization{Name: "Acme", Roles: []*org.Role{{Name: "SWE"}, {Name: "Ops"}}}
	q.e.epoch.current.Store(&Company{Org: chart})
	q.e.notify.registry = notify.NewRegistry(chart)
	q.meets = &mutedMeets{Meets: q.e.backends.Fleet}
	q.e.meets = meet.NewStore(q.meets)
	for i := range q.in {
		m, _, err := meet.Open(uuid.New(), meet.Call{Caller: meet.Caller{Seat: "ops", TurnID: "ops-turn"},
			Summary: "the canary"}, []meet.Participant{{Seat: "swe", State: meet.StateCalled}}, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if m, _, err = m.Join("swe", meet.HowRun, q.job, "run-1", time.Now()); err != nil {
			t.Fatal(err)
		}
		if err := q.e.meets.Create(ctx, m); err != nil {
			t.Fatal(err)
		}
		if _, err := q.store.FileWake(ctx, "run-1", sandbox.WakeFiling{Launch: q.job, Room: sandbox.RoomMeet,
			Wake: sandbox.SealedWake{ID: "joins-" + m.ID.String(), Sealed: []byte("sealed"), Units: 1},
			Meet: sandbox.MeetMove{ID: m.ID, Join: true}}); err != nil {
			t.Fatal(err)
		}
		q.in[i] = m
	}
	return q
}

// says has ops write in m to swe.
func (q *mutedRig) says(t *testing.T, m meet.Meet, seq int, words string) *events.Event {
	t.Helper()
	return q.tells(t, "swe", m.Message(seq, "ops", "ops-turn", nil, words, true, ""))
}

// givenUp is how many of the seat's messages were retired.
func (q *mutedRig) givenUp(t *testing.T) int {
	t.Helper()
	n := 0
	for _, failed := range []bool{false, true} {
		kept, err := q.q.DeadLettersOn(t.Context(), queue.RetiredTo(q.subject, q.group, failed))
		if err != nil {
			t.Fatalf("DeadLettersOn: %v", err)
		}
		n += len(kept)
	}
	return n
}

// waits waits for a look to be armed for the seat's mail, and fails where one of its
// messages was given up instead.
func (q *mutedRig) waits(t *testing.T) {
	t.Helper()
	waitFor(t, "the message to wait, or to be given up", func() bool {
		q.looks.mu.Lock()
		defer q.looks.mu.Unlock()
		return len(q.looks.armed) > 0 || q.givenUp(t) > 0
	})
	if n := q.givenUp(t); n > 0 {
		t.Fatalf("%d messages were given up while the meet's record did not answer, want them waiting", n)
	}
}

func (q *mutedRig) hears(t *testing.T, ev *events.Event) bool {
	t.Helper()
	return slices.Contains(q.idsOn(t, "run-1"), ev.ID.String())
}

// A MEET'S MESSAGE OUTLIVES AN HOUR IN WHICH THE MEET'S RECORD DOES NOT ANSWER, and is its
// run's once it does, in the order it was written and with no delivery spent. Given up, nothing
// offers it again.
//
// Mutation: NAK it, and it is given up.
func TestAMeetsMessageOutlivesItsSilentRecord(t *testing.T) {
	t.Parallel()
	for backend, open := range unreadQueues {
		t.Run(backend, func(t *testing.T) {
			t.Parallel()
			q := newMutedRig(t, open(t))
			q.meets.only(q.in[0].ID)
			subscribeBeside(t, q.routerRig, q.routes)
			first := q.says(t, q.in[0], 1, "look at the canary")
			q.waits(t)
			second := q.says(t, q.in[0], 2, "its error rate, I mean")
			for silence := time.Duration(0); silence < time.Hour; {
				silence += q.looks.fire(t)
				q.waits(t)
			}
			if q.hears(t, first) || q.hears(t, second) {
				t.Fatal("the premise: the run was handed a message of a meet nobody could read")
			}
			q.meets.only()
			q.looks.fire(t)
			waitFor(t, "both messages to reach the run", func() bool { return q.hears(t, first) && q.hears(t, second) })
			ids := q.idsOn(t, "run-1")
			if slices.Index(ids, first.ID.String()) > slices.Index(ids, second.ID.String()) {
				t.Errorf("the run was handed %v, want %s before %s", ids, first.ID, second.ID)
			}
			if n := q.spent.Load(); n != 0 {
				t.Errorf("a message had spent %d deliveries on the wait, want none", n)
			}
		})
	}
}

// A MEET THAT STAYS SILENT HOLDS UP NO OTHER'S MESSAGES: each look goes on from the meet the
// last one asked, so the other's are handed back by the second.
//
// Mutation: have each look ask for the same meet, and they never are.
func TestASilentMeetHoldsUpNoOthersMessages(t *testing.T) {
	t.Parallel()
	for backend, open := range unreadQueues {
		t.Run(backend, func(t *testing.T) {
			t.Parallel()
			q := newMutedRig(t, open(t))
			silent, other := q.in[0], q.in[1]
			q.meets.only(silent.ID, other.ID)
			subscribeBeside(t, q.routerRig, q.routes)
			stays := q.says(t, silent, 1, "look at the canary")
			q.waits(t)
			goes := q.says(t, other, 1, "and the release date")
			q.waits(t)
			q.meets.only(silent.ID)
			for range 2 {
				q.looks.fire(t)
				q.waits(t)
			}
			waitFor(t, "the message of the meet that answers to reach the run", func() bool { return q.hears(t, goes) })
			if q.hears(t, stays) {
				t.Error("the run was handed a message of the meet nobody could read")
			}
		})
	}
}

// A SILENT MEET STOPS NONE OF THE SEAT'S OTHER MAIL: what has nothing to do with it runs.
//
// Mutation: hold the inbox for it, as for runs that cannot be read.
func TestASilentMeetStopsNoOtherMail(t *testing.T) {
	t.Parallel()
	q := newMutedRig(t, unreadQueues["memory"](t))
	q.meets.only(q.in[0].ID)
	ran := subscribeBeside(t, q.routerRig, q.routes)
	q.says(t, q.in[0], 1, "look at the canary")
	q.waits(t)
	mail := q.post(t, "ceo", "chat:C2", "what is the build status", 10)
	waitFor(t, "the other message to run", func() bool {
		return slices.ContainsFunc(ran(), func(ids []string) bool { return slices.Contains(ids, mail.ID.String()) })
	})
}

// A RECORD THAT CANNOT BE READ IS NO SILENCE: its message is offered again within its
// deliveries and then kept with the seat's unhandled ones, which says so, as no waiting mends
// the record and nobody would hear of it.
//
// Mutation: wait for it as for a silent store, and it never is.
func TestAMeetsMessageWhoseRecordCannotBeReadIsGivenUp(t *testing.T) {
	t.Parallel()
	for backend, open := range unreadQueues {
		t.Run(backend, func(t *testing.T) {
			t.Parallel()
			q := newMutedRig(t, open(t))
			q.meets.garble()
			subscribeBeside(t, q.routerRig, q.routes)
			q.says(t, q.in[0], 1, "look at the canary")
			waitFor(t, "the message to be kept with the unhandled", func() bool { return q.givenUp(t) == 1 })
			if q.asides.Load() != 0 {
				t.Error("the message waited for a record that can't be read")
			}
		})
	}
}

// A MEET THAT CLOSED WHILE ITS MESSAGE WAITED, and one whose record is gone, leave nothing
// waiting: the run is handed the message its meet's record still names it for, and the other is
// settled.
//
// Mutation: take a record that is not there for a silence, and its message waits for good.
func TestAWaitingMessageIsDecidedOnWhatItsMeetBecame(t *testing.T) {
	t.Parallel()
	q := newMutedRig(t, unreadQueues["memory"](t))
	closed, gone := q.in[0], meet.Meet{ID: uuid.New()}
	q.meets.only(closed.ID, gone.ID)
	subscribeBeside(t, q.routerRig, q.routes)
	hers := q.says(t, closed, 1, "one last thing")
	q.waits(t)
	lost := q.says(t, gone, 1, "is anyone there?")
	waitFor(t, "both to wait", func() bool { return q.asides.Load() == 2 })
	q.meets.only()
	if _, err := q.e.meets.Update(t.Context(), closed.ID, func(m meet.Meet) (meet.Meet, error) {
		return closedBy(m, "ops")
	}); err != nil {
		t.Fatalf("closing the meet: %v", err)
	}
	q.looks.fire(t)
	waitFor(t, "the closed meet's message to reach the run", func() bool { return q.hears(t, hers) })
	waitFor(t, "nothing to wait", func() bool { return q.left(t) == 0 })
	if q.hears(t, lost) || q.givenUp(t) != 0 {
		t.Errorf("of a meet that is gone the run heard %v, and %d messages were given up", q.hears(t, lost), q.givenUp(t))
	}
}

// PAST WHAT AN INBOX KEEPS ASIDE IT TAKES NO NEW MAIL, AND THE WAIT ENDS ALL THE SAME: what ends
// it is the node's own look, never a delivery.
//
// Mutation: ask the store as a message arrives, and no look ever does.
func TestAFullListOfWaitingMessagesComesBackWithNoNewMail(t *testing.T) {
	t.Parallel()
	for backend, open := range unreadQueues {
		t.Run(backend, func(t *testing.T) {
			t.Parallel()
			q := newMutedRig(t, open(t))
			m := q.in[0]
			q.meets.only(m.ID)
			subscribeBeside(t, q.routerRig, q.routes)
			const many = queue.MaxAside + 1
			sent := make([]*events.Event, 0, many)
			for seq := range many {
				sent = append(sent, q.says(t, m, seq+1, "line"))
			}
			waitFor(t, "every message to wait", func() bool { return q.asides.Load() == many })
			q.meets.only()
			q.looks.fire(t)
			waitFor(t, "every message to be settled", func() bool {
				return !slices.ContainsFunc(sent, func(ev *events.Event) bool { return !q.e.meetSettled(t.Context(), "swe", ev) })
			})
			if n := q.givenUp(t); n != 0 {
				t.Errorf("%d messages were given up", n)
			}
		})
	}
}

// A LATER MESSAGE OF A MEET WAITS BEHIND ONE THAT DOES, though the record answers by then: decided
// as it came, it would reach the run first.
//
// Mutation: decide each message for itself, and the run hears the second before the first.
func TestALaterMessageOfAWaitingMeetStaysBehindIt(t *testing.T) {
	t.Parallel()
	q := newMutedRig(t, unreadQueues["memory"](t))
	m := q.in[0]
	q.meets.only(m.ID)
	subscribeBeside(t, q.routerRig, q.routes)
	first := q.says(t, m, 1, "stop the canary")
	q.waits(t)
	q.meets.only()
	second := q.says(t, m, 2, "start it again")
	waitFor(t, "the second message to wait or reach the run", func() bool {
		return q.asides.Load() == 2 || q.hears(t, second)
	})
	if q.hears(t, second) {
		t.Fatal("the run was handed the second message with the first still waiting")
	}
	q.looks.fire(t)
	waitFor(t, "both messages to reach the run", func() bool { return q.hears(t, first) && q.hears(t, second) })
	ids := q.idsOn(t, "run-1")
	if slices.Index(ids, first.ID.String()) > slices.Index(ids, second.ID.String()) {
		t.Errorf("the run was handed %v, want %s before %s", ids, first.ID, second.ID)
	}
}

// mutedRuns is a run store that lists no seat's runs while silent.
type mutedRuns struct {
	sandbox.PendingStore
	silent atomic.Bool
}

func (s *mutedRuns) ListActiveForSeat(ctx context.Context, handle string) ([]sandbox.PendingRun, error) {
	if s.silent.Load() {
		return nil, coord.ErrUnavailable
	}
	return s.PendingStore.ListActiveForSeat(ctx, handle)
}

// A LISTING THAT DOES NOT ANSWER HAS THE MESSAGE WAIT AS ITS RECORD DOES, and a record that answers
// does not end the wait by itself: handed back then, the message would only wait again.
//
// Mutations, each red: NAK it; ask at a look for the record alone.
func TestAMeetsMessageWaitsForTheSeatsListingToo(t *testing.T) {
	t.Parallel()
	q := newMutedRig(t, unreadQueues["memory"](t))
	runs := &mutedRuns{PendingStore: q.store}
	runs.silent.Store(true)
	q.runs.store = runs
	subscribeBeside(t, q.routerRig, q.routes)
	said := q.says(t, q.in[0], 1, "look at the canary")
	q.waits(t)
	waitFor(t, "the message to wait", func() bool { return q.asides.Load() == 1 })
	for range 5 {
		q.looks.fire(t)
	}
	if n := q.asides.Load(); n != 1 {
		t.Errorf("the message waited %d times over while the seat's runs were not listed, want once", n)
	}
	runs.silent.Store(false)
	q.looks.fire(t)
	waitFor(t, "the message to reach the run", func() bool { return q.hears(t, said) })
}
