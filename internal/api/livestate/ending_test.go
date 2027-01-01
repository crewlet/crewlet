package livestate_test

import (
	"reflect"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api/livestate"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/worklet"
)

// closing is a run that is over and not closed yet, as its row says it, one that is stuck with its
// seat's inbox waiting for it.
func closing(turnID, seat string, status livestate.ExecutorStatus, stuck bool) livestate.ExecutorRecord {
	rec := executorRecord(turnID, seat, status, fixtureNow.Add(-time.Hour))
	rec.Ending = &livestate.RunEnding{At: fixtureNow.Add(-time.Minute).Format(time.RFC3339Nano),
		Stuck: stuck, HoldsInbox: stuck}
	return rec
}

// takesASlot is rec, stuck, whose seat reads its messages beside it.
func takesASlot(rec livestate.ExecutorRecord) livestate.ExecutorRecord {
	rec.Ending.HoldsInbox = false
	return rec
}

// runs is records as one read of them.
func runs(records ...livestate.ExecutorRecord) []livestate.ExecutorRecord { return records }

// readTwice lands records as two reads an interval apart, the later at fixtureNow.
func readTwice(s *livestate.LiveState, records ...livestate.ExecutorRecord) livestate.Change {
	s.ReconcileExecutors(records, fixtureNow.Add(-livestate.ReconcileInterval))
	return s.ReconcileExecutors(records, fixtureNow)
}

// seatEnding is the seat's run still to be closed, as its row says it, zero for none.
func seatEnding(t *testing.T, s *livestate.LiveState, seat string) livestate.SeatEnding {
	t.Helper()
	for _, row := range s.MergeAgents([]map[string]any{{"id": seat, "agent_id": seat, "role": seat}}) {
		if e, _ := row["ending"].(*livestate.SeatEnding); e != nil {
			return *e
		}
	}
	return livestate.SeatEnding{}
}

