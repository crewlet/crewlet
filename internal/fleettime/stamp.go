package fleettime

import "time"

// EACH STAMP'S FIELD HAS ITS OWN NAME so the five struct types differ in
// their underlying type too: with one field name, Deadline(lapse) would be a
// legal conversion and the polarity a type keeps would be one cast away.

// Deadline promises its holder at least the window it was minted for: never
// read as passed early by any node (package doc, "Four promises"). The zero
// Deadline has passed.
type Deadline struct{ deadline time.Time }

// Passed reports whether d has passed on c, judged at the earliest the fleet's
// time can be. The zero Deadline has.
func (d Deadline) Passed(c Clock) bool {
	return d.deadline.IsZero() || !c.earliest().Before(d.deadline)
}

// Plus is d moved later by linger: how long a record answers past it, or an
// allowance a judge grants. The zero Deadline stays zero, and passed.
func (d Deadline) Plus(linger time.Duration) Deadline {
	if d.deadline.IsZero() {
		return d
	}
	return Deadline{deadline: d.deadline.Add(linger)}
}

// Sooner is whichever of d and other passes first, a zero one first of all:
// the deadline that keeps both promises.
func (d Deadline) Sooner(other Deadline) Deadline {
	switch {
	case d.deadline.IsZero(), other.deadline.IsZero():
		return Deadline{}
	case other.deadline.Before(d.deadline):
		return other
	}
	return d
}

// Later is whichever of d and other passes last: the deadline that keeps the
// longer promise, never shortening either. The zero Deadline has passed
// already, so it gives way to any other, and a fold that starts from it
// starts with nothing held.
func (d Deadline) Later(other Deadline) Deadline {
	if other.deadline.After(d.deadline) {
		return other
	}
	return d
}

// Until is the least time left before d passes on c, read at the earliest
// the fleet's time can be, never negative: zero once [Deadline.Passed]. A
// DOOR (package doc): a duration leaves here for a local timer or a context
// that must not end before d does, or a header's max-age that must not
// outlive [Deadline.Passed] on c. Zero for the zero Deadline.
func (d Deadline) Until(c Clock) time.Duration {
	if d.deadline.IsZero() {
		return 0
	}
	return max(d.deadline.Sub(c.earliest()), 0)
}

// Past is the least time since d passed on c, read at the earliest the fleet's
// time can be, the edge [Deadline.Passed] judges at, never negative: zero
// before. A DOOR (package doc): a duration leaves here for an alarm over what
// was due by d. Zero for the zero Deadline, which was never due.
func (d Deadline) Past(c Clock) time.Duration {
	if d.deadline.IsZero() {
		return 0
	}
	return max(c.earliest().Sub(d.deadline), 0)
}

// IsZero reports the zero Deadline, as its time's IsZero does.
func (d Deadline) IsZero() bool { return d.deadline.IsZero() }

// Equal reports whether d and other are one instant.
func (d Deadline) Equal(other Deadline) bool { return d.deadline.Equal(other.deadline) }

// Shown is d's instant for display, a log line or an encoding; never judged
// (package doc, "The doors").
func (d Deadline) Shown() time.Time { return d.deadline }

// MarshalJSON is time.Time's.
func (d Deadline) MarshalJSON() ([]byte, error) { return d.deadline.MarshalJSON() }

// UnmarshalJSON is time.Time's, in UTC.
func (d *Deadline) UnmarshalJSON(b []byte) error { return unmarshal(b, &d.deadline) }

// StoredDeadline is a deadline a decoder read back from its own encoding. Its
// caller carries the `//fleettime:decode` marker (package doc, "The doors").
func StoredDeadline(t time.Time) Deadline { return Deadline{deadline: t.UTC()} }

// CalendarDeadline is a calendar window's end as the deadline a holder waits
// on before the next window: a boundary every node computes alike from the
// window's label and zone, so no clock's reading, judged at the earliest
// ([Deadline.Passed]). Its caller carries the `//fleettime:calendar` marker
// (package doc, "The doors").
func CalendarDeadline(end time.Time) Deadline { return Deadline{deadline: end.UTC()} }

// Lapse promises its grantor at most the window it was minted for: never
// honoured late by any node. The zero Lapse has passed.
type Lapse struct{ lapse time.Time }

// Passed reports whether l has passed on c, judged at the latest the fleet's
// time can be. The zero Lapse has.
func (l Lapse) Passed(c Clock) bool {
	return l.lapse.IsZero() || !c.latest().Before(l.lapse)
}

// Sooner is whichever of l and other passes first, a zero one first of all:
// the lapse that keeps both promises.
func (l Lapse) Sooner(other Lapse) Lapse {
	switch {
	case l.lapse.IsZero(), other.lapse.IsZero():
		return Lapse{}
	case other.lapse.Before(l.lapse):
		return other
	}
	return l
}

// After reports whether l passes later than other, by the two stamps alone
// and no clock: which of two grants outlasts the other, or a lapse held to a
// bound minted beside it. The zero Lapse has passed, so it is After none, and
// every other Lapse is After it.
func (l Lapse) After(other Lapse) bool { return l.lapse.After(other.lapse) }

