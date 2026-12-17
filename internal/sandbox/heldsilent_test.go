package sandbox

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
)

// reports has the box of turnID's job say report, as its hold route does.
func (r *waiterRig) reports(turnID string, report HoldReport) {
	r.t.Helper()
	_, live, err := r.pending.StepHold(r.t.Context(), turnID, r.get(turnID).LaunchID,
		func(h RunHold, now coord.StoreNow[coord.InRuns]) RunHold {
			h, _ = h.Next(report, testCheck, now)
			return h
		})
	if err != nil || !live {
		r.t.Fatalf("the report = %v, %v", live, err)
	}
}

// A RUN WHOSE BOX ASKED AND WENT SILENT IS ENDED, once it has missed what a slow
// store or a moving seat would miss; one that goes on reporting never is,
// however long, its agent at rest or in a turn; nor is one told to end, nor one
// that never asked.
//
// Mutations, each red: take no report for word; end it at its host's shorter
// grace; watch a box told to end, or one that never asked; read a report made in
// a turn as none.
func TestARunWhoseBoxStopsReportingIsEnded(t *testing.T) {
	t.Parallel()
	const silence = heldMissed * HoldBeat
	for name, tc := range map[string]struct {
		first, then *HoldReport
		fired       int
	}{
		"silent once it asked":   {first: &HoldReport{Work: []HeldWork{subWork}, RequestsLeft: -1}, fired: 1},
		"silent once it held":    {first: &HoldReport{Work: []HeldWork{subWork}, Deaf: true}, fired: 1},
		"still holding":          {first: &HoldReport{Work: []HeldWork{subWork}, Deaf: true}, then: &HoldReport{Work: []HeldWork{subWork}, Deaf: true}},
		"its agent in a turn":    {first: &HoldReport{Work: []HeldWork{subWork}, RequestsLeft: -1}, then: &HoldReport{Working: true}},
		"told to end":            {first: &HoldReport{}},
		"a run that never asked": {},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newWaiterRig(t)
			rig.manager.hostGrace = time.Minute
			rig.launch("t1")
			state := JobRunning
			rig.polls(&state)
			if tc.first != nil {
				rig.reports("t1", *tc.first)
			}
			fired, waited := rig.tick(), time.Duration(0)
			for range 4 * heldMissed {
				waited += HoldBeat - time.Second
				rig.now = rig.now.Add(HoldBeat - time.Second)
				if tc.then != nil {
					rig.reports("t1", *tc.then)
				}
				if fired += rig.tick(); fired != 0 {
					break
				}
			}
			if fired != tc.fired || rig.get("t1").Launch.EndedHeldSilent != (tc.fired == 1) {
				t.Fatalf("fired %d, recorded %v after %s; want fired %d", fired,
					rig.get("t1").Launch.EndedHeldSilent, waited, tc.fired)
			}
			if fired == 1 && waited < silence {
				t.Errorf("ended after %s of silence, want %s at least", waited, silence)
			}
		})
	}
}

// A REPORT THE ENGINE TURNED AWAY IS NO SILENCE: the record stands still while
// the box goes on trying, so the box is asked before its run is ended. One that
// stopped trying is ended, and so is one that cannot say, later and as that,
// whether or not its job can still be polled; one that answers once starts over.
//
// Mutations: end it without asking; end an unreadable box at the first failure,
// never, or as a silent one; time no box whose poll fails.
func TestABoxTurnedAwayIsNotSilent(t *testing.T) {
	t.Parallel()
	const bound = DefaultHostGrace
	dead := errors.New("the box did not answer")
	for name, c := range map[string]struct {
		quiet          func(asked int) (time.Duration, error)
		pollErr        error
		silent, unread bool
		after          time.Duration
	}{
		"still trying":     {quiet: func(int) (time.Duration, error) { return time.Minute, nil }},
		"stopped long ago": {quiet: func(int) (time.Duration, error) { return time.Hour, nil }, silent: true, after: bound},
		"not to be read":   {quiet: func(int) (time.Duration, error) { return 0, dead }, unread: true, after: 2 * bound},
		"not to be polled": {quiet: func(int) (time.Duration, error) { return 0, dead }, pollErr: dead, unread: true, after: 2 * bound},
		"read now and then": {quiet: func(asked int) (time.Duration, error) {
			if asked%2 == 0 {
				return time.Minute, nil
			}
			return 0, dead
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newWaiterRig(t)
			rig.launch("t1")
			rig.runner.PollFunc = func(context.Context, Sandbox) (JobState, error) { return JobRunning, c.pollErr }
			asked := 0
			rig.runner.Quiet = func() (time.Duration, error) { asked++; return c.quiet(asked) }
			rig.reports("t1", atRest(0, subWork))
			fired, waited := rig.tick(), time.Duration(0)
			for fired == 0 && waited < 4*bound {
				waited += HoldBeat - time.Second
				rig.now = rig.now.Add(HoldBeat - time.Second)
				fired += rig.tick()
			}
			got := rig.get("t1").Launch
			if got.EndedHeldSilent != c.silent || got.EndedHeldUnread != c.unread || (fired == 1) != (c.silent || c.unread) {
				t.Errorf("fired %d after %s, recorded silent %v, unread %v; want %v, %v", fired, waited,
					got.EndedHeldSilent, got.EndedHeldUnread, c.silent, c.unread)
			}
			if fired == 1 && waited < c.after {
				t.Errorf("ended after %s, want %s at least", waited, c.after)
			}
		})
	}
}

