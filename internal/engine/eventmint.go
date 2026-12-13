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
// its skew, and is counted (metrics.EventInstantsUnmeasured).
func newEventMint(c *fleetClock, rec *metrics.Recorder) func() fleettime.Started {
	clock := c.clock(time.Now).WithinAtMost(fleettime.WindowClockErr)
	return func() fleettime.Started {
		at, measured := clock.StartedMeasured()
		if !measured && rec != nil {
			rec.Add(metrics.EventInstantsUnmeasured, 1, nil)
		}
		return at
	}
}
