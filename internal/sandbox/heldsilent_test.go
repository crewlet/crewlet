package sandbox

import (
	"context"
	"encoding/json"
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
			if fired != tc.fired || (rig.get("t1").Launch.EndedHeld == HeldSilent) != (tc.fired == 1) {
				t.Fatalf("fired %d, recorded %q after %s; want fired %d", fired,
					rig.get("t1").Launch.EndedHeld, waited, tc.fired)
			}
			if fired == 1 && waited < silence {
				t.Errorf("ended after %s of silence, want %s at least", waited, silence)
			}
		})
	}
}

// A REPORT THE ENGINE TURNED AWAY IS NO SILENCE, NOR IS IT AN ANSWER: the record
// stands still while the box goes on trying, so the box is asked before its run is
// ended as silent, and ended as unchecked once none has landed for a whole check
// interval, its first included. One that stopped trying is ended, and so is one
// that cannot say, later and as that, whether or not its job can still be polled.
//
// Mutations: end it without asking; end an unreadable box at the first failure,
// never, or as a silent one; time no box whose poll fails, or none of whose
// reports landed; let a try stand for a report, or a report the engine turned
// away for one refused; take the box's clock as it comes.
func TestAHoldNobodyHearsOfEnds(t *testing.T) {
	t.Parallel()
	const bound, check = DefaultHostGrace, 4 * DefaultHostGrace
	dead := errors.New("the box did not answer")
	trying := func(int) (time.Duration, error) { return time.Minute, nil }
	steppedBack := func(asked int) (time.Duration, error) {
		if asked == 1 {
			return -9 * time.Hour, nil
		}
		return time.Hour, nil
	}
	for name, c := range map[string]struct {
		quiet   func(asked int) (time.Duration, error)
		pollErr error
		// unlanded is a box whose first report did not land; never, one that
		// made none.
		unlanded, never bool
		// turnedAway is a box the engine answered at each try that it could not
		// take its report.
		turnedAway bool
		// answered is what each try was answered.
		answered  int
		want      HeldEnd
		after, by time.Duration
	}{
		"still trying":                            {quiet: trying, want: HeldUnchecked, after: check, by: check + HoldBeat},
		"refused from its first":                  {quiet: trying, unlanded: true, want: HeldUnchecked, after: check, by: check + 3*HoldBeat},
		"a report the engine fails on every time": {quiet: trying, answered: 500, want: HeldUnchecked, after: check, by: check + HoldBeat},
		"its first one too":                       {quiet: trying, unlanded: true, answered: 500, want: HeldUnchecked, after: check, by: check + 3*HoldBeat},
		"turned away by the engine":               {quiet: trying, turnedAway: true},
		"turned away from its first":              {quiet: trying, unlanded: true, turnedAway: true},
		"its first and then no more":              {quiet: func(int) (time.Duration, error) { return time.Hour, nil }, unlanded: true, want: HeldSilent, after: HoldBeat, by: bound + 2*HoldBeat},
		"a clock that stepped back, then no more": {quiet: steppedBack, want: HeldSilent, after: 2 * bound, by: 2*bound + 2*HoldBeat},
		"stopped long ago":                        {quiet: func(int) (time.Duration, error) { return time.Hour, nil }, want: HeldSilent, after: bound, by: bound + HoldBeat},
		"not to be read":                          {quiet: func(int) (time.Duration, error) { return 0, dead }, want: HeldUnread, after: 2 * bound, by: 2*bound + 2*HoldBeat},
		"not to be polled":                        {quiet: func(int) (time.Duration, error) { return 0, dead }, pollErr: dead, want: HeldUnread, after: 2 * bound, by: 2*bound + 2*HoldBeat},
		"a job that holds nothing":                {quiet: func(int) (time.Duration, error) { return 0, nil }, never: true},
		"unread, and it holds nothing":            {quiet: func(int) (time.Duration, error) { return 0, dead }, never: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newWaiterRig(t)
			rig.waiter.holdCheck = func(string) time.Duration { return check }
			rig.launch("t1")
			rig.runner.PollFunc = func(context.Context, Sandbox) (JobState, error) { return JobRunning, c.pollErr }
			asked := 0
			rig.runner.HoldAsks = true
			rig.runner.Tries = func() (HoldTries, error) {
				asked++
				quiet, err := c.quiet(asked)
				if err != nil || c.never {
					return HoldTries{}, err
				}
				tries := HoldTries{Last: &quiet, Answered: c.answered}
				if c.turnedAway {
					tries.TurnedAway = &quiet
				}
				return tries, nil
			}
			if !c.unlanded && !c.never {
				rig.reports("t1", atRest(0, subWork))
			}
			fired, waited := rig.tick(), time.Duration(0)
			for fired == 0 && waited < 2*check {
				waited += HoldBeat - time.Second
				rig.now = rig.now.Add(HoldBeat - time.Second)
				fired += rig.tick()
			}
			if got := rig.get("t1").Launch.EndedHeld; got != c.want || (fired == 1) != (c.want != "") {
				t.Fatalf("fired %d after %s, recorded %q; want %q", fired, waited, got, c.want)
			}
			// AND SAYS WHAT THE ENGINE ANSWERED, or a fault of its own reads as the box's.
			job := rig.get("t1").Launch
			if said := strings.Contains(endedHeld(Result{}, job, "").Error, "HTTP 500 Internal Server Error"); job.EndedHeldAnswer != c.answered ||
				said != (c.answered == 500) {
				t.Errorf("recorded as last answered %d, said %v; want %d", job.EndedHeldAnswer, said, c.answered)
			}
			if fired == 1 && (waited < c.after || waited > c.by) {
				t.Errorf("ended after %s, want from %s to %s", waited, c.after, c.by)
			}
		})
	}
}

