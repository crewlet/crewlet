package usage_test

import (
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/schedule"
	"github.com/crewlet/crewlet/internal/usage"
)

// A WEEK'S SKIPS ARE COUNTED WHOLE, however many there are: two and a half
// thousand of one schedule are one line that says so, beside each other runner's
// and schedule's own. Mutation: count recorded rows rather than due times, and a
// skip two nodes hold is two; drop a bound of the window, and last month's count.
func TestAWeeksSkipsAreCountedWhole(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	from := monday.Add(-7 * 24 * time.Hour)
	const missed = 2500
	var fires []historyFire
	for i := range missed {
		fires = append(fires, historyFire{due: monday.Add(-time.Duration(i) * 4 * time.Minute),
			recorded: monday.Add(-time.Duration(missed-i) * time.Millisecond),
			outcome:  schedule.OutcomeSkippedCatchup, name: "check"})
	}
	one := func(at time.Time, outcome schedule.Outcome, name, target, node string) historyFire {
		return historyFire{due: at, recorded: at, outcome: outcome, name: name, target: target, node: node}
	}
	fires = append(fires,
		one(from, schedule.OutcomeSkippedCatchup, "standup", "a", ""),
		one(from, schedule.OutcomeSkippedCatchup, "standup", "a", "n2"),
		one(monday, schedule.OutcomeSkippedCatchup, "standup", "b", ""),
		one(from.Add(-time.Millisecond), schedule.OutcomeSkippedCatchup, "standup", "b", ""),
		one(monday.Add(time.Millisecond), schedule.OutcomeSkippedCatchup, "standup", "b", ""),
		one(monday, schedule.OutcomeSkippedPaused, "standup", "c", ""),
		one(monday, schedule.OutcomeFired, "standup", "d", ""))
	for i := range fires {
		// Recorded at the instant it says, to the window's own ends: seedHistory
		// writes each row this much later.
		fires[i].recorded = fires[i].recorded.Add(-time.Duration(i) * time.Millisecond)
	}
	seedHistory(t, db, fires)
	got, err := usage.CountScheduleSkips(t.Context(), db.Replicated(), usage.ScheduleSkipsQuery{
		From: from, To: monday, Outcome: string(schedule.OutcomeSkippedCatchup)})
	if err != nil {
		t.Fatal(err)
	}
	for i := range got {
		got[i].ScopeType, got[i].ScopeID = "", ""
	}
	want := []usage.ScheduleSkips{{Name: "check", Count: missed}, {Name: "standup", Target: "a", Count: 1},
		{Name: "standup", Target: "b", Count: 1}}
	if !slices.Equal(got, want) {
		t.Fatalf("counted %+v, want %+v", got, want)
	}
}
