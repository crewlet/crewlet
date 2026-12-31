package engine

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/ledger/ledgerstore"
	"github.com/crewlet/crewlet/internal/agent/phase"
	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/meet"
	"github.com/crewlet/crewlet/internal/node"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/seat/placement"
)

// slowReads is a broker whose reads of an inbox each wait for one to be let go.
type slowReads struct {
	queue.EventQueue
	underWay, read atomic.Int64
	letGo          chan struct{}
}

func (s *slowReads) Backlog(ctx context.Context, topic, group string, limit int) ([]*events.Event, error) {
	s.underWay.Add(1)
	defer s.underWay.Add(-1)
	<-s.letGo
	s.read.Add(1)
	return s.EventQueue.Backlog(ctx, topic, group, limit)
}

// A NODE'S ROUTERS READ A FEW INBOXES AT A TIME, however many are due at once: one whose
// link was down has every busy seat's read when it is back. The others wait for a place,
// and one whose seat is free again waits no longer.
//
// Mutations: read without a place, and all of them are under way at once; keep the place
// of a read that ended, and the later ones never come.
func TestTheRoutersReadAFewInboxesAtATime(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRouterRig(t)
		slow := &slowReads{EventQueue: r.q, letGo: make(chan struct{})}
		r.e.backends.Queue = slow
		const seats = routeReadsAtOnce + 9
		read := func(ctx context.Context) <-chan struct{} {
			done := make(chan struct{})
			go func() {
				defer close(done)
				r.e.routeSeat(ctx, "swe", r.subject, r.group, newSeatRoute())
			}()
			return done
		}
		for range seats {
			read(t.Context())
		}
		synctest.Wait()
		if got := slow.underWay.Load(); got != routeReadsAtOnce {
			t.Fatalf("%d of %d reads are under way at once, want %d", got, seats, routeReadsAtOnce)
		}
		gone, leave := context.WithCancel(t.Context())
		last := read(gone)
		synctest.Wait()
		leave()
		synctest.Wait()
		select {
		case <-last:
		default:
			t.Error("a router whose seat is free again still waits for its read")
		}
		for n := range int64(seats) {
			slow.letGo <- struct{}{}
			synctest.Wait()
			if got, want := slow.underWay.Load(), min(routeReadsAtOnce, seats-n-1); got != want {
				t.Fatalf("after %d reads %d are under way, want %d", n+1, got, want)
			}
		}
		if got := slow.read.Load(); got != seats {
			t.Errorf("%d inboxes were read, want each of %d", got, seats)
		}
	})
}

// A READ WAITS FOR ITS PLACE BEFORE IT LISTS ITS SEAT'S RUNS, with the seat's lock
// free: what the inbox holds is weighed against the runs of the moment it is read, and a
// dispatch of the seat doesn't wait out other seats' reads.
//
// Mutation: list the runs and then wait for the place, and the letter is filed on no
// run; take the lock first, and it isn't free.
func TestARouterWaitsForItsPlaceBeforeItListsTheSeatsRuns(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRouterRig(t)
		places, route := r.e.wakeRouters.readsAtOnce(), newSeatRoute()
		for range routeReadsAtOnce {
			places <- struct{}{}
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			r.e.routeSeat(t.Context(), "swe", r.subject, r.group, route)
		}()
		synctest.Wait()
		if !route.mu.TryLock() {
			t.Fatal("a read that waits for its place keeps its seat's lock")
		}
		route.mu.Unlock()
		r.startRun(t, "run-2", "chat:C2")
		r.post(t, "lead", "chat:C2", "and the footer", 7)
		<-places
		<-done
		if got := r.heldBy(t, "run-2"); got != 1 {
			t.Errorf("a run that began while the read waited holds %d of the 1 letter about its work", got)
		}
		if got := len(places); got != routeReadsAtOnce-1 {
			t.Errorf("%d places are taken after the read, want the other %d", got, routeReadsAtOnce-1)
		}
	})
}

