package incarnation

import "time"

// Instant is a time as one process's clock read it: At, and that process's
// incarnation in Clock, "" where it is not known.
//
// TWO ARE ORDERED ON ONE CLOCK ALONE. Two nodes' clocks differ by an amount
// nothing here measures, so an order read across them could be the wrong one. By
// the incarnation and not the node's id, which names a placement: its next
// process may run on another host.
type Instant struct {
	At    time.Time
	Clock string
}

// IsZero reports whether i is no time at all.
func (i Instant) IsZero() bool { return i.At.IsZero() }

// SameClock reports whether i and o were read on one clock, and that clock known.
func (i Instant) SameClock(o Instant) bool { return i.Clock != "" && i.Clock == o.Clock }

// After reports whether i is known to be past o: never where either is no time or
// they were not read on one clock.
func (i Instant) After(o Instant) bool {
	return i.SameClock(o) && !i.IsZero() && !o.IsZero() && i.At.After(o.At)
}

// Latest is what stands for i and next together where one is kept: the later on
// one clock, and next where they are not ordered. An instant that is no time gives
// way to the other.
func (i Instant) Latest(next Instant) Instant {
	if next.IsZero() || i.After(next) {
		return i
	}
	return next
}
