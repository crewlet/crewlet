package engine

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/queue"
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