// A READ THAT WAITS FOR ITS SEAT'S LOCK HOLDS NO PLACE: the others' reads go on while a
// dispatch decides that seat's mail, and it reads once that has.
//
// Mutation: wait for the lock with the place, and the other seats' reads end with
// their time.
func TestARouterThatWaitsForItsSeatHoldsNoPlace(t *testing.T) {
	t.Parallel()
	r := newRouterRig(t)
	read := &slowReads{EventQueue: r.q, letGo: make(chan struct{})}
	close(read.letGo)
	r.e.backends.Queue = read
	places, decided := r.e.wakeRouters.readsAtOnce(), newSeatRoute()
	for range routeReadsAtOnce - 1 {
		places <- struct{}{}
	}
	decided.mu.Lock()
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.e.routeSeat(t.Context(), "swe", r.subject, r.group, decided)
	}()
	const others = 500
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	for range others {
		r.e.routeSeat(ctx, "swe", r.subject, r.group, newSeatRoute())
	}
	if got := read.read.Load(); got != others {
		t.Errorf("%d inboxes were read beside the seat being decided, want each of %d", got, others)
	}
	decided.mu.Unlock()
	<-done
	if got := read.read.Load(); got != others+1 {
		t.Errorf("%d inboxes were read once the seat was decided, want its own too", got)
	}
}

// quietRuns, quietLedger, quietInbox and quietMeets are what a router's read asks, each
// silent while part names what it is asked for.
type (
	quietRuns struct {
		sandbox.PendingStore
		part *atomic.Value
	}
	quietLedger struct {
		ledgerstore.Completions
		part *atomic.Value
	}
	quietInbox struct {
		queue.EventQueue
		part *atomic.Value
	}
	quietMeets struct {
		coord.Meets
		part *atomic.Value
	}
)

const (
	partRuns   = "the listing of the seat's runs"
	partInbox  = "the inbox"
	partLog    = "a run's log"
	partLedger = "what runs gave back"
	partRecord = "the run's record"
	partAnswer = "the record of an answer"
	partMeet   = "a meet's record"
)

func (s quietRuns) ListActiveForSeat(ctx context.Context, handle string) ([]sandbox.PendingRun, error) {
	if s.part.Load() == partRuns {
		return nil, errSilent
	}
	return s.PendingStore.ListActiveForSeat(ctx, handle)
}

func (s quietRuns) TurnLog(ctx context.Context, run sandbox.PendingRun) (sandbox.BridgeLog, error) {
	if s.part.Load() == partLog {
		return sandbox.BridgeLog{}, errSilent
	}
	return s.PendingStore.TurnLog(ctx, run)
}

func (s quietRuns) FileWake(ctx context.Context, turn string, w sandbox.WakeFiling) (sandbox.RunNote, error) {
	if s.part.Load() == partRecord {
		return sandbox.RunNote{}, errSilent
	}
	return s.PendingStore.FileWake(ctx, turn, w)
}

func (s quietRuns) RecordAnswer(ctx context.Context, turn, launch string, answer sandbox.RecordedAnswer,
	fence sandbox.Fence) (sandbox.PendingRun, bool, error) {

	if s.part.Load() == partAnswer {
		return sandbox.PendingRun{}, false, errSilent
	}
	return s.PendingStore.RecordAnswer(ctx, turn, launch, answer, fence)
}

func (s quietLedger) WorkedBy(ctx context.Context, handle string, keys []string) (map[string]string, error) {
	if s.part.Load() == partLedger {
		return nil, errSilent
	}
	return s.Completions.WorkedBy(ctx, handle, keys)
}

func (s quietInbox) Backlog(ctx context.Context, topic, group string, limit int) ([]*events.Event, error) {
	if s.part.Load() == partInbox {
		return nil, errSilent
	}
	return s.EventQueue.Backlog(ctx, topic, group, limit)
}

