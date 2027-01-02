package engine

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/statelog"
)

// THIS NODE'S CLOCK AGAINST THE FLEET'S, on every node whatever its roles
// (ADR-0201). A data node measures off its positions row; a node without `data`
// writes a clock row in the same register ([Engine.clockBeat]), so one stream
// leader stores both. One listing yields two measures: the alarm's, judged
// against an hour over every fresh row ([measureSkew]), and fleet time's
// ([fleetClock.Now]), over the rows inside this node's own history alone, with
// the most it can err by: each row's stamp-to-ack, and the largest jump of the
// store's clock against this node's monotonic one across that history. A
// store-clock change undone between two of this node's rows leaves no reading
// (ADR-0201, "The premise"); the alarm's broker half names a member past the hour.

// clockRow is one row as a measure reads it, a positions row's or a clock
// row's: whose, its writer's stamp, the store's instant, and the stamp-to-ack
// its writer carried. The store's instant leaves its type here, through Shown:
// the measure's subject is that clock against a node's (ADR-0201).
type clockRow struct {
	node       string
	at, stored time.Time
	ack        time.Duration
}

// positionsClock is a positions row as a measure reads it.
func positionsClock(row coord.NodePositions) clockRow {
	return clockRow{node: row.NodeID, at: row.At, stored: row.StoredAt.Shown(), ack: row.AckWithin}
}

// clockWrite is one of this node's writes: its stamp as written (wall), its
// monotonic reading, and how long its acknowledgement took.
type clockWrite struct {
	at   time.Time
	mono time.Time
	ack  time.Duration
}

// clockSeen is one of this node's writes read back: the store's instant
// beside the write's monotonic reading and stamp-to-ack.
type clockSeen struct {
	stored time.Time
	mono   time.Time
	ack    time.Duration
}

// fleetMeasure is fleet time's measure: this node's clock less the fleet's,
// positive ahead, and the most it can err by.
type fleetMeasure struct {
	offset, within time.Duration
}

// clockReading is what one beat measured: the alarm's measure, nil where it
// measured nothing, and fleet time's, nil where its bound is unknown.
type clockReading struct {
	skew  *skewMeasure
	fleet *fleetMeasure
}

// clockHistoryMost bounds the writes kept awaiting their read back and the
// rows kept read back: the freshness window's beats twice over, past which
// the window's pruning keeps it anyway.
const clockHistoryMost = 2 * int(skewRowFresh/statelog.PositionHeartbeat)

// fleetClock is this node's last clock reading and the history it is read
// with, nil-safe as a state log built without one measures nothing. Every
// node has one; one beat at a time writes it (a data node's
// publishing lock, the clock beat of a node without `data`), and mu keeps a
// case that drives a beat beside the loop whole.
type fleetClock struct {
	now func() time.Time

	reading atomic.Pointer[clockReading]

	mu      sync.Mutex
	misses  int
	written []clockWrite
	seen    []clockSeen
	lastAck time.Duration
	// unbounded is how many beats in a row left fleet time unmeasured, the
	// [skewMissesDropped]th of which logs why, once until a beat measures.
	unbounded int
	// measured is closed at the next beat's reading, measured or not, and
	// made afresh by the next wait ([fleetClock.next]): what a mint waiting
	// for a measure wakes on ([fleettime.Clock.WithMeasured]). forget leaves
	// it: a wait it woke would find nothing measured, as it already has.
	measured chan struct{}
}

// newFleetClock is a clock reading time.Now, whose monotonic reading the
// drift is measured on.
func newFleetClock() *fleetClock {
	return &fleetClock{now: time.Now}
}

// Offset is this node's clock less the fleet's, positive ahead, and the most
// it can err by, as the last beat measured it; ok false while unmeasured.
func (c *fleetClock) Offset() (d, within time.Duration, ok bool) {
	if c == nil {
		return 0, 0, false
	}
	r := c.reading.Load()
	if r == nil || r.fleet == nil {
		return 0, 0, false
	}
	return r.fleet.offset, r.fleet.within, true
}

// Now is the fleet's time: this node's clock less its offset, and the most it
// can err by. Unmeasured, it is this node's own clock and ok is false.
func (c *fleetClock) Now() (t time.Time, within time.Duration, ok bool) {
	d, within, ok := c.Offset()
	now := time.Now
	if c != nil {
		now = c.now
	}
	return now().Add(-d).UTC(), within, ok
}

// FleetTime is this node's reading of the fleet's clock as an interval, for an
// instant another node judges or one another node stamped (internal/fleettime,
// ADR-0203): this engine's clock less the offset its beat last measured.
func (e *Engine) FleetTime() fleettime.Clock { return e.fleetTime.clock(e.now) }

// clock is c over now as the fleet's time: the engine's FleetTime, and the
// tokens' that are built before the engine is, on the wall clock a run reads.
func (c *fleetClock) clock(now func() time.Time) fleettime.Clock {
	return fleettime.New(now, c.Offset).WithMeasured(c.next)
}

