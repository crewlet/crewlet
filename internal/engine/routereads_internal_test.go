package engine

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"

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