func (s quietMeets) Meet(ctx context.Context, id uuid.UUID) (coord.Meet, bool, error) {
	if s.part.Load() == partMeet {
		return coord.Meet{}, false, errSilent
	}
	return s.Meets.Meet(ctx, id)
}

// silence has every part of r a router's read asks silent while the returned value
// names it.
func (r *routerRig) silence() *atomic.Value {
	part := &atomic.Value{}
	part.Store("")
	r.e.backends.Queue = quietInbox{r.q, part}
	r.runs.store = quietRuns{r.runs.store, part}
	r.runs.completions = quietLedger{r.runs.completions, part}
	r.e.meets = meet.NewStore(quietMeets{r.e.backends.Fleet, part})
	return part
}

// route starts swe's router and returns what ends it.
func (r *routerRig) route(t *testing.T) (end func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	router := &seatRouter{cancel: cancel, done: make(chan struct{}), nudge: make(chan struct{}, 1)}
	go r.e.runRouter(ctx, "swe", router, nil)
	return func() {
		cancel()
		<-router.done
	}
}

// nodeHoldsSwe gives r's engine a model and a node that holds swe, as whoever decides a
// meet's message is asked for. The node reads a queue of its own, never r's inbox.
func (r *routerRig) nodeHoldsSwe(t *testing.T) {
	t.Helper()
	ctx := t.Context()
	r.e.epoch.current.Store(&Company{Org: r.e.Company().Org, Models: &phase.Registry{}})
	swe := placedSeat(t, r.e, "swe")
	q := memory.New()
	if err := q.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = q.Stop(context.WithoutCancel(ctx)) })
	n, err := node.New(node.Config{
		Queue: q, Coord: coordmem.New(), NodeID: "node-a", Owner: "node-a:1",
		Seats: func() []placement.Seat { return []placement.Seat{swe} },
		Turn:  func(context.Context, string, []*events.Event) queue.Result { return queue.Ack() },
	})
	if err != nil {
		t.Fatal(err)
	}
	r.e.node = n
	if err := n.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { n.Stop(context.WithoutCancel(ctx)) })
	waitHeld(t, r.e, "swe")
}

// A LETTER WHOSE READ FAILED IS READ AGAIN WITHIN SECONDS, whichever part of the read
// didn't answer: its router is nudged for it once, and the backstop is minutes away. So
// is the answer to a question a held run put, and a meet's message to a run in it.
//
// Mutations: call a read that any one of the parts failed a good one, and that part's
// case goes red; leave a failed read to the backstop, and all do.
func TestALetterWhoseReadFailedIsReadAgainWithinSeconds(t *testing.T) {
	t.Parallel()
	// Each sends swe one letter, and says whether run-1 has it.
	type rig func(t *testing.T) (r *routerRig, part *atomic.Value, send func(), arrived func() bool)
	comment := func(t *testing.T) (*routerRig, *atomic.Value, func(), func() bool) {
		r := newRouterRig(t)
		return r, r.silence(), func() { r.post(t, "lead", "chat:C1", "and fix the logo", 7) },
			func() bool { return len(r.filed(t)) == 1 }
	}
	answer := func(t *testing.T) (*routerRig, *atomic.Value, func(), func() bool) {
		r := newRouterRig(t)
		part := r.silence()
		r.putHeldQuestion(t, r.runs.store)
		return r, part, func() { r.post(t, "lead", "chat:C1", "staging", 7) },
			func() bool { return mustRow(t, r.store, "run-1").Answer != nil }
	}
	said := func(t *testing.T) (*routerRig, *atomic.Value, func(), func() bool) {
		r, m, _ := fullMeetRig(t, false)
		r.nodeHoldsSwe(t)
		before := len(r.idsOn(t, "run-1"))
		return r, r.silence(), func() {
				r.tells(t, "swe", m.Message(2, "ops", "ops-turn", []string{"swe"}, "17:00 is fine", false, ""))
			},
			func() bool { return len(r.idsOn(t, "run-1")) == before+1 }
	}
	for _, tc := range []struct {
		name, silent string
		of           rig
	}{
		{"a comment", partRuns, comment},
		{"a comment", partInbox, comment},
		{"a comment", partLog, comment},
		{"a comment", partLedger, comment},
		{"a comment", partRecord, comment},
		{"an answer", partAnswer, answer},
		{"a meet's message", partMeet, said},
		{"a meet's message", partRecord, said},
	} {
		t.Run(tc.name+", "+tc.silent, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r, part, send, arrived := tc.of(t)
				defer r.route(t)()
				synctest.Wait()
				part.Store(tc.silent)
				send()
				synctest.Wait()
				part.Store("")
				if arrived() {
					t.Fatalf("%s arrived while %s was silent", tc.name, tc.silent)
				}
				time.Sleep(routeRetryBase + routeRetryBase/5)
				synctest.Wait()
				if !arrived() {
					t.Errorf("%s has not arrived seconds after %s was silent", tc.name, tc.silent)
				}
			})
		})
	}
}

