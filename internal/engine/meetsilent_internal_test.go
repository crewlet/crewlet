package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/inbox"
	"github.com/crewlet/crewlet/internal/agent/ledger/ledgerstore"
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
	// purged has no record there.
	purged bool
	// once has a quiet record answer from its second read on.
	once bool
}

func (s *mutedMeets) Meet(ctx context.Context, id uuid.UUID) (coord.Meet, bool, error) {
	s.mu.Lock()
	quiet, garbled, purged := s.quiet[id], s.garbled, s.purged
	if s.once {
		delete(s.quiet, id)
	}
	s.mu.Unlock()
	if garbled {
		return coord.Meet{}, false, fmt.Errorf("%w: %w", coord.ErrUnavailable, coord.ErrMeetUnreadable)
	}
	if purged {
		return coord.Meet{}, false, nil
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

// purge has no record there any more.
func (s *mutedMeets) purge() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.purged = true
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

// mutedRig is swe's run-1 joined in three meets ops called, its inbox dispatched, whose
// records go quiet and whose coordinator's alarms the case fires.
type mutedRig struct {
	*routerRig
	meets *mutedMeets
	in    [3]meet.Meet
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
	besideRigOf(t, q.routerRig, 2, func(r *routerRig, o *sandbox.CoordinatorOptions) {
		o.After, o.MailBack = q.looks.after, r.e.nudgeRouter
	})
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

// THE SEAT'S ROUTER KEEPS THAT ORDER TOO, off an inbox that is held: what waits aside is in no
// read of it, so the router sees the later message alone. Nor does it decide that one while the
// first is on its way back, which the read then misses; and once both are there, the run is
// handed them in their order.
//
// Mutations, each red: decide the later message by itself; ask what waits after the read alone;
// or count the first as back from its answer on.
func TestTheRouterKeepsALaterMessageOfAWaitingMeetBehindIt(t *testing.T) {
	t.Parallel()
	q := newMutedRig(t, unreadQueues["memory"](t))
	q.nodeHoldsSwe(t)
	m := q.in[0]
	reads := &answersLate{parkQueue: q.q}
	q.e.backends.Queue = reads
	q.meets.only(m.ID)
	subscribeBeside(t, q.routerRig, q.routes)
	first := q.says(t, m, 1, "stop the canary")
	q.waits(t)
	q.holdsInbox(t)
	q.meets.only()
	second := q.says(t, m, 2, "start it again")
	route := func() {
		t.Helper()
		q.e.routeSeat(t.Context(), "swe", q.subject, q.group, q.e.seatRoute("swe"))
	}
	if route(); q.hears(t, second) {
		t.Fatal("the run was handed the second message with the first still waiting")
	}
	// HANDED BACK AS THE ROUTER READS: its read was made before, its decision after.
	reads.then = func() { q.looks.fire(t) }
	if route(); q.hears(t, second) && !q.hears(t, first) {
		t.Fatal("the run was handed the second message, the first back on the inbox since the read")
	}
	route()
	ids := q.idsOn(t, "run-1")
	if i, j := slices.Index(ids, first.ID.String()), slices.Index(ids, second.ID.String()); i < 0 || j < i {
		t.Errorf("the run was handed %v, want %s and then %s", ids, first.ID, second.ID)
	}
}

// A MEET IS HEARD IN ORDER WITH ITS SEAT'S ROUTER AT WORK, woken by each letter as the
// dispatcher is: a message waits aside, the store answers again, the next comes, and the look
// hands the first back while the router decides what it read. Below the cap the dispatcher
// reads the same inbox, at it the router alone.
//
// Mutation: have the router decide the later message by itself, and the run hears it first.
func TestAMeetIsHeardInOrderWithItsSeatsRouterAtWork(t *testing.T) {
	t.Parallel()
	for backend, open := range unreadQueues {
		for _, full := range []bool{false, true} {
			t.Run(backend+"/at the cap "+strconv.FormatBool(full), func(t *testing.T) {
				t.Parallel()
				q := newMutedRig(t, open(t))
				q.nodeHoldsSwe(t)
				m := q.in[0]
				reads := &seenReads{parkQueue: q.q}
				q.e.backends.Queue = reads
				q.meets.only(m.ID)
				subscribeBeside(t, q.routerRig, q.routes)
				first := q.says(t, m, 1, "stop the canary")
				waitFor(t, "the first message to wait", func() bool { return q.asides.Load() == 1 })
				if full {
					q.startRun(t, "run-2", "chat:C7")
					q.recount(t, "run-2")
				}
				end := q.routed(t)
				defer end()
				q.meets.only()
				second := q.says(t, m, 2, "start it again")
				waitFor(t, "the second message to be read, or to wait too", func() bool {
					return reads.saw(second) || q.asides.Load() > 1
				})
				q.looks.fire(t)
				eventually(t, "both messages to reach the run", func() bool { return q.hears(t, first) && q.hears(t, second) })
				ids := q.idsOn(t, "run-1")
				if slices.Index(ids, first.ID.String()) > slices.Index(ids, second.ID.String()) {
					t.Errorf("the run was handed %v, want %s before %s", ids, first.ID, second.ID)
				}
			})
		}
	}
}

// seenReads is a queue that notes which letters its backlogs held.
type seenReads struct {
	parkQueue
	mu   sync.Mutex
	held map[uuid.UUID]bool
	made int
}

func (q *seenReads) Backlog(ctx context.Context, topic, group string, limit int) ([]*events.Event, error) {
	mail, err := q.parkQueue.Backlog(ctx, topic, group, limit)
	q.mu.Lock()
	defer q.mu.Unlock()
	q.made++
	if q.held == nil {
		q.held = map[uuid.UUID]bool{}
	}
	for _, ev := range mail {
		q.held[ev.ID] = true
	}
	return mail, err
}

func (q *seenReads) saw(ev *events.Event) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.held[ev.ID]
}

// A MEET'S WAIT NEVER GOES ROUND WITH THE SEAT'S ROUTER, which a hand-back wakes: over a minute the
// router reads at its own pace while the store says nothing, and where it answers and only the
// write is refused, each look's hand-back wakes it once a meet, and the looks still grow apart.
//
// Mutations, each red: wake the router at each look, whatever it was answered; or begin the looks'
// growth anew at each.
func TestASilentMeetAndItsSeatsRouterDoNotWakeEachOther(t *testing.T) {
	t.Parallel()
	for _, silent := range []string{partMeet, partRecord} {
		for _, meets := range []int{1, 3} {
			t.Run(silent+" silent for "+strconv.Itoa(meets), func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					q := newMutedRig(t, unreadQueues["memory"](t))
					q.nodeHoldsSwe(t)
					q.looks.clock = func(wait time.Duration, run func()) func() bool {
						return time.AfterFunc(wait, run).Stop
					}
					part, reads := q.silence(), &seenReads{parkQueue: q.q}
					q.e.backends.Queue = reads
					subscribeBeside(t, q.routerRig, q.routes)
					defer q.routed(t)()
					part.Store(silent)
					var said []*events.Event
					for _, m := range q.in[:meets] {
						said = append(said, q.says(t, m, 1, "look at the canary"))
					}
					synctest.Wait()
					if got := q.asides.Load(); got != int64(meets) {
						t.Fatalf("premise: %d messages wait, want %d", got, meets)
					}
					before, looked := reads.count(), q.looks.count()
					time.Sleep(time.Minute)
					synctest.Wait()
					read, looks := reads.count()-before, q.looks.count()-looked
					// ONE A BACKSTOP, and where the looks hand back one a meet too, each of which
					// may be tried again as a failed read is.
					most := int(time.Minute/routeMeetBackstop) + 1
					if silent == partRecord {
						most = looks*meets + int(time.Minute/(routeRetryBase-routeRetryBase/5))
					}
					if looks < 4 || looks > 8 || read > most {
						t.Errorf("over a minute the router read %d times and %d looks were armed, want at most %d "+
							"reads and four to eight looks", read, looks, most)
					}
					part.Store("")
					time.Sleep(time.Minute)
					synctest.Wait()
					for _, ev := range said {
						if !q.hears(t, ev) {
							t.Errorf("the run has not heard %s a minute after the store was back", ev.ID)
						}
					}
				})
			})
		}
	}
}

