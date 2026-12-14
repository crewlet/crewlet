package coord

import "time"

// LogReading is a state log's clock as one judgment read it: its stream
// leader's, which the broker stamped every record of the log on, and so every
// instant an applier stored from one. It is [StoreNow]'s counterpart for a
// log, whose stamps its appliers keep as plain instants: a window that ages
// one is elapsed time on it, never on the reading node's clock (ADR-0210).
// THE ZERO VALUE IS UNREAD, and on it no window has passed: a judgment waits
// for a clock that reads rather than fire early on another.
type LogReading struct{ at time.Time }

// LogAt is a successful read of a log's clock, at. The caller keeps the read's
// error and logs or answers it; a failed read is the zero [LogReading].
func LogAt(at time.Time) LogReading { return LogReading{at: at.UTC()} }

// Read reports whether the log's clock answered this reading.
func (r LogReading) Read() bool { return !r.at.IsZero() }

// At is the log's instant, zero when unread: for a cutoff on the broker's own
// nanoseconds, such as a record's stored instant against a day before it.
func (r LogReading) At() time.Time { return r.at }

// Passed reports whether window has elapsed since stamp on the log's clock:
// never on an unread reading.
//
// STRICTLY PAST, IN THE STORE'S MICROSECONDS (truncation to the microsecond
// is its encoding): stamp is the broker's instant floored, so the raw one may
// lie up to a microsecond later, and a reading inside the edge's own
// microsecond may still be short of it. Judged on the next microsecond, no
// window passes early, and one passes at most a microsecond late (ADR-0210).
func (r LogReading) Passed(stamp time.Time, window time.Duration) bool {
	return r.Read() && r.at.Truncate(time.Microsecond).After(
		stamp.Add(window).Truncate(time.Microsecond))
}