// next is the channel closed at this clock's next reading: every beat wakes a
// wait, which reads the measure afresh. A nil clock never measures, so its
// wait is its caller's context.
func (c *fleetClock) next() <-chan struct{} {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.measured == nil {
		c.measured = make(chan struct{})
	}
	return c.measured
}

// woken wakes every wait for a measure. Called with mu held.
func (c *fleetClock) woken() {
	if c.measured != nil {
		close(c.measured)
		c.measured = nil
	}
}

// stamp is the instant a row is stamped at, and the stamp-to-ack of this
// node's previous write for the row to carry.
func (c *fleetClock) stamp() (time.Time, time.Duration) {
	if c == nil {
		return time.Now(), 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now(), c.lastAck
}

// wrote records that the row stamped at was acknowledged now.
func (c *fleetClock) wrote(at time.Time) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	ack := c.now().Sub(at)
	c.lastAck = ack
	c.written = append(c.written, clockWrite{at: at.UTC(), mono: at, ack: ack})
	if extra := len(c.written) - clockHistoryMost; extra > 0 {
		c.written = slices.Delete(c.written, 0, extra)
	}
}

// observe measures off one beat's listing: own, this node's row read back
// (zero where the listing holds none), peers, the data nodes' rows, and
// whether own joins the fleet's median (a data node's does). A listing the
// beat could not read is a nil own with why; see [fleetClock.record].
func (c *fleetClock) observe(own *clockRow, peers []clockRow, joins bool, why string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if own == nil || own.at.IsZero() || own.stored.IsZero() {
		if why == "" {
			why = "this node's own row was not read back with both its instants"
		}
		c.record(clockReading{}, why)
		return
	}
	skew := measureSkew(*own, peers, joins)
	fleet, why := c.measureFleet(*own, peers, joins)
	if skew == nil {
		why = "the register holds no data node's row stored within " + skewRowFresh.String() +
			" of this node's"
	}
	c.record(clockReading{skew: skew, fleet: fleet}, why)
}

// measureFleet is fleet time's measure off own and peers, with this node's
// history, or nil and why its bound is unknown. Called with mu held.
func (c *fleetClock) measureFleet(own clockRow, peers []clockRow, joins bool) (*fleetMeasure, string) {
	i := slices.IndexFunc(c.written, func(w clockWrite) bool { return w.at.Equal(own.at) })
	if i < 0 {
		return nil, "this node's row read back is no write this process timed"
	}
	w := c.written[i]
	c.written = slices.Delete(c.written, 0, i+1)
	cur := clockSeen{stored: own.stored, mono: w.mono, ack: w.ack}
	// The window by this node's monotonic clock, never the store's: a store
	// clock stepped back is drift to read, not a row to drop.
	c.seen = slices.DeleteFunc(append(c.seen, cur), func(s clockSeen) bool {
		return cur.mono.Sub(s.mono) > skewRowFresh
	})
	if extra := len(c.seen) - clockHistoryMost; extra > 0 {
		c.seen = slices.Delete(c.seen, 0, extra)
	}
	if len(c.seen) < 2 {
		return nil, "this node holds no earlier row of its own within " + skewRowFresh.String() +
			" to measure the store's clock against"
	}
	var drift, acks time.Duration
	oldest := cur.stored
	for _, s := range c.seen {
		acks = max(acks, s.ack)
		if s.stored.Before(oldest) {
			oldest = s.stored
		}
		d := cur.stored.Sub(s.stored) - cur.mono.Sub(s.mono)
		drift = max(drift, d, -d)
	}
	latency := cur.ack
	var offsets []time.Duration
	if joins {
		offsets = append(offsets, offsetOf(own))
	}
	for _, row := range peers {
		// A row carrying no stamp-to-ack (its writer's first, or an older
		// build's) has no bound, and one stored before the history began has
		// no drift reading spanning it.
		if row.node == own.node || row.at.IsZero() || row.stored.IsZero() || row.ack <= 0 ||
			row.stored.Before(oldest) || row.stored.Sub(cur.stored) > skewRowFresh {
			continue
		}
		offsets = append(offsets, offsetOf(row))
		latency = max(latency, row.ack)
	}
	if len(offsets) == 0 {
		return nil, "the register holds no data node's row stored since this node's oldest own row"
	}
	return &fleetMeasure{offset: medianOf(offsets) - offsetOf(own), within: latency + drift + acks}, ""
}

// record keeps a beat's reading: one whose alarm measure is nil is a miss, the
// [skewMissesDropped]th in a row of which drops the reading; and fleet time
// left unmeasured that many beats in a row is logged once, with why, until a
// beat measures it. Called with mu held.
func (c *fleetClock) record(r clockReading, why string) {
	defer c.woken()
	switch {
	case r.skew != nil:
		c.misses = 0
		c.reading.Store(&r)
	default:
		c.misses++
		if c.misses >= skewMissesDropped {
			c.reading.Store(nil)
		}
	}
	if _, _, ok := c.Offset(); ok {
		if c.unbounded >= skewMissesDropped {
			log.Info("clock_measured", "detail", "this node's clock is measured against the fleet's again")
		}
		c.unbounded = 0
		return
	}
	if c.unbounded++; c.unbounded == skewMissesDropped {
		log.Warn("clock_unmeasured", "reason", why,
			"detail", "fleet time on this node is its own clock until a beat measures it again")
	}
}

