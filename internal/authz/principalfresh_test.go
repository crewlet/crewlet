package authz_test

import (
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
)

// A principal's step-up proof judged on the fleet's time ([iam.Principal.Fresh],
// [iam.Principal.Proved]): here rather than in internal/iam, whose suite may
// import nothing of the module.

// TestAZeroReauthDeadlineIsStaleNotEternal protects the reading that fails
// safe. The two are one keystroke apart, and the other one turns a field
// somebody forgot to fill in into a session that outlives the company.
func TestAZeroReauthDeadlineIsStaleNotEternal(t *testing.T) {
	now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	clock := fleettime.New(func() time.Time { return now }, nil)

	if (iam.Principal{}).Fresh(clock) {
		t.Error("a principal with no re-auth deadline reads as fresh")
	}
	if (iam.Principal{ReauthAt: clock.LapseIn(-time.Second)}).Fresh(clock) {
		t.Error("a deadline one second in the past reads as fresh")
	}
	if (iam.Principal{ReauthAt: clock.LapseIn(0)}).Fresh(clock) {
		t.Error("a deadline exactly now reads as fresh — the instant AFTER which it is stale is not still valid at it")
	}
	// The control: something has to come back fresh, or the three
	// assertions above are satisfied by a method that always says stale.
	if !(iam.Principal{ReauthAt: clock.LapseIn(time.Hour)}).Fresh(clock) {
		t.Error("a deadline an hour out reads as stale, so the checks above prove nothing")
	}
}

// A PROOF ANOTHER NODE TOOK IS NEVER FRESH PAST ITS WINDOW (ADR-0203). Node A
// runs seven minutes ahead of the fleet and stamps the proof; node B runs ten
// behind and judges it; each measure errs by up to its bound either way. B
// never reads the proof fresh once the fleet is at the window's end, and
// reads it fresh while the fleet is surely inside it, the two bounds short.
// Mutation: judge Fresh at the earliest, or mint Proved at the latest, and
// a row is fresh late.
func TestAProofAnotherNodeTookIsNeverFreshPastItsWindow(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	const window = time.Hour
	const aheadBy, aheadWithin = 7 * time.Minute, 2 * time.Second
	const behindBy, behindWithin = -10 * time.Minute, 3 * time.Second
	short := 2 * (aheadWithin + behindWithin)
	for _, errA := range []time.Duration{-aheadWithin, 0, aheadWithin} {
		for _, errB := range []time.Duration{-behindWithin, 0, behindWithin} {
			p := iam.Principal{ReauthAt: node(t0, aheadBy, errA, aheadWithin).Proved().Lapse(window)}
			for _, past := range []time.Duration{0, time.Nanosecond, time.Minute} {
				judge := node(t0.Add(window+past), behindBy, errB, behindWithin)
				if p.Fresh(judge) || p.Proved(iam.RecencyStepUp, judge) {
					t.Errorf("A erring %s, B erring %s: fresh %s past the window's end",
						errA, errB, past)
				}
			}
			judge := node(t0.Add(window-short-time.Nanosecond), behindBy, errB, behindWithin)
			if !p.Fresh(judge) || !p.Proved(iam.RecencyStepUp, judge) {
				t.Errorf("A erring %s, B erring %s: stale %s short of the window's end",
					errA, errB, short)
			}
		}
	}
}

// node is a node whose clock reads raw off the fleet at fleet instant at,
// measured as raw+err within its bound.
func node(at time.Time, raw, err, within time.Duration) fleettime.Clock {
	return fleettime.New(func() time.Time { return at.Add(raw) },
		func() (time.Duration, time.Duration, bool) { return raw + err, within, true })
}

