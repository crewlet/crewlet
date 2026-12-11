package coord_test

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
)

// fleetAt is a node's fleet time when the fleet's true time is at: its clock
// runs skew from the fleet's, measured exactly, the measure erring by at most
// within either side.
func fleetAt(at time.Time, skew, within time.Duration) fleettime.Clock {
	return fleettime.New(func() time.Time { return at.Add(skew) },
		func() (time.Duration, time.Duration, bool) { return skew, within, true })
}

// A CHECK NOBODY ENDED IS LOST AT ITS DEADLINE, AND EVERY CHECK LAPSES A
// LINGER AFTER IT IS OVER: after its end, or after its deadline for one that
// never ended.
//
// Mutation: read a running check's lifetime from its start rather than its
// deadline, ignore an ended check's end, or let an ended check be lost, and
// this is red.
func TestAModelCheckIsLostAtItsDeadlineAndLapsesALingerAfterItIsOver(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)
	at := func(d time.Duration) fleettime.Clock { return fleetAt(start.Add(d), 0, 0) }
	minted := at(0)
	running := coord.ModelCheck{StartedAt: minted.Started(), Deadline: minted.DeadlineIn(3 * time.Minute)}
	ended := running
	ended.EndedAt = at(time.Minute).Started()
	const deadline, linger = 3 * time.Minute, coord.ModelCheckLinger
	for name, tc := range map[string]struct {
		check        coord.ModelCheck
		at           time.Duration
		lost, lapsed bool
	}{
		"running, before its deadline":          {check: running, at: 2 * time.Minute},
		"running, a moment short of a deadline": {check: running, at: deadline - time.Nanosecond},
		"running, at its deadline":              {check: running, at: deadline, lost: true},
		"running, a moment short of a linger past its deadline": {check: running,
			at: deadline + linger - time.Nanosecond, lost: true},
		"running, a linger past its deadline": {check: running, at: deadline + linger, lost: true, lapsed: true},
		"ended, past its deadline":            {check: ended, at: deadline + time.Minute},
		"ended, a moment short of a linger past its end": {check: ended,
			at: time.Minute + linger - time.Nanosecond},
		"ended, a linger past its end": {check: ended, at: time.Minute + linger, lapsed: true},
	} {
		if got := tc.check.Lost(at(tc.at)); got != tc.lost {
			t.Errorf("%s: Lost = %v, want %v", name, got, tc.lost)
		}
		if got := tc.check.Lapsed(at(tc.at)); got != tc.lapsed {
			t.Errorf("%s: Lapsed = %v, want %v", name, got, tc.lapsed)
		}
	}
}

// A CHECK ANOTHER NODE RAN IS NEVER LOST OR LAPSED EARLY on a node whose
// clock runs ahead of the fleet's by more than its whole life, and reads so
// once the fleet is surely past it: the check's window is its runner's and
// its reader's, so it is stamped at the runner's latest and judged at the
// poller's earliest (ADR-0203).
//
// Mutation: judge Lost or Lapsed on the poller's own clock, or stamp the
// deadline at the runner's earliest, and this is red.
func TestAModelCheckAnotherNodeRanIsNeverLostOrLapsedEarly(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)
	const within, deadline, linger = 2 * time.Second, 3 * time.Minute, coord.ModelCheckLinger
	runner := fleetAt(start, -3*time.Minute, within)
	poller := func(d time.Duration) fleettime.Clock { return fleetAt(start.Add(d), 40*time.Minute, within) }
	running := coord.ModelCheck{StartedAt: runner.Started(), Deadline: runner.DeadlineIn(deadline)}
	ended := running
	ended.EndedAt = fleetAt(start.Add(time.Minute), -3*time.Minute, within).Started()
	late := 2 * (within + within)

	if running.Lost(poller(deadline)) {
		t.Error("a running check read lost at its deadline by the fleet's time, on a node 40 minutes ahead")
	}
	if !running.Lost(poller(deadline + late)) {
		t.Errorf("a running check still live %s past its deadline by the fleet's time", late)
	}
	if running.Lapsed(poller(deadline + linger)) {
		t.Error("a running check lapsed a linger past its deadline, on a node 40 minutes ahead")
	}
	if !running.Lapsed(poller(deadline + linger + late)) {
		t.Errorf("a running check still answers %s past its linger", late)
	}
	if ended.Lapsed(poller(time.Minute + linger)) {
		t.Error("an ended check lapsed a linger past its end, on a node 40 minutes ahead")
	}
	if !ended.Lapsed(poller(time.Minute + linger + late)) {
		t.Errorf("an ended check still answers %s past its linger", late)
	}
}

// TWO STAMPS OF A CHECK ARE ORDERED BY THEMSELVES: Validate refuses a check
// ending before it started, or whose deadline is not after its start, and
// takes the control, with no clock to read.
//
// Mutation: invert Started.After or Started.Before, and this is red.
func TestAModelChecksStampsAreOrderedWithoutAClock(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)
	at := func(d time.Duration) fleettime.Clock { return fleetAt(start.Add(d), 0, 0) }
	good := coord.ModelCheck{ID: uuid.New(), Entry: "sonnet", Node: "node-1", StartedAt: at(0).Started(),
		Deadline: at(0).DeadlineIn(time.Minute), EndedAt: at(time.Second).Started(), Failure: "the node stopped",
		By: "jane-doe", ByKind: iam.ActorHuman}
	if err := good.Validate(); err != nil {
		t.Fatalf("the control was refused, so the cases below prove nothing: %v", err)
	}
	for name, mutate := range map[string]func(*coord.ModelCheck){
		"ended before it started":   func(c *coord.ModelCheck) { c.EndedAt = at(-time.Second).Started() },
		"a deadline at its start":   func(c *coord.ModelCheck) { c.Deadline = c.StartedAt.Deadline(0) },
		"a deadline before a start": func(c *coord.ModelCheck) { c.Deadline = c.StartedAt.Deadline(-time.Second) },
	} {
		bad := good
		mutate(&bad)
		if err := bad.Validate(); err == nil {
			t.Errorf("%s: Validate took it", name)
		}
	}
	atStart := good
	atStart.EndedAt = good.StartedAt
	if err := atStart.Validate(); err != nil {
		t.Errorf("a check ending the instant it started was refused: %v", err)
	}
}

// A CHECK'S KEY NAMES ITS ENTRY AND NOTHING ELSE: the class's listing reads
// the entry back from the key, and a key of another class, or one naming no
// entry, is none of the class's.
func TestAModelChecksKeyNamesItsEntry(t *testing.T) {
	t.Parallel()
	if entry, ok := coord.ModelCheckEntry(coord.ModelCheckKey("sonnet")); !ok || entry != "sonnet" {
		t.Errorf("ModelCheckEntry(ModelCheckKey(sonnet)) = %q, %v", entry, ok)
	}
	for _, key := range []string{coord.DeviceSignInKey("sonnet"), coord.ModelCheckKey(""),
		coord.DocumentKey(coord.ModelCheckClass, "sonnet", "extra")} {
		if entry, ok := coord.ModelCheckEntry(key); ok {
			t.Errorf("ModelCheckEntry(%q) = %q, want none", key, entry)
		}
	}
}