// count is how often the inbox was read.
func (q *seenReads) count() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.made
}

// HOWEVER THE OLDER MESSAGE'S WAIT ENDS, THE LATER ONE GOES ON, on a held inbox too, which the
// router alone reads: the older is handed back, at once or after the queue refused it; is
// nowhere any more, retired meanwhile; its meet closes or is purged; or the seat is let go.
//
// Mutation: keep a meet waiting once its mail was handed back, and no later message goes on.
func TestALaterMessageGoesOnHoweverTheWaitBeforeItEnds(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		ends func(*testing.T, *mutedRig, *answersLate)
		// both is that the run hears the two, in their order.
		both bool
	}{
		"handed back": {ends: func(*testing.T, *mutedRig, *answersLate) {}, both: true},
		"handed back once the queue takes it": {
			ends: func(_ *testing.T, _ *mutedRig, q *answersLate) { q.refuses = 2 }, both: true},
		"nowhere any more": {ends: func(_ *testing.T, _ *mutedRig, q *answersLate) { q.lost = true }},
		"its meet closed":  {ends: func(t *testing.T, q *mutedRig, _ *answersLate) { q.closes(t, q.in[0]) }},
		"its meet purged":  {ends: func(_ *testing.T, q *mutedRig, _ *answersLate) { q.meets.purge() }},
		"its seat let go": {ends: func(t *testing.T, q *mutedRig, _ *answersLate) {
			q.e.sandbox.Load().coordinator.ReleaseSeat("swe")
			if _, err := q.q.Detach(t.Context(), q.subject, q.group); err != nil {
				t.Errorf("Detach: %v", err)
			}
		}, both: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			q := newMutedRig(t, unreadQueues["memory"](t))
			q.nodeHoldsSwe(t)
			m := q.in[0]
			inbox := &answersLate{parkQueue: q.q}
			q.e.backends.Queue = inbox
			q.meets.only(m.ID)
			subscribeBeside(t, q.routerRig, q.routes)
			first := q.says(t, m, 1, "stop the canary")
			q.waits(t)
			q.holdsInbox(t)
			q.meets.only()
			second := q.says(t, m, 2, "start it again")
			route := func() {
				q.e.routeSeat(t.Context(), "swe", q.subject, q.group, q.e.seatRoute("swe"))
			}
			if route(); q.e.meetSettled(t.Context(), "swe", second) {
				t.Fatal("the second message was decided with the first still waiting")
			}
			tc.ends(t, q, inbox)
			for range 4 {
				q.looks.pass()
				route()
			}
			if !q.e.meetSettled(t.Context(), "swe", second) {
				t.Fatalf("the second message is still undecided, behind %v", q.e.waitingMeets("swe"))
			}
			ids := q.idsOn(t, "run-1")
			i, j := slices.Index(ids, first.ID.String()), slices.Index(ids, second.ID.String())
			if tc.both && (i < 0 || j < i) {
				t.Errorf("the run was handed %v, want %s and then %s", ids, first.ID, second.ID)
			}
		})
	}
}

