package engine

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/statelog"
)

// HOW LONG THIS NODE HAS BEEN UNABLE TO READ THE TRIM FLOOR, for
// `floor_unknown`, which fires on an age. A health read has no memory and fails
// whole on an unreadable floor, so the age is this node's own observation on
// the alarm heartbeat (first failing beat to latest), in memory because it is a
// fact about this node alone.
//
// A read is the read path's own two steps: each domain's floor by its own key
// ([readFloorsOf]), then [floorFor] at its applier's generation, as the write
// fence and the readiness gate read it, so the alarm names which failed. Never a
// listing of the register: that is an index and a pass, either of which can fail under
// load with every key readable. The keys are read at once: one round trip per beat.

// floorSubject is one domain the watch asks about, at the generation its
// applier is on and of the stream created at created.
type floorSubject struct {
	domain     statelog.Domain
	generation uint32
	created    time.Time
}

// floorWatch is how long each domain's floor has been unreadable on this node.
type floorWatch struct {
	// floors reads the published floor of each domain named, each by its
	// key ([readFloorsOf]). Nil observes nothing, which is a node with no
	// fleet store — and one with nothing to read either.
	floors func(ctx context.Context, domains []string) publishedFloors

	mu sync.Mutex
	// first is when each domain's floor was first found unreadable, and
	// cause what the latest read said; both are dropped the moment a read
	// succeeds, so an outage that ends and a later one start two clocks.
	first map[string]time.Time
	cause map[string]error
	// at is the latest observation.
	at time.Time
}

// newFloorWatch is a watch over the published floors as floors reads them.
func newFloorWatch(floors func(ctx context.Context, domains []string) publishedFloors) *floorWatch {
	return &floorWatch{floors: floors, first: map[string]time.Time{},
		cause: map[string]error{}}
}

// observe takes one look at every domain's floor at now. A read that failed
// because the beat's own ctx ended starts no clock and clears none: it says
// nothing about coordination. It answers what it read, and false for no look.
func (w *floorWatch) observe(ctx context.Context, now time.Time, subjects []floorSubject) (publishedFloors, bool) {
	if w == nil || w.floors == nil {
		return publishedFloors{}, false
	}
	domains := make([]string, 0, len(subjects))
	for _, s := range subjects {
		domains = append(domains, s.domain.Name())
	}
	read := w.floors(ctx, domains)
	if read.unread() != nil && ctx.Err() != nil {
		return publishedFloors{}, false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	seen := make(map[string]bool, len(subjects))
	for _, s := range subjects {
		name := s.domain.Name()
		seen[name] = true
		// The read path's own error ([publishedFloors.floor]), so the cause
		// names the key or the generation rather than a bare transport error.
		_, err := read.floor(s.domain, s.generation, s.created)
		if err == nil {
			delete(w.first, name)
			delete(w.cause, name)
			continue
		}
		if _, known := w.first[name]; !known {
			w.first[name] = now
		}
		w.cause[name] = err
	}
	// A DOMAIN THIS NODE NO LONGER RUNS has no floor to be unable to read.
	for domain := range w.first {
		if !seen[domain] {
			delete(w.first, domain)
			delete(w.cause, domain)
		}
	}
	w.at = now
	return read, true
}

// unread is the latest observation of one domain's floor: how long it has been
// unreadable and what its latest read said, both zero while it is readable. Per
// domain: a read refuses on its own log's floor, and each is raised and cleared alone.
//
// ONE CAUSE, ONE ALARM: a floor at a later generation of a log passed says a peer
// re-anchored is `log_stopped`'s to judge, raised or held off while that peer's snapshot
// comes ([statelog.Runner.Judged]). A key that cannot be read is a fault of its own.
//
// Measured to the latest observation, never to now: a report between beats
// would otherwise show an alarm the gauge set at the beat does not.
func (w *floorWatch) unread(domain string, passed bool) (time.Duration, string) {
	if w == nil {
		return 0, ""
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	first, unreadable := w.first[domain]
	if !unreadable {
		return 0, ""
	}
	cause := w.cause[domain]
	if _, ahead := errors.AsType[*floorAheadError](cause); ahead && passed {
		return 0, ""
	}
	if errors.Is(cause, coord.ErrFloorUnreadable) {
		return w.at.Sub(first), fmt.Sprintf("Trim row %s can't be read as %s's. The trim replaces it on its next run. "+
			"If this lasts, no node can run the trim, or a node in a later generation of the log keeps it from that: see "+
			"\"An unreadable trim floor\" in docs/guides/retention.md", coord.FloorKey(domain), domain)
	}
	return w.at.Sub(first), cause.Error()
}

// damaged reports whether the latest observation found a row that is there and can't be read as its log's floor, which
// a trim writes anew ([retention.heartbeat]).
func (w *floorWatch) damaged() bool {
	if w == nil {
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, cause := range w.cause {
		if errors.Is(cause, coord.ErrFloorUnreadable) {
			return true
		}
	}
	return false
}