// endingOf is [seatEnding]'s turn, "" for none.
func endingOf(t *testing.T, s *livestate.LiveState, seat string) string {
	t.Helper()
	return seatEnding(t, s, seat).TurnID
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
			change := readTwice(s, closing("tn-1", "Coder", status, false))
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

// A RUN THAT ONE READ ALONE FOUND SHOWS NOTHING, however often that read lands: most are closed in
// seconds, and the idle seat of one would work until the next read. One that can't be closed shows at
// once.
//
// Mutations: show a run after one read; count the same read landed again; wait with a stuck one too.
func TestARunBeingClosedShowsOnceTwoReadsFoundIt(t *testing.T) {
	t.Parallel()
	s := sandboxState(t)
	s.SetPlacement(map[string]bool{"Coder": true})
	over := runs(closing("tn-1", "Coder", "resumed", false))
	for range 2 {
		s.ReconcileExecutors(over, fixtureNow)
		wantState(t, s, "Coder", livestate.ActivityIdle, "")
		if got := endingOf(t, s, "Coder"); got != "" {
			t.Errorf("after one read the row names %q", got)
		}
	}
	// CLOSED BEFORE THE NEXT READ, and another run's turn: its first read is its own.
	s.ReconcileExecutors(runs(closing("tn-2", "Coder", "resumed", false)), fixtureNow.Add(time.Minute))
	wantState(t, s, "Coder", livestate.ActivityIdle, "")
	s.ReconcileExecutors(runs(closing("tn-2", "Coder", "resumed", false)), fixtureNow.Add(2*time.Minute))
	wantState(t, s, "Coder", livestate.ActivityWorking, "")

	s = sandboxState(t)
	s.SetPlacement(map[string]bool{"Coder": true})
	s.ReconcileExecutors(runs(closing("tn-1", "Coder", "resumed", true)), fixtureNow)
	wantState(t, s, "Coder", livestate.ActivityStopped, livestate.StoppedEnding)
}

// OF SEVERAL RUNS THE ROW NAMES ONE THE SEAT'S MESSAGES WAIT FOR, then one that can't be closed, and of
// those, or with none, the one whose ending was decided first.
//
// Mutations: name the one decided first, whatever it holds, or stuck or not; name the one decided last.
func TestTheRowNamesTheRunThatCannotBeClosed(t *testing.T) {
	t.Parallel()
	decided := func(turnID string, ago time.Duration, stuck bool) livestate.ExecutorRecord {
		rec := closing(turnID, "Coder", "resumed", stuck)
		rec.Ending.At = fixtureNow.Add(-ago).Format(time.RFC3339Nano)
		return rec
	}
	for name, tc := range map[string]struct {
		records []livestate.ExecutorRecord
		want    string
	}{
		"one stuck, decided last": {runs(decided("tn-1", time.Hour, false), decided("tn-2", time.Minute, true)), "tn-2"},
		"one holds the inbox": {runs(takesASlot(decided("tn-1", time.Hour, true)),
			decided("tn-2", time.Minute, true)), "tn-2"},
		"one takes up a slot": {runs(decided("tn-1", time.Hour, false),
			takesASlot(decided("tn-2", time.Minute, true))), "tn-2"},
		"both stuck": {runs(decided("tn-1", time.Minute, true), decided("tn-2", time.Hour, true)), "tn-2"},
		"none stuck": {runs(decided("tn-1", time.Minute, false), decided("tn-2", time.Hour, false)), "tn-2"},
	} {
		s := sandboxState(t)
		s.SetPlacement(map[string]bool{"Coder": true})
		readTwice(s, tc.records...)
		if got := endingOf(t, s, "Coder"); got != tc.want {
			t.Errorf("%s: the row names %q, want %s", name, got, tc.want)
		}
	}
}

// A RUN THAT CAN'T BE CLOSED STOPS THE SEAT WHOSE INBOX WAITS FOR IT, with the reason `ending`, and no
// other: one that reads its messages reads as it would without the run. Every other stop of the seat's is
// said before it; and a seat whose other run goes on, or is being closed, works, one whose other run asks
// needs somebody. ITS ROW SAYS SO WHATEVER THE SEAT READS, since its
// messages wait all the same.
//
// Mutations: read a stuck ending as work; let it hide that another run is being closed; stop a seat whose
// inbox is free over it; rank it before a pause; before the seat's other runs; say on the row that it can't
// be closed only where the seat is stopped over it, or that the messages wait wherever it can't be.
func TestARunThatCannotBeClosedStopsItsSeat(t *testing.T) {
	t.Parallel()
	stuck := closing("tn-1", "Coder", livestate.ExecutorAwaiting, true)
	beside := func(status livestate.ExecutorStatus) livestate.ExecutorRecord {
		return executorRecord("tn-2", "Coder", status, fixtureNow)
	}
	// ONE WHOSE ROW COULDN'T BE READ IN TIME says no decided ending, only that it runs.
	undecided := executorRecord("tn-1", "Coder", livestate.ExecutorRunning, fixtureNow)
	undecided.Ending = &livestate.RunEnding{Stuck: true, HoldsInbox: true}
	closes := func(turnID string) livestate.ExecutorRecord {
		return closing(turnID, "Coder", livestate.ExecutorRunning, false)
	}
	const stopped = livestate.ActivityStopped
	for name, tc := range map[string]struct {
		records        []livestate.ExecutorRecord
		unheld, paused bool
		closes         bool // the run is being closed, and not stuck
		slot           bool // it's stuck, and the seat's inbox is free
		activity       livestate.Activity
		reason         livestate.StoppedReason
	}{
		"alone":                   {records: runs(stuck), activity: stopped, reason: livestate.StoppedEnding},
		"its row says it runs":    {records: runs(undecided), activity: stopped, reason: livestate.StoppedEnding},
		"beside one being closed": {records: runs(stuck, closes("tn-0")), activity: livestate.ActivityWorking},
		"a slot to spare, one being closed": {records: runs(takesASlot(closing("tn-1", "Coder", "resumed", true)),
			closes("tn-0")), slot: true, activity: livestate.ActivityWorking},
		"on a paused seat": {records: runs(stuck), paused: true, activity: stopped, reason: livestate.StoppedPaused},
		"on a seat no node holds": {records: runs(stuck), unheld: true, activity: stopped,
			reason: livestate.StoppedUnplaced},
		"beside a run at work": {records: runs(stuck, beside(livestate.ExecutorRunning)),
			activity: livestate.ActivityWorking},
		"beside a run that asks": {records: runs(stuck, beside(livestate.ExecutorAwaiting)),
			activity: livestate.ActivityNeeds},
		"a slot to spare": {records: runs(takesASlot(closing("tn-1", "Coder", "resumed", true))), slot: true,
			activity: livestate.ActivityIdle},
		"a slot to spare, a run at work": {records: runs(takesASlot(closing("tn-1", "Coder", "resumed", true)),
			beside(livestate.ExecutorRunning)), slot: true, activity: livestate.ActivityWorking},
		"a slot to spare, paused": {records: runs(takesASlot(closing("tn-1", "Coder", "resumed", true))), slot: true,
			paused: true, activity: stopped, reason: livestate.StoppedPaused},
		"being closed, no node holds the seat": {records: runs(closes("tn-1")), closes: true, unheld: true, activity: stopped,
			reason: livestate.StoppedUnplaced},
		"being closed on a paused seat": {records: runs(closes("tn-1")), closes: true, paused: true,
			activity: livestate.ActivityWorking},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := sandboxState(t)
			s.SetPlacement(map[string]bool{"Coder": !tc.unheld})
			if tc.paused {
				s.Apply(env("seat_paused", map[string]any{"agent_id": "Coder", "paused_by": "jane"}))
			}
			readTwice(s, tc.records...)
			wantState(t, s, "Coder", tc.activity, tc.reason)
			if got := seatEnding(t, s, "Coder"); got.TurnID != "tn-1" || got.Stuck == tc.closes ||
				got.HoldsInbox == (tc.closes || tc.slot) {
				t.Errorf("the row says %+v of the run to be closed, want tn-1, stuck %v, the inbox waiting %v", got,
					!tc.closes, !tc.closes && !tc.slot)
			}
		})
	}
}

