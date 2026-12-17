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
			fired := rig.tick()
			for range 4 * heldMissed {
				rig.now = rig.now.Add(HoldBeat - time.Second)
				if tc.then != nil {
					rig.reports("t1", *tc.then)
				}
				if fired += rig.tick(); fired != 0 {
					break
				}
			}
			waited := rig.now.Sub(time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC))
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
	rig.now = rig.now.Add(DefaultHostGrace)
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
}
