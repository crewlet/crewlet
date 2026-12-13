package engine

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/statelog"
)

// clockBase is the instant a case's clocks start at.
var clockBase = time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

// clockCase drives a [fleetClock] by hand: this node's clock reads `now`, and
// each beat writes a row the store stamps `store` off it.
type clockCase struct {
	c   *fleetClock
	now time.Time
}

func newClockCase() *clockCase {
	cc := &clockCase{now: clockBase}
	cc.c = &fleetClock{now: func() time.Time { return cc.now }}
	return cc
}

// beat is one beat of a node without `data`: its row stamped now, acknowledged
// `ack` later, stored `store` off this node's clock, read back beside peers;
// then the clock moves on to the next beat.
func (cc *clockCase) beat(store, ack time.Duration, peers ...clockRow) {
	at, _ := cc.c.stamp()
	cc.now = cc.now.Add(ack)
	cc.c.wrote(at)
	own := clockRow{node: "self", at: at, stored: at.Add(store)}
	cc.c.observe(&own, peers, false, "")
	cc.now = cc.now.Add(statelog.PositionHeartbeat - ack)
}

// dataRow is a data node's row the store stored at `stored`, its node's clock
// `offset` behind the store's, carrying a stamp-to-ack of ack.
func dataRow(node string, stored time.Time, offset, ack time.Duration) clockRow {
	return clockRow{node: node, at: stored.Add(-offset), stored: stored, ack: ack}
}

// A STORE-CLOCK JUMP BETWEEN TWO OF THIS NODE'S ROWS WIDENS THE BOUND BY AT
// LEAST THE JUMP: a leader change to a member Δ off the last one moves every
// offset by Δ, which no row's stamp-to-ack shows, and this node's monotonic
// clock is what tells it the store's clock moved. Each way: ahead, and behind
// by more than the history spans, so every earlier row was stored after it.
//
// Mutation: drop the drift term, or prune the history by the store's instant
// (a store clock stepped back then reads as no history), and a case fails.
func TestAStoreClockJumpWidensTheBoundByTheJump(t *testing.T) {
	t.Parallel()
	const ack = 40 * time.Millisecond
	for _, jump := range []time.Duration{5 * time.Second, -30 * time.Second} {
		cc := newClockCase()
		// Stored as this node's row was being acknowledged, by the same member.
		peer := func(store time.Duration) clockRow {
			return dataRow("data-1", cc.now.Add(store+ack/2), store, ack)
		}
		cc.beat(0, ack, peer(0))
		cc.beat(0, ack, peer(0))
		_, before, ok := cc.c.Offset()
		if !ok || before >= time.Second {
			t.Fatalf("jump %v: before it, the bound is %v (measured %v), want under a second: "+
				"this case measures nothing", jump, before, ok)
		}
		cc.beat(jump, ack, peer(jump))
		_, within, ok := cc.c.Offset()
		if !ok {
			t.Fatalf("jump %v: the beat across it left fleet time unmeasured", jump)
		}
		if magnitude := max(jump, -jump); within < magnitude {
			t.Errorf("jump %v: the bound across it is %v, want at least %v: a data row the "+
				"other member stored is off by the jump, unseen", jump, within, magnitude)
		}
	}
}

// A DATA ROW STORED BEFORE THIS NODE'S OLDEST OWN ROW IS NOT COUNTED: no drift
// reading spans it, so the member that stored it may stand anywhere. Nor is a
// row that carries no stamp-to-ack, which has no bound.
//
// Mutation: drop either condition from measureFleet, and the row moves the
// offset or measures alone.
func TestARowOutsideThisNodesHistoryIsNotCounted(t *testing.T) {
	t.Parallel()
	const ack = 40 * time.Millisecond
	for name, stray := range map[string]func(oldest time.Time) clockRow{
		"stored before the oldest own row": func(oldest time.Time) clockRow {
			return dataRow("stale", oldest.Add(-time.Second), 30*time.Minute, ack)
		},
		"carrying no stamp-to-ack": func(oldest time.Time) clockRow {
			return dataRow("first", oldest.Add(time.Second), 30*time.Minute, 0)
		},
	} {
		cc := newClockCase()
		oldest := cc.now
		cc.beat(0, ack)
		cc.beat(0, ack, stray(oldest))
		if d, within, ok := cc.c.Offset(); ok {
			t.Errorf("%s: alone, it measured %v within %v", name, d, within)
		}
		cc.beat(0, ack, stray(oldest), dataRow("data-1", cc.now.Add(-time.Second), 0, ack))
		d, _, ok := cc.c.Offset()
		if !ok {
			t.Fatalf("%s: beside a counted row, fleet time is unmeasured", name)
		}
		if d != 0 {
			t.Errorf("%s: beside a row in time, the offset is %v, want 0", name, d)
		}
	}
}

