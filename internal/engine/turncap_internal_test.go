package engine

import (
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// turnBegan is the fleet's true time a case's turn begins at.
var turnBegan = time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)

// nodeAt is a node's clock running skew from the fleet's, its measure off by
// err and known within, when the fleet's true time is at.
func nodeAt(at time.Time, skew, err, within time.Duration) fleettime.Clock {
	return fleettime.New(func() time.Time { return at.Add(skew) },
		func() (time.Duration, time.Duration, bool) { return skew + err, within, true })
}

// A TURN'S CAP IS STAMPED ON THE FLEET'S TIME, NEVER EARLY: minted at the
// fleet's latest on whichever node began the turn, so no node that judges it
// ends it before cap of true time, and any ends it at most four caps late. A
// node behind the fleet mints the same instant a node ahead does.
//
// Mutation: mint on the node's raw clock, or at the fleet's earliest, and a
// case is red.
func TestATurnsCapIsStampedOnTheFleetsTimeNeverEarly(t *testing.T) {
	t.Parallel()
	const capSeconds = 1800
	for _, skew := range []time.Duration{40 * time.Minute, -3 * time.Minute, 0} {
		for _, within := range []time.Duration{fleettime.WindowClockErr, 500 * time.Millisecond} {
			for _, err := range []time.Duration{-within, 0, within} {
				deadline := wallClockDeadline(nodeAt(turnBegan, skew, err, within), capSeconds)
				run := sandbox.PendingRun{TurnID: "t1", Deadline: deadline}
				for _, judge := range []time.Duration{40 * time.Minute, -3 * time.Minute} {
					ends := turnBegan.Add(capSeconds * time.Second)
					if run.PastDeadline(nodeAt(ends.Add(-time.Nanosecond), judge, -fleettime.WindowClockErr,
						fleettime.WindowClockErr)) {
						t.Errorf("a cap minted %v off the fleet (measure %v within %v) ended early on a node %v off",
							skew, err, within, judge)
					}
					if !run.PastDeadline(nodeAt(ends.Add(4*fleettime.WindowClockErr), judge, fleettime.WindowClockErr,
						fleettime.WindowClockErr)) {
						t.Errorf("a cap minted %v off the fleet (measure %v within %v) ran past four caps on a "+
							"node %v off", skew, err, within, judge)
					}
				}
			}
		}
	}
}

// A MEASURE ERRING PAST THE WINDOWS' CAP STAMPS A TURN'S CAP ON THE NODE'S OWN
// CLOCK: counted up to objstore.AssumedClockSkew, a turn would run past its
// cap by up to four hours.
//
// Mutation: drop fleettime.WindowClockErr from wallClockDeadline's mint, and the
// cap is stamped thirty seconds and the offset later.
func TestATurnsCapIsStampedOnTheRawClockPastTheMeasuresCap(t *testing.T) {
	t.Parallel()
	wide := nodeAt(turnBegan, -3*time.Minute, 0, 30*time.Second)
	raw := turnBegan.Add(-3 * time.Minute).Add(time.Hour)
	if got := wallClockDeadline(wide, 3600).Shown(); !got.Equal(raw) {
		t.Errorf("a cap minted on a measure erring past fleettime.WindowClockErr is stamped %v, want the node's own "+
			"clock's %v", got, raw)
	}
}

// A ZERO CAP MINTS NO DEADLINE, which no node ever reads as passed.
//
// Mutation: mint a zero cap as now, and both checks are red.
func TestAZeroCapMintsNoDeadline(t *testing.T) {
	t.Parallel()
	for _, capSeconds := range []int{0, -1} {
		deadline := wallClockDeadline(nodeAt(turnBegan, 0, 0, time.Second), capSeconds)
		if !deadline.IsZero() {
			t.Errorf("a cap of %d s minted the deadline %v, want none", capSeconds, deadline.Shown())
		}
		if (sandbox.PendingRun{Deadline: deadline}).PastDeadline(nodeAt(turnBegan.Add(time.Hour), 0, 0, 0)) {
			t.Errorf("a cap of %d s passed an hour on", capSeconds)
		}
	}
}