// Until is the most time left before l passes on c, counted to the latest the
// fleet's time can be, the edge [Lapse.Passed] judges at, never negative: zero
// exactly when Passed. A DOOR (package doc): a duration leaves here for a
// local timer that must fire no later than l does. Zero for the zero Lapse.
func (l Lapse) Until(c Clock) time.Duration {
	if l.lapse.IsZero() {
		return 0
	}
	return max(l.lapse.Sub(c.latest()), 0)
}

// Truncate is l rounded down to a multiple of d since the zero time, as its
// time's Truncate rounds: never later, so it keeps a lapse's promise, for a
// lapse an encoding holds only to the second. The zero Lapse stays zero.
func (l Lapse) Truncate(d time.Duration) Lapse { return Lapse{lapse: l.lapse.Truncate(d)} }

// IsZero reports the zero Lapse, as its time's IsZero does.
func (l Lapse) IsZero() bool { return l.lapse.IsZero() }

// Equal reports whether l and other are one instant.
func (l Lapse) Equal(other Lapse) bool { return l.lapse.Equal(other.lapse) }

// Shown is l's instant for display, a log line or an encoding; never judged.
func (l Lapse) Shown() time.Time { return l.lapse }

// MarshalJSON is time.Time's.
func (l Lapse) MarshalJSON() ([]byte, error) { return l.lapse.MarshalJSON() }

// UnmarshalJSON is time.Time's, in UTC.
func (l *Lapse) UnmarshalJSON(b []byte) error { return unmarshal(b, &l.lapse) }

// MarshalYAML is time.Time's, so a document a lapse sits in keeps its bytes.
func (l Lapse) MarshalYAML() (any, error) { return l.lapse, nil }

// UnmarshalYAML is time.Time's, in UTC. The YAML decoder's callback form, so
// this package imports no YAML library; a null never reaches it.
func (l *Lapse) UnmarshalYAML(decode func(any) error) error {
	var t time.Time
	if err := decode(&t); err != nil {
		return err
	}
	l.lapse = t.UTC()
	return nil
}

// StoredLapse is a lapse a decoder read back from its own encoding. Its caller
// carries the `//fleettime:decode` marker.
func StoredLapse(t time.Time) Lapse { return Lapse{lapse: t.UTC()} }

// Started is the start of an age counted for its holder: never aged early by
// any node. The zero Started is never older than anything.
type Started struct{ started time.Time }

// Older reports whether more than d has passed since s on c, aged from the
// earliest the fleet's time can be. The zero Started never is: a missing
// start ends nothing early.
func (s Started) Older(c Clock, d time.Duration) bool {
	return !s.started.IsZero() && s.Age(c) > d
}

// Age is the least time that can have passed since s on c, read at the
// earliest the fleet's time can be, never negative. A DOOR (package doc): a
// duration leaves here for a record of how long something ran, a refusal's
// words, or a window its holder keeps open at least this long. Zero for the
// zero Started.
func (s Started) Age(c Clock) time.Duration {
	if s.started.IsZero() {
		return 0
	}
	return max(c.earliest().Sub(s.started), 0)
}

// Ahead reports whether s is more than slack later than the latest the
// fleet's time can be on c: a start no node could have stamped yet, which a
// judge refuses as forged or as a clock run wild. Another node's start stands
// up to twice its measure's error past the fleet's time, so slack covers
// that ([Clock.WithinAtMost]). The zero Started never is.
func (s Started) Ahead(c Clock, slack time.Duration) bool {
	return !s.started.IsZero() && s.started.After(c.latest().Add(slack))
}

// After reports whether s is later than other, by the two stamps alone and
// no clock: an ordering of records, or a later stamp clamped to an earlier.
// Two nodes' stamps order within their measures' error.
func (s Started) After(other Started) bool { return s.started.After(other.started) }

// SurelyAfter reports whether s began after h happened, as
// [Happened.SurelyAfter] judges two events: a start is stamped at the latest edge
// too. A START'S MINT WAITS FOR NO MEASURE, so this holds for one stamped on a
// measure within [WindowClockErr], or on a clock no further off. A zero either
// side is never after.
func (s Started) SurelyAfter(h Happened) bool { return Happened{at: s.started}.SurelyAfter(h) }

// Before reports whether s is earlier than d, by the two stamps alone and no
// clock: a lifetime that ends after it starts.
func (s Started) Before(d Deadline) bool { return s.started.Before(d.deadline) }

// Deadline is d after s: a lifetime counted from a start, such as a sign-in's
// absolute deadline. The zero Started's is the zero Deadline, passed.
func (s Started) Deadline(d time.Duration) Deadline {
	if s.started.IsZero() {
		return Deadline{}
	}
	return Deadline{deadline: s.started.Add(d)}
}

// IsZero reports the zero Started, as its time's IsZero does.
func (s Started) IsZero() bool { return s.started.IsZero() }

