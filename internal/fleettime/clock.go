package fleettime

import (
	"context"
	"errors"
	"time"

	"github.com/crewlet/crewlet/internal/objstore"
)

// Clock is this node's reading of the fleet's clock as an interval (package
// doc, "The rule"). Made only by [New]; the zero value panics on use.
type Clock struct {
	now    func() time.Time
	offset func() (d, within time.Duration, ok bool)
	most   time.Duration
	// next is the measure's signal ([Clock.WithMeasured]); pinned marks a
	// [Clock.Pinned] reading, which no later measure moves.
	next   func() <-chan struct{}
	pinned bool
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

// WithMeasured is c told when its source measures next: next answers a
// channel its source closes at the next measure it takes (a beat's reading,
// measured or not), and a fresh one after, so [Clock.Happened] waits for a
// measure rather than minting without one. A source that stops measuring
// closes nothing, which leaves a wait to its context. A Clock with an offset
// and no next refuses to mint a [Happened].
func (c Clock) WithMeasured(next func() <-chan struct{}) Clock {
	c.next = next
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

// StartedMeasured is [Clock.Started] from ONE reading, and whether a measure
// within the cap bounded it: false is this node's own clock, before its first
// measure, with none at all, or past the cap. The report only, for a caller
// that counts the instants it mints unmeasured; one reading, so the stamp and
// the report never disagree at the cap's edge.
func (c Clock) StartedMeasured() (Started, bool) {
	t, within, measured := c.read()
	return Started{started: t.Add(within)}, measured
}

// Proved is now as the start of an age counted for its grantor, at the
// earliest: another node never counts it fresh late.
func (c Clock) Proved() Proved { return Proved{proved: c.earliest()} }

// ProvedAgo is a proof d before now, stamped at the earliest the fleet's time
// can be: an act from outside the engine that its sender dates d ago,
// converted at receipt (package doc) and never counted fresh late.
func (c Clock) ProvedAgo(d time.Duration) Proved { return Proved{proved: c.earliest().Add(-d)} }

// DeadlinesPassedBy is the instant every [Deadline] at or before which has
// passed on c, the earliest the fleet's time can be: a DOOR (package doc) for
// a query whose column holds deadlines, `deadline <= ?` selecting exactly
// those [Deadline.Passed] would.
func (c Clock) DeadlinesPassedBy() time.Time { return c.earliest() }

// LapsesPassedBy is the instant every [Lapse] at or before which has passed on
// c, the latest the fleet's time can be: [Clock.DeadlinesPassedBy]'s door for
// a column of lapses.
func (c Clock) LapsesPassedBy() time.Time { return c.latest() }

// StartsAgedAt is the instant every [Started] is aged to on c, the earliest
// the fleet's time can be: a DOOR (package doc) for a query whose column holds
// starts, `start < StartsAgedAt().Add(-d)` selecting exactly those
// [Started.Older] by d would, so a sweep or a horizon drops none early.
func (c Clock) StartsAgedAt() time.Time { return c.earliest() }

// AskedAt is ONE reading's two edges, for a read that pins the instant it is
// asked at: floor, the earliest, is what a history's horizon is counted back
// from, as [Clock.StartsAgedAt]; ceiling, the latest, caps its newest rows, so
// no row stamped at or before the fleet's time is hidden. A row stamped past
// the ceiling is not lost: it lands on a later read. An event's instant leads
// the fleet's time by at most 2·[WindowClockErr] when measured, or by its
// node's skew, at most [objstore.AssumedClockSkew], when not (ADR-0203, "An
// event's instant"). A DOOR.
func (c Clock) AskedAt() (floor, ceiling time.Time) {
	t, within, _ := c.read()
	return t.Add(-within), t.Add(within)
}

// CalendarAt is the instant a calendar window (a token budget's day, week or
// month) is cut at, the latest the fleet's time can be: a window rolls on no
// node later than the fleet's time does. A DOOR (package doc) only a function
// carrying the `//fleettime:calendar` marker reads; the window's end waits as
// a [CalendarDeadline].
func (c Clock) CalendarAt() time.Time { return c.latest() }

// NumberPast is the next number of a counter whose holders keep the number they were given: the
// fleet's time in milliseconds, or last + 1 where that is not above it. Rows that lost a move, with
// a restored copy or a log's lost end, would count the lost number out again. measured is what
// [Clock.MeasuresNumbers] said AT THE SAME READING: asked beside it, a beat between the two makes it a lie.
//
// THE FLEET'S TIME, OR THE EARLIER OF TWO CLOCKS. While this node's is not measured, as in its first
// beats, or no closer than objstore.AssumedClockSkew, it is held to stamped: what another clock said
// just now, as the broker's on a record this node wrote, zero for none. NEVER THE LATER: a number out
// of a clock years ahead stays in the rows, and after a loss nothing would come out above it for
// years, where one that is behind costs no more than counting up by one, as with no stamp at all.
// With no fleet to measure against ([New] with no offset) and no stamp it is this process's own. A
// tighter cap ([Clock.WithinAtMost]) doesn't apply: a little off misses only what was given out in that little. A DOOR.
func (c Clock) NumberPast(last uint64, stamped time.Time) (next uint64, measured bool) {
	c.most = 0
	t, _, measured := c.read()
	switch {
	case measured:
	case !stamped.IsZero():
		if stamped.Before(t) {
			t = stamped
		}
	case c.offset != nil:
		return last + 1, false
	}
	return max(last+1, uint64(max(t.UnixMilli(), 0))), measured || c.offset == nil
}

// MeasuresNumbers reports whether [Clock.NumberPast] reads the fleet's time now: a measure is there, or
// this process has no fleet to measure against.
func (c Clock) MeasuresNumbers() bool {
	c.most = 0
	_, _, measured := c.read()
	return measured || c.offset == nil
}

// AwaitNumbers waits until [Clock.MeasuresNumbers], and reports false where ctx ended first or nothing
// will say when a measure is taken: a pinned clock, or one without [Clock.WithMeasured].
func (c Clock) AwaitNumbers(ctx context.Context) bool {
	for {
		// The signal taken BEFORE the read, as [Clock.HappenedBy] takes it.
		var next <-chan struct{}
		if c.next != nil && !c.pinned {
			next = c.next()
		}
		if c.MeasuresNumbers() {
			return true
		}
		if next == nil {
			return false
		}
		select {
		case <-next:
		case <-ctx.Done():
			return false
		}
	}
}

// Outside is ONE reading of c to judge what somebody outside the engine dates on a
// clock of their own, as a token's issuer does: neither stamped nor handed on, only
// taken or refused here (package doc, "Converting at receipt").
type Outside struct {
	earliest, latest time.Time
	measured         bool
}

// Outside reads it.
func (c Clock) Outside() Outside {
	t, within, measured := c.read()
	return Outside{earliest: t.Add(-within), latest: t.Add(within), measured: measured}
}

// Past reports whether t has surely gone by, on the earliest it can be now.
func (o Outside) Past(t time.Time) bool { return o.earliest.After(t) }

// ToCome reports whether t is surely still to come, on the latest it can be now.
func (o Outside) ToCome(t time.Time) bool { return t.After(o.latest) }

// Measured reports whether a measure within c's cap bounded the reading. Without
// one both answers are this node's own clock's, so a refusal by either may be that
// clock's fault: it is "ask again", never "no".
func (o Outside) Measured() bool { return o.measured }

// Pinned is c fixed at ONE reading: this node's clock and its measure, read
// once, here, so every later stamp and judgement of the result is made at that
// one instant, on the edges it gave. For one decision asked several times, as
// every check of one request is (internal/authz's DecidedAt), where a second
// reading could find stale what the first admitted. A cap set on the pin
// ([Clock.WithinAtMost]) holds that same reading to it.
func (c Clock) Pinned() Clock {
	c.mustBeMade()
	now := c.now().UTC()
	pinned := Clock{now: func() time.Time { return now }, most: c.most, next: c.next, pinned: true, made: true}
	if c.offset != nil {
		d, within, ok := c.offset()
		pinned.offset = func() (time.Duration, time.Duration, bool) { return d, within, ok }
	}
	return pinned
}

// ErrUnmeasured is a [Happened] a pinned Clock cannot mint: its one reading
// holds no measure within the cap a Happened is held to.
var ErrUnmeasured = errors.New("fleettime: this node's fleet time is not measured within " +
	WindowClockErr.String() + ", so no instant can be stamped for another node to order")

// errNoMeasure is a Happened minted on an offset no measure signals: the
// Clock was built without [Clock.WithMeasured], a wiring fault.
var errNoMeasure = errors.New("fleettime: a Happened was minted on a measured clock built " +
	"without WithMeasured, so it cannot wait for a measure")

// Happened is now, for any node to order against another's ([Happened]),
// stamped at the latest edge on ONE reading whose measure errs by at most
// [WindowClockErr] (or the tighter cap [Clock.WithinAtMost] set). It waits
// for such a measure, until ctx ends (its error), and never mints without
// one: a clock with no offset at all, a process that is no node, mints on
// its own clock at once; a pinned one answers [ErrUnmeasured] rather than
// wait.
func (c Clock) Happened(ctx context.Context) (Happened, error) {
	return c.HappenedBy(ctx, time.Time{})
}

// HappenedBy is [Clock.Happened] for an event from outside the engine that had
// happened by the instant by, on the fleet's time (package doc, "Converting at
// receipt"): stamped then, or now where that is still to come. A zero by bounds
// nothing. It takes the INSTANT and never its age, which a caller has only this
// node's own clock to work out on, and which is off by all that clock is.
func (c Clock) HappenedBy(ctx context.Context, by time.Time) (Happened, error) {
	c.mustBeMade()
	stamped := func(latest time.Time) Happened {
		if !by.IsZero() && by.Before(latest) {
			latest = by.UTC()
		}
		return Happened{at: latest}
	}
	if c.offset == nil {
		return stamped(c.now().UTC()), nil
	}
	most := WindowClockErr
	if c.most > 0 {
		most = min(most, c.most)
	}
	if c.next == nil && !c.pinned {
		return Happened{}, errNoMeasure
	}
	for {
		// The signal taken BEFORE the read, so a measure landing between
		// the two still wakes the wait.
		var next <-chan struct{}
		if !c.pinned {
			next = c.next()
		}
		now := c.now().UTC()
		off, within, ok := c.offset()
		if ok && within >= 0 && within <= most {
			return stamped(now.Add(-off).Add(within)), nil
		}
		if c.pinned {
			return Happened{}, ErrUnmeasured
		}
		select {
		case <-next:
		case <-ctx.Done():
			return Happened{}, ctx.Err()
		}
	}
}

// latest is the latest the fleet's time can be now.
func (c Clock) latest() time.Time {
	t, within, _ := c.read()
	return t.Add(within)
}

// earliest is the earliest the fleet's time can be now.
func (c Clock) earliest() time.Time {
	t, within, _ := c.read()
	return t.Add(-within)
}

// read is the fleet's time, its error and true, or this node's clock, none
// and false while there is no measure to correct it by.
func (c Clock) read() (time.Time, time.Duration, bool) {
	c.mustBeMade()
	now := c.now().UTC()
	if c.offset == nil {
		return now, 0, false
	}
	d, within, ok := c.offset()
	most := objstore.AssumedClockSkew
	if c.most > 0 {
		most = min(most, c.most)
	}
	if !ok || within < 0 || within > most {
		return now, 0, false
	}
	return now.Add(-d), within, true
}

// mustBeMade panics on a Clock [New] did not make (package doc, "Zero values
// fail closed").
func (c Clock) mustBeMade() {
	if !c.made {
		panic("fleettime: a zero Clock was read; build one with fleettime.New")
	}
}
