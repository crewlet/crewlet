package store_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/store"
)

// segmentEnd is one segment's completion as the turn loop writes it: its own
// start and span, and on the record that ends the turn its whole tally.
func segmentEnd(t *testing.T, id string, at time.Time, agent, turn string, start time.Time,
	span time.Duration, tally *types.TurnTally) store.EventRecord {

	t.Helper()
	return usageRecord(t, id, "turn_completed", at, agent, types.TurnCompleted{
		Agent: agent, AgentHandle: "dev", RoleName: "Dev", TurnID: turn, Suspended: tally == nil,
		StartedAt: start, EndedAt: start.Add(span), DurationMS: int(span.Milliseconds()), Turn: tally,
	})
}

// busyOn is a seat's busy time in one window as the node derives it.
func busyOn(t *testing.T, db *store.DB, w store.UsageWindow, seat string) time.Duration {
	t.Helper()
	day, err := db.UsageForDay(t.Context(), w)
	if err != nil {
		t.Fatalf("derive %s..%s: %v", w.Start, w.End, err)
	}
	for _, s := range day.Seats {
		if s.AgentID == seat {
			return s.Turns.Busy
		}
	}
	return 0
}

// A TURN'S BUSY TIME IS EVERY SEGMENT'S SPAN ON THE DAYS IT FALLS ON: a
// segment that crosses midnight counts its seconds on each day, a parked one
// counts though its turn has not ended, the time between segments counts on
// none, and the days hold exactly the turn's tally once it ends; the day before
// is fingerprinted again when a segment ending after midnight lands.
// Mutation: count a segment on the day its record falls on, or drop the
// fingerprint's branch for rows after the day, and a check fails.
func TestATurnsBusyTimeIsItsSegmentsSpansOnTheDaysTheyFallOn(t *testing.T) {
	t.Parallel()
	db := open(t)
	at := func(d, h, m int) time.Time { return time.Date(2026, 9, d, h, m, 0, 0, time.UTC) }
	before, after := usageDayOf(at(23, 0, 0), at(24, 0, 0)), usageDayOf(at(24, 0, 0), at(25, 0, 0))
	if err := db.Events().Append(t.Context(),
		segmentEnd(t, "s1", at(23, 22, 0), "seat-1", "t-1", at(23, 21, 0), time.Hour, nil)); err != nil {
		t.Fatal(err)
	}
	if got := busyOn(t, db, before, "seat-1"); got != time.Hour {
		t.Errorf("a parked segment counts %s on its day, want 1h0m0s", got)
	}
	mark, err := db.UsageMark(t.Context(), before)
	if err != nil {
		t.Fatal(err)
	}
	// RESUMED at 23:30 and ended at 01:15 the next day, recorded a little
	// later: its tally is both segments' spans.
	tally := types.TurnTally{DurationMS: int((time.Hour + 105*time.Minute).Milliseconds())}
	if err := db.Events().Append(t.Context(), segmentEnd(t, "s2", at(24, 1, 16), "seat-1", "t-1",
		at(23, 23, 30), 105*time.Minute, &tally)); err != nil {
		t.Fatal(err)
	}
	if moved, err := db.UsageMark(t.Context(), before); err != nil || moved == mark {
		t.Errorf("the day before's fingerprint is %+v after a segment it holds ended after midnight, "+
			"want it moved from %+v (%v)", moved, mark, err)
	}
	first, second := busyOn(t, db, before, "seat-1"), busyOn(t, db, after, "seat-1")
	if first != 90*time.Minute || second != 75*time.Minute {
		t.Errorf("the turn counts %s and %s on its two days, want 1h30m0s and 1h15m0s", first, second)
	}
	if whole := time.Duration(tally.DurationMS) * time.Millisecond; first+second != whole {
		t.Errorf("the days hold %s of the turn, want its tally's %s", first+second, whole)
	}
}