// Equal reports whether s and other are one instant.
func (s Started) Equal(other Started) bool { return s.started.Equal(other.started) }

// Shown is s's instant for display, a log line or an encoding; never judged.
func (s Started) Shown() time.Time { return s.started }

// MarshalJSON is time.Time's.
func (s Started) MarshalJSON() ([]byte, error) { return s.started.MarshalJSON() }

// UnmarshalJSON is time.Time's, in UTC.
func (s *Started) UnmarshalJSON(b []byte) error { return unmarshal(b, &s.started) }

// StoredStarted is a start a decoder read back from its own encoding. Its
// caller carries the `//fleettime:decode` marker.
func StoredStarted(t time.Time) Started { return Started{started: t.UTC()} }

// Proved is the start of an age counted for its grantor: never counted fresh
// late by any node. The zero Proved is never fresh.
type Proved struct{ proved time.Time }

// Fresh reports whether less than d has passed since p on c, judged at the
// latest the fleet's time can be. The zero Proved never is.
func (p Proved) Fresh(c Clock, d time.Duration) bool {
	return !p.proved.IsZero() && c.latest().Before(p.proved.Add(d))
}

// Lapse is d after p: the end of a window counted from a proof, which its
// grantor stops honouring once the latest reaches it ([Lapse.Passed]), so
// judged as [Proved.Fresh] judges p. The zero Proved's is the zero Lapse,
// passed.
func (p Proved) Lapse(d time.Duration) Lapse {
	if p.proved.IsZero() {
		return Lapse{}
	}
	return Lapse{lapse: p.proved.Add(d)}
}

// Age is the most time that can have passed since p on c, read at the latest
// the fleet's time can be, never negative. A DOOR (package doc): a duration
// leaves here for a refusal's words or an alarm, which must never read a
// proof younger than its grantor would. Zero for the zero Proved.
func (p Proved) Age(c Clock) time.Duration {
	if p.proved.IsZero() {
		return 0
	}
	return max(c.latest().Sub(p.proved), 0)
}

// After reports whether p is later than other, by the two stamps alone and
// no clock: the newer of two proofs. Two nodes' proofs order within their
// measures' error.
func (p Proved) After(other Proved) bool { return p.proved.After(other.proved) }

// IsZero reports the zero Proved, as its time's IsZero does.
func (p Proved) IsZero() bool { return p.proved.IsZero() }

// Equal reports whether p and other are one instant.
func (p Proved) Equal(other Proved) bool { return p.proved.Equal(other.proved) }

// Shown is p's instant for display, a log line or an encoding; never judged.
func (p Proved) Shown() time.Time { return p.proved }

// MarshalJSON is time.Time's.
func (p Proved) MarshalJSON() ([]byte, error) { return p.proved.MarshalJSON() }

// UnmarshalJSON is time.Time's, in UTC.
func (p *Proved) UnmarshalJSON(b []byte) error { return unmarshal(b, &p.proved) }

// Happened is when something happened, for any node to order against
// another's: stamped at the latest edge on a clock held to [WindowClockErr]
// ([Clock.Happened]), so it happened within [at − 2·WindowClockErr, at]. The
// zero Happened orders against nothing.
type Happened struct{ at time.Time }

// SurelyAfter reports whether h happened after o whatever either stamp's
// error: h's earliest possible instant is past o's latest. A zero either side
// is never after, nor before.
func (h Happened) SurelyAfter(o Happened) bool {
	return !h.at.IsZero() && !o.at.IsZero() && h.at.Add(-2*WindowClockErr).After(o.at)
}

// Later is whichever of h and other is stamped later, by the two stamps alone and
// no clock: the one bound that covers both, for a record that keeps the last of
// several. The zero Happened gives way to any other.
func (h Happened) Later(other Happened) Happened {
	if other.at.After(h.at) {
		return other
	}
	return h
}

// IsZero reports the zero Happened, as its time's IsZero does.
func (h Happened) IsZero() bool { return h.at.IsZero() }

// Equal reports whether h and other are one instant.
func (h Happened) Equal(other Happened) bool { return h.at.Equal(other.at) }

// Shown is h's instant for display, a log line, an encoding or a sort; never
// judged.
func (h Happened) Shown() time.Time { return h.at }

// MarshalJSON is time.Time's.
func (h Happened) MarshalJSON() ([]byte, error) { return h.at.MarshalJSON() }

// UnmarshalJSON is time.Time's, in UTC.
func (h *Happened) UnmarshalJSON(b []byte) error { return unmarshal(b, &h.at) }

// StoredHappened is an instant a decoder read back from its own encoding. Its
// caller carries the `//fleettime:decode` marker.
func StoredHappened(t time.Time) Happened { return Happened{at: t.UTC()} }

// unmarshal decodes b as time.Time does into at, in UTC; JSON null leaves it
// as it was, as time.Time's own does.
func unmarshal(b []byte, at *time.Time) error {
	if err := at.UnmarshalJSON(b); err != nil {
		return err
	}
	*at = at.UTC()
	return nil
}