// AN EMPTY HISTORY REPORTS UNMEASURED, NOT A SMALL BOUND: before any beat,
// after one (a single own row reads no drift), and once the beat stops.
//
// Mutation: answer ok with a zero bound before two own rows, or keep the
// reading past forget, and a step fails.
func TestAnEmptyHistoryReportsUnmeasured(t *testing.T) {
	t.Parallel()
	cc := newClockCase()
	unmeasured := func(when string) {
		t.Helper()
		if d, within, ok := cc.c.Offset(); ok || d != 0 || within != 0 {
			t.Errorf("%s: Offset is %v within %v (measured %v), want unmeasured", when, d, within, ok)
		}
		if now, within, ok := cc.c.Now(); ok || within != 0 || !now.Equal(cc.now) {
			t.Errorf("%s: Now is %v within %v (measured %v), want this node's own %v, unmeasured",
				when, now, within, ok, cc.now)
		}
	}
	unmeasured("before any beat")
	// Stored after this node's row, so one own row is all that leaves it unmeasured.
	peer := func() clockRow { return dataRow("data-1", cc.now.Add(time.Millisecond/2), 0, time.Millisecond) }
	cc.beat(0, time.Millisecond, peer())
	unmeasured("after one beat")
	cc.beat(0, time.Millisecond, peer())
	if _, _, ok := cc.c.Offset(); !ok {
		t.Fatal("two beats beside a data row left fleet time unmeasured: this case measures nothing")
	}
	cc.c.forget()
	unmeasured("once the beat stopped")
	var nilClock *fleetClock
	if _, _, ok := nilClock.Offset(); ok {
		t.Error("no clock at all reports itself measured")
	}
}

// A STAMP WAITS FOR THE BEAT THAT MEASURES THIS NODE'S CLOCK: a fresh node is
// unmeasured until its second beat, and a stamp asked before it is made on
// that beat's measure, never this node's own clock. A stamp asked once the
// beat restarts waits for its second beat again, or ends with its context.
//
// Mutation: never close the signal in record, and a wait is never woken.
func TestAStampWaitsForTheBeatThatMeasuresThisNodesClock(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		cc := newClockCase()
		// The bubble's clock, which nothing here moves: the case's own `now`
		// is the beat's, written as the stamp reads.
		clock := cc.c.clock(time.Now)
		ahead := 2 * time.Hour
		peer := func() clockRow { return dataRow("data-1", cc.now.Add(-ahead-time.Second), 0, time.Millisecond) }
		type minted struct {
			at  fleettime.Happened
			err error
		}
		out := make(chan minted, 1)
		go func() {
			at, err := clock.Happened(t.Context())
			out <- minted{at, err}
		}()
		synctest.Wait()
		cc.beat(-ahead, time.Millisecond, peer())
		synctest.Wait()
		select {
		case m := <-out:
			t.Fatalf("stamped %v, %v after one beat, which measures nothing", m.at.Shown(), m.err)
		default:
		}
		cc.beat(-ahead, time.Millisecond, peer())
		_, within, ok := cc.c.Offset()
		if !ok {
			t.Fatal("two beats beside a data row left fleet time unmeasured: this case measures nothing")
		}
		m := <-out
		if want := time.Now().Add(-ahead + within); m.err != nil || !m.at.Shown().Equal(want) {
			t.Fatalf("stamped %v, %v; want the measure's latest edge %v", m.at.Shown(), m.err, want)
		}

		cc.c.forget()
		ctx, cancel := context.WithCancel(t.Context())
		go func() {
			at, err := clock.Happened(ctx)
			out <- minted{at, err}
		}()
		synctest.Wait()
		cc.beat(-ahead, time.Millisecond, peer())
		synctest.Wait()
		select {
		case m := <-out:
			t.Fatalf("stamped %v, %v on one beat after the clock was forgotten", m.at.Shown(), m.err)
		default:
		}
		cancel()
		if m := <-out; !errors.Is(m.err, context.Canceled) {
			t.Fatalf("a stamp whose context ended returned %v, want its context's error", m.err)
		}
	})
}