// cannotList is a store whose listing fails while away.
type cannotList struct {
	PendingStore
	away *bool
}

func (s cannotList) ListActive(ctx context.Context) ([]PendingRun, error) {
	if *s.away {
		return nil, errors.New("the store is away")
	}
	return s.PendingStore.ListActive(ctx)
}

// AN OUTAGE THE WAITER SLEPT THROUGH IS NOT THE BOX'S SILENCE: no report could
// land in it, so the silence is timed anew from the first listing after.
//
// Mutation: keep the silence being timed across the gap.
func TestAnOutageIsNotABoxesSilence(t *testing.T) {
	t.Parallel()
	rig := newWaiterRig(t)
	rig.launch("t1")
	state := JobRunning
	rig.polls(&state)
	rig.reports("t1", atRest(0, subWork))
	rig.tick()
	away := true
	rig.waiter.pending = cannotList{rig.waiter.pending, &away}
	rig.now = rig.now.Add(2 * DefaultHostGrace)
	if _, err := rig.waiter.pass(t.Context()); err == nil {
		t.Fatal("the premise: a pass listed the runs of a store that is away")
	}
	away = false
	if fired := rig.tick(); fired != 0 {
		t.Fatalf("fired %d completions on the first listing after the outage", fired)
	}
	rig.reports("t1", atRest(0, subWork))
	rig.now = rig.now.Add(HoldBeat - time.Second)
	if fired := rig.tick(); fired != 0 {
		t.Errorf("fired %d completions of a box that reports", fired)
	}
}

// refusesHeldSilent is a store whose [PendingStore.MarkEndedHeldSilent] fails.
type refusesHeldSilent struct{ PendingStore }

func (refusesHeldSilent) MarkEndedHeldSilent(context.Context, string, string) (bool, error) {
	return false, errors.New("the store refused the write")
}

// AN END FOR SILENCE IS RECORDED BEFORE IT IS ANNOUNCED, or its collection would
// read a run still at work as one that finished; and what it reports says why.
//
// Mutations: announce it whatever the record's write answered; report it as a
// script that outlived its harness.
func TestAnEndForSilenceIsRecordedAndSaysWhy(t *testing.T) {
	t.Parallel()
	rig := newWaiterRig(t)
	rig.launch("t1")
	state := JobRunning
	rig.polls(&state)
	rig.reports("t1", atRest(0, subWork))
	rig.tick()
	for range heldMissed {
		rig.now = rig.now.Add(HoldBeat - time.Second)
		rig.tick()
	}
	rig.now = rig.now.Add(DefaultHostGrace - heldMissed*(HoldBeat-time.Second))
	pending := rig.waiter.pending
	rig.waiter.pending = refusesHeldSilent{pending}
	if fired := rig.tick(); fired != 0 {
		t.Fatalf("fired %d completions of a run whose end is not recorded", fired)
	}
	rig.waiter.pending = pending
	if fired := rig.tick(); fired != 1 {
		t.Fatalf("the next poll fired %d completions, want the end announced", fired)
	}
	if got := endedHeldSilent(Result{Success: true, Text: "so far"}, ""); got.Success || !strings.Contains(got.Error, "stopped reporting") {
		t.Errorf("the run reports success %v, %q", got.Success, got.Error)
	}
	if got := endedHeldUnread(Result{Success: true}, ""); got.Success || !strings.Contains(got.Error, "could not be read") {
		t.Errorf("an unreadable box's run reports success %v, %q", got.Success, got.Error)
	}
}
