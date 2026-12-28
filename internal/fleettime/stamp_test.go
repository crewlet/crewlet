package fleettime_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/crewlet/crewlet/internal/fleettime"
)

// node is one node of a two-node fleet: its clock runs skew from the fleet's,
// and its measure of that is off by err, known within.
type node struct {
	skew, err, within time.Duration
}

// at is n's Clock when the fleet's true time is fleet.
func (n node) at(fleet time.Time) fleettime.Clock {
	return fleettime.New(func() time.Time { return fleet.Add(n.skew) },
		func() (time.Duration, time.Duration, bool) { return n.skew + n.err, n.within, true })
}

// pairs are a stamping node and a judging node, each ahead, behind or true,
// each measure off by its whole bound either way: every corner the edges cover.
func pairs() []struct{ stamp, judge node } {
	var nodes []node
	for _, skew := range []time.Duration{40 * time.Minute, -3 * time.Minute, 0} {
		for _, within := range []time.Duration{2 * time.Second, 500 * time.Millisecond} {
			for _, sign := range []time.Duration{-1, 0, 1} {
				nodes = append(nodes, node{skew: skew, err: sign * within, within: within})
			}
		}
	}
	var out []struct{ stamp, judge node }
	for _, a := range nodes {
		for _, b := range nodes {
			out = append(out, struct{ stamp, judge node }{a, b})
		}
	}
	return out
}

var (
	t0     = time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	window = 15 * time.Minute
)

// A DEADLINE ANOTHER NODE STAMPED IS NEVER PASSED EARLY, and is passed once the
// two measures' bounds have gone by on top of it, whichever node runs ahead.
func TestADeadlineAnotherNodeStampedIsNeverPassedEarly(t *testing.T) {
	t.Parallel()
	for _, p := range pairs() {
		dl := p.stamp.at(t0).DeadlineIn(window)
		if dl.Passed(p.judge.at(t0.Add(window - time.Nanosecond))) {
			t.Errorf("%+v stamped, %+v judged: passed before its window", p.stamp, p.judge)
		}
		if late := 2 * (p.stamp.within + p.judge.within); !dl.Passed(p.judge.at(t0.Add(window + late))) {
			t.Errorf("%+v stamped, %+v judged: still live %s past its window", p.stamp, p.judge, late)
		}
	}
}

// A LAPSE ANOTHER NODE STAMPED IS NEVER HONOURED LATE, and is honoured until
// the two measures' bounds short of it, whichever node runs ahead.
func TestALapseAnotherNodeStampedIsNeverHonouredLate(t *testing.T) {
	t.Parallel()
	for _, p := range pairs() {
		l := p.stamp.at(t0).LapseIn(window)
		if !l.Passed(p.judge.at(t0.Add(window))) {
			t.Errorf("%+v stamped, %+v judged: honoured past its window", p.stamp, p.judge)
		}
		short := 2 * (p.stamp.within + p.judge.within)
		if l.Passed(p.judge.at(t0.Add(window - short - time.Nanosecond))) {
			t.Errorf("%+v stamped, %+v judged: refused %s short of its window", p.stamp, p.judge, short)
		}
	}
}

// A START ANOTHER NODE STAMPED IS NEVER AGED EARLY: not older than its window
// at its window's end, older once the bounds have gone by on top of it.
func TestAStartAnotherNodeStampedIsNeverAgedEarly(t *testing.T) {
	t.Parallel()
	for _, p := range pairs() {
		s := p.stamp.at(t0).Started()
		if s.Older(p.judge.at(t0.Add(window)), window) {
			t.Errorf("%+v stamped, %+v judged: older than its window at its end", p.stamp, p.judge)
		}
		late := 2 * (p.stamp.within + p.judge.within)
		if !s.Older(p.judge.at(t0.Add(window+late+time.Nanosecond)), window) {
			t.Errorf("%+v stamped, %+v judged: not older %s past its window", p.stamp, p.judge, late)
		}
		if s.Deadline(window).Passed(p.judge.at(t0.Add(window - time.Nanosecond))) {
			t.Errorf("%+v stamped, %+v judged: its deadline passed early", p.stamp, p.judge)
		}
	}
}

