package duty_test

import (
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/advisor"
	"github.com/crewlet/crewlet/internal/advisor/duty"
	"github.com/crewlet/crewlet/internal/fleettime"
)

// NO GROUP RUNS EARLY WHEN THE LEASE MOVES TO A NODE AN HOUR AHEAD: every
// group last concluded on the fleet's time, and the new holder, whose clock
// reads an hour ahead and is measured so, runs neither the rules, the model's
// pass nor a deep run while each is not due on the fleet's time, and runs each
// once it is.
//
// Mutation: judge any group's cadence on the holder's own clock, and it runs
// an hour early.
func TestNoGroupRunsEarlyWhenTheLeaseMovesToANodeAnHourAhead(t *testing.T) {
	t.Parallel()
	ahead := func(fleetNow time.Time) (*clock, fleettime.Clock) {
		c := &clock{now: fleetNow.Add(time.Hour)}
		return c, fleettime.New(c.Now, func() (time.Duration, time.Duration, bool) { return time.Hour, time.Second, true })
	}
	concluded := func(at time.Time) *fakeLog {
		var scopes []duty.ScopeRun
		for _, s := range []string{string(advisor.GroupEvidence), string(advisor.GroupSetup),
			string(advisor.GroupModel), duty.DeepScope} {
			scopes = append(scopes, duty.ScopeRun{Scope: s, Status: duty.ScopeDone})
		}
		return &fakeLog{runs: []duty.Run{{ID: "earlier", StartedAt: fleettime.StoredStarted(at), Scopes: scopes}}}
	}
	tuesday := func(hour, minute int) time.Time { return time.Date(2030, 1, 8, hour, minute, 0, 0, time.UTC) }

	// THE RULES AND THE NIGHT'S DEEP RUN: last at 02:30, the holder at 02:45
	// on the fleet's time and 03:45 on its own.
	c, fleet := ahead(tuesday(2, 45))
	l, r := concluded(tuesday(2, 30)), &fakeReader{}
	d := newDuty(l, r, nil, c)
	d.Fleet = fleet
	deep := &fakeDeep{assigned: true, release: make(chan struct{})}
	close(deep.release)
	d.Deep = deep
	step(t, d)
	d.WaitDeep()
	if r.reads != 0 || deep.runs != 0 {
		t.Fatalf("at 02:45 on the fleet's time: %d reads and %d deep runs, want neither", r.reads, deep.runs)
	}
	c.now = tuesday(3, 1).Add(time.Hour)
	step(t, d)
	d.WaitDeep()
	if deep.runs != 1 {
		t.Errorf("past 03:00 on the fleet's time: %d deep runs, want the night's", deep.runs)
	}
	c.now = tuesday(3, 31).Add(time.Hour)
	step(t, d)
	if r.reads != 1 {
		t.Errorf("an hour past the last on the fleet's time: %d reads, want the rules run", r.reads)
	}

	// THE MODEL'S PASS: last at 05:30, the holder at 05:45 on the fleet's
	// time and 06:45 on its own.
	c, fleet = ahead(tuesday(5, 45))
	m := &fakeModel{}
	d = newDuty(concluded(tuesday(5, 30)), &fakeReader{}, m, c)
	d.Fleet = fleet
	step(t, d)
	if m.passes != 0 {
		t.Fatalf("at 05:45 on the fleet's time: %d model passes, want none before 06:00", m.passes)
	}
	c.now = tuesday(6, 31).Add(time.Hour)
	step(t, d)
	if m.passes != 1 {
		t.Errorf("past 06:00 on the fleet's time: %d model passes, want the day's", m.passes)
	}
}

// A RUN ENDS NO EARLIER THAN IT BEGAN on the fleet's time, though the clock
// it is read on steps back a minute mid-run: the log refuses a run whose end
// is before its start.
//
// Mutation: stamp the end as read, and the run ends a minute before it began.
func TestARunEndsNoEarlierThanItBeganWhenTheClockStepsBack(t *testing.T) {
	t.Parallel()
	l, r, c := &fakeLog{}, &fakeReader{signature: "r1"}, &clock{now: start}
	d := newDuty(l, r, nil, c)
	d.Fleet = fleettime.New(func() time.Time {
		if r.reads > 0 {
			return start.Add(-time.Minute)
		}
		return start
	}, nil)
	step(t, d)
	if len(l.runs) != 1 || l.runs[0].StartedAt.After(l.runs[0].EndedAt) {
		t.Fatalf("runs %+v, want one that ends no earlier than it began", l.runs)
	}
}
