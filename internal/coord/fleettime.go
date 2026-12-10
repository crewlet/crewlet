package coord

import (
	"time"

	"github.com/crewlet/crewlet/internal/objstore"
)

// FleetTime is this node's reading of the fleet's clock as an interval: its
// clock less its measured offset (ADR-0201), the measure's error either side.
// An instant another node will judge is STAMPED at the latest, and one another
// node stamped is JUDGED at the earliest, so a window L is honoured between
// two measured nodes for [L, L + 2(w_stamp + w_judge)] of true time and no
// token carries the stamper's error (ADR-0203). Unmeasured, or past
// [objstore.AssumedClockSkew], both edges are this node's own clock: today's
// rule, early or late by two raw clocks' difference, confined to the first
// beats after a boot and a register outage. The zero value is the wall clock.
type FleetTime struct {
	now    func() time.Time
	offset func() (d, within time.Duration, ok bool)
	most   time.Duration
}

// NewFleetTime is fleet time over this node's clock now and its measured
// offset from the fleet's (the engine's fleet clock), positive ahead. Either
// may be nil: the wall clock, and no measure.
func NewFleetTime(now func() time.Time, offset func() (d, within time.Duration, ok bool)) FleetTime {
	return FleetTime{now: now, offset: offset}
}

// WithinAtMost is f counting a measure whose error passes most as none, for a
// window something else bounds tighter than [objstore.AssumedClockSkew] does:
// a replay guard whose record lives a fixed age, say.
func (f FleetTime) WithinAtMost(most time.Duration) FleetTime {
	f.most = most
	return f
}

// Latest is the latest the fleet's time can be now: what an instant another
// node judges is stamped at.
func (f FleetTime) Latest() time.Time {
	t, within := f.read()
	return t.Add(within)
}

// Earliest is the earliest the fleet's time can be now: what an instant
// another node stamped is judged at.
func (f FleetTime) Earliest() time.Time {
	t, within := f.read()
	return t.Add(-within)
}

// read is the fleet's time and its error, or this node's clock and none
// while there is no measure to correct it by.
func (f FleetTime) read() (time.Time, time.Duration) {
	now := time.Now().UTC()
	if f.now != nil {
		now = f.now().UTC()
	}
	if f.offset == nil {
		return now, 0
	}
	d, within, ok := f.offset()
	most := objstore.AssumedClockSkew
	if f.most > 0 {
		most = min(most, f.most)
	}
	if !ok || within < 0 || within > most {
		return now, 0
	}
	return now.Add(-d), within
}
