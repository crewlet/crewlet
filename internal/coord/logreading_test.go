package coord_test

import (
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
)

// A WINDOW ON A LOG'S STAMP PASSES ONLY PAST ITS EDGE'S MICROSECOND, AND NEVER
// UNREAD: the stamp is the broker's instant floored to the microsecond the
// store keeps, so a reading inside the edge's microsecond may be short of it,
// and an unread clock ages nothing (ADR-0210).
//
// Mutations: compare raw nanoseconds or not strictly, or pass a window on an
// unread reading, and a case goes red.
func TestALogWindowPassesOnlyPastItsEdgesMicrosecond(t *testing.T) {
	t.Parallel()
	stamp := time.Date(2031, 4, 2, 3, 0, 0, 1000, time.UTC)
	edge := stamp.Add(time.Minute)
	for _, c := range []struct {
		name   string
		log    coord.LogReading
		passed bool
	}{
		{"at the edge", coord.LogAt(edge), false},
		{"inside the edge's microsecond", coord.LogAt(edge.Add(999 * time.Nanosecond)), false},
		{"a microsecond past it", coord.LogAt(edge.Add(time.Microsecond)), true},
		{"unread, whatever the stamp", coord.LogReading{}, false},
	} {
		if got := c.log.Passed(stamp, time.Minute); got != c.passed {
			t.Errorf("%s: passed %v, want %v", c.name, got, c.passed)
		}
	}
	if got := (coord.LogReading{}).Passed(time.Time{}, 0); got {
		t.Error("an unread reading passed a window on a zero stamp")
	}
	east := time.FixedZone("east", 3*3600)
	if r := coord.LogAt(edge.In(east)); !r.Read() || r.At().Location() != time.UTC || !r.At().Equal(edge) {
		t.Errorf("a reading in another zone reads %v (read %v), want %v in UTC", r.At(), r.Read(), edge)
	}
}
