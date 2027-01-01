package livestate_test

import (
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api/livestate"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/worklet"
)

// closing is a run that is over and not closed yet, as its row says it.
func closing(turnID, seat string, status livestate.ExecutorStatus, stuck bool) livestate.ExecutorRecord {
	rec := executorRecord(turnID, seat, status, fixtureNow.Add(-time.Hour))
	rec.Ending = &livestate.RunEnding{At: fixtureNow.Add(-time.Minute).Format(time.RFC3339Nano), Stuck: stuck}
	return rec
}

// runs is records as one read of them.
func runs(records ...livestate.ExecutorRecord) []livestate.ExecutorRecord { return records }

// endingOf is the seat's run still to be closed, as its row names it, "" for none.
func endingOf(t *testing.T, s *livestate.LiveState, seat string) string {
	t.Helper()
	for _, row := range s.MergeAgents([]map[string]any{{"id": seat, "agent_id": seat, "role": seat}}) {
		if e, _ := row["ending"].(*livestate.SeatEnding); e != nil {
			return e.TurnID
		}
	}
	return ""
}

// A SEAT WITH A RUN BEING CLOSED WORKS, whatever the run did last: one that asked a question waits
// on nobody once it is over, and one whose turn took its result back is the engine's to close. The
// row names the run, and the running-runs panel doesn't list it.
//
// Mutations: read the seat's state off the run's status; list the run in the panel; leave the run
// off the row.
func TestASeatWorksWhileTheEngineClosesItsLastRun(t *testing.T) {
	t.Parallel()
	for _, status := range []livestate.ExecutorStatus{livestate.ExecutorRunning, livestate.ExecutorAwaiting,
		livestate.ExecutorReseed, "resumed"} {
		t.Run(string(status), func(t *testing.T) {
			t.Parallel()
			s := sandboxState(t)
			s.SetPlacement(map[string]bool{"Coder": true})
			change := s.ReconcileExecutors([]livestate.ExecutorRecord{closing("tn-1", "Coder", status, false)},
				fixtureNow)
			wantState(t, s, "Coder", livestate.ActivityWorking, "")
			if got := endingOf(t, s, "Coder"); got != "tn-1" {
				t.Errorf("the row names %q as the run to be closed, want tn-1", got)
			}
			if got := s.ActiveExecutors(); len(got) != 0 {
				t.Errorf("the panel lists %+v, a run that is over", got)
			}
			if _, moved := change.Agents["Coder"]; !moved {
				t.Error("the seat was not pushed")
			}
			s.ReconcileExecutors(nil, fixtureNow.Add(time.Second))
			wantState(t, s, "Coder", livestate.ActivityIdle, "")
			if got := endingOf(t, s, "Coder"); got != "" {
				t.Errorf("the row still names %q once the run is closed", got)
			}
		})
	}
}

