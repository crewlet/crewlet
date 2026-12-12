package turn_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/agent/phase"
	"github.com/crewlet/crewlet/internal/agent/turn"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
)

// capEnds is the fleet's true instant a case's wall-clock cap ends at.
var capEnds = time.Date(2026, 12, 11, 9, 30, 0, 0, time.UTC)

// runCapped runs a two-round turn under deadline on clock, its second round
// the first the cap can refuse.
func runCapped(t *testing.T, deadline fleettime.Deadline, clock fleettime.Clock) turn.Result {
	t.Helper()
	f := &fake{
		works:   []turn.Work{{Text: "a"}, {Text: "b"}},
		reviews: []turn.Review{{Decision: phase.SelfIterate}, {Decision: phase.Done}},
	}
	res, err := turn.Run(context.Background(), f, turn.Settings{MaxIterations: 2, Deadline: deadline, Fleet: clock},
		turn.Input{RunID: "t-1", Reply: turn.NoReply()})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	return res
}

// measuredAt is a node's clock running skew from the fleet's, its measure off
// by err and known within, when the fleet's true time is at.
func measuredAt(at time.Time, skew, err, within time.Duration) fleettime.Clock {
	return fleettime.New(func() time.Time { return at.Add(skew) },
		func() (time.Duration, time.Duration, bool) { return skew + err, within, true })
}

// THE LOOP JUDGES THE TURN'S CAP AT ITS EDGE, on one reading: a nanosecond
// before the deadline the next round starts, at it none does. The sandbox's
// judges of the same cap hold the same edge (PendingRun.PastDeadline).
//
// Mutation: judge the cap with a strict comparison, or at the fleet's latest,
// and a case is red.
func TestTheLoopJudgesTheTurnsCapAtItsEdge(t *testing.T) {
	t.Parallel()
	deadline := fleettime.StoredDeadline(capEnds)
	for _, c := range []struct {
		at     time.Time
		passed bool
	}{{capEnds.Add(-time.Nanosecond), false}, {capEnds, true}} {
		res := runCapped(t, deadline, fleettime.New(func() time.Time { return c.at }, nil))
		if passed := res.Breach != nil && res.Breach.Kind == types.GuardScheduledTimeout; passed != c.passed {
			t.Errorf("at %v the cap refused the second round: %v (breach %+v), want %v", c.at, passed,
				res.Breach, c.passed)
		}
	}
}

// A TURN'S CAP IS NEVER REACHED EARLY ON A NODE WHOSE CLOCK RUNS AHEAD of the
// fleet's, its measure off by its whole bound either way: the segment that
// collects a run another node launched starts its next round up to the
// deadline. Unmeasured, the same node would have refused it forty minutes
// early.
//
// Mutation: judge the cap at the fleet's latest, or on the node's raw clock,
// and a case is red.
func TestATurnsCapIsNeverReachedEarlyOnANodeAhead(t *testing.T) {
	t.Parallel()
	deadline := fleettime.StoredDeadline(capEnds)
	for _, within := range []time.Duration{iam.WindowClockErr, time.Second} {
		for _, err := range []time.Duration{-within, 0, within} {
			clock := measuredAt(capEnds.Add(-time.Nanosecond), 40*time.Minute, err, within)
			if res := runCapped(t, deadline, clock); res.Breach != nil {
				t.Errorf("a node forty minutes ahead, its measure off by %v within %v, ended the turn before "+
					"its cap: %+v", err, within, res.Breach)
			}
			late := measuredAt(capEnds.Add(2*iam.WindowClockErr), 40*time.Minute, err, within)
			if res := runCapped(t, deadline, late); res.Breach == nil {
				t.Errorf("a node forty minutes ahead, its measure off by %v within %v, ran the turn past its "+
					"cap by twice the window's cap", err, within)
			}
		}
	}
}

// A CAPPED TURN WITH NO FLEET'S TIME IS REFUSED, never judged on a clock
// nobody wired: a zero Clock would fall to nothing safe.
//
// Mutation: drop the refusal, and Run panics on the zero Clock.
func TestACappedTurnWithNoFleetsTimeIsRefused(t *testing.T) {
	t.Parallel()
	f := &fake{works: []turn.Work{{Text: "a"}}, reviews: []turn.Review{{Decision: phase.Done}}}
	_, err := turn.Run(context.Background(), f, turn.Settings{MaxIterations: 1,
		Deadline: fleettime.StoredDeadline(capEnds)}, turn.Input{RunID: "t-1", Reply: turn.NoReply()})
	if err == nil || !strings.Contains(err.Error(), "Settings.Fleet") {
		t.Errorf("a capped turn with no fleet's time ran: %v", err)
	}
}
