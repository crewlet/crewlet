package worklet

import (
	"time"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
)

// TrackerNow is the instant a tracker read is asked at: the earliest the
// fleet's time can be on c, held to iam.WindowClockErr, read once per pass.
// Every judgment a read makes of it is "has X passed" (an item's start, its
// due through dayStart, the stuck and quiet windows, the due grace), so the
// earliest edge never judges one early on a node whose clock runs ahead, and
// an "as of" it dates reads at most 2·WindowClockErr behind (ADR-0203). It
// crosses the estate as the op's own Now, so an older asker's raw clock still
// reads.
func TrackerNow(c fleettime.Clock) time.Time {
	return c.WithinAtMost(iam.WindowClockErr).DeadlinesPassedBy().UTC()
}