// A RUN THAT ENDS WHILE ITS MEET IS SILENT TAKES NOTHING OF ITS ORDER ALONG: its record stands until
// its session is saved and it reads nothing more, so what waited for the meet is decided without it
// once the store answers, the older message first. With a slot free each starts a turn; with none the
// seat leaves the meet, and no message is left over.
//
// Mutations, each red: have the router decide the later message by itself; or give a message to a
// run whose end is decided.
func TestAMeetsMessagesKeepTheirOrderPastTheEndOfTheirRun(t *testing.T) {
	t.Parallel()
	for backend, open := range unreadQueues {
		for _, full := range []bool{false, true} {
			t.Run(backend+"/at the cap "+strconv.FormatBool(full), func(t *testing.T) {
				t.Parallel()
				q := newMutedRig(t, open(t))
				q.nodeHoldsSwe(t)
				m := q.in[0]
				worked := &orderWorked{Completions: q.e.runSteers.completions}
				q.e.runSteers.completions = worked
				q.meets.only(m.ID)
				ran := subscribeBeside(t, q.routerRig, q.routes)
				first := q.says(t, m, 1, "stop the canary")
				waitFor(t, "the first message to wait", func() bool { return q.asides.Load() == 1 })
				if _, ok, err := q.store.DecideEnding(t.Context(), "run-1", sandbox.Decision{
					License: sandbox.License{WhileIn: sandbox.Active, Launch: sandbox.EveryLaunch}}); err != nil || !ok {
					t.Fatalf("DecideEnding = %v, %v", ok, err)
				}
				if full {
					q.startRun(t, "run-2", "chat:C7")
					q.recount(t, "run-2")
				}
				q.meets.only()
				second := q.says(t, m, 2, "start it again")
				q.e.routeSeat(t.Context(), "swe", q.subject, q.group, q.e.seatRoute("swe"))
				if q.e.meetSettled(t.Context(), "swe", second) || len(ran()) != 0 {
					t.Fatalf("turns ran on %v or the second message was settled, the first still waiting", ran())
				}
				end := q.routed(t)
				defer end()
				q.looks.fire(t)
				want := []string{first.ID.String(), second.ID.String()}
				if !full {
					waitFor(t, "a turn on each message", func() bool { return len(slices.Concat(ran()...)) >= len(want) })
					if got := slices.Concat(ran()...); !slices.Equal(got, want) {
						t.Errorf("turns ran on %v, want %v", got, want)
					}
				} else {
					waitFor(t, "both messages to be settled", func() bool {
						return q.e.meetSettled(t.Context(), "swe", first) && q.e.meetSettled(t.Context(), "swe", second)
					})
					if i, j := worked.at(first), worked.at(second); i > j {
						t.Error("the second message was settled before the first")
					}
				}
				if q.hears(t, first) || q.hears(t, second) {
					t.Error("a run whose end is decided was given a message it never reads")
				}
			})
		}
	}
}

