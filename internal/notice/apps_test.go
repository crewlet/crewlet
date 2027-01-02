package notice_test

import (
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/advisor"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/notice"
)

var notedAt = time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)

// WHAT AN INSTALLED MODULE CALLS IS A NOTICE FROM THE SAME NINETY DAYS BEFORE ITS VENDOR
// TAKES IT AWAY, on the connection's page and for an update of the module, never of
// Crewlet: no build of the engine changes what a module calls.
//
// Mutation: word it as the build's own, and an administrator updates the wrong thing.
func TestWhatAModuleCallsIsANoticeFromNinetyDaysBeforeItRetires(t *testing.T) {
	t.Parallel()
	soon, past := notedAt.Add(notice.RetiringWithin), notedAt
	got := notice.FromModules([]notice.ModuleRetirement{
		{Connection: "acme_ads", Module: "Acme Suite", What: "Acme Ads API v26", Day: soon},
		{Connection: "acme_mail", Module: "Acme Suite", What: "Acme Mail API v1", Day: soon.Add(time.Second)},
		{Connection: "desk", Module: "Acme Desk", What: "Acme Desk API v3", Day: past},
	}, notedAt)
	want := []notice.Notice{
		{Class: notice.ClassAPIVersionRetiring, Since: past.Add(-notice.RetiringWithin),
			Subject: advisor.Subject{Kind: advisor.SubjectIntegration, Name: "desk"},
			Title:   "Acme Desk API v3 has retired",
			Person: "The module Acme Desk calls Acme Desk API v3, which ended on " + past.Format("2 January 2006") +
				". Update the module now."},
		{Class: notice.ClassAPIVersionRetiring, Since: notedAt,
			Subject: advisor.Subject{Kind: advisor.SubjectIntegration, Name: "acme_ads"},
			Title:   "Acme Ads API v26 is retiring",
			Person: "The module Acme Suite calls Acme Ads API v26, which ends on " + soon.Format("2 January 2006") +
				". Update the module before then."},
	}
	if !slices.EqualFunc(got, want, equalNotice) {
		t.Errorf("the notices are\n%+v\nwant\n%+v", got, want)
	}
}

// A CLOCK THAT AN APP REFUSES IS ONE NOTICE FOR THE CONNECTION, naming every node it stands on,
// in the words of the one furthest off and with which way that is.
//
// Mutation: word it for the first node, or drop the sign, and an administrator sets the wrong
// clock, or sets it the wrong way.
func TestAClockThatAnAppRefusesIsOneNotice(t *testing.T) {
	t.Parallel()
	since := notedAt.Add(-10 * time.Minute)
	on := func(node, connection string, ahead time.Duration, since time.Time) notice.RefusedClock {
		return notice.RefusedClock{Node: node, App: "Acme Stores", RefusedClock: coord.RefusedClock{Connection: connection, Ahead: ahead, Since: since}}
	}
	got := notice.FromClocks([]notice.RefusedClock{
		on("n1", "stores", 2*time.Minute, since.Add(time.Minute)),
		on("n2", "stores", -7*time.Minute, since),
		on("n3", "stores", 3*time.Minute, since.Add(time.Hour)),
		on("n1", "stores_eu", 2*time.Minute, since.Add(time.Second)),
	})
	want := []notice.Notice{
		{Class: notice.ClassClockSkew, Since: since, Nodes: []string{"n1", "n2", "n3"},
			Subject: advisor.Subject{Kind: advisor.SubjectIntegration, Name: "stores"},
			Title:   "Acme Stores refuses what Crewlet signs",
			Person: "The clocks of 3 servers are up to 7m behind Acme Stores's, so it refuses what Crewlet signs there. " +
				"Have their clocks set by a time server (NTP)."},
		{Class: notice.ClassClockSkew, Since: since.Add(time.Second), Nodes: []string{"n1"},
			Subject: advisor.Subject{Kind: advisor.SubjectIntegration, Name: "stores_eu"},
			Title:   "Acme Stores refuses what Crewlet signs",
			Person: "The clock of the server n1 is about 2m ahead of Acme Stores's, so it refuses what Crewlet signs there. " +
				"Have it set by a time server (NTP)."},
	}
	if !slices.EqualFunc(got, want, equalNotice) {
		t.Errorf("the notices are\n%+v\nwant\n%+v", got, want)
	}
	if none := notice.FromClocks(nil); len(none) != 0 {
		t.Errorf("no node's clock is refused, and it says %+v", none)
	}
}

// WHAT THE APPS HOLD AGAINST THE COMPANY IS READ WITH EVERY OTHER NOTICE: notice.Read lists
// a module's retirement and a refused clock beside the findings, the alarms and the holds.
//
// Mutation: leave the apps' list out of Read, and the notices are built and never said.
func TestTheAppsNoticesAreReadWithEveryOther(t *testing.T) {
	t.Parallel()
	apps := append(notice.FromModules([]notice.ModuleRetirement{
		{Connection: "acme_ads", Module: "Acme Suite", What: "Acme Ads API v26", Day: notedAt}}, notedAt),
		notice.FromClocks([]notice.RefusedClock{{Node: "n1", App: "Acme Stores",
			RefusedClock: coord.RefusedClock{Connection: "stores", Ahead: time.Minute, Since: notedAt}}})...)
	var got []string
	for _, n := range notice.Read(nil, notice.Alarms{}, nil, apps, nil, nil, nil, notedAt) {
		got = append(got, n.Class)
	}
	slices.Sort(got)
	want := []string{notice.ClassAPIVersionRetiring, notice.ClassClockSkew}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("the notices read are %v, want %v", got, want)
	}
}

// equalNotice compares two notices field by field.
func equalNotice(a, b notice.Notice) bool {
	return a.Class == b.Class && a.Subject == b.Subject && a.Since.Equal(b.Since) &&
		slices.Equal(a.Nodes, b.Nodes) && a.Title == b.Title && a.Person == b.Person && a.Cause == b.Cause &&
		a.Alarm == b.Alarm && a.Finding == b.Finding
}