// A START ANOTHER NODE STAMPED IS NEVER AHEAD OF A JUDGE early: judged at
// the latest, a start any node stamped at the same true instant stands at
// most twice the stamper's error past it, and one stamped later by more than
// the slack and the judge's own error is ahead.
func TestAStartAnotherNodeStampedIsNeverAheadEarly(t *testing.T) {
	t.Parallel()
	for _, p := range pairs() {
		slack := 2 * p.stamp.within
		judge := p.judge.at(t0)
		if s := p.stamp.at(t0).Started(); s.Ahead(judge, slack) {
			t.Errorf("%+v stamped, %+v judged: a start of the same instant read ahead", p.stamp, p.judge)
		}
		later := p.stamp.at(t0.Add(slack + 2*p.judge.within + time.Nanosecond)).Started()
		if !later.Ahead(judge, slack) {
			t.Errorf("%+v stamped, %+v judged: a start past the slack and both errors not ahead", p.stamp, p.judge)
		}
	}
	if (fleettime.Started{}).Ahead(fleettime.New(func() time.Time { return t0 }, nil), -time.Hour) {
		t.Error("the zero Started read ahead")
	}
}

// TWO STAMPS ORDER BY THEMSELVES, with no clock: a later start is After an
// earlier, neither is After itself, and a start is Before a deadline after it
// and not one at it.
func TestStampsOrderByThemselves(t *testing.T) {
	t.Parallel()
	at := func(d time.Duration) fleettime.Clock {
		return fleettime.New(func() time.Time { return t0.Add(d) }, nil)
	}
	early, late := at(0).Started(), at(time.Second).Started()
	if !late.After(early) || early.After(late) || early.After(early) {
		t.Errorf("After: late>early %v, early>late %v, early>early %v; want true, false, false",
			late.After(early), early.After(late), early.After(early))
	}
	if !early.Before(early.Deadline(time.Nanosecond)) || early.Before(early.Deadline(0)) ||
		early.Before(early.Deadline(-time.Second)) {
		t.Error("Before does not hold a start strictly earlier than a deadline")
	}
	older, newer := at(0).Proved(), at(time.Second).Proved()
	if !newer.After(older) || older.After(newer) || older.After(older) {
		t.Errorf("Proved.After: newer>older %v, older>newer %v, older>older %v; want true, false, false",
			newer.After(older), older.After(newer), older.After(older))
	}
}

// THE TIME LEFT BEFORE A DEADLINE ANOTHER NODE STAMPED NEVER ENDS IT EARLY: a
// timer set for it at any true instant fires no sooner than the window's end,
// and at most the two measures' bounds after it; zero once it has passed.
func TestTheTimeLeftBeforeADeadlineNeverEndsItEarly(t *testing.T) {
	t.Parallel()
	for _, p := range pairs() {
		dl := p.stamp.at(t0).DeadlineIn(window)
		late := 2 * (p.stamp.within + p.judge.within)
		for _, set := range []time.Duration{0, window / 2, window - time.Nanosecond} {
			left := dl.Until(p.judge.at(t0.Add(set)))
			if fires := set + left; fires < window || fires > window+late {
				t.Errorf("%+v stamped, %+v judged at %s: a timer of %s fires at %s, want within [%s, %s]",
					p.stamp, p.judge, set, left, fires, window, window+late)
			}
		}
		if left := dl.Until(p.judge.at(t0.Add(window + late))); left != 0 {
			t.Errorf("%+v stamped, %+v judged: %s left once it surely passed", p.stamp, p.judge, left)
		}
	}
	if left := (fleettime.Deadline{}).Until(fleettime.New(func() time.Time { return t0 }, nil)); left != 0 {
		t.Errorf("the zero Deadline has %s left, want none", left)
	}
}

// HOW LONG A DEADLINE ANOTHER NODE STAMPED HAS PASSED IS NEVER SAID TO BE LONGER THAN IT HAS: none
// before it, and at the least after, short of it by the two measures' bounds at most. None for a
// deadline that never was.
//
// Mutation: read the clock's latest edge, or answer what is left with its sign turned.
func TestHowLongADeadlineHasPassedIsNeverTooMuch(t *testing.T) {
	t.Parallel()
	for _, p := range pairs() {
		dl := p.stamp.at(t0).DeadlineIn(window)
		late := 2 * (p.stamp.within + p.judge.within)
		for _, set := range []time.Duration{0, window - time.Nanosecond, window, window + late, 3*window + late} {
			clock := p.judge.at(t0.Add(set))
			past, been := dl.Past(clock), max(set-window, 0)
			if past < 0 || past > been || past < been-late {
				t.Errorf("%+v stamped, %+v judged at %s: it passed %s ago, want within %s of %s, and never more",
					p.stamp, p.judge, set, past, late, been)
			}
			if past > 0 && !dl.Passed(clock) {
				t.Errorf("%+v stamped, %+v judged at %s: it passed %s ago and hasn't passed", p.stamp, p.judge, set, past)
			}
		}
	}
	if past := (fleettime.Deadline{}).Past(fleettime.New(func() time.Time { return t0 }, nil)); past != 0 {
		t.Errorf("the zero Deadline passed %s ago, want never", past)
	}
}