// A SEAT WITH A SLOT FREE LEAVES NO MEET "AT CAPACITY", whoever reads the message first: its router,
// there for the run that holds the other slot and is in the meet no more, leaves it to the
// dispatcher, which starts the turn.
//
// Mutation: answer for a seat below its cap as for one at it, and the seat is out of the meet.
func TestARouterLeavesNoMeetForASeatWithASlotFree(t *testing.T) {
	t.Parallel()
	for _, full := range []bool{false, true} {
		t.Run("at the cap "+strconv.FormatBool(full), func(t *testing.T) {
			t.Parallel()
			q := newMutedRig(t, unreadQueues["memory"](t))
			q.nodeHoldsSwe(t)
			m := q.in[0]
			ran := subscribeBeside(t, q.routerRig, q.routes)
			if _, ok, err := q.store.DecideEnding(t.Context(), "run-1", sandbox.Decision{
				License: sandbox.License{WhileIn: sandbox.Active, Launch: sandbox.EveryLaunch}}); err != nil || !ok {
				t.Fatalf("DecideEnding = %v, %v", ok, err)
			}
			if full {
				q.startRun(t, "run-2", "chat:C7")
				q.recount(t, "run-2")
			}
			at := q.holdsInbox(t)
			said := q.says(t, m, 1, "look at the canary")
			read := q.e.routeSeat(t.Context(), "swe", q.subject, q.group, q.e.seatRoute("swe"))
			now, err := q.e.meets.Get(t.Context(), m.ID)
			if err != nil {
				t.Fatal(err)
			}
			if p, _ := now.Participant("swe"); read.failed || (p.State == meet.StateLeft) != full ||
				full && p.Reason != meet.ReasonAtCapacity {
				t.Fatalf("after the router's read (failed %t) swe is %+v, want it to have left at capacity: %t",
					read.failed, p, full)
			}
			if err := q.q.ResumeTopic(t.Context(), q.subject, q.group, at, "the case's"); err != nil {
				t.Fatal(err)
			}
			if !full {
				waitFor(t, "a turn on the message", func() bool {
					return slices.Equal(slices.Concat(ran()...), []string{said.ID.String()})
				})
			}
		})
	}
}

