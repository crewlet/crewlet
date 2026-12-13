package engine

import (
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
	return func() fleettime.Started {
		at, measured := clock.StartedMeasured()
		if !measured && rec != nil {
			rec.Add(metrics.EventInstantsUnmeasured, 1, nil)
		}
		return at
	}
}
