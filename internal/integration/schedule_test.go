package integration

import (
	"errors"
	"testing"
	"time"
)

// The cadence is derived from WHO has to act, not from what failed. Two
// reports in the same phase and two in different phases both come apart on
// the actor, which is the property the whole schedule rests on.
func TestNextTurnsOnTheActor(t *testing.T) {
	s := DefaultSchedule
	degradedAdmin := Report{Phase: PhaseDegraded, Actor: ActorAdmin}
	degradedOperator := Report{Phase: PhaseDegraded, Actor: ActorOperator}

	admin := s.Next(degradedAdmin, 1)
	operator := s.Next(degradedOperator, 1)
	if admin != s.AdminBase {
		t.Fatalf("a first admin wait is %s, want %s", admin, s.AdminBase)
	}
	if operator != s.Operator {
		t.Fatalf("an operator wait is %s, want the flat %s", operator, s.Operator)
	}
	if admin >= operator {
		t.Fatalf("a person acting at the third-party app (%s) is not watched more "+
			"closely than a config nobody has edited (%s)", admin, operator)
	}
}

// An operator wait is FLAT. Backing it off buys nothing, because nothing at
// the third-party app will ever change a ${VAR} this deployment did not set, and a
// stretching interval only delays noticing the moment somebody does.
func TestOperatorWaitDoesNotBackOff(t *testing.T) {
	s := DefaultSchedule
	report := Report{Phase: PhaseUnconfigured, Actor: ActorOperator}
	for _, attempts := range []int{1, 2, 10, 1000} {
		if got := s.Next(report, attempts); got != s.Operator {
			t.Fatalf("after %d attempts the operator wait is %s, want %s",
				attempts, got, s.Operator)
		}
	}
}

// A wait on a person starts brisk and stretches out. Somebody told to install
// an app is usually installing it as they read; somebody who has not acted in
// ten minutes is not acting right now.
func TestAdminWaitDoublesAndCaps(t *testing.T) {
	s := DefaultSchedule
	report := Report{Phase: PhaseAwaitingAdmin, Actor: ActorAdmin}

	var previous time.Duration
	for attempts := 1; attempts <= 20; attempts++ {
		got := s.Next(report, attempts)
		if got <= 0 {
			t.Fatalf("attempt %d produced a wait of %s, which every caller "+
				"reads as already due", attempts, got)
		}
		if got > s.AdminMax {
			t.Fatalf("attempt %d produced %s, past the %s ceiling", attempts, got, s.AdminMax)
		}
		if got < previous {
			t.Fatalf("attempt %d produced %s, shorter than the previous %s",
				attempts, got, previous)
		}
		previous = got
	}
	if previous != s.AdminMax {
		t.Fatalf("twenty attempts settled at %s, want the %s ceiling", previous, s.AdminMax)
	}
}

// A SETTLED SURFACE TAKES THE SHARED INTERVAL, and there is only one.
//
// This pins that there is one cadence, so adding a knob for one surface means
// adding a caller with it.
func TestASettledSurfaceTakesTheSharedInterval(t *testing.T) {
	s := DefaultSchedule
	if got := s.Next(Ready(), 0); got != s.Settled {
		t.Fatalf("a settled surface waited %s, want the shared %s", got, s.Settled)
	}
	// And a surface still working takes the waiting cadence, not the
	// settled one, however many passes it has had.
	working := Report{Phase: PhaseActivating, Actor: ActorEngine}
	if got := s.Next(working, 1); got != s.WaitingBase {
		t.Fatalf("a surface still working waited %s, want the %s waiting base",
			got, s.WaitingBase)
	}
}

// A zero duration means "look again immediately", so a schedule nobody wired
// would be a pass every tick against every third-party app's API.
func TestWithDefaultsFillsEveryField(t *testing.T) {
	got := Schedule{}.WithDefaults()
	if got != DefaultSchedule {
		t.Fatalf("an empty schedule filled to %+v, want %+v", got, DefaultSchedule)
	}
	// A value somebody set is kept.
	custom := Schedule{Settled: time.Minute}.WithDefaults()
	if custom.Settled != time.Minute {
		t.Fatalf("a set Settled became %s", custom.Settled)
	}
	if custom.Operator != DefaultSchedule.Operator {
		t.Fatalf("setting one field cleared another: Operator is %s", custom.Operator)
	}
}

