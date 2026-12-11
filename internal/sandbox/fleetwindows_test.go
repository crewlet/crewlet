package sandbox

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
)

// fleetBegan is the fleet's true time a case's window is minted at.
var fleetBegan = time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)

// clockAt is an unmeasured clock fixed at at: both of its edges are at.
func clockAt(at time.Time) fleettime.Clock {
	return fleettime.New(func() time.Time { return at }, nil)
}

// fleetOf is the fleet's time over now, unmeasured, as a coordinator's or a
// waiter's Fleet option: the case's own clock drives every judgement on it.
func fleetOf(now func() time.Time) func() fleettime.Clock {
	return func() fleettime.Clock { return fleettime.New(now, nil) }
}

// fleetNode is a node whose clock runs skew from the fleet's true time, its
// measure of that off by err and known within.
type fleetNode struct{ skew, err, within time.Duration }

// at is n's Clock when the fleet's true time is fleet.
func (n fleetNode) at(fleet time.Time) fleettime.Clock {
	return fleettime.New(func() time.Time { return fleet.Add(n.skew) },
		func() (time.Duration, time.Duration, bool) { return n.skew + n.err, n.within, true })
}

// fleetNodes are measured nodes ahead of the fleet, behind it and on it, each
// measure off by its whole bound either way, every bound within
// iam.WindowClockErr.
func fleetNodes() []fleetNode {
	var out []fleetNode
	for _, skew := range []time.Duration{40 * time.Minute, -3 * time.Minute, 0} {
		for _, within := range []time.Duration{iam.WindowClockErr, 500 * time.Millisecond} {
			for _, sign := range []time.Duration{-1, 0, 1} {
				out = append(out, fleetNode{skew: skew, err: sign * within, within: within})
			}
		}
	}
	return out
}

// A RUN'S TURN CAP IS NEVER PASSED EARLY ON ANY NODE, and at most four caps
// late: minted where the turn began (the engine's mint, at the fleet's latest)
// and judged where the run is collected, at its earliest, on a node whose
// clock runs forty minutes ahead of the fleet's as on one behind it.
//
// Mutation: judge PastDeadline at the fleet's latest (LapsesPassedBy) and the
// first check is red on a node whose measure errs late.
func TestARunsTurnCapIsNeverPassedEarlyOnAnyNode(t *testing.T) {
	t.Parallel()
	const turnCap = 30 * time.Minute
	for _, minter := range fleetNodes() {
		run := PendingRun{TurnID: "t1",
			Deadline: windowClock(minter.at(fleetBegan)).DeadlineIn(turnCap)}
		for _, judge := range fleetNodes() {
			early := fleetBegan.Add(turnCap - time.Nanosecond)
			if run.PastDeadline(judge.at(early)) {
				t.Errorf("a cap minted on %+v passed early on %+v", minter, judge)
			}
			if left := run.Deadline.Until(windowClock(judge.at(early))); left <= 0 {
				t.Errorf("a cap minted on %+v has %v left on %+v before it ends, want some", minter, left, judge)
			}
			late := fleetBegan.Add(turnCap + 4*iam.WindowClockErr)
			if !run.PastDeadline(judge.at(late)) {
				t.Errorf("a cap minted on %+v has not passed on %+v four caps past its end", minter, judge)
			}
		}
	}
}

// A MEASURE ERRING PAST THE CAP JUDGES A TURN'S CAP ON THE NODE'S OWN CLOCK:
// counted at objstore.AssumedClockSkew it would end the cap up to an hour
// early on the node it errs for.
//
// Mutation: drop windowClock from PastDeadline, and the cap passes early.
func TestATurnsCapIsJudgedOnTheRawClockPastTheMeasuresCap(t *testing.T) {
	t.Parallel()
	deadline := fleettime.StoredDeadline(fleetBegan.Add(time.Hour))
	wide := fleetNode{err: -30 * time.Second, within: 30 * time.Second}
	at := fleetBegan.Add(time.Hour - time.Second)
	if (PendingRun{Deadline: deadline}).PastDeadline(wide.at(at)) {
		t.Errorf("a measure erring past iam.WindowClockErr ended a cap a second before it on the node's own clock")
	}
}

