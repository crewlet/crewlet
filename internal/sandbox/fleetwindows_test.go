package sandbox

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/objstore"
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

// lapseAt is a lapse at at, minted on an unmeasured clock.
func lapseAt(at time.Time) fleettime.Lapse { return clockAt(at).LapseIn(0) }

// deadlineAt is a deadline at at, minted on an unmeasured clock.
func deadlineAt(at time.Time) fleettime.Deadline { return clockAt(at).DeadlineIn(0) }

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
// fleettime.WindowClockErr.
func fleetNodes() []fleetNode {
	var out []fleetNode
	for _, skew := range []time.Duration{40 * time.Minute, -3 * time.Minute, 0} {
		for _, within := range []time.Duration{fleettime.WindowClockErr, 500 * time.Millisecond} {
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
			late := fleetBegan.Add(turnCap + 4*fleettime.WindowClockErr)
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
		t.Errorf("a measure erring past fleettime.WindowClockErr ended a cap a second before it on the node's own clock")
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

// A HELD CALL'S LAPSE IS NEVER HONOURED LATE ON ANY NODE, and at most four
// caps early: minted at the fleet's earliest where the call was held, judged
// at its latest wherever it is answered, so a node behind the fleet never
// lets an allow through past the day.
//
// Mutation: mint the lapse later by the measure's whole span (as the latest
// edge would), and the first check is red on a node whose measure errs early.
func TestAHeldCallsLapseIsNeverHonouredLateOnAnyNode(t *testing.T) {
	t.Parallel()
	for _, minter := range fleetNodes() {
		held := HeldCall{LapsesAt: HeldLapseIn(minter.at(fleetBegan))}
		for _, judge := range fleetNodes() {
			if !held.Lapsed(judge.at(fleetBegan.Add(HeldLapse))) {
				t.Errorf("a lapse minted on %+v is honoured past its day on %+v", minter, judge)
			}
			if held.Lapsed(judge.at(fleetBegan.Add(HeldLapse - 4*fleettime.WindowClockErr - time.Nanosecond))) {
				t.Errorf("a lapse minted on %+v lapsed more than four caps early on %+v", minter, judge)
			}
		}
	}
}

// A CALL WITH NO LAPSE NEVER LAPSES, though a zero Lapse has passed: every
// call but a growth act waits until answered.
//
// Mutation: drop the zero guard from Lapsed, and every case is red.
func TestACallWithNoLapseNeverLapses(t *testing.T) {
	t.Parallel()
	held := HeldCall{HeldAt: fleetBegan}
	for _, at := range []time.Time{{}, fleetBegan, fleetBegan.Add(100 * 365 * 24 * time.Hour)} {
		if held.Lapsed(clockAt(at)) {
			t.Errorf("a call with no lapse lapsed at %v", at)
		}
		for _, n := range fleetNodes() {
			if held.Lapsed(n.at(at)) {
				t.Errorf("a call with no lapse lapsed at %v on %+v", at, n)
			}
		}
	}
}

// A GROWTH ACT'S LAPSE IS SHAPED AGAINST ITS HOLD: a fresh mint stands, held
// on the node's raw clock and lapsing on its fleet clock, wherever that node's
// clock runs; a lapse further from a day after the hold than one mint can put
// it, or none, is refused.
//
// Mutation: hold the lapse to exactly a day after the hold, and a node off the
// fleet's clock is refused; widen the bound, and the far lapses stand.
func TestAGrowthActsLapseIsShapedAgainstItsHold(t *testing.T) {
	t.Parallel()
	for _, n := range append(fleetNodes(), fleetNode{skew: time.Hour, err: fleettime.WindowClockErr,
		within: fleettime.WindowClockErr}, fleetNode{skew: -time.Hour, err: -fleettime.WindowClockErr,
		within: fleettime.WindowClockErr}) {
		heldAt := fleetBegan.Add(n.skew)
		if lapses := HeldLapseIn(n.at(fleetBegan)).Shown(); !heldLapseShaped(heldAt, lapses) {
			t.Errorf("a lapse minted on %+v at %v, held at %v, was refused", n, lapses, heldAt)
		}
	}
	bound := objstore.AssumedClockSkew + 2*fleettime.WindowClockErr
	day := fleetBegan.Add(HeldLapse)
	for _, c := range []struct {
		lapses time.Time
		shaped bool
	}{
		{day, true}, {day.Add(bound), true}, {day.Add(-bound), true},
		{day.Add(bound + time.Nanosecond), false}, {day.Add(-bound - time.Nanosecond), false}, {time.Time{}, false},
	} {
		if got := heldLapseShaped(fleetBegan, c.lapses); got != c.shaped {
			t.Errorf("a lapse at %v for a hold at %v stands = %v, want %v", c.lapses, fleetBegan, got, c.shaped)
		}
	}
}

// A SAVE IS COUNTED AGAINST ITS SEAT NO SHORTER THAN ITS UNTIL ON ANY NODE:
// minted as a save mints it, judged wherever the seat is charged next.
//
// Mutation: judge an entry on the fleet's latest edge, and a node whose
// measure errs late stops counting it early.
func TestASaveIsCountedNoShorterThanItsUntilOnAnyNode(t *testing.T) {
	t.Parallel()
	for _, minter := range fleetNodes() {
		ledger := saveLedger{V: saveLedgerVersion, Entries: []savedEntry{{ID: uuid.New(),
			Until: windowClock(minter.at(fleetBegan)).DeadlineIn(saveLedgerHold), Bytes: 1}}}
		for _, judge := range fleetNodes() {
			if live := ledger.live(judge.at(fleetBegan.Add(saveLedgerHold - time.Nanosecond))); len(live) != 1 {
				t.Errorf("a save minted on %+v stopped counting early on %+v", minter, judge)
			}
			if live := ledger.live(judge.at(fleetBegan.Add(saveLedgerHold + 4*fleettime.WindowClockErr))); len(live) != 0 {
				t.Errorf("a save minted on %+v still counts on %+v four caps past its end", minter, judge)
			}
		}
	}
}

// A SEAT'S ROOM COUNTS A SAVE ON THE FLEET'S TIME, never the node's own clock:
// a node whose clock runs forty minutes ahead still counts a save another
// node's ledger holds to the fleet's next minute.
//
// Mutation: read the ledger on the coordinator's raw clock (its Now), and the
// room is the whole budget.
func TestASeatsSaveRoomIsReadOnTheFleetsTime(t *testing.T) {
	t.Parallel()
	ahead := fleetNode{skew: 40 * time.Minute, within: time.Second}
	ledger := memory.NewFleet()
	co := &Coordinator{now: func() time.Time { return fleetBegan.Add(ahead.skew) },
		fleet: func() fleettime.Clock { return ahead.at(fleetBegan) }, saves: saveState{ledger: ledger}}
	writeLedger(t, ledger, "swe", ledgerEntries(t, 1, 100, fleetBegan.Add(time.Minute)))
	room, err := co.seatSaveRoom(t.Context(), "swe", 1000)
	if err != nil {
		t.Fatalf("seatSaveRoom: %v", err)
	}
	if room != 900 {
		t.Errorf("the seat's room is %d, want 900: the save holds its 100 bytes until the fleet's next minute",
			room)
	}
}

// THE RETYPED STAMPS KEEP THEIR BYTES: a run's cap, a held call's lapse and a
// save's end are written as the instant always was, omitted where zero, and
// read back as the same instant.
//
// Mutation: drop omitzero from PendingRun.Deadline or HeldCall.LapsesAt, or
// marshal either other than as its time, and a case is red.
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

	held, err := json.Marshal(HeldCall{ID: "h1", HeldAt: at, LapsesAt: lapseAt(at)})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(held, append([]byte(`"lapses_at":`), instant...)) {
		t.Errorf("a held call's lapse is written %s, want its instant %s", held, instant)
	}
	var heldBack HeldCall
	if err := json.Unmarshal(held, &heldBack); err != nil || !heldBack.LapsesAt.Shown().Equal(at) {
		t.Errorf("a held call's lapse reads back as %v (%v), want %v", heldBack.LapsesAt.Shown(), err, at)
	}
	if none, _ := json.Marshal(HeldCall{ID: "h1", HeldAt: at}); bytes.Contains(none, []byte(`"lapses_at"`)) {
		t.Errorf("a call with no lapse writes one: %s", none)
	}

	entry, err := json.Marshal(savedEntry{Until: fleettime.StoredDeadline(at)})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(entry, append([]byte(`"until":`), instant...)) {
		t.Errorf("a save's end is written %s, want its instant %s", entry, instant)
	}
}