// The shipped defaults have to be internally consistent, or the loop's
// behaviour stops matching what the doc comment claims.
func TestDefaultScheduleIsOrdered(t *testing.T) {
	s := DefaultSchedule
	switch {
	case s.AdminBase >= s.AdminMax:
		t.Errorf("AdminBase %s is not below AdminMax %s", s.AdminBase, s.AdminMax)
	case s.WaitingBase >= s.WaitingMax:
		t.Errorf("WaitingBase %s is not below WaitingMax %s", s.WaitingBase, s.WaitingMax)
	case s.AdminBase >= s.WaitingBase:
		t.Errorf("a person acting now (%s) is watched no more closely than a "+
			"pass that failed (%s)", s.AdminBase, s.WaitingBase)
	case s.Operator <= s.AdminMax:
		t.Errorf("an unedited config (%s) is retried as often as a person "+
			"mid-install (%s)", s.Operator, s.AdminMax)
	}
	// Interval has to be no coarser than the finest wait the schedule can
	// ask for, or that wait is a claim the loop cannot keep.
	if Interval > s.AdminBase {
		t.Errorf("the loop ticks every %s but the schedule asks for %s",
			Interval, s.AdminBase)
	}
}

// A CHANGE OF WAIT RESTARTS THE BACKOFF.
//
// Attempts pace the backoff and [Schedule.Next] reads them against whichever
// wait the row is NOW on, so a count accumulated under one wait was carried
// straight into another. A surface that spent ten ticks waiting on the engine
// entered the wait for a PERSON already at its ceiling.
//
// That is the one cadence where the ceiling is wrong. The brisk admin
// interval exists so an operator who installs an app sees provisioning
// continue without pressing anything, and inherited attempts skipped every
// fast retry: the screen would not move for ten minutes.
func TestTheBackoffRestartsWhenTheWaitChanges(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	schedule := Schedule{}.WithDefaults()

	// Ten passes waiting on the engine.
	state := State{Kind: "desk"}
	for range 10 {
		state, _ = Observe(state, "desk",
			[]Finding{{Kind: FindingIngressPending}}, nil, now)
	}
	if state.Attempts < 10 {
		t.Fatalf("attempts = %d, want the engine wait to have accumulated", state.Attempts)
	}
	waiting := schedule.Next(state.Report, state.Attempts)
	if waiting != schedule.WaitingMax {
		t.Fatalf("the engine wait is %s, want it at its ceiling %s", waiting, schedule.WaitingMax)
	}

	// The same surface now waits on a PERSON.
	state, _ = Observe(state, "desk",
		[]Finding{{Kind: FindingApprovalRequired}}, nil, now)

	admin := schedule.Next(state.Report, state.Attempts)
	if admin > 2*schedule.AdminBase {
		t.Errorf("the first wait for a person is %s, want it near %s: an operator "+
			"installing the app sees nothing happen for %s",
			admin, schedule.AdminBase, admin)
	}
}

