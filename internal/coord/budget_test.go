package coord_test

import (
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/period"
)

// The arithmetic both backends share, exercised as values. The contract suite
// proves each backend runs it; these prove what it says, including the cases
// no charge through a backend can arrange on demand.

func windowsOn(y int, m time.Month, d int) coord.Windows {
	return coord.WindowsAt(fixedAt(time.Date(y, m, d, 12, 0, 0, 0, time.UTC)), time.UTC)
}

// fixedAt is a clock with no measure that reads at: both edges are at itself.
func fixedAt(at time.Time) fleettime.Clock {
	return fleettime.New(func() time.Time { return at }, nil)
}

// nodeAt is a node whose own clock reads raw while its beat measured it
// ahead of the fleet's by offset, within err.
func nodeAt(raw time.Time, offset, err time.Duration) fleettime.Clock {
	return fleettime.New(func() time.Time { return raw },
		func() (time.Duration, time.Duration, bool) { return offset, err, true }).
		WithinAtMost(fleettime.WindowClockErr)
}

// A CHARGE CROSSING MIDNIGHT ON THE FLEET'S TIME COUNTS IN THE NEW DAY, whatever
// the charging node's own clock reads: a node 10 s behind, its clock at
// 23:59:55 when the fleet's is 00:00:05, cuts the new day; a node whose
// reading is within its error of midnight cuts it already, at the latest
// edge; and a node 10 s ahead cuts it no sooner than its error allows. The
// day's end it waits on passes only once the fleet's time is past it on the
// judge's earliest edge, so no node is still on the old day when a hold lifts.
func TestAChargeCrossingMidnightOnFleetTimeCountsInTheNewDay(t *testing.T) {
	t.Parallel()
	midnight := time.Date(2026, time.December, 11, 0, 0, 0, 0, time.UTC)
	const err = time.Second
	behind := nodeAt(midnight.Add(-5*time.Second), -10*time.Second, err)
	if got := coord.WindowsAt(behind, time.UTC)[0].Label; got != "2026-12-11" {
		t.Errorf("a node 10 s behind, its clock at 23:59:55 and the fleet's at 00:00:05, "+
			"cut day %s, want 2026-12-11", got)
	}
	edge := nodeAt(midnight.Add(-err/2), 0, err)
	if got := coord.WindowsAt(edge, time.UTC)[0].Label; got != "2026-12-11" {
		t.Errorf("a node whose fleet's time is half its error before midnight cut day %s, "+
			"want 2026-12-11: the window is cut at the latest edge", got)
	}
	early := nodeAt(midnight.Add(5*time.Second), 10*time.Second, err)
	if got := coord.WindowsAt(early, time.UTC)[0].Label; got != "2026-12-10" {
		t.Errorf("a node 10 s ahead, the fleet's time at 23:59:55, cut day %s more than "+
			"its error early, want 2026-12-10", got)
	}
	today := coord.WindowsAt(fixedAt(midnight.Add(-time.Hour)), time.UTC)[0]
	end := coord.WindowEnd(today)
	if end.Passed(nodeAt(midnight.Add(9*time.Second), 10*time.Second, err)) {
		t.Error("a node 10 s ahead, its clock at 00:00:09, passed the day's end at the " +
			"fleet's 23:59:59")
	}
	if !end.Passed(nodeAt(midnight.Add(-5*time.Second), -10*time.Second, err)) {
		t.Error("a node 10 s behind still holds the day's end at the fleet's 00:00:05")
	}
}

// A MEASURE LOOSER THAN THE WINDOW'S ERROR CUTS ON THE NODE'S OWN CLOCK, however
// the caller's clock is capped: the cap is CutAt's, so no window is cut on a
// fleet's time known only to within more than fleettime.WindowClockErr. A node
// 10 s behind whose measure is 30 s loose stays on its own 23:59:55.
func TestALooseMeasureCutsOnTheNodesOwnClock(t *testing.T) {
	t.Parallel()
	raw := time.Date(2026, time.December, 10, 23, 59, 55, 0, time.UTC)
	loose := fleettime.New(func() time.Time { return raw },
		func() (time.Duration, time.Duration, bool) { return -10 * time.Second, 30 * time.Second, true })
	if got := coord.CutAt(loose); !got.Equal(raw) {
		t.Errorf("a measure 30 s loose cut at %s, want the node's own %s", got, raw)
	}
	if got := coord.WindowsAt(loose, time.UTC)[0].Label; got != "2026-12-10" {
		t.Errorf("a measure 30 s loose cut day %s, want the node's own 2026-12-10", got)
	}
}