// failingReads is a broker that notes when an inbox is read, and fails the read while
// down.
type failingReads struct {
	queue.EventQueue
	down atomic.Bool
	mu   sync.Mutex
	at   []time.Time
}

// since is when each read was made since the last call.
func (f *failingReads) since() []time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	at := f.at
	f.at = nil
	return at
}

func (f *failingReads) Backlog(ctx context.Context, topic, group string, limit int) ([]*events.Event, error) {
	f.mu.Lock()
	f.at = append(f.at, time.Now())
	f.mu.Unlock()
	if f.down.Load() {
		return nil, errSilent
	}
	return f.EventQueue.Backlog(ctx, topic, group, limit)
}

// READS THAT KEEP FAILING ARE MADE EVER MORE RARELY, NEVER MORE RARELY THAN THE
// BACKSTOP, each wait spread a fifth either way; a nudge and a read that worked begin
// again at the first wait.
//
// Mutations: wait the first wait each time, or count on after a nudge or a good read,
// and a wait is off.
func TestARoutersFailedReadsAreMadeEverMoreRarely(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRouterRig(t)
		reads := &failingReads{EventQueue: r.q}
		r.e.backends.Queue = reads
		reads.down.Store(true)
		defer r.route(t)()
		// apart checks how long the router waited between its reads, which are before and
		// those made in the time after.
		apart := func(when string, before []time.Time, after time.Duration, want ...time.Duration) {
			t.Helper()
			time.Sleep(after)
			synctest.Wait()
			at := slices.Concat(before, reads.since())
			var got []time.Duration
			for i := range at[1:] {
				got = append(got, at[i+1].Sub(at[i]))
			}
			if !slices.EqualFunc(got, want, func(got, want time.Duration) bool {
				return got >= want-want/5 && got <= min(want+want/5, routeBackstop)
			}) {
				t.Errorf("%s the router's reads are %v apart, want about %v", when, got, want)
			}
		}
		apart("from the first failed one on", nil, 310*time.Second, 5*time.Second, 10*time.Second, 20*time.Second,
			40*time.Second, 80*time.Second, routeBackstop)
		r.post(t, "lead", "chat:C1", "and fix the logo", 7)
		apart("after a nudge", nil, 20*time.Second, 5*time.Second, 10*time.Second)
		reads.down.Store(false)
		time.Sleep(30 * time.Second)
		synctest.Wait()
		if got := len(reads.since()); got != 1 {
			t.Fatalf("%d reads in the half minute after they work again, want 1", got)
		}
		reads.down.Store(true)
		var first []time.Time
		for len(first) == 0 {
			time.Sleep(time.Second)
			synctest.Wait()
			first = reads.since()
		}
		apart("after one that worked", first, 20*time.Second, 5*time.Second, 10*time.Second)
	})
}