// WHOEVER PRESSES CHECK NOW UNTIL IT WORKS MAKES NOBODY WAIT LONGER: a pass that was asked for
// before one was due counts for nothing while the wait is the same, and the next try is the one
// that was to come, or sooner. One that was due counts, and a new wait begins at its first turn.
// So it is for a connection that is being taken apart.
//
// Mutations, of [State.paced]: count every pass; keep a standing try across a change of wait;
// take a due pass for one that nobody waited for.
func TestAPassThatSomebodyAskedForLengthensNoWait(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	schedule := Schedule{}.WithDefaults()
	away := errors.New("dial tcp: connection refused")
	installs, settles := []Finding{{Kind: FindingApprovalRequired}}, []Finding(nil)
	for name, c := range map[string]struct {
		finds    []Finding
		fails    error
		due      time.Duration // when the next try was to be, from now
		leaves   bool
		attempts int
		next     time.Duration
	}{
		"away as before":                 {fails: away, due: 4 * time.Minute, attempts: 5, next: 4 * time.Minute},
		"away as before, as it was due":  {fails: away, due: 0, attempts: 6, next: schedule.WaitingMax},
		"away as before, and overdue":    {fails: away, due: -time.Second, attempts: 6, next: schedule.WaitingMax},
		"away as before, far off":        {fails: away, due: time.Hour, attempts: 5, next: schedule.WaitingMax},
		"a person's turn now":            {finds: installs, due: 4 * time.Minute, attempts: 1, next: schedule.AdminBase},
		"it works now":                   {finds: settles, due: 4 * time.Minute, attempts: 0, next: schedule.Settled},
		"it stays there on a disconnect": {fails: away, due: 4 * time.Minute, leaves: true, attempts: 5, next: 4 * time.Minute},
		"the same, as it was due":        {fails: away, due: 0, leaves: true, attempts: 6, next: schedule.WaitingMax},
	} {
		state := State{Kind: "desk", Report: Report{Phase: PhaseActivating, Actor: ActorEngine}, Attempts: 5, NextAttemptAt: now.Add(c.due)}
		if c.leaves {
			state.Report.Phase, state.Disconnecting = PhaseDisconnecting, true
			state, _ = ObserveTeardown(state, "desk", c.fails, now)
		} else {
			state, _ = Observe(state, "desk", c.finds, c.fails, now)
		}
		state.Again(now.Add(schedule.Next(state.Report, state.Attempts)))
		if next := now.Add(c.next); state.Attempts != c.attempts || !state.NextAttemptAt.Equal(next) || !state.LastAttemptAt.Equal(now) {
			t.Errorf("%s: %d tries, and the next at %s, want %d and %s", name, state.Attempts, state.NextAttemptAt, c.attempts, next)
		}
	}

	settled := State{Kind: "desk", Report: Report{Phase: PhaseReady}, NextAttemptAt: now.Add(time.Minute)}
	settled, _ = Observe(settled, "desk", nil, nil, now)
	settled.Again(now.Add(schedule.Settled))
	if !settled.NextAttemptAt.Equal(now.Add(time.Minute)) || !settled.SettledAt.Equal(now) {
		t.Errorf("a look at one that works puts off the next to %s", settled.NextAttemptAt)
	}
}

// A WAIT IS SCATTERED, so surfaces that settled together do not stay
// together.
//
// Every surface is stamped from ONE reading of the clock with ONE settled
// interval, so a company whose integrations all converge on the same tick
// becomes due on the same tick — and nothing ever pulls them apart, because
// each pass re-stamps them the same way. That is one burst of every vendor's
// API at once, six times an hour, rather than a trickle.
func TestAWaitIsScatteredButNeverStretched(t *testing.T) {
	t.Parallel()
	const wait = 10 * time.Minute
	seen := map[time.Duration]bool{}
	for range 200 {
		got := spreadWait(wait)
		// NEVER LONGER. The interval is also a promise — the settled
		// cadence is "the horizon on which an administrator who revokes an
		// agent's access by hand is noticed" — so scattering may only
		// bring a pass forward.
		if got > wait {
			t.Fatalf("a wait was stretched to %s, past its own %s", got, wait)
		}
		// AND NEVER BY MUCH: a tenth is enough to decorrelate a handful of
		// surfaces and small enough that no cadence changes meaning.
		if got < wait-wait/10 {
			t.Fatalf("a wait was cut to %s, more than a tenth off %s", got, wait)
		}
		seen[got] = true
	}
	if len(seen) < 2 {
		t.Error("every wait came back identical, so surfaces stay in one batch")
	}
}

// AND A ZERO WAIT STAYS ZERO. "Due now" is what a fresh surface and a
// disconnect both carry, and delaying either would be a scatter changing
// behaviour rather than timing.
func TestAZeroWaitIsNotScattered(t *testing.T) {
	t.Parallel()
	if got := spreadWait(0); got != 0 {
		t.Errorf("spreadWait(0) = %s, want 0", got)
	}
}