// A SEGMENT STILL RUNNING COUNTS FROM ITS START TO THE READ, cut at midnight;
// once its end is measured it counts to that end however late the read, and
// once the store holds its record it counts by it alone and is named held.
// Mutation: count a measured segment to the read, or beside its own record,
// and a check fails.
func TestARunningSegmentCountsUntilItsRecordStatesItsSpan(t *testing.T) {
	t.Parallel()
	db := open(t)
	at := func(d, h, m int) time.Time { return time.Date(2026, 9, d, h, m, 0, 0, time.UTC) }
	running := store.RunningSegment{TurnID: "t-1", AgentID: "seat-1", Handle: "dev", Role: "Dev",
		StartedAt: at(23, 23, 30)}
	live := func(w store.UsageWindow, now time.Time) store.UsageWindow {
		w.Live = &store.UsageLive{Now: now, Running: []store.RunningSegment{running}}
		return w
	}
	before, after := usageDayOf(at(23, 0, 0), at(24, 0, 0)), usageDayOf(at(24, 0, 0), at(25, 0, 0))
	now := at(24, 0, 20)
	if a, b := busyOn(t, db, live(before, now), "seat-1"), busyOn(t, db, live(after, now), "seat-1"); a != 30*time.Minute ||
		b != 20*time.Minute {
		t.Errorf("the running segment counts %s and %s on its two days, want 30m0s and 20m0s", a, b)
	}
	if _, err := db.UsageForDay(t.Context(), store.UsageWindow{Start: before.Start, End: before.End, Label: before.Label,
		Accepted: "done", SentBack: "self_iterate", Live: &store.UsageLive{Running: []store.RunningSegment{running}}}); err == nil {
		t.Error("a window counting running segments with no time it is read was derived")
	}
	running.EndedAt = at(24, 0, 20)
	now = at(24, 0, 25)
	if a, b := busyOn(t, db, live(before, now), "seat-1"), busyOn(t, db, live(after, now), "seat-1"); a != 30*time.Minute ||
		b != 20*time.Minute {
		t.Errorf("the measured segment counts %s and %s read past its end, want 30m0s and 20m0s", a, b)
	}
	tally := types.TurnTally{DurationMS: int((50 * time.Minute).Milliseconds())}
	if err := db.Events().Append(t.Context(), segmentEnd(t, "s1", at(24, 0, 26), "seat-1", "t-1",
		running.StartedAt, 50*time.Minute, &tally)); err != nil {
		t.Fatal(err)
	}
	if a, b := busyOn(t, db, live(before, now), "seat-1"), busyOn(t, db, live(after, now), "seat-1"); a != 30*time.Minute ||
		b != 20*time.Minute {
		t.Errorf("the recorded segment, still listed live, counts %s and %s, want 30m0s and 20m0s", a, b)
	}
	day, err := db.UsageForDay(t.Context(), live(after, now))
	if err != nil || len(day.Held) != 1 || day.Held[0].TurnID != "t-1" {
		t.Errorf("the day names %+v held (%v), want the recorded segment", day.Held, err)
	}
}

// A DAY READS ONLY THE SEGMENTS OVERLAPPING IT, however much history follows:
// one longer than the day counts the whole day, and a later day's segments
// none of it. Mutation: drop the seek of long segments, and the whole day
// counts nothing.
func TestADayCountsOnlyTheSegmentsOverlappingIt(t *testing.T) {
	t.Parallel()
	db := open(t)
	at := func(d, h int) time.Time { return time.Date(2026, 9, d, h, 0, 0, 0, time.UTC) }
	long := types.TurnTally{DurationMS: int((60 * time.Hour).Milliseconds())}
	recs := []store.EventRecord{segmentEnd(t, "long", at(26, 6), "seat-1", "t-long", at(23, 18), 60*time.Hour, &long)}
	for d := 24; d < 30; d++ {
		recs = append(recs, segmentEnd(t, fmt.Sprintf("later-%d", d), at(d, 10), "seat-2",
			fmt.Sprintf("t-%d", d), at(d, 9), time.Hour, nil))
	}
	for _, r := range recs {
		if err := db.Events().Append(t.Context(), r); err != nil {
			t.Fatal(err)
		}
	}
	day := usageDayOf(at(24, 0), at(25, 0))
	if got := busyOn(t, db, day, "seat-1"); got != 24*time.Hour {
		t.Errorf("the segment spanning the day counts %s on it, want 24h0m0s", got)
	}
	if got := busyOn(t, db, day, "seat-2"); got != time.Hour {
		t.Errorf("the day's own segment and the later days' count %s on it, want 1h0m0s", got)
	}
}

// A KEPT SETTLE OF A SEGMENT THAT STARTED DAYS BEFORE ITS RECORD MARKS THE DAY
// IT STARTED, whose busy time the record changes too. Mutation: mark the
// record's own instant, and the earlier day is never derived again.
func TestAKeptSettleOfALongSegmentMarksTheDayItStarted(t *testing.T) {
	t.Parallel()
	db := open(t)
	now := time.Now().UTC().Truncate(24 * time.Hour).Add(12 * time.Hour)
	start := now.Add(-50 * time.Hour)
	if err := db.Events().WriteCustody(t.Context(), store.CustodyBatch{ID: "a", Origin: "stateless-1",
		Records: []store.EventRecord{segmentEnd(t, "a1", now, "seat-1", "t-1", start, 50*time.Hour, nil)}},
		now); err != nil {
		t.Fatal(err)
	}
	if err := db.Events().SettleCustody(t.Context(), "a", true); err != nil {
		t.Fatal(err)
	}
	m, ok, err := db.UsageRederive(t.Context())
	if err != nil || !ok || !m.Since.Equal(start) {
		t.Fatalf("the mark is (%+v, %v, %v), want the segment's start %s", m, ok, err, start)
	}
}
