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

// fleetAt is the fleet's time read at t, unmeasured.
func fleetAt(t time.Time) fleettime.Clock { return fleettime.New(func() time.Time { return t }, nil) }

// holdIn is a hold d from now on the wall clock, unmeasured, as the store under
// test judges one: a negative d is a hold already past.
func holdIn(d time.Duration) fleettime.Deadline { return Fleet(nil)().DeadlineIn(d) }