// A SLOT NEVER ROLLS BACK. A node whose clock trails a peer's across a
// boundary must count in the window the counter is already on; rolling the
// slot back would hand that window its whole allowance again on every charge a
// trailing clock makes.
func TestARollMovesASlotForwardOnly(t *testing.T) {
	t.Parallel()
	today, tomorrow := windowsOn(2026, time.March, 14), windowsOn(2026, time.March, 15)
	tally := coord.Tally{}.Roll(tomorrow).Add(60, time.Now())

	back := tally.Roll(today)
	if back.Slots[0] != tally.Slots[0] {
		t.Fatalf("rolled to an earlier day: %+v, want the later day's slot kept %+v",
			back.Slots[0], tally.Slots[0])
	}
	next := tally.Roll(windowsOn(2026, time.March, 16))
	if next.Slots[0].Used != 0 || next.Slots[0].Label != "2026-03-16" {
		t.Fatalf("a later day did not roll the slot: %+v", next.Slots[0])
	}
	// The week (Mon 16 March begins W12) rolled too; the month did not.
	if next.Slots[1].Used != 0 || next.Slots[2].Used != 60 {
		t.Fatalf("week/month after the roll = %d/%d, want 0/60", next.Slots[1].Used, next.Slots[2].Used)
	}
}

// A POST-CHARGE COUNTS IN THE WINDOWS IT NAMES, NEVER IN ONE THAT REPLACED
// THEM: yesterday's spend recorded once the counter is on today stays out of
// today's day slot, which a judged round of today is admitted against, and
// lands in the week and month yesterday shares with today. A judged charge
// from a clock trailing the boundary still counts on today, failing closed.
//
// Mutation: add a post-charge to every slot after the roll, as a judged round
// is, and yesterday's spend costs today's admission.
func TestAPostChargeIntoARolledDayLeavesTodayUntouched(t *testing.T) {
	t.Parallel()
	// Sat 14 and Sun 15 March 2026: one ISO week (W11), one month.
	yesterday, today := windowsOn(2026, time.March, 14), windowsOn(2026, time.March, 15)
	tally := coord.Tally{}.Roll(today).Add(30, time.Now())

	late := tally.PostCount(50, yesterday, time.Now())
	if day := late.Slots[0]; day.Label != "2026-03-15" || day.Used != 30 {
		t.Fatalf("today's day slot after yesterday's post-charge = %+v, want 2026-03-15 at 30", day)
	}
	if late.Slots[1].Used != 80 || late.Slots[2].Used != 80 {
		t.Fatalf("week/month after yesterday's post-charge = %d/%d, want 80/80: they share its labels",
			late.Slots[1].Used, late.Slots[2].Used)
	}
	if own := tally.PostCount(50, today, time.Now()); own.Slots[0].Used != 80 {
		t.Fatalf("today's own post-charge left today's day at %d, want 80", own.Slots[0].Used)
	}
	judged, _ := tally.Count(50, coord.Caps{period.Day: 1000}, yesterday, time.Now())
	if day := judged.Slots[0]; day.Label != "2026-03-15" || day.Used != 80 {
		t.Fatalf("a judged round from a trailing clock left today's day at %+v, want 80: it fails closed", day)
	}
}

// A ROLL CLEARS THE WINDOW'S REFUSAL WITH ITS SPEND, and only the window that
// turned over: a refusal of yesterday is not a refusal of today, and a
// refusal of this month still is.
func TestARollClearsOnlyTheRefusalsOfWindowsThatTurnedOver(t *testing.T) {
	t.Parallel()
	today := windowsOn(2026, time.March, 14)
	stamp := time.Date(2026, time.March, 14, 12, 0, 0, 0, time.UTC)
	tally := coord.Tally{}.Roll(today).Stamp([]period.Period{period.Day, period.Month},
		coord.Tally{}.Roll(today), stamp)

	rolled := tally.Roll(windowsOn(2026, time.March, 15))
	if !rolled.Slots[0].RefusedAt.IsZero() {
		t.Error("yesterday's refusal survived into today")
	}
	if !rolled.Slots[2].RefusedAt.Equal(stamp) {
		t.Error("the month's refusal was cleared by the day turning over")
	}
}

