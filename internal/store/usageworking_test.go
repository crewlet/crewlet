package store_test

import (
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/store"
)

// resumedEnd is a resumed segment's completion stating the park it resumed from.
func resumedEnd(t *testing.T, id string, at time.Time, agent, turn string, start time.Time,
	span time.Duration, park types.TurnPark, tally *types.TurnTally) store.EventRecord {

	t.Helper()
	return usageRecord(t, id, "turn_completed", at, agent, types.TurnCompleted{
		Agent: agent, AgentHandle: "dev", RoleName: "Dev", TurnID: turn, Suspended: tally == nil,
		StartedAt: start, EndedAt: start.Add(span), DurationMS: int(span.Milliseconds()), Turn: tally,
		Park: &park,
	})
}

// workingOn is a seat's working time in one window as the node derives it.
func workingOn(t *testing.T, db *store.DB, w store.UsageWindow, seat string) time.Duration {
	t.Helper()
	day, err := db.UsageForDay(t.Context(), w)
	if err != nil {
		t.Fatalf("derive %s..%s: %v", w.Start, w.End, err)
	}
	for _, s := range day.Seats {
		if s.AgentID == seat {
			return s.Turns.Working
		}
	}
	return 0
}

// A TURN'S WORKING TIME IS ITS WALL TIME LESS ITS WAIT ON A PERSON, ON THE DAYS
// IT FALLS ON: the park between two segments counts, its executor's box run
// included, the stretch its run waited on a person's answer does not, a park
// across midnight counts on both days, and the seat time beside it is the
// segments' alone. The day before is fingerprinted again when the record
// stating a park that began in it lands. Mutation: count the park's wait, read
// the stretch from the segment's start, or drop the working branches of the
// fingerprint, and a check fails.
func TestATurnsWorkingTimeIsItsWallTimeLessItsWaitOnAPerson(t *testing.T) {
	t.Parallel()
	db := open(t)
	at := func(d, h, m int) time.Time { return time.Date(2026, 9, d, h, m, 0, 0, time.UTC) }
	before, after := usageDayOf(at(23, 0, 0), at(24, 0, 0)), usageDayOf(at(24, 0, 0), at(25, 0, 0))
	// 22:00 to 22:10, then parked on its executor; the run asked a person at
	// 23:40 and was answered at 00:20; resumed at 00:30 and ended at 00:40.
	if err := db.Events().Append(t.Context(),
		segmentEnd(t, "w1", at(23, 22, 10), "seat-1", "t-1", at(23, 22, 0), 10*time.Minute, nil)); err != nil {
		t.Fatal(err)
	}
	mark, err := db.UsageMark(t.Context(), before)
	if err != nil {
		t.Fatal(err)
	}
	park := types.TurnPark{Since: at(23, 22, 10), PersonFrom: at(23, 23, 40), PersonTo: at(24, 0, 20)}
	tally := types.TurnTally{DurationMS: int((20 * time.Minute).Milliseconds())}
	if err := db.Events().Append(t.Context(), resumedEnd(t, "w2", at(24, 0, 41), "seat-1", "t-1",
		at(24, 0, 30), 10*time.Minute, park, &tally)); err != nil {
		t.Fatal(err)
	}
	if moved, err := db.UsageMark(t.Context(), before); err != nil || moved == mark {
		t.Errorf("the day before's fingerprint is %+v after a park that began in it was stated, want it "+
			"moved from %+v (%v)", moved, mark, err)
	}
	first, second := workingOn(t, db, before, "seat-1"), workingOn(t, db, after, "seat-1")
	if first != 100*time.Minute || second != 20*time.Minute {
		t.Errorf("the turn works %s and %s on its two days, want 1h40m0s and 20m0s", first, second)
	}
	if seat := busyOn(t, db, before, "seat-1") + busyOn(t, db, after, "seat-1"); seat != 20*time.Minute {
		t.Errorf("the turn's seat time is %s, want its segments' 20m0s alone", seat)
	}
}

// A PARK STILL RUNNING COUNTS TO ITS LISTING, LESS A WAIT STILL OPEN, AND ONCE
// ITS RECORD IS KEPT COUNTS BY THAT ALONE: a live segment resumed from it
// counts the park from its start. Mutation: count a listed park whose record
// the store holds, or count an open wait as work.
func TestARunningParkCountsToItsListingAndOnceByItsRecord(t *testing.T) {
	t.Parallel()
	db := open(t)
	at := func(h, m int) time.Time { return time.Date(2026, 9, 23, h, m, 0, 0, time.UTC) }
	day := usageDayOf(at(0, 0), at(0, 0).Add(24*time.Hour))
	live := func(parked []store.RunningPark, running []store.RunningSegment) store.UsageWindow {
		w := day
		w.Live = &store.UsageLive{Now: at(12, 0), Parked: parked, Running: running}
		return w
	}
	waiting := store.RunningPark{TurnID: "t-1", AgentID: "seat-1", Handle: "dev", Role: "Dev",
		Park: types.TurnPark{Since: at(9, 0), PersonFrom: at(10, 0)}, Until: at(11, 0)}
	if got := workingOn(t, db, live([]store.RunningPark{waiting}, nil), "seat-1"); got != time.Hour {
		t.Errorf("a park waiting on a person since 10:00, listed at 11:00, works %s, want 1h0m0s", got)
	}
	resumed := store.RunningSegment{TurnID: "t-1", AgentID: "seat-1", Handle: "dev", Role: "Dev",
		StartedAt: at(11, 30), Park: &types.TurnPark{Since: at(9, 0), PersonFrom: at(10, 0), PersonTo: at(11, 15)}}
	stale := waiting
	if got := workingOn(t, db, live([]store.RunningPark{stale}, []store.RunningSegment{resumed}),
		"seat-1"); got != 105*time.Minute {
		t.Errorf("a live segment resumed at 11:30 from a park answered at 11:15 works %s by noon, want "+
			"1h45m0s and the stale listing none", got)
	}
	if err := db.Events().Append(t.Context(), resumedEnd(t, "r1", at(11, 41), "seat-1", "t-1", at(11, 30),
		10*time.Minute, *resumed.Park, &types.TurnTally{DurationMS: 600_000})); err != nil {
		t.Fatal(err)
	}
	if got := workingOn(t, db, live([]store.RunningPark{stale}, nil), "seat-1"); got != 85*time.Minute {
		t.Errorf("a park whose record is kept works %s, want its record's 1h25m0s and the listing none", got)
	}
}
