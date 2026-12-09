package coord_test

import (
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
)

// A RECORD WITH NO STORED INSTANT HAS STOOD FOR NOTHING. A write's answer
// carries none, and a reader that judged it would read it as older than any
// window: a send claim it had just taken would read as dead and be taken over.
// A stored instant stands once the window and the allowance have both passed on
// the reader's clock, and not a nanosecond before.
func TestAMissingStoredInstantHasStoodForNothing(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 6, 7, 42, 13, 0, time.UTC)
	window := time.Hour
	cases := map[string]struct {
		stored time.Time
		d      time.Duration
		stood  bool
	}{
		"no stored instant, no window":        {stored: time.Time{}, d: 0},
		"no stored instant, the window":       {stored: time.Time{}, d: window},
		"stored the window and allowance ago": {stored: now.Add(-window - coord.StoredClockAllowance), d: window, stood: true},
		"stored a nanosecond later than that": {stored: now.Add(-window - coord.StoredClockAllowance + 1), d: window},
	}
	for name, c := range cases {
		if got := coord.StoodFor(c.stored, now, c.d); got != c.stood {
			t.Errorf("%s: StoodFor = %v, want %v", name, got, c.stood)
		}
	}
}