// A CLEAR TAKES ONLY THE STAMPS IT SAW. A refusal stamped after an admitted
// charge read the counter is still true, and clearing it would hide a scope
// that is refusing now.
func TestAClearLeavesANewerRefusalStanding(t *testing.T) {
	t.Parallel()
	w := windowsOn(2026, time.March, 14)
	day := []period.Period{period.Day}
	first := time.Date(2026, time.March, 14, 12, 0, 0, 0, time.UTC)
	seen := coord.Tally{}.Roll(w).Stamp(day, coord.Tally{}.Roll(w), first)
	newer := seen.Stamp(day, seen, first.Add(time.Second))

	if got := newer.Clear(seen); !got.Slots[0].RefusedAt.Equal(first.Add(time.Second)) {
		t.Fatalf("a clear of a stale stamp erased the newer refusal: %+v", got.Slots[0])
	}
	if got := seen.Clear(seen); !got.Slots[0].RefusedAt.IsZero() {
		t.Fatalf("a clear of the stamp it saw left it: %+v", got.Slots[0])
	}
}

// A REFUSAL NAMES THE REFUSING WINDOW THAT ENDS LAST — by its end, not by its
// period. On Tuesday 31 March the month ends at midnight and the week on
// Sunday, so a seat refused by both waits for the week; windows that end
// together name the longer period.
func TestARefusalNamesTheWindowThatEndsLast(t *testing.T) {
	t.Parallel()
	w := windowsOn(2026, time.March, 31)
	caps := coord.Caps{period.Day: 500, period.Week: 100, period.Month: 100}
	tally := coord.Tally{}.Roll(w).Add(100, time.Now())

	refusing := tally.Refusing(1, caps)
	if len(refusing) != 2 {
		t.Fatalf("refusing = %v, want the week and the month", refusing)
	}
	got := tally.Refusal("org", refusing, caps, w)
	if got.RefusedPeriod != period.Week || got.RefusedWindow.Label != "2026-W14" ||
		got.RefusedUsed != 100 || got.RefusedLimit != 100 || got.RefusedScope != "org" {
		t.Fatalf("refusal = %+v, want the org's week 2026-W14 at 100 of 100", got)
	}

	// A day that ends before a month: the month is named.
	mid := windowsOn(2026, time.March, 14)
	full := coord.Tally{}.Roll(mid).Add(100, time.Now())
	both := coord.Caps{period.Day: 100, period.Month: 100}
	if got := full.Refusal("org", full.Refusing(1, both), both, mid); got.RefusedPeriod != period.Month {
		t.Fatalf("refusal = %+v, want the month, which ends after the day", got)
	}

	// Sunday 31 May: day, week and month end at one midnight, and the
	// longest is named in any order, the tie broken on the period, not the list.
	sunday := windowsOn(2026, time.May, 31)
	all := coord.Caps{period.Day: 100, period.Week: 100, period.Month: 100}
	spent := coord.Tally{}.Roll(sunday).Add(100, time.Now())
	for _, order := range [][]period.Period{
		{period.Day, period.Week, period.Month},
		{period.Month, period.Week, period.Day},
		{period.Week, period.Month, period.Day},
	} {
		if got := spent.Refusal("org", order, all, sunday); got.RefusedPeriod != period.Month ||
			got.RefusedWindow.Label != "2026-05" {
			t.Fatalf("refusing %v: refusal = %+v, want the month 2026-05, the longest of three "+
				"windows ending together", order, got)
		}
	}
}

// A READ AGAINST A LATER WINDOW IS THAT WINDOW UNSPENT, and names the window
// it was asked about, so a reader never shows a figure under a label it does
// not belong to — which is what the charge that rolls the slot will make it.
func TestAReadAgainstALaterWindowIsThatWindowUnspent(t *testing.T) {
	t.Parallel()
	today, tomorrow := windowsOn(2026, time.March, 14), windowsOn(2026, time.March, 15)
	u := coord.Tally{}.Roll(today).Add(70, time.Now()).Usage("org", tomorrow)
	if day := u.In(period.Day); day.Used != 0 || day.Window.Label != "2026-03-15" {
		t.Fatalf("tomorrow's day read %+v, want it unspent under its own label", day)
	}
	if month := u.In(period.Month); month.Used != 70 {
		t.Fatalf("the month read %d, want the 70 it holds", month.Used)
	}
	if empty := coord.Unspent("agent:x", today); empty.Scope != "agent:x" || empty.In(period.Week).Window.Label != "2026-W11" {
		t.Fatalf("Unspent = %+v, want the scope and the week it was read against", empty)
	}
}