// A PROOF ANOTHER NODE STAMPED IS NEVER FRESH LATE: stale at its window's end,
// fresh until the bounds short of it.
func TestAProofAnotherNodeStampedIsNeverFreshLate(t *testing.T) {
	t.Parallel()
	for _, p := range pairs() {
		proved := p.stamp.at(t0).Proved()
		if proved.Fresh(p.judge.at(t0.Add(window)), window) {
			t.Errorf("%+v stamped, %+v judged: fresh at its window's end", p.stamp, p.judge)
		}
		short := 2 * (p.stamp.within + p.judge.within)
		if !proved.Fresh(p.judge.at(t0.Add(window-short-time.Nanosecond)), window) {
			t.Errorf("%+v stamped, %+v judged: stale %s short of its window", p.stamp, p.judge, short)
		}
	}
}

// A PROOF'S WINDOW IS NEVER HONOURED LATE: the lapse a proof another node
// stamped ends where the proof goes stale, at every instant a judge reads, so
// its window passes at its end and stands until the bounds short of it.
func TestAProofsWindowIsNeverHonouredLate(t *testing.T) {
	t.Parallel()
	for _, p := range pairs() {
		proved := p.stamp.at(t0).Proved()
		l := proved.Lapse(window)
		for _, since := range []time.Duration{0, window / 2, window - 5*time.Second, window, window + time.Second} {
			c := p.judge.at(t0.Add(since))
			if l.Passed(c) == proved.Fresh(c, window) {
				t.Errorf("%+v stamped, %+v judged %s on: the window and the proof disagree", p.stamp, p.judge, since)
			}
		}
		if !l.Passed(p.judge.at(t0.Add(window))) {
			t.Errorf("%+v stamped, %+v judged: honoured past its window", p.stamp, p.judge)
		}
		short := 2 * (p.stamp.within + p.judge.within)
		if l.Passed(p.judge.at(t0.Add(window - short - time.Nanosecond))) {
			t.Errorf("%+v stamped, %+v judged: refused %s short of its window", p.stamp, p.judge, short)
		}
	}
}

// A PROOF'S AGE IS NEVER READ YOUNG: whichever node stamped it and whichever
// reads, the age is at least the true time since and at most the two
// measures' bounds more, never negative; the zero Proved's is zero.
func TestAProofsAgeIsNeverReadYoung(t *testing.T) {
	t.Parallel()
	for _, p := range pairs() {
		proved := p.stamp.at(t0).Proved()
		over := 2 * (p.stamp.within + p.judge.within)
		for _, since := range []time.Duration{0, window} {
			if age := proved.Age(p.judge.at(t0.Add(since))); age < since || age > since+over {
				t.Errorf("%+v stamped, %+v judged %s on: age %s, want within [%s, %s]",
					p.stamp, p.judge, since, age, since, since+over)
			}
		}
		if age := proved.Age(p.judge.at(t0.Add(-time.Hour))); age != 0 {
			t.Errorf("%+v stamped, %+v judged an hour before: age %s, want zero", p.stamp, p.judge, age)
		}
	}
	if age := (fleettime.Proved{}).Age(fleettime.New(func() time.Time { return t0 }, nil)); age != 0 {
		t.Errorf("the zero Proved is %s old, want zero", age)
	}
}

// A PROOF DATED IN THE PAST AT RECEIPT IS NEVER FRESH LATE: an act its sender
// dates d before the receiving node's reading goes stale on every node by d
// short of its window, and stays fresh until the bounds short of that.
func TestAProofDatedAtReceiptIsNeverFreshLate(t *testing.T) {
	t.Parallel()
	const ago = 4 * time.Minute
	for _, p := range pairs() {
		proved := p.stamp.at(t0).ProvedAgo(ago)
		if proved.Fresh(p.judge.at(t0.Add(window-ago)), window) {
			t.Errorf("%+v received, %+v judged: fresh at its window's end", p.stamp, p.judge)
		}
		short := 2 * (p.stamp.within + p.judge.within)
		if !proved.Fresh(p.judge.at(t0.Add(window-ago-short-time.Nanosecond)), window) {
			t.Errorf("%+v received, %+v judged: stale %s short of its window", p.stamp, p.judge, short)
		}
	}
}

