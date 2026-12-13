package sandbox

import (
	"fmt"
	"testing"
)

// A COLLECTED LAUNCH NAMES THE DAY IT WAS CHARGED: the windows its charge
// counted in ride the row, so a publish retried a day later, or by another
// node, names the day the counters did, never the day it was published on. A
// launch no charge carried names the day the accountant would charge now, and
// the seat's share a retry records goes into the windows the company's did.
//
// Mutation: cut the record's day at the publish, and a retry after midnight
// counts yesterday's launch today.
func TestACollectedLaunchNamesTheDayItWasCharged(t *testing.T) {
	t.Parallel()
	spy := &ledgerSpy{days: []string{"2026-09-22", "2026-09-23"}}
	c := &Coordinator{account: spy}
	result := Result{InputTokens: 70, OutputTokens: 30, Turns: 4}

	charged, companyCharged, in := c.charge(t.Context(), PendingRun{TurnID: "t1", AgentID: "a-1"}, result)
	if !charged || !companyCharged || fmt.Sprint(in) != fmt.Sprint(spyWindows("2026-09-22")) {
		t.Fatalf("charge = (%v, %v, %+v), want it recorded in the 22nd's windows", charged, companyCharged, in)
	}
	// The publish is retried on the 23rd, by whichever node holds the row.
	run := PendingRun{TurnID: "t1", AgentID: "a-1", Charged: true, CompanyCharged: true, ChargedIn: in}
	if _, _, again := c.charge(t.Context(), run, result); fmt.Sprint(again) != fmt.Sprint(in) {
		t.Errorf("a charge already recorded answered windows %+v, want the row's %+v", again, in)
	}
	days := launchDays(c.spendDay(run), result)
	if len(days) != 1 || days[0].Day != "2026-09-22" || days[0].TotalTokens != 100 || days[0].Calls != 4 {
		t.Errorf("the retried publish names %+v, want the 22nd, its charge's day", days)
	}
	if day := c.spendDay(PendingRun{AgentID: "a-1"}); day != "2026-09-23" {
		t.Errorf("a launch no charge carried names %q, want the accountant's day now, 2026-09-23", day)
	}

	// A partial: the company's share landed in the 22nd's windows; the retry
	// hands them back for the seat's.
	spy.partial = true
	_, companyCharged, in = c.charge(t.Context(), PendingRun{TurnID: "t2", AgentID: "a-1"}, result)
	if !companyCharged {
		t.Fatal("a partial was not recorded as the company's share")
	}
	c.charge(t.Context(), PendingRun{TurnID: "t2", AgentID: "a-1", CompanyCharged: true, ChargedIn: in}, result)
	if handed := spy.ins[len(spy.ins)-1]; fmt.Sprint(handed) != fmt.Sprint(in) {
		t.Errorf("the seat's retry was handed windows %+v, want the company's %+v", handed, in)
	}
}
