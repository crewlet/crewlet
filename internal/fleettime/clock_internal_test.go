package fleettime

import (
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/objstore"
)

// A CLOCK BRACKETS THE FLEET'S TIME, or is this node's own: a measured node
// reads its clock less its offset with the measure's error either side, and a
// node with no measure it may trust (none, a failed one, or one erring past the
// bound) reads its own clock on both edges, never a corrected one.
func TestAClockBracketsTheFleetsTimeOnlyWhileAMeasureBoundsIt(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	now := func() time.Time { return at }
	measured := func(d, within time.Duration, ok bool) func() (time.Duration, time.Duration, bool) {
		return func() (time.Duration, time.Duration, bool) { return d, within, ok }
	}
	for _, tc := range []struct {
		name             string
		clock            Clock
		earliest, latest time.Time
	}{
		{"no measure at all", New(now, nil), at, at},
		{"a node 40 minutes ahead, known within 2 s",
			New(now, measured(40*time.Minute, 2*time.Second, true)),
			at.Add(-40*time.Minute - 2*time.Second), at.Add(-40*time.Minute + 2*time.Second)},
		{"a node 3 minutes behind, known within 500 ms",
			New(now, measured(-3*time.Minute, 500*time.Millisecond, true)),
			at.Add(3*time.Minute - 500*time.Millisecond), at.Add(3*time.Minute + 500*time.Millisecond)},
		{"a measure that stands no more", New(now, measured(40*time.Minute, time.Second, false)),
			at, at},
		{"a measure erring past the assumed skew",
			New(now, measured(40*time.Minute, objstore.AssumedClockSkew+time.Second, true)), at, at},
		{"a measure erring past the bound a window asks",
			New(now, measured(40*time.Minute, 4*time.Minute, true)).WithinAtMost(3 * time.Minute),
			at, at},
		{"a measure within the bound a window asks",
			New(now, measured(40*time.Minute, 2*time.Minute, true)).WithinAtMost(3 * time.Minute),
			at.Add(-42 * time.Minute), at.Add(-38 * time.Minute)},
	} {
		if got := tc.clock.earliest(); !got.Equal(tc.earliest) {
			t.Errorf("%s: earliest %s, want %s", tc.name, got, tc.earliest)
		}
		if got := tc.clock.latest(); !got.Equal(tc.latest) {
			t.Errorf("%s: latest %s, want %s", tc.name, got, tc.latest)
		}
	}
}

// A CLOCK NOBODY BUILT IS A WIRING FAULT, never the wall clock: read, it
// panics naming the constructor, so the fault is found where it is made.
func TestAZeroClockPanicsNamingNew(t *testing.T) {
	t.Parallel()
	defer func() {
		got, _ := recover().(string)
		if !strings.Contains(got, "fleettime.New") {
			t.Fatalf("reading a zero Clock recovered %q, want a panic naming fleettime.New", got)
		}
	}()
	var zero Clock
	if !zero.IsZero() || New(nil, nil).IsZero() {
		t.Fatal("IsZero does not tell a Clock New made from the zero one")
	}
	zero.DeadlineIn(time.Minute)
	t.Fatal("a zero Clock minted a deadline")
}