// FLEET TIME IS THIS NODE'S CLOCK LESS ITS OFFSET: a node 2h ahead of the data
// nodes reads their time, within the bound, as Now.
//
// Mutation: add the offset rather than subtract it, and Now is 4h out.
func TestFleetTimeIsThisNodesClockLessItsOffset(t *testing.T) {
	t.Parallel()
	const ack = 40 * time.Millisecond
	cc := newClockCase()
	// The store keeps the data nodes' time, this node's clock 2h ahead of it.
	ahead := 2 * time.Hour
	peer := func() clockRow { return dataRow("data-1", cc.now.Add(-ahead-time.Second), 0, ack) }
	cc.beat(-ahead, ack, peer())
	cc.beat(-ahead, ack, peer())
	d, within, ok := cc.c.Offset()
	if !ok || d != ahead {
		t.Fatalf("the offset is %v (measured %v), want %v", d, ok, ahead)
	}
	now, nowWithin, ok := cc.c.Now()
	if want := cc.now.Add(-ahead); !ok || !now.Equal(want) || nowWithin != within {
		t.Errorf("Now is %v within %v (measured %v), want %v within %v", now, nowWithin, ok, want, within)
	}
}

// A NODE WITHOUT `data` IS MEASURED AGAINST THE DATA NODES ALONE, ON ITS OWN
// CLOCK BEAT: its clock row read back off the register beside their positions
// rows raises `clock_skew` about its own clock 2h off, and nothing within the
// hour; and no number of such nodes moves the fleet's median, as their clock
// rows are never counted.
//
// Mutation: count the clock rows as peers, or let the node's own row join the
// median, and the fleet's clock moves to the leaves'.
func TestANodeWithoutDataIsMeasuredAgainstTheDataNodes(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	for name, c := range map[string]struct {
		self   time.Duration // this node's clock off the data nodes'
		leaves time.Duration // two other leaves' clocks off them
		fires  bool
	}{
		"its clock 2h ahead":               {self: 2 * time.Hour, fires: true},
		"its clock 2h behind":              {self: -2 * time.Hour, fires: true},
		"its clock 50m ahead":              {self: 50 * time.Minute},
		"in time, beside leaves 2h ahead":  {leaves: 2 * time.Hour},
		"2h ahead, beside leaves 2h ahead": {self: 2 * time.Hour, leaves: 2 * time.Hour, fires: true},
		"in time, beside leaves 3h behind": {leaves: -3 * time.Hour},
	} {
		fleet := memory.NewFleet()
		e := &Engine{testNode: "leaf-self"}
		e.fleetTime = newFleetClock()
		e.fleetTime.now = func() time.Time { return time.Now().Add(c.self) }
		beat := func() {
			for _, node := range []string{"data-1", "data-2", "data-3"} {
				caseWrote(t, fleet.PutPositions(ctx, coord.NodePositions{NodeID: node,
					At: time.Now().UTC(), AckWithin: time.Millisecond}))
			}
			for _, node := range []string{"leaf-1", "leaf-2"} {
				caseWrote(t, fleet.PutClock(ctx, coord.NodeClock{NodeID: node,
					At: time.Now().Add(c.leaves).UTC(), AckWithin: time.Millisecond}))
			}
			e.clockBeat(ctx, fleet)
		}
		beat()
		beat()
		var reading statelog.Reading
		e.fleetTime.skewReading(&reading)
		if reading.ClockSkewNodes != 3 || !reading.ClockSkewApart || reading.BrokerClockSkew != 0 {
			t.Errorf("%s: measured against %d nodes, apart %v, the member %v; want the 3 data "+
				"nodes, apart, and no member's half", name, reading.ClockSkewNodes,
				reading.ClockSkewApart, reading.BrokerClockSkew)
		}
		if off := reading.ClockSkew - c.self; off > time.Second || off < -time.Second {
			t.Errorf("%s: this node reads itself %v off the fleet, want %v", name, reading.ClockSkew, c.self)
		}
		fired, up := alarmOf(statelog.Report{Alarms: statelog.EvaluateLocal(reading)},
			statelog.KindClockSkew)
		if up != c.fires {
			t.Errorf("%s: raised clock_skew %v, want %v (it reads %q)", name, up, c.fires, fired.Detail)
		}
		if up && !strings.Contains(fired.Detail, "this node's clock runs 2h") {
			t.Errorf("%s: the alarm reads %q, want it to name this node's clock", name, fired.Detail)
		}
		if _, within, ok := e.fleetTime.Offset(); !ok || within > time.Second {
			t.Errorf("%s: fleet time is within %v (measured %v), want measured within a second",
				name, within, ok)
		}
	}
}

