package coord_test

import (
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
)

// A LONGER ABSENCE OUTLIVES A SHORTER ONE THAT CAME AFTER IT, and nothing else does: an app
// that gives up only after a day is told by the day away, which an hour away since says
// nothing of, and one that gives up after an hour by the hour, its newest.
//
// Mutation: keep the newest alone, or every one, and this is red.
func TestALongerAbsenceOutlivesAShorterOneAfterIt(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 3, 14, 0, 0, 0, 0, time.UTC)
	rec, now := coord.EdgeRecord{StoredAt: coord.StoredOn[coord.InDeliveries](start)}, start
	// away has no node serve for that long, and the first that does write the record.
	away := func(long time.Duration) {
		t.Helper()
		now = now.Add(long)
		rec = rec.WentAway(coord.StoreNowOn[coord.InDeliveries](now))
		if err := rec.Validate(); err != nil {
			t.Fatal(err)
		}
		rec = rec.Resolved(coord.StoredOn[coord.InDeliveries](now))
	}
	lasted := func() (out []time.Duration) {
		for _, a := range rec.Absences {
			out = append(out, a.Lasted())
		}
		return out
	}
	const day = 24 * time.Hour
	for _, step := range []struct {
		away time.Duration
		kept []time.Duration
	}{
		{2 * time.Hour, []time.Duration{2 * time.Hour}},
		{day, []time.Duration{day}},
		{3 * time.Hour, []time.Duration{day, 3 * time.Hour}},
		{time.Hour, []time.Duration{day, 3 * time.Hour, time.Hour}},
		{3 * time.Hour, []time.Duration{day, 3 * time.Hour}},
	} {
		if away(step.away); !slices.Equal(lasted(), step.kept) {
			t.Fatalf("after %v away the record keeps %v, want %v", step.away, lasted(), step.kept)
		}
	}
	for long, want := range map[time.Duration]time.Duration{time.Hour: 3 * time.Hour, 4 * time.Hour: day, day: day, day + 1: 0} {
		if got, was := rec.Away(long); was != (want > 0) || got.Lasted() != want {
			t.Errorf("the newest absence of %v or more is one of %v, %v, want %v", long, got.Lasted(), was, want)
		}
	}
	now = now.Add(coord.DeliveryRetention)
	rec.StoredAt = coord.StoredOn[coord.InDeliveries](now)
	if away(time.Hour); !slices.Equal(lasted(), []time.Duration{time.Hour}) {
		t.Errorf("a retention after the others ended the record keeps %v, and they say nothing of who is quiet since", lasted())
	}
}

// READING A RECORD CHANGES NONE THAT SOMEBODY HOLDS: a memory hands out what it keeps, and
// two readers of one revision would otherwise write into each other's absence.
func TestResolvingARecordLeavesTheOneItWasGiven(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 3, 14, 0, 0, 0, 0, time.UTC)
	written := coord.EdgeRecord{Absences: []coord.EdgeAbsence{{From: coord.StoredOn[coord.InDeliveries](start)}}}
	read := written.Resolved(coord.StoredOn[coord.InDeliveries](start.Add(time.Hour)))
	if read.Absences[0].Lasted() != time.Hour || !written.Absences[0].Until.IsZero() {
		t.Errorf("read, the absence lasted %v, and the record as written now ends at %v", read.Absences[0].Lasted(), written.Absences[0].Until)
	}
}
