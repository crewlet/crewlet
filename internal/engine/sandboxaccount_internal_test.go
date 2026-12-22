package engine

import (
	"context"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/period"
)

// collectedAt is the instant the runs here are collected at, on UTC.
var collectedAt = time.Date(2026, time.March, 14, 15, 0, 0, 0, time.UTC)

// accountant is a sandboxAccountant over fleet, judging a run against the
// given day ceilings (0 leaving that scope uncapped) and collecting it at
// collectedAt.
func accountant(fleet *coordmem.Fleet, org, seat coord.Caps) sandboxAccountant {
	return sandboxAccountant{
		budgets: fleet,
		basis:   func(string) budgetBasis { return budgetBasis{org: org, seat: seat, zone: time.UTC} },
		clock:   fleetOn(func() time.Time { return collectedAt }),
	}
}

// dayUsed is a scope's spend in the day of collectedAt.
func dayUsed(ctx context.Context, t *testing.T, fleet *coordmem.Fleet, scope string) int {
	t.Helper()
	u, err := fleet.Used(ctx, scope, windowsAt(collectedAt, time.UTC))
	if err != nil {
		t.Fatalf("Used(%s): %v", scope, err)
	}
	return u.In(period.Day).Used
}

// A COLLECTED RUN'S SPEND IS RECORDED EVEN WHEN IT OVERRAN THE CAP: it is
// already spent, possibly on another node, so it is post-charged, with no
// verdict. Charged through the gate, a run that did not fit would count nothing
// exactly when the cap binds, admitting the next round against room it used.
func TestACollectedRunIsRecordedEvenPastTheCap(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	fleet := coordmem.NewFleet()
	scope := coord.AgentScope("a-1")
	orgCaps, seatCaps := coord.Caps{period.Day: 1000}, coord.Caps{period.Day: 100}
	windows := windowsAt(collectedAt, time.UTC)
	if got, err := fleet.Charge(ctx, coord.ChargeRequest{
		Seat: scope, Tokens: 90, Windows: windows, OrgCaps: orgCaps, SeatCaps: seatCaps,
	}); err != nil || !got.OK {
		t.Fatalf("setup charge = (%+v, %v)", got, err)
	}

	_, over, err := accountant(fleet, orgCaps, seatCaps).Charge(ctx, "a-1", "lead", 50, nil, false)
	if err != nil {
		t.Fatalf("Charge: %v", err)
	}
	if !over {
		t.Error("a run that took the seat past its cap was not reported over")
	}
	for _, s := range []string{coord.OrgScope, scope} {
		if used := dayUsed(ctx, t, fleet, s); used != 140 {
			t.Errorf("%s used = %d, want the 140 the company actually spent", s, used)
		}
	}
	rows, err := fleet.Usage(ctx, windows)
	if err != nil {
		t.Fatalf("Usage: %v", err)
	}
	for _, row := range rows {
		if !row.In(period.Day).RefusedAt.IsZero() {
			t.Errorf("%s reads as refusing after a run was recorded: nothing was refused", row.Scope)
		}
	}
	// And the gate now judges the next round against what was really spent.
	if got, err := fleet.Charge(ctx, coord.ChargeRequest{
		Seat: scope, Tokens: 1, Windows: windows, OrgCaps: orgCaps, SeatCaps: seatCaps,
	}); err != nil || got.OK {
		t.Errorf("next round = (%+v, %v), want it refused against the recorded run", got, err)
	}
}

// A RUN INSIDE THE CAP IS RECORDED AND NOT OVER, and a company with no caps at
// all is never over, so the warning means something when it appears.
func TestACollectedRunInsideTheCapIsNotOver(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	for _, tc := range []struct {
		name          string
		org, seat     coord.Caps
		wantOver      bool
		tokens, prior int
	}{
		{"inside both caps", coord.Caps{period.Day: 1000}, coord.Caps{period.Day: 100}, false, 10, 50},
		{"exactly at the seat cap", coord.Caps{period.Day: 1000}, coord.Caps{period.Day: 100}, false, 50, 50},
		{"past the company cap only", coord.Caps{period.Day: 120}, nil, true, 80, 50},
		{"past the company's month only", coord.Caps{period.Day: 10_000, period.Month: 120}, nil, true, 80, 50},
		{"uncapped", nil, nil, false, 5000, 50},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fleet := coordmem.NewFleet()
			scope := coord.AgentScope("a-1")
			if _, err := fleet.PostCharge(ctx, scope, tc.prior, windowsAt(collectedAt, time.UTC)); err != nil {
				t.Fatalf("setup: %v", err)
			}
			_, over, err := accountant(fleet, tc.org, tc.seat).Charge(ctx, "a-1", "lead", tc.tokens, nil, false)
			if err != nil {
				t.Fatalf("Charge: %v", err)
			}
			if over != tc.wantOver {
				t.Errorf("over = %v, want %v", over, tc.wantOver)
			}
			if used := dayUsed(ctx, t, fleet, scope); used != tc.prior+tc.tokens {
				t.Errorf("seat used = %d, want %d", used, tc.prior+tc.tokens)
			}
		})
	}
}