// THE SOONER OF TWO LAPSES IS THE ONE THAT PASSES FIRST, whichever is asked:
// the ceiling that keeps both promises.
func TestTheSoonerOfTwoLapsesPassesFirst(t *testing.T) {
	t.Parallel()
	c := fleettime.New(func() time.Time { return t0 }, nil)
	near, far := c.LapseIn(time.Minute), c.LapseIn(time.Hour)
	if !near.Sooner(far).Equal(near) || !far.Sooner(near).Equal(near) {
		t.Errorf("the sooner of a minute and an hour is %s and %s, want %s",
			near.Sooner(far).Shown(), far.Sooner(near).Shown(), near.Shown())
	}
	at := fleettime.New(func() time.Time { return t0.Add(30 * time.Minute) }, nil)
	if !near.Sooner(far).Passed(at) || far.Passed(at) {
		t.Error("half an hour on, the sooner has not passed or the later has")
	}
}

// THE LATER OF TWO DEADLINES IS THE ONE THAT PASSES LAST, whichever is asked:
// it passes only once both have, so neither promise is cut short. A zero
// Deadline, passed already, gives way to a live one either side, and two zero
// ones stay zero and passed.
func TestTheLaterOfTwoDeadlinesPassesLast(t *testing.T) {
	t.Parallel()
	c := fleettime.New(func() time.Time { return t0 }, nil)
	near, far := c.DeadlineIn(time.Minute), c.DeadlineIn(time.Hour)
	var zero fleettime.Deadline
	for name, got := range map[string]fleettime.Deadline{
		"near later than far": near.Later(far), "far later than near": far.Later(near),
	} {
		if !got.Equal(far) {
			t.Errorf("%s is %s, want %s", name, got.Shown(), far.Shown())
		}
	}
	half := fleettime.New(func() time.Time { return t0.Add(30 * time.Minute) }, nil)
	if !near.Passed(half) || near.Later(far).Passed(half) {
		t.Error("half an hour on, the nearer has not passed or the later of the two has")
	}
	for name, got := range map[string]fleettime.Deadline{
		"zero later than a live one": zero.Later(near), "a live one later than zero": near.Later(zero),
	} {
		if !got.Equal(near) || got.Passed(c) {
			t.Errorf("%s is %s, passed %t; want the live one, not passed", name, got.Shown(), got.Passed(c))
		}
	}
	if both := zero.Later(zero); !both.IsZero() || !both.Passed(c) {
		t.Errorf("the later of two zero deadlines is %s, passed %t; want zero, passed", both.Shown(), both.Passed(c))
	}
}

// TWO LAPSES ORDER BY THEMSELVES, with no clock: the later is After the
// earlier, neither is After itself, a lapse After a bound minted beside it on
// the same reading is exactly one that outlasts the bound, and the zero
// Lapse, which has passed, is After none while every other is After it.
func TestTwoLapsesOrderByThemselves(t *testing.T) {
	t.Parallel()
	c := fleettime.New(func() time.Time { return t0 }, nil)
	near, far := c.LapseIn(time.Minute), c.LapseIn(time.Hour)
	if !far.After(near) || near.After(far) || near.After(near) {
		t.Errorf("After: far>near %v, near>far %v, near>near %v; want true, false, false",
			far.After(near), near.After(far), near.After(near))
	}
	if c.LapseIn(time.Hour).After(far) || !c.LapseIn(time.Hour+time.Nanosecond).After(far) {
		t.Error("a lapse minted for the bound itself outlasts it, or one a nanosecond longer does not")
	}
	var zero fleettime.Lapse
	if zero.After(near) || zero.After(zero) || !near.After(zero) {
		t.Errorf("After: zero>near %v, zero>zero %v, near>zero %v; want false, false, true: the zero Lapse has passed",
			zero.After(near), zero.After(zero), near.After(zero))
	}
}

// THE TIME LEFT BEFORE A LAPSE RUNS OUT EXACTLY AS IT PASSES: on one pinned
// reading, Until counts to the edge Passed judges at, so a nanosecond short
// of that instant one nanosecond is left and it stands, and at it and past it
// none is left and it has passed. Mutation: count Until to the earliest edge,
// and a lapse judged passed still has time left.
func TestTheTimeLeftBeforeALapseRunsOutExactlyAsItPasses(t *testing.T) {
	t.Parallel()
	for _, p := range pairs() {
		l := p.stamp.at(t0).LapseIn(window)
		// Until on the true instant t0 is how far the judge's latest edge
		// stands from l, so t0 plus it is the instant l passes on that judge.
		boundary := t0.Add(l.Until(p.judge.at(t0).Pinned()))
		for _, step := range []struct {
			off, left time.Duration
			passed    bool
		}{{-time.Nanosecond, time.Nanosecond, false}, {0, 0, true}, {time.Nanosecond, 0, true}} {
			c := p.judge.at(boundary.Add(step.off)).Pinned()
			if left, passed := l.Until(c), l.Passed(c); left != step.left || passed != step.passed {
				t.Errorf("%+v stamped, %+v judged %s from its boundary: %s left, passed %v; want %s, %v",
					p.stamp, p.judge, step.off, left, passed, step.left, step.passed)
			}
		}
	}
}

