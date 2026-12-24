package usage_test

import (
	"cmp"
	"database/sql"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/schedule"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/usage"
)

// historyFire is one fire as a node recorded it. Zero fields take the `check`
// schedule of the role `pm` on node n1, recorded as it was due.
type historyFire struct {
	due, recorded  time.Time
	outcome        schedule.Outcome
	scope, scopeID string
	name           string
	target, node   string
}

func seedHistory(t *testing.T, db *store.DB, fires []historyFire) {
	t.Helper()
	or := func(s, fallback string) string {
		if s == "" {
			return fallback
		}
		return s
	}
	if err := db.Replicated().Tx(t.Context(), func(tx *sql.Tx) error {
		for i, f := range fires {
			if f.recorded.IsZero() {
				f.recorded = f.due
			}
			if _, err := tx.ExecContext(t.Context(), `
				INSERT INTO usage_schedule_runs
					(day, node, scope_type, scope_id, name, fired_at, target, outcome,
					 trace_id, turn_id, version, scheduled_at, fire_label)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, '', '', 1, ?, ?)`,
				f.recorded.Format("2006-01-02"), or(f.node, "n1"), or(f.scope, "role"), or(f.scopeID, "pm"),
				or(f.name, "check"),
				// Each recorded an instant after the last, as a node writes them.
				store.EncodeTime(f.recorded.Add(time.Duration(i)*time.Millisecond)), f.target,
				string(f.outcome), store.EncodeTime(f.due), f.due.Format("20060102T1504")); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}
}

// historyLines is the history as a page shows it, one line a row.
func historyLines(t *testing.T, db *store.DB, q usage.ScheduleHistoryQuery) ([]string, bool) {
	t.Helper()
	rows, more, err := usage.ScheduleHistory(t.Context(), db.Replicated(), q)
	if err != nil {
		t.Fatalf("ScheduleHistory(%+v): %v", q, err)
	}
	var lines []string
	for _, r := range rows {
		line := fmt.Sprintf("%s %s %s", r.Name, r.Outcome, r.ScheduledAt.Format("02T15:04"))
		if r.Target != "" {
			line += " @" + r.Target
		}
		if r.Count != 1 || !r.Since.Equal(r.ScheduledAt) {
			line += fmt.Sprintf(" x%d since %s", r.Count, r.Since.Format("02T15:04"))
		}
		lines = append(lines, line)
	}
	return lines, more
}

// friday is when the fixtures' engine goes down, and monday when it is back.
var (
	friday = time.Date(2031, 4, 18, 18, 0, 0, 0, time.UTC)
	monday = time.Date(2031, 4, 21, 9, 0, 0, 0, time.UTC)
)

// weekendDown is two schedules that ran on Friday, missed every five minutes
// and every hour until Monday, recorded together as the engine came back, and
// ran again. The misses of the two are recorded interleaved, after Monday's
// runs, as a scheduler that sends first and records after writes them.
func weekendDown() (fires []historyFire, checks, hourly int) {
	for _, name := range []string{"check", "hourly"} {
		fires = append(fires,
			historyFire{due: friday.Add(-time.Hour), name: name, target: "pm", outcome: schedule.OutcomeFired},
			historyFire{due: monday, name: name, target: "pm", outcome: schedule.OutcomeFired})
	}
	for due := friday; due.Before(monday); due = due.Add(5 * time.Minute) { //fixedwait:stated instants the fixture names
		missed := historyFire{due: due, recorded: monday.Add(time.Second), outcome: schedule.OutcomeSkippedCatchup}
		checks++
		missed.name = "check"
		fires = append(fires, missed)
		if due.Minute() == 0 {
			hourly++
			missed.name = "hourly"
			fires = append(fires, missed)
		}
	}
	return fires, checks, hourly
}

// A WEEKEND'S MISSES ARE ONE ROW A SCHEDULE, however many schedules missed it,
// and what ran before and after stays on the page. Mutation: fold only rows
// that follow each other in the company's history, and the two schedules'
// interleaved misses fill the page; order it by when a fire was recorded, and
// Monday's runs are read before the misses they came after.
func TestAWeekendsMissesAreOneRowASchedule(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	fires, checks, hourly := weekendDown()
	seedHistory(t, db, fires)
	want := []string{
		"hourly fired 21T09:00 @pm",
		"check fired 21T09:00 @pm",
		fmt.Sprintf("check skipped_catchup 21T08:55 x%d since 18T18:00", checks),
		fmt.Sprintf("hourly skipped_catchup 21T08:00 x%d since 18T18:00", hourly),
		"hourly fired 18T17:00 @pm",
		"check fired 18T17:00 @pm",
	}
	got, more := historyLines(t, db, usage.ScheduleHistoryQuery{Limit: 6})
	if !slices.Equal(got, want) || more {
		t.Errorf("the company's history reads (more %v)\n%q\nwant\n%q", more, got, want)
	}
	got, more = historyLines(t, db, usage.ScheduleHistoryQuery{ScopeType: "role", ScopeID: "pm", Name: "check", Limit: 6})
	if one := []string{want[1], want[2], want[5]}; !slices.Equal(got, one) || more {
		t.Errorf("one schedule's history reads (more %v)\n%q\nwant\n%q", more, got, one)
	}
}

// A PAGE THAT ENDS INSIDE A FOLD STILL COUNTS ALL OF IT, and says there is
// more. Mutation: count the last fold of a page as one fire, and its row reads as
// a miss of its own.
func TestAFoldAtThePagesEndIsCountedWhole(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	fires, checks, hourly := weekendDown()
	// Neither fold's end is a run: the first miss is the oldest row there is.
	fires = slices.DeleteFunc(fires, func(f historyFire) bool { return f.due.Before(friday) }) //fixedwait:stated instants the fixture names
	// A third schedule's run in the middle, which is the row past the page.
	fires = append(fires, historyFire{due: monday.Add(-24 * time.Hour), name: "other", target: "pm",
		outcome: schedule.OutcomeFired})
	seedHistory(t, db, fires)
	got, more := historyLines(t, db, usage.ScheduleHistoryQuery{Limit: 4})
	want := []string{
		"hourly fired 21T09:00 @pm",
		"check fired 21T09:00 @pm",
		fmt.Sprintf("check skipped_catchup 21T08:55 x%d since 18T18:00", checks),
		fmt.Sprintf("hourly skipped_catchup 21T08:00 x%d since 18T18:00", hourly),
	}
	if !slices.Equal(got, want) || !more {
		t.Errorf("the page reads (more %v)\n%q\nwant, with more past it,\n%q", more, got, want)
	}
}

// A FOLD IS COUNTED TO WHERE IT ENDS: to the schedule's run before it, its own
// runner's skips alone. Mutation: count past the run, or every runner's, and the
// row stands for fires it isn't of.
func TestAFoldIsCountedToWhereItEnds(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	at := func(h int) time.Time { return time.Date(2031, 4, 21, h, 0, 0, 0, time.UTC) }
	fires := []historyFire{{due: at(1), outcome: schedule.OutcomeSkippedPaused, target: "a"},
		{due: at(2), outcome: schedule.OutcomeFired, target: "a"}}
	for h := 3; h < 9; h++ {
		fires = append(fires, historyFire{due: at(h), outcome: schedule.OutcomeSkippedPaused, target: "a"},
			historyFire{due: at(h), outcome: schedule.OutcomeSkippedPaused, target: "b"})
	}
	seedHistory(t, db, fires)
	got, more := historyLines(t, db, usage.ScheduleHistoryQuery{Limit: 1})
	if want := []string{"check skipped_paused 21T08:00 @b x6 since 21T03:00"}; !slices.Equal(got, want) || !more {
		t.Errorf("a page of one row reads %q (more %v), want %q and more", got, more, want)
	}
}

// ONLY SKIPS OF ONE SCHEDULE FOR ONE REASON AND ONE RUNNER FOLD, and any other
// outcome of the schedule between two ends the fold, though it was recorded
// before both.
func TestWhatEndsAFold(t *testing.T) {
	t.Parallel()
	at := func(h int) time.Time { return time.Date(2031, 4, 21, h, 0, 0, 0, time.UTC) }
	const (
		fired  = schedule.OutcomeFired
		manual = schedule.OutcomeFiredManually
		missed = schedule.OutcomeSkippedCatchup
		paused = schedule.OutcomeSkippedPaused
		held   = schedule.OutcomeSkippedHeld
	)
	for name, c := range map[string]struct {
		fires []historyFire
		want  []string
	}{
		"a run between two misses, recorded before both": {
			[]historyFire{{due: at(2), outcome: fired, target: "pm"},
				{due: at(1), recorded: at(9), outcome: missed}, {due: at(3), recorded: at(9), outcome: missed}},
			[]string{"check skipped_catchup 21T03:00", "check fired 21T02:00 @pm", "check skipped_catchup 21T01:00"},
		},
		"a run by hand between two misses": {
			[]historyFire{{due: at(1), outcome: missed}, {due: at(2), outcome: manual, target: "pm"}, {due: at(3), outcome: missed}},
			[]string{"check skipped_catchup 21T03:00", "check fired_manually 21T02:00 @pm", "check skipped_catchup 21T01:00"},
		},
		"another reason": {
			[]historyFire{{due: at(1), outcome: missed}, {due: at(2), outcome: missed},
				{due: at(3), outcome: paused, target: "pm"}, {due: at(4), outcome: paused, target: "pm"},
				{due: at(5), outcome: held, target: "pm"}, {due: at(6), outcome: held, target: "pm"}},
			[]string{"check skipped_held 21T06:00 @pm x2 since 21T05:00", "check skipped_paused 21T04:00 @pm x2 since 21T03:00",
				"check skipped_catchup 21T02:00 x2 since 21T01:00"},
		},
		"another runner's skips fold beside": {
			[]historyFire{{due: at(1), outcome: paused, target: "a"}, {due: at(1), outcome: paused, target: "b"},
				{due: at(2), outcome: paused, target: "a"}, {due: at(2), outcome: paused, target: "b"}},
			[]string{"check skipped_paused 21T02:00 @b x2 since 21T01:00", "check skipped_paused 21T02:00 @a x2 since 21T01:00"},
		},
		"runs never fold": {
			[]historyFire{{due: at(1), outcome: fired, target: "pm"}, {due: at(2), outcome: fired, target: "pm"}},
			[]string{"check fired 21T02:00 @pm", "check fired 21T01:00 @pm"},
		},
		"a run at a skip's own minute, recorded between": {
			[]historyFire{{due: at(1), outcome: paused, target: "b"}, {due: at(2), outcome: paused, target: "b"},
				{due: at(2), outcome: fired, target: "a"}, {due: at(3), outcome: paused, target: "b"}},
			[]string{"check skipped_paused 21T03:00 @b", "check fired 21T02:00 @a",
				"check skipped_paused 21T02:00 @b x2 since 21T01:00"},
		},
		"one miss two nodes recorded counts once": {
			[]historyFire{{due: at(1), outcome: missed}, {due: at(2), outcome: missed}, {due: at(2), outcome: missed, node: "n2"}},
			[]string{"check skipped_catchup 21T02:00 x2 since 21T01:00"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			db := openStore(t)
			// A schedule of the same name in a unit ends nothing here.
			seedHistory(t, db, append(c.fires, historyFire{due: at(2).Add(time.Minute), scope: "unit", outcome: fired, target: "x"}))
			one := usage.ScheduleHistoryQuery{ScopeType: "role", ScopeID: "pm", Name: "check", Limit: 10}
			if got, more := historyLines(t, db, one); !slices.Equal(got, c.want) || more {
				t.Errorf("the history reads (more %v)\n%q\nwant\n%q", more, got, c.want)
			}
			all, _ := historyLines(t, db, usage.ScheduleHistoryQuery{Limit: 10})
			all = slices.DeleteFunc(all, func(l string) bool { return l == "check fired 21T02:01 @x" })
			if !slices.Equal(all, c.want) {
				t.Errorf("the company's history reads\n%q\nwant\n%q", all, c.want)
			}
		})
	}
}

// THE COMPANY'S HISTORY HAS EVERY SCHEDULE'S FIRES, whichever part of its identity,
// or of the fire's, sets one apart from the next. Mutation: step past any of the
// five while listing them, and a schedule's fires are on no page.
func TestTheCompanysHistoryMissesNoSchedule(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	var fires []historyFire
	for _, scope := range []string{"role", "unit"} {
		for _, id := range []string{"cto", "pm"} {
			for _, name := range []string{"retro", "standup"} {
				for _, outcome := range []schedule.Outcome{schedule.OutcomeFired, schedule.OutcomeSkippedPaused} {
					for _, target := range []string{"a", "b"} {
						fires = append(fires, historyFire{due: monday.Add(time.Duration(len(fires)) * time.Hour),
							scope: scope, scopeID: id, name: name, outcome: outcome, target: target})
					}
				}
			}
		}
	}
	seedHistory(t, db, fires)
	rows, more, err := usage.ScheduleHistory(t.Context(), db.Replicated(), usage.ScheduleHistoryQuery{Limit: len(fires)})
	if err != nil || more || len(rows) != len(fires) {
		t.Fatalf("read %d rows (more %v), %v; want all %d", len(rows), more, err, len(fires))
	}
	slices.Reverse(rows)
	for i, r := range rows {
		if f := fires[i]; r.ScopeType != f.scope || r.ScopeID != f.scopeID || r.Name != f.name ||
			r.Outcome != string(f.outcome) || r.Target != f.target {
			t.Errorf("row %d is %+v, want %+v", i, r.ScheduleRun, f)
		}
	}
}

// EVERY SKIP THE LEDGER RECORDS FOLDS, in the ledger's own words: this package
// spells them for itself. Mutation: misspell one, and its two rows stay two.
func TestEverySkipOfTheLedgerFolds(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	outcomes := []schedule.Outcome{schedule.OutcomeSkippedCatchup, schedule.OutcomeSkippedPaused, schedule.OutcomeSkippedHeld}
	var fires []historyFire
	for i, outcome := range outcomes {
		for h := range 2 {
			fires = append(fires, historyFire{due: monday.Add(time.Duration(h) * time.Hour), name: fmt.Sprint("s", i), outcome: outcome})
		}
	}
	seedHistory(t, db, fires)
	if got, _ := historyLines(t, db, usage.ScheduleHistoryQuery{Limit: 10}); len(got) != len(outcomes) {
		t.Errorf("the history reads %q, want one row for each of %v", got, outcomes)
	}
}

// ONE SCHEDULE'S HISTORY IS ALL THREE PARTS OF ITS IDENTITY: two units can each
// declare a `standup`, and a role and a unit can both, so each part narrows on
// its own. A read naming only some of them is refused rather than read as a
// filter on what it named.
//
// Mutation: list the company's lines for a named schedule, and
// the page holds another schedule's fire.
func TestAScheduleHistoryIsOneSchedules(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	at := time.Date(2031, 4, 16, 9, 0, 0, 0, time.UTC)
	if err := db.Replicated().Tx(t.Context(), func(tx *sql.Tx) error {
		for i, s := range [][3]string{
			{"role", "pm", "standup"},
			{"unit", "pm", "standup"},  // another scope type
			{"role", "cto", "standup"}, // another scope
			{"role", "pm", "retro"},    // another name
		} {
			if _, err := tx.ExecContext(t.Context(), `
				INSERT INTO usage_schedule_runs
					(day, node, scope_type, scope_id, name, fired_at, target,
					 outcome, trace_id, turn_id, version)
				VALUES (?, 'n1', ?, ?, ?, ?, 'pm', 'fired', ?, '', 1)`,
				at.Format("2006-01-02"), s[0], s[1], s[2], store.EncodeTime(at),
				fmt.Sprintf("trace-%d", i)); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	rows, more, err := usage.ScheduleHistory(t.Context(), db.Replicated(), usage.ScheduleHistoryQuery{
		ScopeType: "role", ScopeID: "pm", Name: "standup", Limit: 10})
	if err != nil {
		t.Fatalf("ScheduleHistory: %v", err)
	}
	if more || len(rows) != 1 || rows[0].TraceID != "trace-0" {
		t.Errorf("one schedule's fires are %+v (more %v), want trace-0 alone", rows, more)
	}
	for _, q := range []usage.ScheduleHistoryQuery{
		{ScopeType: "role", ScopeID: "pm", Limit: 10},
		{ScopeType: "role", Name: "standup", Limit: 10},
		{ScopeID: "pm", Name: "standup", Limit: 10},
		{},
	} {
		if _, _, err := usage.ScheduleHistory(t.Context(), db.Replicated(), q); err == nil {
			t.Errorf("%+v was read, want it refused for naming part of a schedule, or no row", q)
		}
	}
}

// A PAGE OF HISTORY ENDS AT ITS BYTES TOO, says more lies past it, and counts
// the fold it ends on whole. Mutation: drop the Take check, and every row is on
// one page.
func TestAPageOfHistoryEndsAtItsBytes(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	fires, checks, _ := weekendDown()
	seedHistory(t, db, slices.DeleteFunc(fires, func(f historyFire) bool { return f.name != "check" || f.due.Equal(monday) }))
	rows, more, err := usage.ScheduleHistory(statelog.WithAnswerBytes(t.Context(), 1), db.Replicated(),
		usage.ScheduleHistoryQuery{Limit: 10})
	if err != nil || len(rows) != 1 || !more || rows[0].Count != checks {
		t.Fatalf("a page of one row's bytes = %+v, more %v, %v; want the %d misses' row and more", rows, more, err, checks)
	}
}

// A PAGE IS WHAT FOLDING EVERY FIRE ONE BY ONE GIVES, whatever the order fires were
// due and recorded in: over random histories small enough for ties in both, of
// three schedules, two runners and two nodes. Mutation: compare two lines by less
// than the whole order of their fires, and a tie folds or orders another way.
func TestAHistoryIsItsFiresFoldedOneByOne(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	outcomes := []schedule.Outcome{schedule.OutcomeFired, schedule.OutcomeFiredManually, schedule.OutcomeSkippedCatchup,
		schedule.OutcomeSkippedPaused, schedule.OutcomeSkippedHeld}
	for seed := range uint64(randomHistories) {
		r := rand.New(rand.NewPCG(seed, 3317))
		some := outcomes[r.IntN(len(outcomes)-1):] // often skips alone, which is where folds are long
		held := map[string]bool{}
		var fires []historyFire
		for range 1 + r.IntN(24) {
			f := historyFire{due: monday.Add(time.Duration(r.IntN(5)) * time.Minute),
				recorded: monday.Add(time.Hour + time.Duration(r.IntN(3))*time.Second),
				outcome:  some[r.IntN(len(some))], name: []string{"check", "retro", "standup"}[r.IntN(3)],
				target: []string{"a", "b"}[r.IntN(2)], node: []string{"n1", "n2"}[r.IntN(2)]}
			key := fmt.Sprint(f.name, f.target, f.node, f.recorded)
			if held[key] {
				continue // the table's key: one node records one fire of a runner at an instant
			}
			held[key] = true
			fires = append(fires, f)
		}
		stored := slices.Clone(fires)
		for i := range stored { // seedHistory writes each this much later, and the ties are the point
			stored[i].recorded = stored[i].recorded.Add(-time.Duration(i) * time.Millisecond)
		}
		if err := db.Replicated().Tx(t.Context(), func(tx *sql.Tx) error {
			_, err := tx.ExecContext(t.Context(), `DELETE FROM usage_schedule_runs`)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		seedHistory(t, db, stored)
		for _, name := range []string{"", "check"} {
			q := usage.ScheduleHistoryQuery{}
			of := fires
			if name != "" {
				q.ScopeType, q.ScopeID, q.Name = "role", "pm", name
				of = slices.DeleteFunc(slices.Clone(fires), func(f historyFire) bool { return f.name != name })
			}
			want := foldedOneByOne(of)
			for _, limit := range []int{1, 3, len(fires) + 1} {
				q.Limit = limit
				rows, more, err := usage.ScheduleHistory(t.Context(), db.Replicated(), q)
				if err != nil {
					t.Fatalf("seed %d: %v", seed, err)
				}
				var got []string
				for _, row := range rows {
					got = append(got, foldLine(historyFire{due: row.ScheduledAt, recorded: row.FiredAt.Shown(), name: row.Name,
						target: row.Target, node: row.Node, outcome: schedule.Outcome(row.Outcome)}, row.Count, row.Since))
				}
				if page := want[:min(limit, len(want))]; !slices.Equal(got, page) || more != (len(want) > limit) {
					t.Fatalf("seed %d, schedule %q, limit %d: the page (more %v)\n%s\nwant\n%s", seed, name, limit, more,
						strings.Join(got, "\n"), strings.Join(page, "\n"))
				}
			}
		}
	}
}

// randomHistories is how many histories the comparison draws: about two seconds
// of them. A thousand agreed when the reading was written.
const randomHistories = 1000

func foldLine(f historyFire, count int, since time.Time) string {
	return fmt.Sprintf("%s %s @%s %s due %s recorded %s x%d since %s", f.name, f.outcome, f.target, f.node,
		f.due.Format("15:04"), f.recorded.Format("15:04:05.000"), count, since.Format("15:04"))
}

// foldedOneByOne is the history of fires as the plain reading gives it: sorted
// newest first, then each skip added to the row of its schedule, runner and
// outcome that no other outcome of the schedule has ended since.
func foldedOneByOne(fires []historyFire) []string {
	fires = slices.Clone(fires)
	slices.SortFunc(fires, func(a, b historyFire) int {
		return -cmp.Or(a.due.Compare(b.due), a.recorded.Compare(b.recorded), cmp.Compare(a.node, b.node), //fixedwait:stated instants the case draws
			cmp.Compare(a.name, b.name), cmp.Compare(a.target, b.target))
	})
	type row struct {
		last historyFire
		dues map[time.Time]bool
		over bool
	}
	var rows []*row
	for _, f := range fires {
		var open *row
		for _, r := range rows {
			if r.last.name != f.name {
				continue
			}
			r.over = r.over || r.last.outcome != f.outcome
			if !r.over && r.last.target == f.target && strings.HasPrefix(string(f.outcome), "skipped_") {
				open = r
			}
		}
		if open == nil {
			open = &row{last: f, dues: map[time.Time]bool{}}
			rows = append(rows, open)
		}
		open.dues[f.due] = true
	}
	var out []string
	for _, r := range rows {
		since := r.last.due
		for due := range r.dues {
			if due.Before(since) { //fixedwait:stated instants the case draws
				since = due
			}
		}
		out = append(out, foldLine(r.last, len(r.dues), since))
	}
	return out
}
