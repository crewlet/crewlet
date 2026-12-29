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

// A PINNED CLOCK IS ONE READING: this node's clock and its measure are read
// once, at the pin, and every later stamp and judgement is made on the edges
// that reading gave, however far the clock and the measure have moved since,
// and a cap set on the pin holds that same reading to it.
func TestAPinnedClockKeepsItsOneReading(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	var reads, measures int
	live := New(func() time.Time {
		reads++
		return at.Add(time.Duration(reads) * time.Minute)
	}, func() (time.Duration, time.Duration, bool) {
		measures++
		return time.Duration(measures) * time.Second, 2 * time.Second, true
	})
	pinned := live.Pinned()
	earliest, latest := at.Add(time.Minute-3*time.Second), at.Add(time.Minute+time.Second)
	for i := range 3 {
		if got := pinned.earliest(); !got.Equal(earliest) {
			t.Errorf("read %d: earliest %s, want the pin's %s", i, got, earliest)
		}
		if got := pinned.latest(); !got.Equal(latest) {
			t.Errorf("read %d: latest %s, want the pin's %s", i, got, latest)
		}
	}
	// A CAP ON THE PIN HOLDS THE SAME READING TO IT: under the measure's 2s it
	// counts the measure as none and reads the pin's raw clock, no new read.
	if got := pinned.WithinAtMost(time.Second).latest(); !got.Equal(at.Add(time.Minute)) {
		t.Errorf("the pin capped under its measure reads %s, want its raw %s", got, at.Add(time.Minute))
	}
	if got := pinned.WithinAtMost(2 * time.Second).latest(); !got.Equal(latest) {
		t.Errorf("the pin capped at its measure reads %s, want the pin's %s", got, latest)
	}
	if reads != 1 || measures != 1 {
		t.Errorf("pinning then reading six times read the clock %d and the measure %d times, want once each",
			reads, measures)
	}
	if got, want := live.earliest(), at.Add(2*time.Minute-4*time.Second); !got.Equal(want) {
		t.Errorf("control: the live clock's second reading's earliest is %s, want %s", got, want)
	}
	if got := New(func() time.Time { return at }, nil).Pinned().latest(); !got.Equal(at) {
		t.Errorf("an unmeasured clock pinned reads %s, want its own %s", got, at)
	}
}

// A ZERO CLOCK PANICS AT THE PIN, as at every other read: pinning it is the
// wiring fault, found where it is made.
func TestPinningAZeroClockPanicsNamingNew(t *testing.T) {
	t.Parallel()
	defer func() {
		got, _ := recover().(string)
		if !strings.Contains(got, "fleettime.New") {
			t.Fatalf("pinning a zero Clock recovered %q, want a panic naming fleettime.New", got)
		}
	}()
	Clock{}.Pinned()
	t.Fatal("a zero Clock was pinned")
}

// AN UNMEASURED MINT IS REPORTED, AND STAMPED AS STARTED STAMPS: the report
// rides on the stamp's own reading, so a caller counting the instants it mints
// unmeasured counts exactly the ones stamped on this node's own clock, and the
// stamp is Started's latest edge whichever way the report goes.
func TestStartedMeasuredStampsWhatStartedStampsAndSaysWhetherAMeasureBoundIt(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)
	now := func() time.Time { return at }
	measured := func(d, within time.Duration, ok bool) func() (time.Duration, time.Duration, bool) {
		return func() (time.Duration, time.Duration, bool) { return d, within, ok }
	}
	for _, tc := range []struct {
		name     string
		clock    Clock
		stamp    time.Time
		measured bool
	}{
		{"no measure at all", New(now, nil), at, false},
		{"a measure within the cap", New(now, measured(time.Minute, 2*time.Second, true)).
			WithinAtMost(WindowClockErr), at.Add(-time.Minute + 2*time.Second), true},
		{"a failed measure", New(now, measured(time.Minute, 2*time.Second, false)), at, false},
		{"a measure past the cap", New(now, measured(time.Minute, WindowClockErr+time.Second, true)).
			WithinAtMost(WindowClockErr), at, false},
	} {
		got, ok := tc.clock.StartedMeasured()
		if !got.Shown().Equal(tc.stamp) || ok != tc.measured {
			t.Errorf("%s: StartedMeasured = %v, %v; want %v, %v", tc.name, got.Shown(), ok,
				tc.stamp, tc.measured)
		}
		if want := tc.clock.Started(); !got.Equal(want) {
			t.Errorf("%s: StartedMeasured stamps %v, Started %v: one formula, two answers",
				tc.name, got.Shown(), want.Shown())
		}
	}
}

// A COUNTER'S NUMBER IS NEVER GIVEN OUT TWICE, NOR OUT OF A CLOCK NOBODY
// MEASURED: a node whose clock runs years ahead gives the fleet's time, and one
// that can't tell goes by the earlier of its own and another clock's, or counts up
// by one. Mutations: read an unmeasured node's own clock, or the later of the two,
// and one end puts the number years out of every later one's reach; hold a measured
// clock to the other one.
func TestACountersNumberIsTheFleetsTimeOrOneMore(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC)
	const years = 10 * 365 * 24 * time.Hour
	now := func() time.Time { return at }
	ahead := func(within time.Duration, ok bool) Clock {
		return New(func() time.Time { return at.Add(years) },
			func() (time.Duration, time.Duration, bool) { return years, within, ok })
	}
	fleet := uint64(at.UnixMilli())
	for _, tc := range []struct {
		name       string
		clock      Clock
		last, want uint64
		stamped    time.Time
	}{
		{"nothing given out yet", New(now, nil), 0, fleet, time.Time{}},
		{"a count from before", New(now, nil), 7, fleet, time.Time{}},
		{"given out in this millisecond", New(now, nil), fleet, fleet + 1, time.Time{}},
		{"above the fleet's time already", New(now, nil), fleet + 5000, fleet + 5001, time.Time{}},
		{"years ahead, measured", ahead(time.Second, true), 7, fleet, time.Time{}},
		{"a measure past a window's cap", ahead(time.Minute, true).WithinAtMost(WindowClockErr), 7, fleet, time.Time{}},
		{"years ahead, unmeasured", ahead(time.Second, false), 7, 8, time.Time{}},
		{"a measure past the assumed skew", ahead(objstore.AssumedClockSkew+time.Second, true), 7, 8, time.Time{}},
		{"a clock before 1970", New(func() time.Time { return time.Unix(-9, 0) }, nil), 7, 8, time.Time{}},
		{"years ahead, unmeasured, held to a stamp", ahead(time.Second, false), 7, fleet, at},
		{"a stamp years ahead of this node", New(now, func() (time.Duration, time.Duration, bool) { return 0, 0, false }), 7, fleet, at.Add(years)},
		{"with no fleet, held to a stamp", New(func() time.Time { return at.Add(years) }, nil), 7, fleet, at},
		{"a stamp years behind", New(now, nil), 7, uint64(at.Add(-years).UnixMilli()), at.Add(-years)},
		{"a stamp behind the last one", ahead(time.Second, false), fleet, fleet + 1, at.Add(-time.Minute)},
		{"measured, and a stamp years behind", ahead(time.Second, true), 7, fleet, at.Add(-years)},
	} {
		got, measured := tc.clock.NumberPast(tc.last, tc.stamped)
		if got != tc.want || measured != tc.clock.MeasuresNumbers() {
			t.Errorf("%s: the number past %d is %d, measured %v, want %d, %v", tc.name, tc.last, got, measured,
				tc.want, tc.clock.MeasuresNumbers())
		}
	}
}