// THE TIME LEFT BEFORE A LAPSE ANOTHER NODE STAMPED NEVER HONOURS IT LATE: a
// timer set for it at any true instant fires no later than the window's end,
// and at most the two measures' bounds before it; zero once it has passed, as
// Passed says.
func TestTheTimeLeftBeforeALapseNeverHonoursItLate(t *testing.T) {
	t.Parallel()
	for _, p := range pairs() {
		l := p.stamp.at(t0).LapseIn(window)
		short := 2 * (p.stamp.within + p.judge.within)
		for _, set := range []time.Duration{0, window / 2, window - short - time.Nanosecond} {
			left := l.Until(p.judge.at(t0.Add(set)))
			if fires := set + left; fires > window || fires < window-short {
				t.Errorf("%+v stamped, %+v judged at %s: a timer of %s fires at %s, want within [%s, %s]",
					p.stamp, p.judge, set, left, fires, window-short, window)
			}
		}
		for _, set := range []time.Duration{window - short, window - time.Nanosecond, window} {
			c := p.judge.at(t0.Add(set))
			if (l.Until(c) == 0) != l.Passed(c) {
				t.Errorf("%+v stamped, %+v judged at %s: %s left, but Passed says %v",
					p.stamp, p.judge, set, l.Until(c), l.Passed(c))
			}
		}
		if left := l.Until(p.judge.at(t0.Add(window))); left != 0 {
			t.Errorf("%+v stamped, %+v judged: %s left at its window's end", p.stamp, p.judge, left)
		}
	}
	if left := (fleettime.Lapse{}).Until(fleettime.New(func() time.Time { return t0 }, nil)); left != 0 {
		t.Errorf("the zero Lapse has %s left, want none", left)
	}
}

// A LAPSE WRITES ITS YAML AS ITS TIME DID, byte for byte, and reads back the
// same instant in UTC: a company document a grant's expiry sits in keeps its
// bytes, and an absent or null one stays unset.
func TestALapseWritesItsYAMLAsItsTime(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 10, 9, 30, 15, 123456789, time.UTC)
	type plain struct {
		A time.Time `yaml:"a"`
	}
	type stamped struct {
		A *fleettime.Lapse `yaml:"a,omitempty"`
	}
	l := fleettime.New(func() time.Time { return at }, nil).LapseIn(0)
	want, err := yaml.Marshal(plain{at})
	if err != nil {
		t.Fatal(err)
	}
	got, err := yaml.Marshal(stamped{&l})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("a lapse writes %q, want %q", got, want)
	}
	var back stamped
	if err := yaml.Unmarshal(got, &back); err != nil || back.A == nil || !back.A.Equal(l) {
		t.Fatalf("reads back %v (%v), want %s", back.A, err, l.Shown())
	}
	whole := fleettime.New(func() time.Time { return at.Truncate(time.Second) }, nil).LapseIn(0)
	var ahead stamped
	if err := yaml.Unmarshal([]byte("a: 2026-12-10T10:30:15+01:00\n"), &ahead); err != nil || ahead.A == nil ||
		ahead.A.Shown().Location() != time.UTC || !ahead.A.Equal(whole) {
		t.Errorf("an offset instant reads %v (%v), want %s in UTC", ahead.A, err, whole.Shown())
	}
	for _, doc := range []string{"{}\n", "a: null\n", "a:\n"} {
		var unset stamped
		if err := yaml.Unmarshal([]byte(doc), &unset); err != nil || unset.A != nil {
			t.Errorf("%q reads %v (%v), want no lapse", doc, unset.A, err)
		}
	}
	if absent, err := yaml.Marshal(stamped{}); err != nil || string(absent) != "{}\n" {
		t.Errorf("no lapse writes %q (%v), want it left out", absent, err)
	}
}