// A RUN IS COUNTED IN THE WINDOWS IT IS COLLECTED IN, on the company's clock:
// the collection is the only instant the counter is told, and collected at
// 23:30 in Los Angeles the run is the 22nd's spend, though UTC reached the 23rd.
// Cut on UTC, a company's evening would be charged to a day it has not started.
func TestACollectedRunIsCountedInTheCompanysCollectionDay(t *testing.T) {
	t.Parallel()
	la, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	fleet := coordmem.NewFleet()
	collected := time.Date(2026, time.September, 22, 23, 30, 0, 0, la)
	a := sandboxAccountant{
		budgets: fleet,
		basis:   func(string) budgetBasis { return budgetBasis{zone: la} },
		clock:   fleetOn(func() time.Time { return collected }),
	}
	if _, _, err := a.Charge(t.Context(), "a-1", "lead", 70, nil, false); err != nil {
		t.Fatalf("Charge: %v", err)
	}
	u, err := fleet.Used(t.Context(), coord.OrgScope, windowsAt(collected, la))
	if err != nil {
		t.Fatalf("Used: %v", err)
	}
	if day := u.In(period.Day); day.Window.Label != "2026-09-22" || day.Used != 70 {
		t.Fatalf("the collection day reads %+v, want 70 on the Los Angeles 22nd", day)
	}
}

// THE ENGINE'S ACCOUNTANT COUNTS A RUN ON THE ENGINE'S CLOCK, the one its gate
// charges a seat's rounds on — so a run collected now lands in the window the
// seat's next round is judged in, rather than in one a clock of its own cut.
func TestTheEnginesAccountantCountsOnTheEnginesClock(t *testing.T) {
	t.Parallel()
	fleet := coordmem.NewFleet()
	lead := &org.Role{Name: "Lead"}
	c := meteredCompany(config.TokenBudget{}, lead)
	e := &Engine{backends: &Backends{Fleet: fleet}, clock: fixedClock(collectedAt)}
	e.epoch.current.Store(c)
	id, ok := c.Org.AgentIDFor(lead)
	if !ok {
		t.Fatal("the Lead has no agent id")
	}
	if _, _, err := e.sandboxAccountant().Charge(t.Context(), id.String(), "lead", 70, nil, false); err != nil {
		t.Fatalf("Charge: %v", err)
	}
	windows := windowsAt(collectedAt, time.UTC)
	for _, scope := range []string{coord.OrgScope, scopeOf(t, c, lead)} {
		if day := spentIn(t, fleet, scope, windows, period.Day); day != 70 {
			t.Errorf("%s spent %d on the collection day, want the run's 70", scope, day)
		}
	}
}

// A RUN THE COMPANY ALREADY HOLDS IS CHARGED TO THE SEAT ALONE: a post-charge
// whose seat write failed keeps the company's share (coord.SeatUncountedError),
// recorded on the run, so the retry finishes the seat's share without counting
// the company twice, and reports over only if that took the seat past its own
// ceiling, the one figure it wrote.
func TestARunTheCompanyAlreadyHoldsIsChargedToTheSeatAlone(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	fleet := coordmem.NewFleet()
	scope := coord.AgentScope("a-1")
	windows := windowsAt(collectedAt, time.UTC)
	// The company's share of the run, as the failed attempt left it.
	if _, err := fleet.PostChargeOrg(ctx, 50, windows); err != nil {
		t.Fatalf("setup: %v", err)
	}
	if _, err := fleet.PostChargeSeat(ctx, scope, 80, windows); err != nil {
		t.Fatalf("setup: %v", err)
	}

	_, over, err := accountant(fleet, coord.Caps{period.Day: 1000}, coord.Caps{period.Day: 100}).
		Charge(ctx, "a-1", "lead", 50, budgetWindows(windows), true)
	if err != nil {
		t.Fatalf("Charge: %v", err)
	}
	if !over {
		t.Error("finishing the seat's share took it to 130 of 100 and was not reported over")
	}
	if used := dayUsed(ctx, t, fleet, coord.OrgScope); used != 50 {
		t.Errorf("org used = %d, want the 50 it already held: the company was counted twice", used)
	}
	if used := dayUsed(ctx, t, fleet, scope); used != 130 {
		t.Errorf("seat used = %d, want its 80 and the run's 50", used)
	}
}

