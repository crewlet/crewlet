package statelog_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/statelog"
)

// A TRIM THAT DOES NOT RUN IS SAID, WHATEVER ITS LAST ROW SAID AND WHATEVER THE LOG
// HOLDS: no term is asked, since the terms are the last run's. Only past the time an
// ordinary handover takes, and with what a person needs: since when, the last run and
// where, and the reason. So is a purge refused at every run.
//
// Mutations: fire at four ticks, or at five exactly; judge the terms first; say the
// last run of a trim that never ran.
func TestATrimThatDoesNotRunIsSaidPastFiveTicks(t *testing.T) {
	t.Parallel()
	last := time.Date(2031, 4, 2, 3, 0, 0, 0, time.UTC)
	const why = "this node's copy of the pages log is out of service"
	grace := 5 * statelog.TrimInterval
	for name, tc := range map[string]struct {
		stuck statelog.TrimStuck
		want  []string
	}{
		"a handover: a lease and a tick": {stuck: statelog.TrimStuck{Idle: 4 * statelog.TrimInterval, Last: last, By: "node-a", Why: why}},
		"five ticks":                     {stuck: statelog.TrimStuck{Idle: grace, Last: last, By: "node-a", Why: why}},
		"past them": {stuck: statelog.TrimStuck{Idle: grace + time.Minute, Last: last, By: "node-a", Why: why},
			want: []string{"not run for at least 1h 16m", "last ran at 2031-04-02T03:00:00Z on node-a", why}},
		"never at this generation": {stuck: statelog.TrimStuck{Idle: grace + time.Minute},
			want: []string{"not run for at least 1h 16m", "not run yet at this log's present generation"}},
		"five purges refused": {stuck: statelog.TrimStuck{Owed: grace, Last: last, By: "node-a"}},
		"a purge refused past them": {stuck: statelog.TrimStuck{Owed: grace + time.Minute, Last: last, By: "node-a", Why: "purge below 900"},
			want: []string{"run for 1h 16m without removing", "on node-a", "purge below 900"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			// HELD BY A TERM TOO, for less than that alarm's own time.
			a, fired := find(statelog.Evaluate(statelog.Reading{TrimStuck: tc.stuck, TrimBlockedBy: "applied",
				TrimBlockedFor: time.Minute, TrimPastWindow: 7, ReplayWindow: replayWindow}), statelog.KindTrimBlocked)
			if fired != (tc.want != nil) {
				t.Fatalf("raised %v (%q), want %v", fired, a.Detail, tc.want != nil)
			}
			for _, part := range tc.want {
				if !strings.Contains(a.Detail, part) {
					t.Errorf("the line reads %q, want %q in it", a.Detail, part)
				}
			}
			if strings.Contains(a.Detail, "0001-01-01") {
				t.Errorf("the line dates a run there never was: %q", a.Detail)
			}
		})
	}
}

// ITS LINE NAMES NO TERM, and it isn't folded under the missing backup: a backup taken
// would move nothing while no node runs the trim. It leads every log a term holds,
// however long, since no term of any log clears until it runs.
//
// Mutations: carry the last row's term; fold it into backup_age; lead with the longest.
func TestATrimThatDoesNotRunIsHeldByNoTerm(t *testing.T) {
	t.Parallel()
	stuck := heldDomain("pages", noBackup(), heldPastWindowBy(time.Hour))
	stuck.TrimStuck = statelog.TrimStuck{Idle: 2 * time.Hour, Last: reportAt.Add(-2 * time.Hour), By: "node-a"}
	held := heldDomain("tracker", heldByANodeBehind(), heldPastWindowBy(90*24*time.Hour))
	for _, order := range [][]statelog.DomainInputs{{stuck, held}, {held, stuck}} {
		rep := statelog.NewReport(statelog.ReportInputs{NodeID: "node-1", At: reportAt, RegisterReadable: true,
			ReplayWindow: replayWindow, BackupMaxAge: 24 * time.Hour, Domains: order})
		a, raised := find(rep.Alarms, statelog.KindTrimBlocked)
		if !raised || !strings.Contains(a.Detail, "has not run for at least 2h") {
			t.Fatalf("raised %v, leading with %q, want the log whose trim does not run", raised, a.Detail)
		}
		terms := map[string]statelog.TermName{}
		for _, d := range a.Domains {
			terms[logOf(d)] = d.Term
		}
		if term, listed := terms["pages"]; !listed || term != "" || terms["tracker"] != statelog.TermApplied {
			t.Errorf("trim_blocked lists %+v, want the pages log under no term and the tracker's under its own", a.Domains)
		}
		backup, raised := find(rep.Alarms, statelog.KindBackupAge)
		if !raised || slices.ContainsFunc(backup.Domains, func(d statelog.AlarmDomain) bool { return d.Term != "" }) {
			t.Errorf("backup_age raised %v over %+v, want it with no trim folded in", raised, backup.Domains)
		}
	}
}
