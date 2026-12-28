package notice_test

import (
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/advisor"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/growth"
	"github.com/crewlet/crewlet/internal/notice"
)

var growthNow = time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)

// catalogs names the APIs of two products.
var catalogs = []growth.Catalog{{Kind: "fakeads", API: "Fake Ads API", Version: "v1"},
	{Kind: "steadyads", API: "Steady Ads API", Version: "v3"}}

// heardBy is what node heard its products' vendors call deprecated.
func heardBy(node string, heard ...coord.GrowthDeprecation) notice.NodeGrowth {
	return notice.NodeGrowth{Node: node, Signals: coord.GrowthSignals{Deprecations: heard}}
}

// A VENDOR SAYING A VERSION IS DEPRECATED OPENS A NOTICE, one per product and
// version, on every node that heard it and since the first did: in the
// catalog's name for the API where the build has one, with the date where the
// vendor gave one, and saying so once it is past; a node that stops hearing it
// closes it.
//
// Mutation: key the notice on its kind alone and two versions of one product
// read as one.
func TestAVendorsDeprecationOpensANotice(t *testing.T) {
	t.Parallel()
	retires, gone := growthNow.Add(90*24*time.Hour), growthNow.Add(-48*time.Hour)
	heard := growthNow.Add(-time.Hour)
	got := notice.FromDeprecations(catalogs, []notice.NodeGrowth{
		heardBy("n1", coord.GrowthDeprecation{Product: "fakeads", Version: "v1", Retires: retires, Since: heard.Add(time.Minute)}),
		heardBy("n2",
			coord.GrowthDeprecation{Product: "fakeads", Version: "v1", Retires: retires, Since: heard},
			coord.GrowthDeprecation{Product: "fakeads", Version: "v0", Retires: gone, Since: heard},
			coord.GrowthDeprecation{Product: "steadyads", Version: "v3", Since: heard},
			coord.GrowthDeprecation{Product: "unlisted", Version: "v2", Since: heard}),
	}, growthNow)
	names := map[string]notice.Notice{}
	for _, n := range got {
		names[n.Subject.Name] = n
	}
	if len(got) != 4 || len(names) != 4 {
		t.Fatalf("the notices are %+v, want one per kind and version", got)
	}
	want := notice.Notice{Class: notice.ClassAPIVersionRetiring, Since: heard, Nodes: []string{"n1", "n2"},
		Subject: advisor.Subject{Kind: advisor.SubjectIntegration, Name: "fakeads/v1"},
		Title:   "Fake Ads API v1 is retiring",
		Person:  "This Crewlet build calls Fake Ads API v1, which the vendor retires on 19 February 2027. Update Crewlet before then."}
	if n := names["fakeads/v1"]; !equalNotice(n, want) {
		t.Errorf("a retirement two nodes heard reads as %+v, want %+v", n, want)
	}
	for name, person := range map[string]string{
		"fakeads/v0": "This Crewlet build calls Fake Ads API v0, which the vendor retired on 19 November 2026. Update Crewlet now.",
		"steadyads/v3": "This Crewlet build calls Steady Ads API v3, which the vendor has deprecated. Update Crewlet " +
			"before the vendor retires it.",
		"unlisted/v2": "This Crewlet build calls unlisted v2, which the vendor has deprecated. Update Crewlet " +
			"before the vendor retires it.",
	} {
		if n := names[name]; n.Person != person || !n.Since.Equal(heard) || !slices.Equal(n.Nodes, []string{"n2"}) {
			t.Errorf("%s reads as %+v, want %q", name, n, person)
		}
	}
	if got := notice.FromDeprecations(catalogs, nil, growthNow); len(got) != 0 {
		t.Errorf("a deprecation no node hears any more is still %+v", got)
	}
}

// WHAT AN INSTALLED MODULE CALLS IS A NOTICE FROM THE SAME NINETY DAYS BEFORE ITS VENDOR
// TAKES IT AWAY, on the connection's page and for an update of the module, never of
// Crewlet: no build of the engine changes what a module calls.
//
// Mutation: word it as the build's own, and an administrator updates the wrong thing.
func TestWhatAModuleCallsIsANoticeFromNinetyDaysBeforeItRetires(t *testing.T) {
	t.Parallel()
	soon, past := growthNow.Add(notice.RetiringWithin), growthNow
	got := notice.FromModules([]notice.ModuleRetirement{
		{Connection: "acme_ads", Module: "Acme Suite", What: "Acme Ads API v26", Day: soon},
		{Connection: "acme_mail", Module: "Acme Suite", What: "Acme Mail API v1", Day: soon.Add(time.Second)},
		{Connection: "desk", Module: "Acme Desk", What: "Acme Desk API v3", Day: past},
	}, growthNow)
	want := []notice.Notice{
		{Class: notice.ClassAPIVersionRetiring, Since: past.Add(-notice.RetiringWithin),
			Subject: advisor.Subject{Kind: advisor.SubjectIntegration, Name: "desk"},
			Title:   "Acme Desk API v3 has retired",
			Person: "The module Acme Desk calls Acme Desk API v3, which ended on " + past.Format("2 January 2006") +
				". Update the module now."},
		{Class: notice.ClassAPIVersionRetiring, Since: growthNow,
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
	since := growthNow.Add(-10 * time.Minute)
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

// THE GROWTH NOTICES ARE READ WITH EVERY OTHER: notice.Read lists what the
// growth products meet beside the findings, the alarms and the holds.
//
// Mutation: leave the vendors' list out of Read and the notices are built and
// never said.
func TestTheGrowthNoticesAreReadWithEveryOther(t *testing.T) {
	t.Parallel()
	vendors := notice.FromDeprecations(catalogs, []notice.NodeGrowth{
		heardBy("n1", coord.GrowthDeprecation{Product: "fakeads", Version: "v1", Since: growthNow})}, growthNow)
	got := notice.Read(nil, notice.Alarms{}, nil, vendors, nil, nil, growthNow)
	if len(got) != 1 || got[0].Class != notice.ClassAPIVersionRetiring {
		t.Errorf("the notices read are %+v", got)
	}
}

// equalNotice compares two notices field by field.
func equalNotice(a, b notice.Notice) bool {
	return a.Class == b.Class && a.Subject == b.Subject && a.Since.Equal(b.Since) &&
		slices.Equal(a.Nodes, b.Nodes) && a.Title == b.Title && a.Person == b.Person && a.Cause == b.Cause &&
		a.Alarm == b.Alarm && a.Finding == b.Finding
}
