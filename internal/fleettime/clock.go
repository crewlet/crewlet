package fleettime

import (
	"time"

	"github.com/crewlet/crewlet/internal/objstore"
)

// Clock is this node's reading of the fleet's clock as an interval (package
// doc, "The rule"). Made only by [New]; the zero value panics on use.
type Clock struct {
	now    func() time.Time
	offset func() (d, within time.Duration, ok bool)
	most   time.Duration
	made   bool
}

// New is fleet time over this node's clock now and its measured offset from
// the fleet's (the engine's fleet clock), positive ahead. now nil is the wall
// clock; offset nil is no measure, so both edges are this node's own clock, as
// they are on the engine's until its beat measures one: a case's fixed edges.
func New(now func() time.Time, offset func() (d, within time.Duration, ok bool)) Clock {
	if now == nil {
		now = time.Now
	}
	return Clock{now: now, offset: offset, made: true}
}

// IsZero reports a Clock not made by [New], for a constructor that refuses
// an unset option by name rather than panicking on its first read.
func (c Clock) IsZero() bool { return !c.made }

// WithinAtMost is c counting a measure whose error passes most as none, for a
// window something else bounds tighter than objstore.AssumedClockSkew does: a
// replay guard whose record lives a fixed age, say.
func (c Clock) WithinAtMost(most time.Duration) Clock {
	c.most = most
	return c
}

// DeadlineIn is a deadline d from now, stamped at the latest the fleet's time
// can be: another node never reads it as passed early.
func (c Clock) DeadlineIn(d time.Duration) Deadline { return Deadline{deadline: c.latest().Add(d)} }

// LapseIn is a lapse d from now, stamped at the earliest the fleet's time can
// be: another node never honours it late.
func (c Clock) LapseIn(d time.Duration) Lapse { return Lapse{lapse: c.earliest().Add(d)} }

// Started is now as the start of an age counted for its holder, at the
// latest: another node never ages it early.
func (c Clock) Started() Started { return Started{started: c.latest()} }

// Proved is now as the start of an age counted for its grantor, at the
// earliest: another node never counts it fresh late.
func (c Clock) Proved() Proved { return Proved{proved: c.earliest()} }

// DeadlinesPassedBy is the instant every [Deadline] at or before which has
// passed on c, the earliest the fleet's time can be: a DOOR (package doc) for
// a query whose column holds deadlines, `deadline <= ?` selecting exactly
// those [Deadline.Passed] would.
func (c Clock) DeadlinesPassedBy() time.Time { return c.earliest() }

// LapsesPassedBy is the instant every [Lapse] at or before which has passed on
// c, the latest the fleet's time can be: [Clock.DeadlinesPassedBy]'s door for
// a column of lapses.
func (c Clock) LapsesPassedBy() time.Time { return c.latest() }

// Pinned is c fixed at ONE reading: this node's clock and its measure, read
// once, here, so every later stamp and judgement of the result is made at that
// one instant, on the edges it gave. For one decision asked several times, as
// every check of one request is (internal/authz's DecidedAt), where a second
// reading could find stale what the first admitted. A cap set on the pin
// ([Clock.WithinAtMost]) holds that same reading to it.
func (c Clock) Pinned() Clock {
	c.mustBeMade()
	now := c.now().UTC()
	pinned := Clock{now: func() time.Time { return now }, most: c.most, made: true}
	if c.offset != nil {
		d, within, ok := c.offset()
		pinned.offset = func() (time.Duration, time.Duration, bool) { return d, within, ok }
	}
	return pinned
}

// latest is the latest the fleet's time can be now.
func (c Clock) latest() time.Time {
	t, within := c.read()
	return t.Add(within)
}

// earliest is the earliest the fleet's time can be now.
func (c Clock) earliest() time.Time {
	t, within := c.read()
	return t.Add(-within)
}

// read is the fleet's time and its error, or this node's clock and none
// while there is no measure to correct it by.
func (c Clock) read() (time.Time, time.Duration) {
	c.mustBeMade()
	now := c.now().UTC()
	if c.offset == nil {
		return now, 0
	}
	d, within, ok := c.offset()
	most := objstore.AssumedClockSkew
	if c.most > 0 {
		most = min(most, c.most)
	}
	if !ok || within < 0 || within > most {
		return now, 0
	}
	return now.Add(-d), within
}

// mustBeMade panics on a Clock [New] did not make (package doc, "Zero values
// fail closed").
func (c Clock) mustBeMade() {
	if !c.made {
		panic("fleettime: a zero Clock was read; build one with fleettime.New")
	}
}
