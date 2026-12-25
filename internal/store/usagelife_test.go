package store_test

import (
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/store"
)

// A LIFE BEGINS AT THE FIRST START NOBODY DECIDED, when that start began, and one goes once
// no day still derived can hold a row of it.
func TestALifeBeginsAtTheFirstStartNobodyDecided(t *testing.T) {
	t.Parallel()
	d := open(t)
	at := time.Date(2026, 9, 23, 9, 0, 0, 0, time.UTC)
	lives := func() []store.UsageLife {
		t.Helper()
		file, err := d.UsageFile(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return file.Lives
	}
	start := func(node string, at time.Time) {
		t.Helper()
		if err := d.TakeUsageStart(t.Context(), node, at); err != nil {
			t.Fatal(err)
		}
	}
	decide := func(life string) {
		t.Helper()
		if err := d.DecideUsageStarts(t.Context(), life); err != nil {
			t.Fatal(err)
		}
	}

	if err := d.DecideUsageStarts(t.Context(), "node-a~0"); err == nil {
		t.Error("a life began in a file no start was taken in: no row would count in it")
	}
	start("node-a", at) // 1
	decide("")
	if got := lives(); len(got) != 1 || got[0] != (store.UsageLife{Key: "node-a"}) {
		t.Fatalf("a file's first life is %+v, want node-a's, of every row", got)
	}
	start("node-a", at.Add(time.Hour)) // 2, which dies undecided
	start("node-a", at.Add(2*time.Hour))
	decide("node-a~1")
	if got := lives(); len(got) != 2 || got[1] != (store.UsageLife{From: 2, Key: "node-a~1", Since: at.Add(time.Hour)}) {
		t.Fatalf("the lives are %+v, want the second from start 2 on, when it began", got)
	}

	// UNDER ANOTHER ID at the start itself, and once, though that start dies undecided.
	start("node-b", at.Add(3*time.Hour)) // 4
	first := lives()
	start("node-b", at.Add(4*time.Hour))
	got := lives()
	if len(got) != 3 || got[2] != first[2] || got[2].From != 4 || got[2].Node() != "node-b" || got[2].Key == "node-b" {
		t.Fatalf("the lives are %+v, want one of node-b's from start 4, under a name of its own", got)
	}
	decide("")

	// EACH GOES once the next one's start is past the history and its margin, and the one
	// now stays however old.
	gone := store.EventHistory + 2*store.UsageStray
	for _, tc := range []struct {
		at   time.Time
		want []int64
	}{
		{at.Add(time.Hour + gone), []int64{0, 2, 4}},
		{at.Add(time.Hour + gone + time.Second), []int64{2, 4}},
		{at.Add(3*time.Hour + gone + time.Second), []int64{4}},
		{at.Add(4 * gone), []int64{4}},
	} {
		start("node-b", tc.at)
		var from []int64
		for _, l := range lives() {
			from = append(from, l.From)
		}
		if !slices.Equal(from, tc.want) {
			t.Errorf("at %s the lives begin at starts %v, want %v", tc.at, from, tc.want)
		}
	}
}

// AN EDITION NEVER GOES DOWN, the clock set back included, and is at least the clock's.
func TestAFilesEditionOnlyRises(t *testing.T) {
	t.Parallel()
	d := open(t)
	at := time.Date(2026, 9, 23, 9, 0, 0, 0, time.UTC)
	last := int64(0)
	for _, now := range []time.Time{at, at, at.Add(-time.Hour), at.Add(time.Minute)} {
		got, err := d.RaiseUsageEdition(t.Context(), now)
		if err != nil {
			t.Fatal(err)
		}
		if got <= last || got < store.EncodeTime(now) {
			t.Errorf("at %s the edition is %d after %d", now, got, last)
		}
		last = got
	}
	if file, err := d.UsageFile(t.Context()); err != nil || file.Edition != last {
		t.Errorf("the file reads back edition %d (%v), want %d", file.Edition, err, last)
	}
}

// EACH LIFE OF A FILE HAS ITS OWN ROWS OF A DAY, the two together the whole day's, and
// what is counted by its length is cut where the second began: the first's days have the
// part before.
func TestADayIsSplitByTheLifeThatWroteItsRows(t *testing.T) {
	t.Parallel()
	d := open(t)
	day := time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)
	at := func(h, m int) time.Time { return day.Add(time.Duration(h)*time.Hour + time.Duration(m)*time.Minute) }
	begun := at(10, 30)
	write := func(recs ...store.EventRecord) {
		t.Helper()
		for _, rec := range recs {
			if err := d.Events().Append(t.Context(), rec); err != nil {
				t.Fatalf("append %s: %v", rec.ID, err)
			}
		}
	}
	fire := func(label string, at time.Time) {
		t.Helper()
		if _, err := d.SQL().ExecContext(t.Context(), `INSERT INTO scheduled_runs (scope_type, scope_id,
			schedule_name, fire_label, target_handle, scheduled_at, fired_at, outcome, trace_id, usage_id)
			VALUES ('role', 'Dev', 'digest', ?, 'dev', ?, ?, 'fired', '', `+store.UsageStartNow+`)`,
			label, store.EncodeTime(at), store.EncodeTime(at)); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.TakeUsageStart(t.Context(), "node-a", at(0, 0)); err != nil {
		t.Fatal(err)
	}
	if err := d.DecideUsageStarts(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	write(phaseRecord(t, "a-exec", at(1, 0), "seat-1", "t-a", "execute", "", 100),
		readRecord(t, "a-read", at(2, 0), "seat-1", "p-a"),
		personRecord(t, "a-person", at(2, 0), "maya", 7),
		fetchRecord(t, "a-fetch", at(2, 0), unitFetch("pat:maya", "maya")),
		endedTurn(t, "a-end", at(3, 0), "seat-1", "t-a", types.TurnTally{DurationMS: 60_000, Reviews: 1}))
	fire("a", at(4, 0))
	if err := d.TakeUsageStart(t.Context(), "node-b", begun); err != nil {
		t.Fatal(err)
	}
	// ONE RECORD OF AN HOUR BEFORE the life began, by its writer's clock, and a segment
	// that ran across it.
	write(phaseRecord(t, "b-exec", at(9, 30), "seat-1", "t-b", "execute", "", 1000),
		readRecord(t, "b-read", at(11, 0), "seat-1", "p-b"),
		personRecord(t, "b-person", at(11, 0), "maya", 70),
		fetchRecord(t, "b-fetch", at(11, 0), unitFetch("token:ci", "")),
		segmentEnd(t, "b-end", at(11, 0), "seat-1", "t-b", at(10, 0), time.Hour,
			&types.TurnTally{DurationMS: int(time.Hour.Milliseconds())}))
	fire("b", at(12, 0))

	file, err := d.UsageFile(t.Context())
	if err != nil || len(file.Lives) != 2 {
		t.Fatalf("the file's lives are %+v (%v), want two", file.Lives, err)
	}
	whole := usageDayOf(day, day.Add(24*time.Hour))
	first, second := whole, whole
	first.Rows = &store.UsageRows{Until: file.Lives[1].From}
	second.Rows = &store.UsageRows{From: file.Lives[1].From, Since: file.Lives[1].Since}
	for _, tc := range []struct {
		name string
		w    store.UsageWindow
		want usageTally
		busy time.Duration
		fire string
	}{
		{"the first life", first, usageTally{spend: 100, turns: 1, reviewed: 1, firstPass: 1, reads: 1, person: 7,
			repo: 1, duration: time.Minute}, 0, "a"},
		{"the second", second, usageTally{spend: 1000, turns: 1, reads: 1, person: 70, repo: 1,
			duration: time.Hour}, 30 * time.Minute, "b"},
	} {
		if got, _ := tallyOf(t, d, tc.w); got != tc.want {
			t.Errorf("%s has %+v of the day, want %+v", tc.name, got, tc.want)
		}
		if busy, working := busyOn(t, d, tc.w, "seat-1"), workingOn(t, d, tc.w, "seat-1"); busy != tc.busy || working != tc.busy {
			t.Errorf("%s is busy %s and works %s, want %s", tc.name, busy, working, tc.busy)
		}
		derived, err := d.UsageForDay(t.Context(), tc.w)
		if err != nil {
			t.Fatal(err)
		}
		if len(derived.Schedules) != 1 || len(derived.Schedules[0].Fires) != 1 ||
			derived.Schedules[0].Fires[0].FireLabel != tc.fire {
			t.Errorf("%s has the fires %+v, want %s alone", tc.name, derived.Schedules, tc.fire)
		}
	}
}