// A ZERO DEADLINE HAS PASSED, and stays passed however it is moved or paired:
// a deadline nobody set fails closed.
func TestAZeroDeadlineHasPassed(t *testing.T) {
	t.Parallel()
	c := fleettime.New(func() time.Time { return t0 }, nil)
	var zero fleettime.Deadline
	live := c.DeadlineIn(time.Hour)
	for name, dl := range map[string]fleettime.Deadline{
		"zero": zero, "zero plus an hour": zero.Plus(time.Hour),
		"zero sooner than a live one": zero.Sooner(live), "a live one sooner than zero": live.Sooner(zero),
	} {
		if !dl.Passed(c) {
			t.Errorf("%s: not passed", name)
		}
	}
	if live.Passed(c) {
		t.Error("control: a deadline an hour off has passed")
	}
}

// A ZERO LAPSE HAS PASSED: a grant nobody bounded is honoured by nobody.
func TestAZeroLapseHasPassed(t *testing.T) {
	t.Parallel()
	c := fleettime.New(func() time.Time { return t0 }, nil)
	var zero fleettime.Lapse
	live := c.LapseIn(time.Hour)
	for name, l := range map[string]fleettime.Lapse{
		"zero": zero, "zero sooner than a live one": zero.Sooner(live),
		"a live one sooner than zero": live.Sooner(zero), "a zero proof's window": fleettime.Proved{}.Lapse(time.Hour),
	} {
		if !l.Passed(c) {
			t.Errorf("%s: honoured", name)
		}
	}
	if c.LapseIn(time.Hour).Passed(c) {
		t.Error("control: a lapse an hour off has passed")
	}
}

// A ZERO START IS NEVER OLDER than anything: a missing start ends nothing
// early. Its deadline, a lifetime counted from nothing, has passed.
func TestAZeroStartIsNeverOlder(t *testing.T) {
	t.Parallel()
	c := fleettime.New(func() time.Time { return t0 }, nil)
	var zero fleettime.Started
	if zero.Older(c, 0) || zero.Age(c) != 0 {
		t.Errorf("the zero Started is older than nothing (age %s)", zero.Age(c))
	}
	if !zero.Deadline(time.Hour).Passed(c) {
		t.Error("a deadline counted from the zero Started is live")
	}
	started := fleettime.New(func() time.Time { return t0.Add(-time.Hour) }, nil).Started()
	if !started.Older(c, time.Minute) || started.Age(c) != time.Hour {
		t.Errorf("control: a start an hour ago is not older than a minute (age %s)", started.Age(c))
	}
}

// A ZERO PROOF IS NEVER FRESH: nothing proved is never recent.
func TestAZeroProofIsNeverFresh(t *testing.T) {
	t.Parallel()
	c := fleettime.New(func() time.Time { return t0 }, nil)
	if (fleettime.Proved{}).Fresh(c, 100*365*24*time.Hour) {
		t.Error("the zero Proved is fresh")
	}
	if !c.Proved().Fresh(c, time.Minute) {
		t.Error("control: a proof made now is stale")
	}
}

// A STAMP ENCODES AS ITS TIME DID, byte for byte, zero and `omitzero`
// included, and decodes back to the same instant: a retyped field keeps every
// record and wire body it was in.
func TestAStampEncodesByteForByteAsItsTime(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 10, 9, 30, 15, 123456789, time.UTC)
	c := fleettime.New(func() time.Time { return at }, nil)
	for _, instant := range []time.Time{at, {}} {
		type plain struct {
			A time.Time `json:"a"`
			B time.Time `json:"b,omitzero"`
		}
		want, err := json.Marshal(plain{instant, instant})
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range []struct {
			name string
			in   any
		}{
			{"Deadline", stampPair(pick(instant, c.DeadlineIn(0)))},
			{"Lapse", stampPair(pick(instant, c.LapseIn(0)))},
			{"Started", stampPair(pick(instant, c.Started()))},
			{"Proved", stampPair(pick(instant, c.Proved()))},
		} {
			got, err := json.Marshal(s.in)
			if err != nil {
				t.Fatalf("%s: %v", s.name, err)
			}
			if !bytes.Equal(got, want) {
				t.Errorf("%s at %v: encodes %s, want %s", s.name, instant, got, want)
			}
			if !roundTrip(t, s.in, got) {
				t.Errorf("%s at %v: does not decode back to its instant", s.name, instant)
			}
		}
	}
}

// pick is stamp, or its type's zero value where instant is zero.
func pick[T any](instant time.Time, stamp T) T {
	if instant.IsZero() {
		var zero T
		return zero
	}
	return stamp
}