// A STEP-UP WINDOW ENDS AT MOST FOUR CAPS EARLY, AND NEVER LATE: the minting
// node's measure and the judging node's each err by the whole of
// [fleettime.WindowClockErr], either way, and the proof is stale once the fleet is
// at the window's end and fresh while it is four caps short of it.
func TestAStepUpWindowEndsAtMostFourCapsEarlyAndNeverLate(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	const window, most = 5 * time.Minute, fleettime.WindowClockErr
	for _, errA := range []time.Duration{-most, 0, most} {
		for _, errB := range []time.Duration{-most, 0, most} {
			p := iam.Principal{ReauthAt: node(t0, 7*time.Minute, errA, most).
				WithinAtMost(most).Proved().Lapse(window)}
			if p.Fresh(node(t0.Add(window), -10*time.Minute, errB, most)) {
				t.Errorf("A erring %s, B erring %s: fresh at the window's end", errA, errB)
			}
			if !p.Fresh(node(t0.Add(window-4*most-time.Nanosecond), -10*time.Minute, errB, most)) {
				t.Errorf("A erring %s, B erring %s: stale four caps short of the window's end",
					errA, errB)
			}
		}
	}
}

// A MEASURE WIDER THAN THE CAP NEVER ENDS A STEP-UP WINDOW AT ONCE: a judge
// whose clock is exact but measured to within half an hour, which the default
// cap would count, reads a five-minute proof stale the moment it is taken; held
// to [fleettime.WindowClockErr], the wide measure counts as none and the judge reads
// its own clock. At the cap, the measure still counts.
//
// Mutation: drop the cap from iam.Principal.Fresh and the wide row is stale.
func TestAMeasureWiderThanTheCapNeverEndsAStepUpWindowAtOnce(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	const window, most = 5 * time.Minute, fleettime.WindowClockErr
	p := iam.Principal{ReauthAt: node(t0, 0, 0, 0).Proved().Lapse(window)}
	for _, within := range []time.Duration{30 * time.Minute, most + time.Nanosecond} {
		judge := node(t0.Add(window-time.Nanosecond), 0, 0, within)
		if !p.Fresh(judge) || !p.Proved(iam.RecencyStepUp, judge) {
			t.Errorf("a judge measured to within %s read a %s proof stale inside its window",
				within, window)
		}
	}
	if p.Fresh(node(t0.Add(window-most), 0, 0, most)) {
		t.Errorf("a judge measured to within the cap did not count its measure: fresh %s short "+
			"of the window's end, where its latest is the end", most)
	}
}

// A STEP-UP IS PROVED INSIDE ITS WINDOW AND NOWHERE ELSE, and asking for no
// proof is proved by anybody.
//
// A proof a minute or forty minutes old is inside the hour; two hours old and
// never proved are not. The rows that pass are the control for the rows that
// do not: a method that answered stale for everything would fail the first
// two, and one that answered fresh would fail the last two.
func TestAStepUpIsProvedOnlyInsideItsWindow(t *testing.T) {
	now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	clock := fleettime.New(func() time.Time { return now }, nil)
	proved := func(age time.Duration) iam.Principal {
		return iam.Principal{ReauthAt: clock.LapseIn(time.Hour - age)}
	}
	for _, tc := range []struct {
		name      string
		p         iam.Principal
		any, step bool
	}{
		{"a proof a minute old", proved(time.Minute), true, true},
		{"a proof forty minutes old", proved(40 * time.Minute), true, true},
		{"a proof two hours old", proved(2 * time.Hour), true, false},
		{"nothing ever proved", iam.Principal{}, true, false},
	} {
		if got := tc.p.Proved(iam.RecencyAny, clock); got != tc.any {
			t.Errorf("%s: any = %v, want %v", tc.name, got, tc.any)
		}
		if got := tc.p.Proved(iam.RecencyStepUp, clock); got != tc.step {
			t.Errorf("%s: step_up = %v, want %v", tc.name, got, tc.step)
		}
	}
	// A RECENCY THIS BUILD CANNOT NAME IS NOT PROVED, however fresh the
	// proof — a newer peer's rule must not open a door here.
	for _, r := range []iam.Recency{"", "step_up_paranoid"} {
		if proved(0).Proved(r, clock) {
			t.Errorf("%q reads as proved on a proof taken this instant", r)
		}
	}
}