// orderWorked is a completion ledger that notes the order its keys were recorded in.
type orderWorked struct {
	ledgerstore.Completions
	mu   sync.Mutex
	keys []string
}

func (l *orderWorked) Record(ctx context.Context, handle, key, turnID string, at time.Time) error {
	l.mu.Lock()
	l.keys = append(l.keys, key)
	l.mu.Unlock()
	return l.Completions.Record(ctx, handle, key, turnID, at)
}

// at is the place ev was recorded at, -1 for never.
func (l *orderWorked) at(ev *events.Event) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.IndexFunc(l.keys, func(key string) bool { return slices.Contains(deliveryKeys(ev), key) })
}

// routed is [routerRig.route] with the router the engine's own, which it wakes.
func (q *mutedRig) routed(t *testing.T) (end func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	router := &seatRouter{cancel: cancel, done: make(chan struct{}), nudge: make(chan struct{}, 1)}
	q.e.wakeRouters.mu.Lock()
	q.e.wakeRouters.running = map[string]*seatRouter{"swe": router}
	q.e.wakeRouters.mu.Unlock()
	go q.e.runRouter(ctx, "swe", router, nil)
	return func() {
		cancel()
		<-router.done
	}
}

// holdsInbox holds swe's inbox, as its cap does: its router alone reads it then.
func (q *mutedRig) holdsInbox(t *testing.T) queue.Attachment {
	t.Helper()
	at, err := q.q.Attachment(t.Context(), q.subject, q.group)
	if err == nil {
		err = q.q.PauseTopic(t.Context(), q.subject, q.group, at, "the case's")
	}
	if err != nil {
		t.Fatalf("holding the inbox: %v", err)
	}
	return at
}

// answersLate is a queue whose next backlog is answered once then has run, that refuses so many
// hand-backs, and that has nothing left to hand back where lost.
type answersLate struct {
	parkQueue
	then    func()
	refuses int
	lost    bool
}

func (q *answersLate) Readmit(ctx context.Context, topic, group, key string, but ...uuid.UUID) (int, error) {
	if q.refuses > 0 {
		q.refuses--
		return 0, errors.New("the queue refused")
	}
	if q.lost {
		return 0, nil
	}
	return q.parkQueue.Readmit(ctx, topic, group, key, but...)
}

func (q *answersLate) Backlog(ctx context.Context, topic, group string, limit int) ([]*events.Event, error) {
	mail, err := q.parkQueue.Backlog(ctx, topic, group, limit)
	if then := q.then; then != nil {
		q.then = nil
		then()
	}
	return mail, err
}

// A RECORD THAT ANSWERS IN THE MIDDLE OF A READ turns no order round: the first message is left
// undecided, and the second of its meet with it. Another meet's is decided.
//
// Mutation: leave the first alone undecided, and the run hears the second before it.
func TestARecordThatAnswersMidReadKeepsItsMeetsOrder(t *testing.T) {
	t.Parallel()
	q := newMutedRig(t, unreadQueues["memory"](t))
	q.nodeHoldsSwe(t)
	listed := []sandbox.PendingRun{mustRow(t, q.store, "run-1")}
	said := func(m meet.Meet, seq int) *events.Event {
		return events.New(meetFor("swe", m.Message(seq, "ops", "ops-turn", nil, "go on", true, "")), events.TraceContext{})
	}
	first, second, other := said(q.in[0], 1), said(q.in[0], 2), said(q.in[1], 1)
	q.meets.only(q.in[0].ID)
	q.meets.once = true
	if _, answered := q.e.routeMeets(t.Context(), "swe", listed, []*events.Event{first, second, other},
		newRouteMemo()); answered {
		t.Error("the read counts as answered with a message undecided")
	}
	if q.hears(t, first) || q.hears(t, second) || !q.hears(t, other) {
		t.Errorf("the run was handed %v, want the other meet's %s alone", q.idsOn(t, "run-1"), other.ID)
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