// pair is a stamp in the two fields the encoding test compares.
type pair[T any] struct {
	A T `json:"a"`
	B T `json:"b,omitzero"`
}

func stampPair[T any](s T) *pair[T] { return &pair[T]{A: s, B: s} }

// roundTrip decodes encoded into a fresh value of in's type and reports
// whether it holds in's instants.
func roundTrip(t *testing.T, in any, encoded []byte) bool {
	t.Helper()
	switch in := in.(type) {
	case *pair[fleettime.Deadline]:
		var out pair[fleettime.Deadline]
		mustDecode(t, encoded, &out)
		return out.A.Equal(in.A) && out.B.Equal(in.B)
	case *pair[fleettime.Lapse]:
		var out pair[fleettime.Lapse]
		mustDecode(t, encoded, &out)
		return out.A.Equal(in.A) && out.B.Equal(in.B)
	case *pair[fleettime.Started]:
		var out pair[fleettime.Started]
		mustDecode(t, encoded, &out)
		return out.A.Equal(in.A) && out.B.Equal(in.B)
	case *pair[fleettime.Proved]:
		var out pair[fleettime.Proved]
		mustDecode(t, encoded, &out)
		return out.A.Equal(in.A) && out.B.Equal(in.B)
	}
	panic(fmt.Sprintf("no round trip for %T", in))
}

func mustDecode(t *testing.T, encoded []byte, into any) {
	t.Helper()
	if err := json.Unmarshal(encoded, into); err != nil {
		t.Fatalf("decode %s: %v", encoded, err)
	}
}

// A STORED STAMP IS THE INSTANT ITS DECODER READ, in UTC: the door rebuilds
// what was encoded and nothing else.
func TestAStoredStampIsTheInstantItsDecoderRead(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 10, 9, 0, 0, 0, time.FixedZone("ahead", 3600))
	if got := fleettime.StoredDeadline(at).Shown(); !got.Equal(at) || got.Location() != time.UTC {
		t.Errorf("StoredDeadline shows %v, want %v in UTC", got, at)
	}
	if got := fleettime.StoredLapse(at).Shown(); !got.Equal(at) || got.Location() != time.UTC {
		t.Errorf("StoredLapse shows %v, want %v in UTC", got, at)
	}
	if got := fleettime.StoredStarted(at).Shown(); !got.Equal(at) || got.Location() != time.UTC {
		t.Errorf("StoredStarted shows %v, want %v in UTC", got, at)
	}
}

// A TRUNCATED LAPSE IS NEVER LATER: rounding to an encoding's grain moves it
// down to the grain, never up, so a lapse held to the second is honoured no
// longer than the one minted; and the zero Lapse stays zero, passed.
func TestATruncatedLapseIsNeverLater(t *testing.T) {
	t.Parallel()
	for _, frac := range []time.Duration{0, time.Nanosecond, 499 * time.Millisecond, 500 * time.Millisecond,
		time.Second - time.Nanosecond} {
		minted := fleettime.StoredLapse(t0.Add(frac))
		got := minted.Truncate(time.Second)
		if minted.After(got) == (frac == 0) {
			t.Errorf("%s past the second: truncated to %v from %v, want the second below or itself",
				frac, got.Shown(), minted.Shown())
		}
		if !got.Equal(fleettime.StoredLapse(t0)) {
			t.Errorf("%s past the second: truncated to %v, want %v", frac, got.Shown(), t0)
		}
	}
	if zero := (fleettime.Lapse{}).Truncate(time.Second); !zero.IsZero() {
		t.Errorf("the zero Lapse truncated to %v, want zero", zero.Shown())
	}
}

// A QUERY'S BOUND SELECTS EXACTLY WHAT PASSED WOULD: a row whose deadline is at
// or before DeadlinesPassedBy has passed, and one after it has not, as a lapse
// against LapsesPassedBy, at every instant around the window, so a store's
// sweep never collects a stamp another node still honours.
func TestAQueryBoundSelectsExactlyTheStampsPassedWould(t *testing.T) {
	t.Parallel()
	for _, p := range pairs() {
		dl, l := p.stamp.at(t0).DeadlineIn(window), p.stamp.at(t0).LapseIn(window)
		for _, by := range []time.Duration{-time.Hour, -2 * time.Second, -time.Nanosecond, 0, time.Nanosecond,
			2 * time.Second, time.Hour} {
			judge := p.judge.at(t0.Add(window + by))
			selected := !dl.Shown().After(judge.DeadlinesPassedBy()) //fixedwait:stated instants fixed clocks set
			if selected != dl.Passed(judge) {
				t.Errorf("%+v stamped, %+v judged %s past: the bound selects the deadline %v, Passed says %v",
					p.stamp, p.judge, by, selected, dl.Passed(judge))
			}
			selected = !l.Shown().After(judge.LapsesPassedBy()) //fixedwait:stated instants fixed clocks set
			if selected != l.Passed(judge) {
				t.Errorf("%+v stamped, %+v judged %s past: the bound selects the lapse %v, Passed says %v",
					p.stamp, p.judge, by, selected, l.Passed(judge))
			}
		}
	}
}

