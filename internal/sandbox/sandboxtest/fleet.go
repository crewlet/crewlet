package sandboxtest

import (
	"time"

	"github.com/crewlet/crewlet/internal/fleettime"
)

// Fleet is the fleet's time over now, unmeasured, as a coordinator's or a
// waiter's Fleet option (sandbox.CoordinatorOptions.Fleet): the case's own
// clock drives every judgement on it, and nil is the wall clock.
func Fleet(now func() time.Time) func() fleettime.Clock {
	return func() fleettime.Clock { return fleettime.New(now, nil) }
}