// A SEAT RETRY COUNTS IN THE WINDOWS THE COMPANY WAS CHARGED IN: a launch whose
// company share landed at 23:59:59 and whose seat write failed has the seat's
// share retried at 00:00:05, into yesterday's windows. So the seat's day and
// the company's agree on yesterday, today's seat admission is untouched by
// yesterday's run, and the week both days share counts it.
//
// Mutation: cut the retry's windows at its own instant, or add a post-charge
// to the slot the counter is on, and today's seat day holds yesterday's run.
func TestASeatRetryCountsInTheWindowsTheCompanyWasChargedIn(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	fleet := coordmem.NewFleet()
	// Sat 14 and Sun 15 March 2026: one ISO week.
	charged := time.Date(2026, time.March, 14, 23, 59, 59, 0, time.UTC)
	retried := time.Date(2026, time.March, 15, 0, 0, 5, 0, time.UTC)
	yesterday, today := windowsAt(charged, time.UTC), windowsAt(retried, time.UTC)
	scope := coord.AgentScope("a-1")

	// The first attempt's company share, then a round of today's on the seat.
	if _, err := fleet.PostChargeOrg(ctx, 50, yesterday); err != nil {
		t.Fatalf("company share: %v", err)
	}
	if _, err := fleet.PostCharge(ctx, scope, 10, today); err != nil {
		t.Fatalf("today's round: %v", err)
	}
	a := sandboxAccountant{
		budgets: fleet,
		basis:   func(string) budgetBasis { return budgetBasis{zone: time.UTC} },
		clock:   fleetOn(func() time.Time { return retried }),
	}
	in, _, err := a.Charge(ctx, "a-1", "lead", 50, budgetWindows(yesterday), true)
	if err != nil {
		t.Fatalf("Charge: %v", err)
	}
	if len(in) != len(period.Periods) || in[0].Label != "2026-03-14" {
		t.Fatalf("the retry answered windows %+v, want yesterday's it was handed", in)
	}
	for _, s := range []string{scope, coord.OrgScope} {
		u, err := fleet.Used(ctx, s, today)
		if err != nil {
			t.Fatalf("Used(%s): %v", s, err)
		}
		if day, week := u.In(period.Day).Used, u.In(period.Week).Used; day != 10 || week != 60 {
			t.Errorf("%s's day/week = %d/%d, want 10/60: yesterday's run in the week, never today", s, day, week)
		}
	}
}

// A LATER SHARE OF A LAUNCH COUNTS WHERE ITS FIRST CHARGE DID, on both counters:
// its passes' spend collected past midnight is yesterday's run, never today's.
//
// Mutation: charge a share handed windows in the windows of now.
func TestALaunchsLaterShareCountsInItsFirstChargesWindows(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	fleet := coordmem.NewFleet()
	charged := time.Date(2026, time.March, 14, 23, 59, 59, 0, time.UTC)
	later := time.Date(2026, time.March, 15, 0, 3, 0, 0, time.UTC)
	yesterday, today := windowsAt(charged, time.UTC), windowsAt(later, time.UTC)
	scope := coord.AgentScope("a-1")
	a := sandboxAccountant{
		budgets: fleet,
		basis:   func(string) budgetBasis { return budgetBasis{zone: time.UTC} },
		clock:   fleetOn(func() time.Time { return later }),
	}
	in, _, err := a.Charge(ctx, "a-1", "lead", 30, budgetWindows(yesterday), false)
	if err != nil || len(in) != len(period.Periods) || in[0].Label != "2026-03-14" {
		t.Fatalf("Charge = %+v, %v; want yesterday's windows it was handed", in, err)
	}
	for _, s := range []string{scope, coord.OrgScope} {
		then, err := fleet.Used(ctx, s, yesterday)
		if err != nil {
			t.Fatalf("Used(%s): %v", s, err)
		}
		now, err := fleet.Used(ctx, s, today)
		if err != nil {
			t.Fatalf("Used(%s): %v", s, err)
		}
		if then.In(period.Day).Used != 30 || now.In(period.Day).Used != 0 {
			t.Errorf("%s holds %d yesterday and %d today, want the share's 30 yesterday alone", s,
				then.In(period.Day).Used, now.In(period.Day).Used)
		}
	}
}