// A STARTS' QUERY BOUND SELECTS EXACTLY WHAT OLDER WOULD: a row whose start is
// before StartsAgedAt less d is older than d and one at or after it is not, at
// every instant around the window, so a sweep never takes a start early.
func TestAStartsQueryBoundSelectsExactlyTheStartsOlderWould(t *testing.T) {
	t.Parallel()
	for _, p := range pairs() {
		s := p.stamp.at(t0).Started()
		for _, by := range []time.Duration{-time.Hour, -2 * time.Second, -time.Nanosecond, 0, time.Nanosecond,
			2 * time.Second, time.Hour} {
			judge := p.judge.at(t0.Add(window + by))
			selected := s.Shown().Before(judge.StartsAgedAt().Add(-window)) //fixedwait:stated instants fixed clocks set
			if selected != s.Older(judge, window) {
				t.Errorf("%+v stamped, %+v judged %s past: the bound selects the start %v, Older says %v",
					p.stamp, p.judge, by, selected, s.Older(judge, window))
			}
		}
	}
}

// A READ ASKED AT ONE READING BRACKETS THE FLEET'S TIME: its floor is never past
// it and its ceiling never short of it, whichever way the asker runs, so a
// horizon counted back from the floor hides no row inside it and the ceiling
// none stamped at or before it; the floor is StartsAgedAt's, of that reading.
func TestAReadAskedAtOneReadingBracketsTheFleetsTime(t *testing.T) {
	t.Parallel()
	for _, p := range pairs() {
		asker := p.judge.at(t0).Pinned()
		floor, ceiling := asker.AskedAt()
		if floor.After(t0) || ceiling.Before(t0) { //fixedwait:stated instants fixed clocks set
			t.Errorf("%+v asked: floor %v and ceiling %v do not bracket the fleet's time %v",
				p.judge, floor, ceiling, t0)
		}
		if !floor.Equal(asker.StartsAgedAt()) {
			t.Errorf("%+v asked: floor %v, but the same reading ages starts at %v",
				p.judge, floor, asker.StartsAgedAt())
		}
	}
}

// A CALENDAR WINDOW IS CUT AT THE LATEST AND ITS END PASSES AT THE EARLIEST:
// a node rolls to the next window no later than the fleet's time reaches the
// boundary and at most its measure's error both ways before; the end a holder
// waits on passes never before the boundary and at most the same bound after.
// So the two bracket each other: wherever any node finds the end passed, every
// node already cuts the next window.
func TestACalendarWindowIsCutAtTheLatestAndItsEndPassesAtTheEarliest(t *testing.T) {
	t.Parallel()
	boundary := time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)
	end := fleettime.CalendarDeadline(boundary)
	for _, p := range pairs() {
		cutter, judge := p.stamp, p.judge
		for step := -40; step <= 40; step++ {
			fleet := boundary.Add(time.Duration(step) * 250 * time.Millisecond)
			rolled := !cutter.at(fleet).CalendarAt().Before(boundary) //fixedwait:stated instants fixed clocks set
			passed := end.Passed(judge.at(fleet))
			switch {
			case !fleet.Before(boundary) && !rolled: //fixedwait:stated instants fixed clocks set
				t.Errorf("%+v at %s: still cuts the window that ended", cutter, fleet)
			case fleet.Before(boundary.Add(-2*cutter.within)) && rolled: //fixedwait:stated instants fixed clocks set
				t.Errorf("%+v at %s: rolled more than its error early", cutter, fleet)
			case fleet.Before(boundary) && passed: //fixedwait:stated instants fixed clocks set
				t.Errorf("%+v at %s: the end passed early", judge, fleet)
			case !fleet.Before(boundary.Add(2*judge.within)) && !passed: //fixedwait:stated instants fixed clocks set
				t.Errorf("%+v at %s: the end still holds past its error", judge, fleet)
			case passed && !rolled:
				t.Errorf("%+v judged the end passed at %s while %+v still cuts the window",
					judge, fleet, cutter)
			}
		}
	}
}