// A BOX HEARD FROM NOW AND THEN IS NEVER ENDED: a try known to be recent, and a
// report that lands, each start over what they answer.
func TestAHoldHeardOfGoesOn(t *testing.T) {
	t.Parallel()
	rig := newWaiterRig(t)
	const check = 4 * DefaultHostGrace
	rig.waiter.holdCheck = func(string) time.Duration { return check }
	rig.launch("t1")
	state := JobRunning
	rig.polls(&state)
	asked := 0
	rig.runner.HoldAsks = true
	rig.runner.Tries = func() (HoldTries, error) {
		if asked++; asked%2 == 0 {
			return HoldTries{Last: new(time.Minute)}, nil
		}
		return HoldTries{}, errors.New("the box did not answer")
	}
	for range 3 {
		rig.reports("t1", atRest(0, subWork))
		for waited := time.Duration(0); waited < check-HoldBeat; waited += HoldBeat - time.Second {
			if fired := rig.tick(); fired != 0 {
				t.Fatalf("fired %d completions %s after a report landed, recorded %q", fired, waited, rig.get("t1").Launch.EndedHeld)
			}
			rig.now = rig.now.Add(HoldBeat - time.Second)
		}
	}
	if asked == 0 {
		t.Error("the premise: the box was never asked when it last tried")
	}
}

// A LATER BUILD'S REASON ENDS A RUN AS THIS ONE'S DO: a job a newer node recorded
// as ended, in a fleet mid-upgrade, is collected as ended and said to be.
//
// Mutation: ask in [LaunchRecord.beingEnded] whether the reason is one of this
// build's, and this goes red.
func TestAHoldEndedForALaterReasonIsEnded(t *testing.T) {
	t.Parallel()
	rig := newWaiterRig(t)
	rig.launch("t1")
	state := JobRunning
	rig.polls(&state)
	rig.reports("t1", atRest(0, subWork))
	if _, ok, err := rig.pending.mutate(t.Context(), "t1", func(run *PendingRun) bool {
		return json.Unmarshal([]byte(`{"ended_held":"later"}`), &run.Launch) == nil
	}); err != nil || !ok {
		t.Fatalf("recording a later build's reason = %v, %v", ok, err)
	}
	run := rig.get("t1")
	if run.Launch.EndedHeld != "later" || !run.Launch.beingEnded() {
		t.Fatalf("the record reads %q, being ended %v", run.Launch.EndedHeld, run.Launch.beingEnded())
	}
	if fired := rig.tick(); fired != 1 {
		t.Errorf("fired %d completions of a job a newer node ended, want 1", fired)
	}
	got := endedHeld(Result{Success: true}, run.Launch, "")
	if got.Success || !strings.Contains(got.Error, "held open") || strings.Contains(got.Error, "stopped reporting") {
		t.Errorf("the run reports success %v, %q; want an end, for no reason this build would be guessing", got.Success, got.Error)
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

// refusesHeldEnd is a store whose [PendingStore.MarkEndedHeld] fails.
type refusesHeldEnd struct{ PendingStore }

func (refusesHeldEnd) MarkEndedHeld(context.Context, string, string, HeldEnd, int) (bool, error) {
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
	rig.waiter.pending = refusesHeldEnd{pending}
	if fired := rig.tick(); fired != 0 {
		t.Fatalf("fired %d completions of a run whose end is not recorded", fired)
	}
	rig.waiter.pending = pending
	if fired := rig.tick(); fired != 1 {
		t.Fatalf("the next poll fired %d completions, want the end announced", fired)
	}
	for why, says := range map[HeldEnd]string{HeldSilent: "had stopped reporting;", HeldUnread: "could not be read",
		HeldUnchecked: "no report of its box"} {
		if got := endedHeld(Result{Success: true, Text: "so far"}, LaunchRecord{EndedHeld: why}, ""); got.Success || !strings.Contains(got.Error, says) {
			t.Errorf("%s: the run reports success %v, %q", why, got.Success, got.Error)
		}
	}
}
