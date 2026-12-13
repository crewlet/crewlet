package engine

import (
	"sync/atomic"
	"time"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
)

// newEventMint is THE ONE MINT of every event instant this node makes: the
// queue's stamp of an event that names none (queue.WithMint), and every
// instant a producer seals so a retry publishes the one value (ADR-0203, "An
// event's instant"). Started's latest edge over the wall clock, held to
// fleettime.WindowClockErr as the budget clock is ([Engine.budgetClock]), and
// NEVER WAITING: a publish blocked on a measure would stall every event.
// An instant minted with no measure is this node's own clock, off by at most
// its skew, and is counted (metrics.EventInstantsUnmeasured). now is the
// wall clock, time.Now outside a test.
func newEventMint(c *fleetClock, rec *metrics.Recorder, now func() time.Time) func() fleettime.Started {
	clock := c.clock(now).WithinAtMost(fleettime.WindowClockErr)
	// MONOTONIC ACROSS MEASURES: a measured instant is held at the latest one
	// minted before it, since a later measure (a shrunk within, a larger
	// offset) can put the edge earlier, and the queue orders a seat's events
	// by instant. Bounded: a measured stamp leads the fleet's time by at most
	// twice the within it was read with, 2*WindowClockErr under the cap above.
	// An unmeasured instant neither raises nor reads the floor: raised by a
	// clock an hour fast, it would pin every measured instant for that hour
	// (ADR-0203, "An event's instant").
	var last atomic.Pointer[fleettime.Started]
	return func() fleettime.Started {
		at, measured := clock.StartedMeasured()
		if !measured {
			if rec != nil {
				rec.Add(metrics.EventInstantsUnmeasured, 1, nil)
			}
			return at
		}
		for {
			held := last.Load()
			if held != nil && !at.After(*held) {
				return *held
			}
			if last.CompareAndSwap(held, &at) {
				return at
			}
		}
	}
}
