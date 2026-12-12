package queries_test

import (
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/org"
)

// EVERY ANSWER THAT CUTS A DAY CUTS IT ON THE COMPANY'S CLOCK, AS IT IS AT THE
// CALL (ADR-0018).
//
// Three questions on this surface are cut on a day — the board's relative
// dates, due bands and overdue marks (`work_items`), a person's own day
// (`work_my_work`) and the workload's overdue counts (`work_workload`) — and
// each hands the tracker the instant and the clock to cut it on. All three
// were handed UTC, so for the hours between the company's midnight and UTC's a
// board said "today" about a different day from the one a seat's own tool
// resolved. The tracker's own suite holds what a reader does with the clock
// (TestDueBandsCutAtCompanyMidnight); this holds that the surface passes the
// COMPANY's, read per call so an apply that moves it moves the next answer.
func TestTheWorkAnswersCutTheirDayOnTheCompanysClock(t *testing.T) {
	t.Parallel()
	company, err := config.ParseCompany([]byte(viewerCompany + "timezone: America/Los_Angeles\n"))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	current := company
	now := time.Date(2026, time.September, 24, 6, 30, 0, 0, time.UTC)
	work := &stubWork{}
	sources := queries.Sources{FleetTime: fleettime.New(func() time.Time { return now }, nil),
		Company: func() (*config.Company, *org.Organization) { return companySource(t, current)() },
		Work:    work,
		Now:     func() time.Time { return now },
	}

	for _, tc := range []struct {
		what   string
		params map[string]any
		got    func() (time.Time, *time.Location)
	}{
		{"work_items", nil, func() (time.Time, *time.Location) { return work.expandNow, work.expandZone }},
		{"work_my_work", nil, func() (time.Time, *time.Location) { return work.myWorkNow, work.myWorkZone }},
		{"work_workload", nil, func() (time.Time, *time.Location) { return work.workloadNow, work.workloadZone }},
	} {
		current = company
		if _, err := askAsOperator(t, sources, tc.what, tc.params); err != nil {
			t.Fatalf("%s: %v", tc.what, err)
		}
		at, zone := tc.got()
		if zone == nil || zone.String() != "America/Los_Angeles" {
			t.Errorf("%s cut its day on %v, want the company's clock America/Los_Angeles",
				tc.what, zone)
		}
		if !at.Equal(now) {
			t.Errorf("%s cut its day at %v, want the fleet's time this surface reads, %v",
				tc.what, at, now)
		}

		// AN APPLY THAT DROPS THE CLOCK puts the next answer on UTC —
		// the default company's — rather than on the zone it had.
		current = &config.Company{Name: "Acme", Roles: company.Roles}
		if _, err := askAsOperator(t, sources, tc.what, tc.params); err != nil {
			t.Fatalf("%s after the apply: %v", tc.what, err)
		}
		if _, zone := tc.got(); zone != time.UTC {
			t.Errorf("%s after the clock was removed cut its day on %v, want UTC",
				tc.what, zone)
		}
	}
}

// THE WORK ANSWERS ASK AT THE FLEET'S EARLIEST EDGE (ADR-0203): on a node an
// hour ahead of the fleet each is asked at [worklet.TrackerNow], so a start,
// a due date or a stuck window is never judged passed an hour early, and its
// "as of" reads at most 2·WindowClockErr behind the fleet.
//
// Mutation: ask at the surface's own clock and every answer is an hour ahead.
func TestTheWorkAnswersAskAtTheFleetsEarliestEdge(t *testing.T) {
	t.Parallel()
	company, err := config.ParseCompany([]byte(viewerCompany))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	fleet, within := time.Date(2026, time.September, 24, 6, 30, 0, 0, time.UTC), 5*time.Second
	own := func() time.Time { return fleet.Add(time.Hour) }
	work := &stubWork{}
	sources := queries.Sources{Work: work, Now: own,
		FleetTime: fleettime.New(own, func() (time.Duration, time.Duration, bool) {
			return time.Hour, within, true
		}),
		Company: func() (*config.Company, *org.Organization) { return companySource(t, company)() },
	}
	for what, got := range map[string]*time.Time{"work_items": &work.expandNow,
		"work_my_work": &work.myWorkNow, "work_workload": &work.workloadNow} {
		if _, err := askAsOperator(t, sources, what, nil); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if !got.Equal(fleet.Add(-within)) {
			t.Errorf("%s asked at %v, want the fleet's earliest edge %v", what, *got, fleet.Add(-within))
		}
	}
}
