package engine

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/agent/ledger/ledgerstore"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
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

// errSilent is what a part of the fleet that doesn't answer says.
var errSilent = errors.New("it did not answer")

// silentRuns, silentLedger and silentInbox are the parts a router's read asks, each
// silent while the part it is asked for is the one that is.
type (
	silentRuns struct {
		sandbox.PendingStore
		part *atomic.Value
	}
	silentLedger struct {
		ledgerstore.Completions
		part *atomic.Value
	}
	silentInbox struct {
		queue.EventQueue
		part *atomic.Value
	}
)

const (
	partRuns   = "the listing of the seat's runs"
	partInbox  = "the inbox"
	partLog    = "a run's log"
	partLedger = "what runs gave back"
	partRecord = "the run's record"
)

func (s silentRuns) ListActiveForSeat(ctx context.Context, handle string) ([]sandbox.PendingRun, error) {
	if s.part.Load() == partRuns {
		return nil, errSilent
	}
	return s.PendingStore.ListActiveForSeat(ctx, handle)
}

func (s silentRuns) TurnLog(ctx context.Context, run sandbox.PendingRun) (sandbox.BridgeLog, error) {
	if s.part.Load() == partLog {
		return sandbox.BridgeLog{}, errSilent
	}
	return s.PendingStore.TurnLog(ctx, run)
}

func (s silentRuns) FileWake(ctx context.Context, turn string, w sandbox.WakeFiling) (sandbox.RunNote, error) {
	if s.part.Load() == partRecord {
		return sandbox.RunNote{}, errSilent
	}
	return s.PendingStore.FileWake(ctx, turn, w)
}

func (s silentLedger) WorkedBy(ctx context.Context, handle string, keys []string) (map[string]string, error) {
	if s.part.Load() == partLedger {
		return nil, errSilent
	}
	return s.Completions.WorkedBy(ctx, handle, keys)
}

func (s silentInbox) Backlog(ctx context.Context, topic, group string, limit int) ([]*events.Event, error) {
	if s.part.Load() == partInbox {
		return nil, errSilent
	}
	return s.EventQueue.Backlog(ctx, topic, group, limit)
}

// silence has every part of r a router's read asks silent while the returned value
// names it.
func (r *routerRig) silence() *atomic.Value {
	part := &atomic.Value{}
	part.Store("")
	r.e.backends.Queue = silentInbox{r.q, part}
	r.runs.store = silentRuns{r.runs.store, part}
	r.runs.completions = silentLedger{r.runs.completions, part}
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

// A LETTER WHOSE READ FAILED IS READ AGAIN WITHIN SECONDS, whichever part of the read
// didn't answer: its router is nudged for it once, and the backstop is minutes away.
//
// Mutations: call a read that any one of the parts failed a good one, and that part's
// case goes red; leave a failed read to the backstop, and all do.
func TestALetterWhoseReadFailedIsReadAgainWithinSeconds(t *testing.T) {
	t.Parallel()
	for _, silent := range []string{partRuns, partInbox, partLog, partLedger, partRecord} {
		t.Run(silent, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRouterRig(t)
				part := r.silence()
				defer r.route(t)()
				synctest.Wait()
				part.Store(silent)
				r.post(t, "lead", "chat:C1", "and fix the logo", 7)
				synctest.Wait()
				part.Store("")
				if got := r.filed(t); len(got) != 0 {
					t.Fatalf("with %s silent the run holds %v, want nothing", silent, got)
				}
				time.Sleep(routeRetryBase + routeRetryBase/5)
				synctest.Wait()
				if got := r.filed(t); len(got) != 1 {
					t.Errorf("seconds after %s was silent the run holds %v, want the letter", silent, got)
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
	at   []time.Time
}

func (f *failingReads) Backlog(ctx context.Context, topic, group string, limit int) ([]*events.Event, error) {
	f.at = append(f.at, time.Now())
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
		// apart checks how long the router waited between its reads since the last one
		// that was checked, after a time in which it has made as many as want.
		apart := func(when string, after time.Duration, want ...time.Duration) {
			t.Helper()
			time.Sleep(after)
			synctest.Wait()
			var got []time.Duration
			for i, at := range reads.at[1:] {
				got = append(got, at.Sub(reads.at[i]))
			}
			if !slices.EqualFunc(got, want, func(got, want time.Duration) bool {
				return got >= want-want/5 && got <= min(want+want/5, routeBackstop)
			}) {
				t.Errorf("%s the router's reads are %v apart, want about %v", when, got, want)
			}
			reads.at = nil
		}
		apart("from the first failed one on", 310*time.Second, 5*time.Second, 10*time.Second, 20*time.Second,
			40*time.Second, 80*time.Second, routeBackstop)
		r.post(t, "lead", "chat:C1", "and fix the logo", 7)
		apart("after a nudge", 20*time.Second, 5*time.Second, 10*time.Second)
		reads.down.Store(false)
		time.Sleep(30 * time.Second)
		synctest.Wait()
		if len(reads.at) != 1 {
			t.Fatalf("%d reads in the half minute after they work again, want 1", len(reads.at))
		}
		reads.at = nil
		reads.down.Store(true)
		for len(reads.at) == 0 {
			time.Sleep(time.Second)
			synctest.Wait()
		}
		apart("after one that worked", 20*time.Second, 5*time.Second, 10*time.Second)
	})
}