// A RUN THAT CAN'T BE CLOSED STOPS ITS SEAT, with the reason `ending`, since the seat's whole inbox
// waits for it. Every other stop of the seat's is said before it; and a seat whose other run goes on
// works, one whose other run asks needs somebody.
//
// Mutations: read a stuck ending as work; rank it before a pause; before the seat's other runs.
func TestARunThatCannotBeClosedStopsItsSeat(t *testing.T) {
	t.Parallel()
	stuck := closing("tn-1", "Coder", livestate.ExecutorAwaiting, true)
	beside := func(status livestate.ExecutorStatus) livestate.ExecutorRecord {
		return executorRecord("tn-2", "Coder", status, fixtureNow)
	}
	// ONE WHOSE ROW COULDN'T BE READ IN TIME says no decided ending, only that it runs.
	undecided := executorRecord("tn-1", "Coder", livestate.ExecutorRunning, fixtureNow)
	undecided.Ending = &livestate.RunEnding{Stuck: true}
	closes := func(turnID string) livestate.ExecutorRecord {
		return closing(turnID, "Coder", livestate.ExecutorRunning, false)
	}
	const stopped = livestate.ActivityStopped
	for name, tc := range map[string]struct {
		records        []livestate.ExecutorRecord
		unheld, paused bool
		activity       livestate.Activity
		reason         livestate.StoppedReason
	}{
		"alone":                {records: runs(stuck), activity: stopped, reason: livestate.StoppedEnding},
		"its row says it runs": {records: runs(undecided), activity: stopped, reason: livestate.StoppedEnding},
		"beside one being closed": {records: runs(stuck, closes("tn-0")), activity: stopped,
			reason: livestate.StoppedEnding},
		"on a paused seat": {records: runs(stuck), paused: true, activity: stopped, reason: livestate.StoppedPaused},
		"on a seat no node holds": {records: runs(stuck), unheld: true, activity: stopped,
			reason: livestate.StoppedUnplaced},
		"beside a run at work": {records: runs(stuck, beside(livestate.ExecutorRunning)),
			activity: livestate.ActivityWorking},
		"beside a run that asks": {records: runs(stuck, beside(livestate.ExecutorAwaiting)),
			activity: livestate.ActivityNeeds},
		"being closed, no node holds the seat": {records: runs(closes("tn-1")), unheld: true, activity: stopped,
			reason: livestate.StoppedUnplaced},
		"being closed on a paused seat": {records: runs(closes("tn-1")), paused: true,
			activity: livestate.ActivityWorking},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := sandboxState(t)
			s.SetPlacement(map[string]bool{"Coder": !tc.unheld})
			if tc.paused {
				s.Apply(env("seat_paused", map[string]any{"agent_id": "Coder", "paused_by": "jane"}))
			}
			s.ReconcileExecutors(tc.records, fixtureNow)
			wantState(t, s, "Coder", tc.activity, tc.reason)
			if got := endingOf(t, s, "Coder"); got != "tn-1" {
				t.Errorf("the row names %q as the run to be closed, want tn-1", got)
			}
		})
	}
}

// AN ANNOUNCED END TAKES ITS RUN OFF THE ROW AT ONCE, and a record read before the announcement
// doesn't put it back; one read after it does, where the run is still there.
//
// Mutations: wait for the next reconcile; let the older record win; or keep the run off for good.
func TestAnAnnouncedEndTakesTheRunOffTheSeatsRow(t *testing.T) {
	t.Parallel()
	s := sandboxState(t)
	s.SetPlacement(map[string]bool{"Coder": true})
	records := []livestate.ExecutorRecord{closing("tn-1", "Coder", livestate.ExecutorRunning, false)}
	s.ReconcileExecutors(records, fixtureNow.Add(-time.Second))
	s.Apply(env("executor_stopped", map[string]any{"agent_id": "Coder", "turn_id": "tn-1", "launch_id": "l-tn-1"}))
	wantState(t, s, "Coder", livestate.ActivityIdle, "")
	s.ReconcileExecutors(records, fixtureNow.Add(-time.Second))
	wantState(t, s, "Coder", livestate.ActivityIdle, "")
	s.ReconcileExecutors(records, fixtureNow.Add(time.Hour))
	wantState(t, s, "Coder", livestate.ActivityWorking, "")
}

// AN ITEM OF A SEAT WHOSE RUN CAN'T BE CLOSED IS HELD BY THAT, and the run fills its slot; one whose
// run is being closed is still worked on.
//
// Mutations: say no stop in the posture; leave a run to be closed out of the seat's count.
func TestThePostureSaysARunStillToBeClosed(t *testing.T) {
	t.Parallel()
	for _, stuck := range []bool{false, true} {
		s := sandboxState(t)
		s.SetPlacement(map[string]bool{"Coder": true})
		s.SeedPauses(nil)
		s.Apply(env("budget_meters", map[string]any{"meter_id": "m-1", "seq": 1, "timezone": "UTC",
			"org": map[string]any{"windows": []any{}}}, streamOnly))
		rec := closing("tn-1", "Coder", livestate.ExecutorRunning, stuck)
		rec.Entry.WorkItem = &types.WorkItem{Backend: types.WorkWorklet, ID: "i-1", Key: "ENG-1", Project: "ENG"}
		s.ReconcileExecutors([]livestate.ExecutorRecord{rec}, fixtureNow)
		got := s.Posture(map[string]livestate.PostureSeat{"Coder": {Handle: "coder", Runs: 1}}).Seats["coder"]
		want := worklet.FlowCause("")
		if stuck {
			want = worklet.FlowCauseEnding
		}
		if got.Stop != want || !got.Full || (len(got.On) == 1) == stuck {
			t.Errorf("stuck %v: the posture is %+v, want the stop %q, its one slot full", stuck, got, want)
		}
	}
}
