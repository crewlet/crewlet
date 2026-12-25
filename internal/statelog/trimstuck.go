package statelog

import (
	"fmt"
	"time"
)

// TrimStuckAfter is how long a log's trim may go without a run, or without
// removing what a run permitted, before `trim_blocked` says so: FIVE TICKS. A
// duty holder that dies right after a tick leaves its lease of three to lapse,
// and the next node takes it up to a tick later, so four ticks without a run is
// an ordinary handover. The fifth is not.
const TrimStuckAfter = 5 * TrimInterval

// TrimStuck is one log's trim at a standstill that no term explains: the row it
// publishes says what holds a trim that runs, and nothing of one that does not.
// The zero value is a trim nobody has seen stand still.
type TrimStuck struct {
	// Idle is how long this node has watched the log's published row stay as it
	// was, on its own clock and from its own first look: a fleet that was off
	// for a night, or whose clocks differ, ages no row.
	Idle time.Duration

	// Owed is how long the log has held records a tick permitted removing, from
	// the first such tick to the last: a purge the broker refuses each time.
	Owed time.Duration

	// Last is when the trim last ran on this log and By is the node it ran on,
	// both zero where it never has at the log's present generation.
	Last time.Time
	By   string

	// Why is what this node knows of the reason, empty for nothing.
	Why string
}

// said is the standstill as the alarm says it on its log's line, and false
// while it is none.
func (s TrimStuck) said() (string, bool) {
	var detail string
	switch {
	case s.Idle > TrimStuckAfter:
		last := "it has not run yet at this log's present generation"
		if !s.Last.IsZero() {
			last = fmt.Sprintf("it last ran at %s on %s", s.Last.UTC().Format(time.RFC3339), s.By)
		}
		detail = fmt.Sprintf("the trim has not run for at least %s (%s)", spoken(s.Idle), last)
	case s.Owed > TrimStuckAfter:
		detail = fmt.Sprintf("the trim has run for %s without removing the records it may remove "+
			"(it last ran at %s on %s)", spoken(s.Owed), s.Last.UTC().Format(time.RFC3339), s.By)
	default:
		return "", false
	}
	if s.Why != "" {
		detail += ": " + s.Why
	}
	return detail, true
}

// longest is the figure two standing logs are compared by.
func (s TrimStuck) longest() time.Duration { return max(s.Idle, s.Owed) }
