package livestate

import (
	"time"

	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/seat"
)

// endedRunHorizon is how long a run's ending is remembered, from the instant
// the projection applied it, so that a repeat changes nothing, its feed row
// included. The broker collapses a repeat inside its window
// ([queue.EventRepeatWindow]); one past it comes from a holder that took the
// run's row over from a node that announced the ending and stopped before
// deleting the row, which waits out that node's seat lease (leaseTTL:
// [seat.SeatLeaseTTL] unless Tier A's coordination.lease_ttl_seconds sets the
// fleet's) and then publishes within the publish retry budget, which the
// repeat window bounds. An owed ending's retry can come later still: it moves
// nothing either, an ending moving only its own launch (the package doc's
// LAUNCHES), and lists its row again only if the feed no longer holds it.
func endedRunHorizon(leaseTTL time.Duration) time.Duration {
	if leaseTTL <= 0 {
		leaseTTL = seat.SeatLeaseTTL
	}
	return leaseTTL + queue.EventRepeatWindow
}

// expiringSet is a set of keys each held for a fixed horizon from the instant
// it was put: the marks a repeat can follow for a time the producer bounds,
// and no longer. Unlike [boundedSet] no count evicts a key, so a burst of
// endings cannot push out a mark a repeat is still due for.
type expiringSet struct {
	horizon time.Duration
	at      map[string]time.Time
	order   []string
}

func newExpiringSet(horizon time.Duration) *expiringSet {
	return &expiringSet{horizon: horizon, at: map[string]time.Time{}}
}

// put records key as of now, first forgetting every key past its horizon.
// Re-putting a key keeps its first instant: the repeat it guards against is
// of that ending.
func (e *expiringSet) put(key string, now time.Time) {
	e.evict(now)
	if _, seen := e.at[key]; seen {
		return
	}
	e.at[key] = now
	e.order = append(e.order, key)
}

// has reports whether key was put within the horizon of now, its bound
// included.
func (e *expiringSet) has(key string, now time.Time) bool {
	at, ok := e.at[key]
	return ok && now.Sub(at) <= e.horizon
}

// evict forgets the keys past their horizon, oldest first: put order is
// instant order on one clock, so the first key still held ends the scan.
func (e *expiringSet) evict(now time.Time) {
	for len(e.order) > 0 {
		oldest := e.order[0]
		if now.Sub(e.at[oldest]) <= e.horizon {
			return
		}
		delete(e.at, oldest)
		e.order = e.order[1:]
	}
}

// expiringIDs is a set of keys each held until its own instant, for marks whose
// horizon differs per key. A lookup checks the key's instant, so a key held
// longer than the one put before it delays only its neighbours' eviction.
type expiringIDs struct {
	until map[string]time.Time
	order []string
}

func newExpiringIDs() *expiringIDs {
	return &expiringIDs{until: map[string]time.Time{}}
}

// put holds key until the later of its held instant and until.
func (e *expiringIDs) put(key string, until time.Time) {
	held, seen := e.until[key]
	if !seen {
		e.order = append(e.order, key)
	}
	if !seen || until.After(held) {
		e.until[key] = until
	}
}

// has reports whether key is held at now.
func (e *expiringIDs) has(key string, now time.Time) bool {
	until, ok := e.until[key]
	return ok && now.Before(until)
}

// evict forgets the keys at the front whose instant now has reached.
func (e *expiringIDs) evict(now time.Time) {
	for len(e.order) > 0 {
		oldest := e.order[0]
		if now.Before(e.until[oldest]) {
			return
		}
		delete(e.until, oldest)
		e.order = e.order[1:]
	}
}