// AN ANNOUNCED END TAKES ITS RUN OFF THE ROW AT ONCE, and a record read before the announcement
// doesn't put it back; two read after it do, where the run is still there.
//
// Mutations: wait for the next reconcile; let the older record win; or keep the run off for good.
func TestAnAnnouncedEndTakesTheRunOffTheSeatsRow(t *testing.T) {
	t.Parallel()
	s := sandboxState(t)
	s.SetPlacement(map[string]bool{"Coder": true})
	records := []livestate.ExecutorRecord{closing("tn-1", "Coder", livestate.ExecutorRunning, false)}
	s.ReconcileExecutors(records, fixtureNow.Add(-time.Minute))
	s.ReconcileExecutors(records, fixtureNow.Add(-time.Second))
	wantState(t, s, "Coder", livestate.ActivityWorking, "")
	s.Apply(env("executor_stopped", map[string]any{"agent_id": "Coder", "turn_id": "tn-1", "launch_id": "l-tn-1"}))
	wantState(t, s, "Coder", livestate.ActivityIdle, "")
	s.ReconcileExecutors(records, fixtureNow.Add(-time.Second))
	wantState(t, s, "Coder", livestate.ActivityIdle, "")
	s.ReconcileExecutors(records, fixtureNow.Add(time.Hour))
	wantState(t, s, "Coder", livestate.ActivityIdle, "")
	s.ReconcileExecutors(records, fixtureNow.Add(2*time.Hour))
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
		readTwice(s, rec)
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

// BESIDE A STOP THE SEAT AND ITS ITEM SAY OF A RUN BEING CLOSED WHAT THEY SAY OF ONE THAT RUNS: both are
// work under way, which a pause, a spent budget or a model limit lets go on.
//
// Mutation: let a pause, a budget or a limit outrank the run being closed.
func TestARunBeingClosedReadsAsARunningOneBesideAStop(t *testing.T) {
	t.Parallel()
	for _, stop := range []string{"", "paused", "budget", "limit"} {
		read := func(rec livestate.ExecutorRecord) (livestate.Activity, livestate.StoppedReason, worklet.SeatPosture) {
			s := sandboxState(t)
			s.SetPlacement(map[string]bool{"Coder": true})
			s.SeedPauses(nil)
			windows := []any{}
			switch stop {
			case "paused":
				s.Apply(env("seat_paused", map[string]any{"agent_id": "Coder", "paused_by": "jane"}))
			case "budget":
				windows = append(windows, dayWindow(1000, 1000, fixtureNow.Add(-time.Hour).Format(time.RFC3339Nano)))
			case "limit":
				s.Apply(env("seat_provider_parked", map[string]any{"agent_id": "Coder", "agent": "Coder",
					"since": fixtureNow.Format(time.RFC3339Nano)}))
			}
			s.Apply(env("budget_meters", map[string]any{"meter_id": "m-1", "seq": 1, "timezone": "UTC",
				"org": map[string]any{"windows": windows}}, streamOnly))
			rec.Entry.WorkItem = &types.WorkItem{Backend: types.WorkWorklet, ID: "i-1", Key: "ENG-1", Project: "ENG"}
			readTwice(s, rec)
			activity, reason := stateOf(t, s, "Coder")
			seats := map[string]livestate.PostureSeat{"Coder": {Handle: "coder", Runs: 2}}
			return activity, reason, s.Posture(seats).Seats["coder"]
		}
		activity, reason, item := read(closing("tn-1", "Coder", "resumed", false))
		wantActivity, wantReason, wantItem := read(executorRecord("tn-1", "Coder", livestate.ExecutorRunning,
			fixtureNow.Add(-time.Hour)))
		if activity != wantActivity || reason != wantReason || !reflect.DeepEqual(item, wantItem) {
			t.Errorf("beside %q a run being closed reads %s/%q, its item %+v; a running one %s/%q, %+v", stop,
				activity, reason, item, wantActivity, wantReason, wantItem)
		}
		if stopped := item.Stop != ""; stopped != (stop != "") {
			t.Errorf("premise: beside %q the item's stop is %q", stop, item.Stop)
		}
	}
}