// A READ BEHIND A SLOT THAT LEADS IT IS THE LATER WINDOW, WITH ITS SPEND. A
// slot never rolls back, so the gate refuses against the later window's spend;
// a read answering the earlier window unspent would promise every reader (a
// turn's headroom, the learning gate, the budgets answer) room the gate will
// not admit, for seconds behind a peer's clock or a day after the company's
// zone moves west.
func TestAReadBehindALaterSlotIsThatSlot(t *testing.T) {
	t.Parallel()
	today, tomorrow := windowsOn(2026, time.March, 14), windowsOn(2026, time.March, 15)
	caps := coord.Caps{period.Day: 100}
	stamp := time.Date(2026, time.March, 15, 1, 0, 0, 0, time.UTC)
	tally := coord.Tally{}.Roll(tomorrow).Add(90, time.Now())
	tally = tally.Stamp([]period.Period{period.Day}, tally, stamp)

	day := tally.Usage("org", today).In(period.Day)
	if day.Used != 90 || day.Window.Label != "2026-03-15" || !day.Window.Start.Equal(tomorrow[0].Start) ||
		!day.RefusedAt.Equal(stamp) {
		t.Fatalf("a read of the 14th behind a slot on the 15th = %+v, want the 15th at 90, refusing", day)
	}
	// The gate agrees: the charge the read left room for is refused,
	// naming the same window at the same spend.
	rolled := tally.Roll(today)
	refusing := rolled.Refusing(20, caps)
	named := rolled.Refusal("org", refusing, caps, today)
	if len(refusing) != 1 || named.RefusedWindow.Label != day.Window.Label || named.RefusedUsed != day.Used {
		t.Fatalf("the gate refused %v naming %+v, the read said %+v", refusing, named, day)
	}
}

// A REQUEST THAT CANNOT BE COUNTED IS REFUSED BY NAME: no windows, windows out
// of order, and a ceiling of 0 — which reads as unlimited to some people and
// as nothing may be spent to others.
func TestAnUncountableRequestIsRefusedByName(t *testing.T) {
	t.Parallel()
	w := windowsOn(2026, time.March, 14)
	for name, req := range map[string]coord.ChargeRequest{
		"no seat":         {Tokens: 1, Windows: w},
		"no windows":      {Seat: "agent:x", Tokens: 1},
		"reversed":        {Seat: "agent:x", Tokens: 1, Windows: coord.Windows{w[2], w[1], w[0]}},
		"a zero ceiling":  {Seat: "agent:x", Tokens: 1, Windows: w, OrgCaps: coord.Caps{period.Day: 0}},
		"not a period":    {Seat: "agent:x", Tokens: 1, Windows: w, SeatCaps: coord.Caps{"fortnight": 5}},
		"a negative ceil": {Seat: "agent:x", Tokens: 1, Windows: w, SeatCaps: coord.Caps{period.Week: -1}},
	} {
		if err := req.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if err := (coord.ChargeRequest{Seat: "agent:x", Tokens: 1, Windows: w,
		OrgCaps: coord.Caps{period.Month: 1}}).Validate(); err != nil {
		t.Errorf("a well-formed request was refused: %v", err)
	}
}

// OUTLASTS IS THE ONE TIE-BREAK, exported for a caller choosing across scopes:
// the window that ends later, and at an end both share, the longer period —
// never whichever of the two was handed in first.
func TestOutlastsIsTheRefusalsTieBreak(t *testing.T) {
	t.Parallel()
	mid := windowsOn(2026, time.March, 14)
	day, month := mid[0], mid[2]
	if !coord.Outlasts(month, day) || coord.Outlasts(day, month) {
		t.Fatal("a month did not outlast a day it ends after")
	}
	sunday := windowsOn(2026, time.May, 31)
	for _, shorter := range []period.Window{sunday[0], sunday[1]} {
		if !coord.Outlasts(sunday[2], shorter) || coord.Outlasts(shorter, sunday[2]) {
			t.Fatalf("the month 2026-05 did not outlast the %s ending at the same midnight",
				shorter.Period)
		}
	}
	if coord.Outlasts(day, day) {
		t.Fatal("a window outlasted itself")
	}
}