// forget drops the reading and the history as the beat stops: nothing reads
// the clock any more, and a restarted beat starts a history of its own.
func (c *fleetClock) forget() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reading.Store(nil)
	c.written, c.seen, c.misses, c.unbounded = nil, nil, 0, 0
}

// skewReading fills the reading's clock half from the last measure, with the
// bound the deletions rest on (objstore.AssumedClockSkew), or nothing where it
// holds none, which is then unread: the broker member's half only where this
// node's row joins the fleet's median, since every data node raises it alike.
//
// Assigned here, in a method of the concrete runtime, so
// engine.TestEveryAlarmReadingFieldHasAProducer follows the call to every
// field; handed through a helper's pointer they would read as unfilled.
func (c *fleetClock) skewReading(out *statelog.Reading) {
	if c == nil {
		return
	}
	r := c.reading.Load()
	if r == nil || r.skew == nil {
		out.Misses(statelog.SourceFleetClock, false)
		return
	}
	out.ClockSkew, out.ClockSkewNodes, out.ClockSkewBound = r.skew.node, r.skew.nodes, objstore.AssumedClockSkew
	out.ClockSkewApart = !r.skew.joined
	if r.skew.joined {
		out.BrokerClockSkew = r.skew.broker
	}
}

// readFailure is why a beat that could not read the register measured nothing,
// or "" where it read.
func readFailure(err error) string {
	if err == nil {
		return ""
	}
	return "the register could not be read: " + err.Error()
}

// clockOf is the clock s records to, nil where s is.
func (s *stateLog) clockOf() *fleetClock {
	if s == nil {
		return nil
	}
	return s.clock
}

// clockFleet is what the clock beat of a node without `data` writes and reads.
type clockFleet interface {
	PutClock(ctx context.Context, c coord.NodeClock) error
	Clocks(ctx context.Context) ([]coord.NodeClock, error)
	ReadablePositions(ctx context.Context) ([]coord.NodePositions, []string, error)
}

// runClock is the clock beat of a node without `data`: one beat now and then
// every statelog.PositionHeartbeat, the cadence a data node's row is written
// at, until ctx ends. An ended beat holds no measure, or the alarm would
// report its last one.
func (e *Engine) runClock(ctx context.Context, fleet clockFleet) {
	defer e.fleetTime.forget()
	tick := time.NewTicker(statelog.PositionHeartbeat)
	defer tick.Stop()
	var started <-chan struct{}
	if e.starting() {
		started = e.orders.started.done
	}
	for {
		e.clockBeat(ctx, fleet)
		select {
		case <-ctx.Done():
			return
		case <-started:
			started = nil // Said at once, as a data node's heartbeat does.
		case <-tick.C:
		}
	}
}

// clockBeat writes this node's clock row, reads it back beside the data
// nodes' positions rows, and measures: its own row never joins the fleet's
// median, so no number of nodes without `data` outvotes those holding the
// estate. A data node whose row can't be read has no say in it, as one whose
// row is old has none.
func (e *Engine) clockBeat(ctx context.Context, fleet clockFleet) {
	self := e.selfNode()
	row := e.clockOnStart(ctx, fleet, self)
	at, ack := e.fleetTime.stamp()
	row.At, row.AckWithin = at.UTC(), ack
	if err := fleet.PutClock(ctx, row); err != nil {
		e.fleetTime.observe(nil, nil, false, "this node's clock row could not be written: "+err.Error())
		return
	}
	e.fleetTime.wrote(at)
	clocks, err := fleet.Clocks(ctx)
	if err != nil {
		e.fleetTime.observe(nil, nil, false, readFailure(err))
		return
	}
	rows, _, err := fleet.ReadablePositions(ctx)
	if err != nil {
		e.fleetTime.observe(nil, nil, false, readFailure(err))
		return
	}
	var own *clockRow
	for _, c := range clocks {
		if c.NodeID == self {
			own = &clockRow{node: self, at: c.At, stored: c.StoredAt.Shown(), ack: c.AckWithin}
		}
	}
	peers := make([]clockRow, 0, len(rows))
	for _, row := range rows {
		peers = append(peers, positionsClock(row))
	}
	e.fleetTime.observe(own, peers, false, "")
}

// clockOnStart is self's clock row before its stamp: until its start is over, saying when an engine
// last ran there by the row before, as [stateLog.publishPositions] does on the other. The row before
// is read for that alone, and one that can't be begins the count, as there.
func (e *Engine) clockOnStart(ctx context.Context, fleet clockFleet, self string) coord.NodeClock {
	row := coord.NodeClock{NodeID: self}
	if !e.starting() {
		return row
	}
	clocks, err := fleet.Clocks(ctx)
	if err != nil {
		return row
	}
	for _, before := range clocks {
		if before.NodeID == self {
			row.LastRan = before.Ran()
		}
	}
	return row
}
