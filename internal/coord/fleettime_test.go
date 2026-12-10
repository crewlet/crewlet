package coord_test

import (
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/objstore"
)

// FLEET TIME BRACKETS THE FLEET'S CLOCK, or is this node's own: a measured node
// reads its clock less its offset with the measure's error either side, and a
// node with no measure it may trust (none, a failed one, or one erring past the
// bound) reads its own clock on both edges, never a corrected one.
func TestFleetTimeBracketsTheFleetsClockOnlyWhileAMeasureBoundsIt(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	now := func() time.Time { return at }
	measured := func(d, within time.Duration, ok bool) func() (time.Duration, time.Duration, bool) {
		return func() (time.Duration, time.Duration, bool) { return d, within, ok }
	}
	for _, tc := range []struct {
		name             string
		clock            coord.FleetTime
		earliest, latest time.Time
	}{
		{"no measure at all", coord.NewFleetTime(now, nil), at, at},
		{"a node 40 minutes ahead, known within 2 s",
			coord.NewFleetTime(now, measured(40*time.Minute, 2*time.Second, true)),
			at.Add(-40*time.Minute - 2*time.Second), at.Add(-40*time.Minute + 2*time.Second)},
		{"a node 3 minutes behind, known within 500 ms",
			coord.NewFleetTime(now, measured(-3*time.Minute, 500*time.Millisecond, true)),
			at.Add(3*time.Minute - 500*time.Millisecond), at.Add(3*time.Minute + 500*time.Millisecond)},
		{"a measure that stands no more", coord.NewFleetTime(now, measured(40*time.Minute, time.Second, false)),
			at, at},
		{"a measure erring past the assumed skew",
			coord.NewFleetTime(now, measured(40*time.Minute, objstore.AssumedClockSkew+time.Second, true)), at, at},
		{"a measure erring past the bound a window asks",
			coord.NewFleetTime(now, measured(40*time.Minute, 4*time.Minute, true)).WithinAtMost(3 * time.Minute),
			at, at},
		{"a measure within the bound a window asks",
			coord.NewFleetTime(now, measured(40*time.Minute, 2*time.Minute, true)).WithinAtMost(3 * time.Minute),
			at.Add(-42 * time.Minute), at.Add(-38 * time.Minute)},
	} {
		if got := tc.clock.Earliest(); !got.Equal(tc.earliest) {
			t.Errorf("%s: earliest %s, want %s", tc.name, got, tc.earliest)
		}
		if got := tc.clock.Latest(); !got.Equal(tc.latest) {
			t.Errorf("%s: latest %s, want %s", tc.name, got, tc.latest)
		}
	}
}