// THE TURN CAP'S JUDGES AGREE AT ITS EDGE: on one reading, a nanosecond
// before the deadline the run is not past it, its calls are still waited for
// and its wait has time left; at the deadline all three say it passed. The
// turn loop holds the same edge (internal/agent/turn).
//
// Mutation: judge any of them at the fleet's latest, or with a strict
// comparison, and a case is red.
func TestTheTurnCapsJudgesAgreeAtItsEdge(t *testing.T) {
	t.Parallel()
	run := PendingRun{TurnID: "t1", Deadline: fleettime.StoredDeadline(fleetBegan)}
	call := BridgeCall{Name: "delegate", Seq: 1}
	for _, c := range []struct {
		at     time.Time
		passed bool
	}{{fleetBegan.Add(-time.Nanosecond), false}, {fleetBegan, true}} {
		co := &Coordinator{now: func() time.Time { return c.at }, fleet: fleetOf(func() time.Time { return c.at })}
		if got := run.PastDeadline(co.fleet()); got != c.passed {
			t.Errorf("at %v PastDeadline = %v, want %v", c.at, got, c.passed)
		}
		waiting, left := co.stillWaited([]BridgeCall{call}, run, nil)
		if gone := len(left) == 1 && len(waiting) == 0; gone != c.passed {
			t.Errorf("at %v the drain waits for %d calls and leaves %+v, want it to leave the call: %v",
				c.at, len(waiting), left, c.passed)
		}
		if due := co.nextDue([]BridgeCall{call}, run); (due == 0) != c.passed {
			t.Errorf("at %v the drain looks again in %v, want at once exactly once the cap passed: %v",
				c.at, due, c.passed)
		}
	}
}

// A ZERO CAP IS NO DEADLINE: never passed on any clock, though a zero
// Deadline has passed, so a run with none is never ended by it and its calls
// are waited for on their own bounds.
//
// Mutation: drop the zero guard from PastDeadline, and every case is red.
func TestAZeroTurnCapIsNeverPassed(t *testing.T) {
	t.Parallel()
	run := PendingRun{TurnID: "t1"}
	call := BridgeCall{Name: "delegate", Seq: 1}
	for _, at := range []time.Time{{}, fleetBegan, fleetBegan.Add(100 * 365 * 24 * time.Hour)} {
		if run.PastDeadline(clockAt(at)) {
			t.Errorf("a run with no cap passed it at %v", at)
		}
		co := &Coordinator{now: func() time.Time { return at }, fleet: fleetOf(func() time.Time { return at })}
		if waiting, left := co.stillWaited([]BridgeCall{call}, run, nil); len(waiting) != 1 || len(left) != 0 {
			t.Errorf("at %v a run with no cap left %+v of its calls", at, left)
		}
		if due := co.nextDue([]BridgeCall{call}, run); due != callsDrainTick {
			t.Errorf("at %v a run with no cap is looked at again in %v, want %v", at, due, callsDrainTick)
		}
	}
}

// THE RETYPED STAMPS KEEP THEIR BYTES: a run's cap is written as the instant
// always was, omitted where zero, and read back as the same instant.
//
// Mutation: drop omitzero from PendingRun.Deadline, or marshal it other than
// as its time, and a case is red.
func TestTheFleetStampsKeepTheirWireBytes(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 11, 9, 30, 15, 123456789, time.UTC)
	instant, err := json.Marshal(at)
	if err != nil {
		t.Fatal(err)
	}
	run, err := json.Marshal(PendingRun{TurnID: "t1", Deadline: fleettime.StoredDeadline(at)})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(run, append([]byte(`"deadline":`), instant...)) {
		t.Errorf("a run's cap is written %s, want its instant %s", run, instant)
	}
	var back PendingRun
	if err := json.Unmarshal(run, &back); err != nil || !back.Deadline.Shown().Equal(at) {
		t.Errorf("a run's cap reads back as %v (%v), want %v", back.Deadline.Shown(), err, at)
	}
	if none, _ := json.Marshal(PendingRun{TurnID: "t1"}); bytes.Contains(none, []byte(`"deadline"`)) {
		t.Errorf("a run with no cap writes one: %s", none)
	}
}