// A BEAT THAT CANNOT WRITE OR READ ITS CLOCK ROW IS A MISS, and two in a row
// leave the node unmeasured: the measure a node without `data` holds follows
// the data node's rule.
//
// Mutation: keep the measure through a failed write, and the last step fails.
func TestAClockBeatThatCannotReachTheRegisterIsAMiss(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	fleet := &blindClocks{Fleet: memory.NewFleet()}
	e := &Engine{testNode: "leaf-self", fleetTime: newFleetClock()}
	beat := func() {
		caseWrote(t, fleet.PutPositions(ctx, coord.NodePositions{NodeID: "data-1",
			At: time.Now().UTC(), AckWithin: time.Millisecond}))
		e.clockBeat(ctx, fleet)
	}
	beat()
	beat()
	if _, _, ok := e.fleetTime.Offset(); !ok {
		t.Fatal("two beats left the node unmeasured: this case measures nothing")
	}
	fleet.blind = true
	beat()
	if _, _, ok := e.fleetTime.Offset(); !ok {
		t.Error("one beat that could not write dropped the measure")
	}
	beat()
	if _, _, ok := e.fleetTime.Offset(); ok {
		t.Error("two beats in a row that could not write left the node measured")
	}
}

// blindClocks is a register whose clock rows cannot be written while blind.
type blindClocks struct {
	*memory.Fleet
	blind bool
}

func (f *blindClocks) PutClock(ctx context.Context, c coord.NodeClock) error {
	if f.blind {
		return coord.ErrUnavailable
	}
	return f.Fleet.PutClock(ctx, c)
}

// caseWrote fails the case where writing one of its rows failed.
func caseWrote(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("write the case's row: %v", err)
	}
}

// A HEALTHY MEASURE CORRECTS THE IDENTITY WINDOWS: puts acknowledged in half
// a second, as a replicated put across regions is, and a store clock slewing
// at NTP's 500 ppm limit leave fleet time's error well within
// [fleettime.WindowClockErr], so the cap takes no healthy measure from them.
//
// Mutation: tighten the cap below such a measure, and this is red.
func TestAHealthyMeasureIsWithinTheIdentityWindowsCap(t *testing.T) {
	t.Parallel()
	const ack = 500 * time.Millisecond
	slew := statelog.PositionHeartbeat / 2000 // 500 ppm of one beat
	cc := newClockCase()
	var store time.Duration
	for range int(skewRowFresh / statelog.PositionHeartbeat) {
		cc.beat(store, ack, dataRow("data-1", cc.now.Add(store+ack/2), store, ack))
		store += slew
	}
	_, within, ok := cc.c.Offset()
	if !ok || within > fleettime.WindowClockErr {
		t.Fatalf("a healthy fleet measures within %v (measured %v), want at most the cap %v",
			within, ok, fleettime.WindowClockErr)
	}
	t.Logf("a healthy cross-region measure errs by %v, the cap %v", within, fleettime.WindowClockErr)
}
