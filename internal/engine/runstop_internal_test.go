package engine

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/execstate"
	"github.com/crewlet/crewlet/internal/agent/turn"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/seat/placement"
)

// A PERSON'S STOP ENDS THE SEAT'S RUNNING WORK, ITS EXECUTOR INCLUDED: every
// way a stop reaches a seat this node holds ends its running run, and the turn
// waiting on the run closes as stopped, with the records a turn stopped at its
// next round leaves, wherever it was when the stop came.

// janeStops is the pause every case puts on the seat: Jane, through her machine
// token, asking for the running work to stop.
func janeStops() coord.SeatPause {
	return coord.SeatPause{
		Seat: seatOf("swe"), By: "jane", ByKind: iam.ActorHuman, OperatorID: "pat:jane-token",
		Reason: "wrong repository", StopRunning: true, At: time.Now().UTC(),
	}
}

// halfwayPlay is a run that had done some of its work, and spent on it, when
// it was read back.
func halfwayPlay(context.Context, sandbox.RunRequest) sandbox.Result {
	return sandbox.Result{Text: "halfway through the migration", InputTokens: 4000, OutputTokens: 600}
}

// parkOnRun runs swe's turn on a task to its park on its executor's run.
func parkOnRun(t *testing.T, e *Engine) {
	t.Helper()
	parkWoken(t, e, taskWake("task-9", "ENG-9"))
}

// parkWoken is [parkOnRun] for the turn wake starts.
func parkWoken(t *testing.T, e *Engine, wake *events.Event) {
	t.Helper()
	res, err := e.runTurn(t.Context(), Request{
		Handle: "swe", WorkKey: "wk-1", RunID: "run-1", WorkSince: time.Now().UTC(),
		Events: []*events.Event{wake},
	})
	if err != nil || !res.Suspended {
		t.Fatalf("runTurn = %+v, %v; want the turn parked on its executor's run", res, err)
	}
}

// stopFinished waits for the stop of run turnID to finish, its row gone: where
// the stop reaches the seat it is only decided, and the ending's own retry
// finishes it off that frame (internal/sandbox's endJob).
func stopFinished(t *testing.T, e *Engine, turnID string) {
	t.Helper()
	eventually(t, "the stop of "+turnID+" to be finished, its row gone", func() bool {
		_, found, err := e.sandbox.Load().pending.Get(t.Context(), turnID)
		return err == nil && !found
	})
}

// stopRecords is every record of one turn's end the queue carried, in order:
// its completions, its turn_completed and its stop.
type stopRecords struct {
	completions []*events.Event
	ends        []*events.Event
	stops       []*events.Event
	runStops    []*events.Event
	runLosses   []*events.Event
}

func recordsOf(q *memory.Queue, turnID string) stopRecords {
	var out stopRecords
	for _, ev := range q.History() {
		switch data := ev.Data.(type) {
		case *types.AgentTurnCompleted:
			if data.TurnID == turnID {
				out.completions = append(out.completions, ev)
			}
		case *types.TurnCompleted:
			if data.TurnID == turnID {
				out.ends = append(out.ends, ev)
			}
		case *types.AgentTurnStopped:
			if data.TurnID == turnID {
				out.stops = append(out.stops, ev)
			}
		case *types.ExecutorStopped:
			if data.TurnID == turnID {
				out.runStops = append(out.runStops, ev)
			}
		case *types.ExecutorFailed:
			if data.TurnID == turnID {
				out.runLosses = append(out.runLosses, ev)
			}
		}
	}
	return out
}

// closedAsStopped asserts a turn ended on the record as stopped by Jane — its
// last completion `stopped` and never `failed`, its last turn_completed an end
// rather than a park, its stop naming her — and that its run was announced as
// stopped, never lost.
func closedAsStopped(t *testing.T, q *memory.Queue, turnID string) stopRecords {
	t.Helper()
	got := recordsOf(q, turnID)
	if len(got.runLosses) != 0 {
		t.Fatalf("the stopped run was announced as a loss: %d executor_failed", len(got.runLosses))
	}
	if len(got.runStops) == 0 {
		t.Fatal("the run's stop was never announced")
	}
	if len(got.completions) == 0 {
		t.Fatal("the turn has no completion at all")
	}
	last := got.completions[len(got.completions)-1].Data.(*types.AgentTurnCompleted)
	if !last.Stopped || last.Failed || last.Suspended {
		t.Fatalf("the turn's last completion is stopped=%v failed=%v suspended=%v; want it stopped",
			last.Stopped, last.Failed, last.Suspended)
	}
	if len(got.ends) == 0 {
		t.Fatal("the turn has no turn_completed")
	}
	if end := got.ends[len(got.ends)-1].Data.(*types.TurnCompleted); end.Suspended {
		t.Fatal("the turn's last turn_completed is still a park: the turn reads parked for good")
	}
	return got
}

// A STOP ENDS A PARKED TURN'S RUNNING RUN AND CLOSES THE TURN AS STOPPED, the
// moment the pause reaches the node that holds the seat: the run ended and its
// row gone, its spend charged to the turn's task as the turn's last, stopped,
// segment, and the turn's end on the record naming who stopped it.
func TestAStopEndsTheSeatsParkedRunAndClosesItsTurnAsStopped(t *testing.T) {
	t.Parallel()
	e, served := spendingEngine(t)
	q := e.backends.Queue.(*memory.Queue)
	rigRuns(t, e, halfwayPlay)
	parkOnRun(t, e)

	pause := janeStops()
	e.applySeatPause(t.Context(), coord.SeatPauseUpdate{Seat: pause.Seat, Pause: &pause})

	stopFinished(t, e, "run-1")
	got := closedAsStopped(t, q, "run-1")
	if len(got.stops) != 1 {
		t.Fatalf("published %d agent_turn_stopped, want one", len(got.stops))
	}
	if stop := got.stops[0].Data.(*types.AgentTurnStopped); stop.StoppedBy != "jane" ||
		stop.OperatorID != "pat:jane-token" || stop.Reason != "wrong repository" {
		t.Fatalf("the turn's stop names %+v, want Jane's pause", stop)
	}
	turns, _ := served.recorded()
	if len(turns) != 2 {
		t.Fatalf("the task was charged %d segments, want the park and the stopped close", len(turns))
	}
	if closing := turns[1]; closing.Outcome != segmentStopped || closing.Spend.Input < 4000 ||
		closing.Spend.Output < 600 || closing.Spend.Turns != 0 {
		t.Fatalf("the closing segment charged %+v; want it stopped, paying the run's 4000/600 "+
			"tokens and counting no second turn", closing)
	}
}

// parkMint is an event mint whose lead on this machine's clock a case sets, as a
// measured one leads the fleet's time by its error ([newEventMint]).
type parkMint struct{ lead atomic.Int64 }

func (m *parkMint) mint() fleettime.Started {
	return fleettime.New(func() time.Time { return time.Now().Add(time.Duration(m.lead.Load())) }, nil).Started()
}

// parksAhead is a spending engine whose mint leads this machine's clock by lead.
func parksAhead(t *testing.T, lead time.Duration) (*Engine, *memory.Queue, *parkMint) {
	t.Helper()
	m := &parkMint{}
	m.lead.Store(int64(lead))
	e, _ := spendingEngine(t, memory.Contract(queue.WithMint(m.mint)))
	e.mint = m.mint
	return e, e.backends.Queue.(*memory.Queue), m
}

// A TURN'S END IS NEWER THAN ITS PARK ON THE RECORD, whose readers take a turn's
// newest record by its instant: however far the mint that dated the park leads the
// clock of whoever ends the turn, a person's stop, a resume that finishes it or a
// park the run's record refused.
//
// Mutation: date the ending off the store's clock, or leave out the park's instant
// on the row, in the resume or in the refused park's ending, or take the second of
// the park's two records for the newer → red.
func TestATurnsEndIsNewerThanItsPark(t *testing.T) {
	t.Parallel()
	stops := func(t *testing.T, e *Engine, _ *runRig) {
		pause := janeStops()
		e.applySeatPause(t.Context(), coord.SeatPauseUpdate{Seat: pause.Seat, Pause: &pause})
		stopFinished(t, e, "run-1")
	}
	finishes := func(t *testing.T, _ *Engine, rig *runRig) { rig.toItsEnd(t, "run-1") }
	for name, tc := range map[string]struct {
		parked, ended time.Duration
		ends          func(t *testing.T, e *Engine, rig *runRig)
		lost          bool // the mint's lead is lost between the park's two records
	}{
		"stopped, the mint on this machine's clock":      {0, 0, stops, false},
		"stopped, the mint ahead of it":                  {5 * time.Second, 5 * time.Second, stops, false},
		"stopped by a node whose mint is behind":         {5 * time.Second, 0, stops, false},
		"stopped, the lead lost between its records":     {5 * time.Second, 0, stops, true},
		"finished, the mint ahead of it":                 {5 * time.Second, 5 * time.Second, finishes, false},
		"finished by a node whose mint is behind by far": {time.Hour, 0, finishes, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, q, mint := parksAhead(t, tc.parked)
			if tc.lost {
				e.backends.Queue = &parkingQueue{q, func(string) { mint.lead.Store(0) }}
			}
			rig := rigRuns(t, e, halfwayPlay)
			parkOnRun(t, e)
			mint.lead.Store(int64(tc.ended))
			tc.ends(t, e, rig)
			endedAfterItsPark(t, recordsOf(q, "run-1"))
		})
	}
}

// endedAfterItsPark asserts the newest record of each kind got holds is an end.
func endedAfterItsPark(t *testing.T, got stopRecords) {
	t.Helper()
	if len(got.ends) < 2 || len(got.completions) < 2 {
		t.Fatalf("the turn has %d turn_completed and %d agent_turn_completed, want its park's and its end's",
			len(got.ends), len(got.completions))
	}
	if newest := newestOf(got.ends); newest.Data.(*types.TurnCompleted).Suspended {
		t.Errorf("the newest turn_completed is the park's, at %s, and the end's is at %s: the turn reads "+
			"parked for good", newest.Timestamp, got.ends[len(got.ends)-1].Timestamp)
	}
	if newest := newestOf(got.completions); newest.Data.(*types.AgentTurnCompleted).Suspended {
		t.Errorf("the newest agent_turn_completed is the park's, at %s, and the end's is at %s: the turn "+
			"reads parked for good", newest.Timestamp, got.completions[len(got.completions)-1].Timestamp)
	}
}

// A RESUMED SEGMENT THAT BREAKS HANDS ITS PARK ON: its completion says that the turn is
// parked still, so the run's record takes that completion's instant as the claim is given
// back, and whatever ends the turn next is dated after it.
//
// Mutation: tell the coordinator nothing of it, and the record keeps the first park's.
func TestAResumedSegmentThatBreaksHandsItsParkOn(t *testing.T) {
	t.Parallel()
	e, q, mint := parksAhead(t, 0)
	rig := rigRuns(t, e, halfwayPlay)
	parkOnRun(t, e)
	first := rig.row(t, "run-1").ParkDated
	model := &signedOut{}
	model.out.Store(true)
	withModels(t, e, model)
	mint.lead.Store(int64(time.Hour))
	if err := rig.collect(t, "run-1"); err != nil {
		t.Logf("the broken resume's delivery answered %v", err)
	}

	got := recordsOf(q, "run-1")
	park := newestOf(append(got.ends, got.completions...)).Timestamp
	if done, ok := newestOf(got.ends).Data.(*types.TurnCompleted); len(got.ends) != 2 || !ok || !done.Suspended {
		t.Fatalf("the premise: the turn has %d turn_completed, the newest %+v; want the broken segment's, parked",
			len(got.ends), done)
	}
	if row := rig.row(t, "run-1"); !row.ParkDated.Equal(park) {
		t.Errorf("the run's record dates the park %s, want the broken segment's %s (the first was %s)",
			row.ParkDated, park, first)
	}
}

// parkRefused is a run store no parked state fits, telling when it is asked.
type parkRefused struct {
	sandbox.PendingStore
	asked func()
}

func (s parkRefused) MarkSuspended(context.Context, string, sandbox.Suspension) (bool, error) {
	s.asked()
	return false, sandbox.ErrStateTooLarge
}

// A RUN LOST AT ITS PARK IS LOST AFTER IT: the turn's completion says it parked, the
// run's record does not take the park, and the loss that ends the turn is the newer
// of the two, though the mint steps behind between them.
func TestARunLostAtItsParkIsLostAfterIt(t *testing.T) {
	t.Parallel()
	e, q, mint := parksAhead(t, 5*time.Second)
	rigRunsOn(t, e, parkRefused{PendingStore: sandbox.NewCoordStore(e.backends.Fleet, e.FleetTime),
		asked: func() { mint.lead.Store(0) }}, halfwayPlay)
	_, _ = e.runTurn(t.Context(), Request{
		Handle: "swe", WorkKey: "wk-1", RunID: "run-1", WorkSince: time.Now().UTC(),
		Events: []*events.Event{taskWake("task-9", "ENG-9")},
	})
	stopFinished(t, e, "run-1")

	got := recordsOf(q, "run-1")
	if len(got.runLosses) == 0 || len(got.ends) == 0 {
		t.Fatalf("the turn has %d executor_failed and %d turn_completed, want its loss and its park",
			len(got.runLosses), len(got.ends))
	}
	park, loss := got.ends[0], got.runLosses[0]
	if !park.Data.(*types.TurnCompleted).Suspended {
		t.Fatal("the premise: the turn's completion does not say it parked")
	}
	if !loss.Timestamp.After(park.Timestamp) { //fixedwait:stated the instants the two records carry
		t.Errorf("the loss is dated %s, not after the park it ends, %s: the turn reads parked for good",
			loss.Timestamp, park.Timestamp)
	}
}

// newestOf is the newest of evs as the event store orders a turn's records: by
// instant, then by id.
func newestOf(evs []*events.Event) *events.Event {
	return slices.MaxFunc(evs, func(a, b *events.Event) int {
		//fixedwait:stated the instants the records carry
		return cmp.Or(a.Timestamp.Compare(b.Timestamp), cmp.Compare(a.ID.String(), b.ID.String()))
	})
}

// A STOP THAT LANDS WHILE A JOB'S COLLECTION IS OUT ENDS THE JOB, however it
// reached the seat, where the job was given up out of reach and goes back to work:
// its box not answering its collection, or answering with the job at work.
//
// Mutation: leave a claimed run to its turn alone, and the job works on with no
// turn to hear the stop.
func TestAStopEndsAJobItsCollectionPutsBackToWork(t *testing.T) {
	t.Parallel()
	stops := map[string]struct {
		by   string
		land func(*testing.T, *Engine)
	}{
		"a seat's stop": {by: "jane", land: func(t *testing.T, e *Engine) {
			pause := janeStops()
			e.applySeatPause(t.Context(), coord.SeatPauseUpdate{Seat: pause.Seat, Pause: &pause})
		}},
		"the stop of every box": {by: "operate", land: func(t *testing.T, e *Engine) {
			got := e.StopHeldRuns(t.Context(), sandbox.RunStop{By: "operate", ByKind: string(iam.ActorOperator),
				OperatorID: "operate", Reason: "stopped by whatever runs the deployment"})
			if !slices.Contains(got.Seats, "swe") || len(got.Failed) != 0 {
				t.Errorf("StopHeldRuns = %+v, want swe stopped and nothing failed", got)
			}
		}},
	}
	for landing, answer := range map[string]error{
		"its box does not answer": errors.New("exec: i/o timeout"),
		"its box has it at work":  nil,
	} {
		for name, stop := range stops {
			t.Run(name+", "+landing, func(t *testing.T) {
				t.Parallel()
				e, _ := spendingEngine(t)
				q := e.backends.Queue.(*memory.Queue)
				rig := rigRuns(t, e, halfwayPlay)
				parkOnRun(t, e)
				row := rig.row(t, "run-1")
				runner := rig.runners[row.Harness]
				stored := func() sandbox.PendingRun { return rig.row(t, "run-1") }
				landed := false
				runner.PollFunc = func(context.Context, sandbox.Sandbox) (sandbox.JobState, error) {
					runner.PollFunc, landed = nil, true
					stop.land(t, e)
					if now := stored(); now.Status != sandbox.StatusResumed || now.Ending != nil {
						t.Errorf("the control: the run is %s with the ending %+v as the stop lands, want it claimed",
							now.Status, now.Ending)
					}
					return sandbox.JobRunning, answer
				}

				completion, ev := completionOf(row)
				completion.Unreached = true
				err := e.sandbox.Load().coordinator.OnCompleted(t.Context(), completion, ev)
				if !landed || (err != nil) != (answer != nil) {
					t.Fatalf("the collection answered %v, the stop landing in it %v", err, landed)
				}
				stopFinished(t, e, "run-1")
				records := closedAsStopped(t, q, "run-1")
				if len(records.stops) != 1 || records.stops[0].Data.(*types.AgentTurnStopped).StoppedBy != stop.by {
					t.Fatalf("published %d agent_turn_stopped, want one, by %s", len(records.stops), stop.by)
				}
			})
		}
	}
}

// THE OPERATE STOP ENDS EVERY HELD SEAT'S RUNNING RUN AS A PAUSE'S STOP DOES,
// and pauses nothing: the run ended and its turn closed as stopped by the stop
// it names, and the seat left free for its next turn.
//
// Mutation: skip a held seat, and its run is never stopped.
func TestTheOperateStopEndsEveryHeldSeatsRunAndPausesNothing(t *testing.T) {
	t.Parallel()
	e, _ := spendingEngine(t)
	q := e.backends.Queue.(*memory.Queue)
	rigRuns(t, e, halfwayPlay)
	parkOnRun(t, e)

	got := e.StopHeldRuns(t.Context(), sandbox.RunStop{By: "operate", ByKind: string(iam.ActorOperator),
		OperatorID: "operate", Reason: "stopped by whatever runs the deployment"})
	if !slices.Contains(got.Seats, "swe") || len(got.Failed) != 0 {
		t.Fatalf("StopHeldRuns = %+v, want swe stopped and nothing failed", got)
	}
	stopFinished(t, e, "run-1")
	records := closedAsStopped(t, q, "run-1")
	if len(records.stops) != 1 {
		t.Fatalf("published %d agent_turn_stopped, want one", len(records.stops))
	}
	if stop := records.stops[0].Data.(*types.AgentTurnStopped); stop.StoppedBy != "operate" ||
		stop.OperatorID != "operate" {
		t.Fatalf("the turn's stop names %+v, want the operate stop", stop)
	}
	pauses, err := e.backends.Fleet.ListSeatPauses(t.Context())
	if err != nil {
		t.Fatalf("ListSeatPauses: %v", err)
	}
	if len(pauses) != 0 {
		t.Fatalf("the stop paused %d seats, want none", len(pauses))
	}
}

// A CLOSE MADE AGAIN IS THE SAME CLOSE: every record it publishes carries the
// identity its ending recorded, so the attempt that repeats it after a crash —
// this node's retry, or the seat's next holder — is the same event to every
// store that keeps it (the stream keeps it once), and the task's charge the
// same operation.
func TestAStoppedTurnsCloseIsTheSameRecordsEveryTime(t *testing.T) {
	t.Parallel()
	e, served := spendingEngine(t)
	q := e.backends.Queue.(*memory.Queue)
	rig := rigRuns(t, e, halfwayPlay)
	parkOnRun(t, e)
	row := rig.row(t, "run-1")
	row.Ending = &sandbox.RecordedEnding{ID: "ending-1", At: time.Now().UTC().Add(-time.Minute),
		Dated: time.Now().UTC().Add(-time.Second), Reclaim: true}
	row.Stop = &sandbox.RunStop{By: "jane", ByKind: "human", Collected: true, InputTokens: 4000, OutputTokens: 600}
	before := len(q.History())
	var mu sync.Mutex
	byType := map[string][]*events.Event{}
	q.AddPublishListener(func(_ context.Context, _ string, ev *events.Event) {
		mu.Lock()
		defer mu.Unlock()
		byType[ev.Type] = append(byType[ev.Type], ev)
	})

	for range 2 {
		if _, err := e.closeStoppedTurn(t.Context(), row, sandbox.RunCalls{}); err != nil {
			t.Fatalf("closeStoppedTurn: %v", err)
		}
	}

	kept := map[string]int{}
	for _, ev := range q.History()[before:] {
		kept[ev.Type]++
	}
	mu.Lock()
	defer mu.Unlock()
	for _, typ := range []string{
		types.AgentTurnCompleted{}.EventType(), types.TurnCompleted{}.EventType(),
		types.AgentTurnStopped{}.EventType(),
	} {
		got := byType[typ]
		if len(got) != 2 {
			t.Fatalf("%s published %d times by two closes, want twice", typ, len(got))
		}
		if kept[typ] != 1 {
			t.Fatalf("the stream kept %s %d times from two closes, want once", typ, kept[typ])
		}
		if got[0].ID != got[1].ID || !got[0].Timestamp.Equal(got[1].Timestamp) {
			t.Fatalf("two closes published %s as two events (%s@%s, %s@%s), want one", typ,
				got[0].ID, got[0].Timestamp, got[1].ID, got[1].Timestamp)
		}
		if !got[0].Timestamp.Equal(row.Ending.Dated) {
			t.Fatalf("%s is dated %s, want the instant the ending's records are dated at, %s", typ,
				got[0].Timestamp, row.Ending.Dated)
		}
	}
	turns, ops := served.recorded()
	if len(turns) != 3 || ops[1] != ops[2] {
		t.Fatalf("two closes charged the task as %v, want the one segment twice under one operation", ops)
	}
}

// A STOPPED TURN'S WAIT ON A PERSON IS COUNTED ON ONE CLOCK, its owner's: from the
// question to when that node decided the stop, and never to the instant the stop's
// records are dated at, which is the fleet's time and lies apart from it by all that
// node's clock is off.
//
// Mutation: count the wait to the records' instant → red on both.
func TestAStoppedWaitIsCountedOnTheNodesOwnClock(t *testing.T) {
	t.Parallel()
	for name, skew := range map[string]time.Duration{"a fast node": 20 * time.Minute, "a slow node": -20 * time.Minute} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, _ := spendingEngine(t)
			rig := rigRuns(t, e, halfwayPlay)
			parkOnRun(t, e)
			row := rig.row(t, "run-1")
			decided := time.Now().UTC()
			row.Status, row.ParkedAt, row.ClaimedAt = sandbox.StatusAwaiting, decided.Add(-10*time.Minute), time.Time{}
			row.AskedAt = decided.Add(-5 * time.Minute)
			row.Ending = &sandbox.RecordedEnding{ID: "ending-1", At: decided, Dated: decided.Add(-skew), Reclaim: true}
			row.Stop = &sandbox.RunStop{By: "jane", ByKind: "human", Collected: true}
			if _, err := e.closeStoppedTurn(t.Context(), row, sandbox.RunCalls{}); err != nil {
				t.Fatalf("closeStoppedTurn: %v", err)
			}

			got := recordsOf(e.backends.Queue.(*memory.Queue), "run-1")
			last := got.ends[len(got.ends)-1]
			want := types.TurnPark{Since: row.ParkedAt, PersonFrom: row.AskedAt, PersonTo: decided}
			if park := last.Data.(*types.TurnCompleted).Park; park == nil || *park != want {
				t.Errorf("the stop counts the park as %+v, want %+v", park, want)
			}
			if !last.Timestamp.Equal(row.Ending.Dated) {
				t.Errorf("the stop is dated %s, want %s", last.Timestamp, row.Ending.Dated)
			}
		})
	}
}

// A STOPPED TURN IS CHARGED TO THE ONE ITEM ITS RUN'S CALLS WROTE, as one that
// finished is, paying what every segment spent; and to none where its log could
// not be read, since a call no reader saw may have written another.
//
// Mutation: close the turn on the park's set alone, and the item is charged
// nothing; read an unread log as one that wrote nothing, and a turn that may
// have written two items is charged to the first.
func TestAStoppedTurnIsChargedToTheOneItemItsRunWrote(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		parked []types.WorkItem
		calls  func(t *testing.T) sandbox.RunCalls
		want   string
	}{
		"its calls wrote one item": {calls: func(t *testing.T) sandbox.RunCalls {
			return sandbox.RunCalls{Log: itemsLogged(t, workletTask)}
		}, want: workletTask.ID},
		"its log could not be read": {parked: []types.WorkItem{workletTask}, calls: func(*testing.T) sandbox.RunCalls {
			return sandbox.RunCalls{Unread: errors.New("the coordination store is electing a leader")}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, served := spendingEngine(t)
			rig := rigRuns(t, e, halfwayPlay)
			parkWoken(t, e, chatTrigger("D0ANA"))
			row := rig.row(t, "run-1")
			state, ok, err := execstate.Decode(row.ExecuteState)
			if err != nil || !ok {
				t.Fatalf("decode the suspension: ok=%v err=%v", ok, err)
			}
			state.Written = tc.parked
			if row.ExecuteState, err = execstate.Encode(state); err != nil {
				t.Fatal(err)
			}
			row.Ending = &sandbox.RecordedEnding{ID: "ending-1", At: time.Now().UTC(), Dated: time.Now().UTC(), Reclaim: true}
			row.Stop = &sandbox.RunStop{By: "jane", ByKind: "human", Collected: true, InputTokens: 4000, OutputTokens: 600}
			if _, err := e.closeStoppedTurn(t.Context(), row, tc.calls(t)); err != nil {
				t.Fatalf("closeStoppedTurn: %v", err)
			}
			turns, _ := served.recorded()
			if tc.want == "" {
				if len(turns) != 0 {
					t.Fatalf("the close charged %+v, want no item", turns)
				}
				return
			}
			if len(turns) != 1 || turns[0].Task != tc.want || turns[0].Outcome != segmentStopped ||
				turns[0].Spend.Turns != 1 || turns[0].Spend.Input < 4000 {
				t.Fatalf("the close charged %+v, want one stopped segment on %s paying the whole turn", turns, tc.want)
			}
		})
	}
}

// parkStopsFirst is a run store whose park lets a person's stop land first —
// the window between a launch and its park, which a stop reaches whenever the
// pause lands while the turn is unwinding.
type parkStopsFirst struct {
	sandbox.PendingStore

	mu sync.Mutex
	// before runs once, at the first park, before the park is written.
	before func()
	done   bool
}

func (s *parkStopsFirst) MarkSuspended(ctx context.Context, turnID string, sus sandbox.Suspension) (bool, error) {
	s.mu.Lock()
	before, done := s.before, s.done
	s.done = true
	s.mu.Unlock()
	if before != nil && !done {
		before()
	}
	return s.PendingStore.MarkSuspended(ctx, turnID, sus)
}

// A LAUNCH A PERSON STOPPED BEFORE ITS TURN COULD PARK CLOSES ITS OWN TURN AS
// STOPPED — not as a suspension that failed, and not as a loss — and its park
// record comes first, so the turn's end is the newer of the two on every reader
// that takes the newest.
func TestALaunchStoppedBeforeItsParkClosesItsOwnTurnAsStopped(t *testing.T) {
	t.Parallel()
	e, served := spendingEngine(t)
	q := e.backends.Queue.(*memory.Queue)
	store := &parkStopsFirst{PendingStore: sandbox.NewCoordStore(e.backends.Fleet, e.FleetTime)}
	rigRunsOn(t, e, store, halfwayPlay)
	parkedFirst := false
	store.before = func() {
		// THE PARK RECORD IS OUT BEFORE THE PARK IS WRITTEN: what can end
		// the parked turn is only possible from the write on.
		for _, ev := range recordsOf(q, "run-1").completions {
			if ev.Data.(*types.AgentTurnCompleted).Suspended {
				parkedFirst = true
			}
		}
		pause := janeStops()
		e.applySeatPause(t.Context(), coord.SeatPauseUpdate{Seat: pause.Seat, Pause: &pause})
	}

	res, err := e.runTurn(t.Context(), Request{
		Handle: "swe", WorkKey: "wk-1", RunID: "run-1", WorkSince: time.Now().UTC(),
		Events: []*events.Event{taskWake("task-9", "ENG-9")},
	})

	if !turn.Stopped(err) || res.Suspended {
		t.Fatalf("runTurn = suspended %v, %v; want the turn stopped", res.Suspended, err)
	}
	if !parkedFirst {
		t.Fatal("the turn's park was published after its park was written, so a stop that " +
			"landed in between is older than the park it closes")
	}
	stopFinished(t, e, "run-1")
	closedAsStopped(t, q, "run-1")
	// AND THE TASK SAYS SO: the close is a segment of its own, never one
	// the tracker's ledger collapses into the park.
	turns, ops := served.recorded()
	if len(turns) != 2 || ops[0] == ops[1] || turns[1].Outcome != segmentStopped || turns[1].Spend.Turns != 0 {
		t.Fatalf("the task was charged %+v under %v; want the park and a stopped close of its own "+
			"counting no second turn", turns, ops)
	}
	// CHARGED ONCE: the park paid for the segment, and the close, which ran
	// nothing, pays none of it again (closeStoppedAtPark).
	if spent := turns[1].Spend; spent.Tokens() != 0 || spent.WallMs != 0 || spent.Rounds != 0 {
		t.Fatalf("the stopped close charged %+v; the park already paid for the segment", spent)
	}
}

// stopsAsItsParkIsRefused is a run store that takes no park, and has a person's stop land as its
// refusal is settled: once the run was read for a stop, and before it is read to be ended.
type stopsAsItsParkIsRefused struct {
	sandbox.PendingStore
	refused atomic.Bool
	stop    func()
}

func (s *stopsAsItsParkIsRefused) MarkSuspended(context.Context, string, sandbox.Suspension) (bool, error) {
	s.refused.Store(true)
	return false, sandbox.ErrStateTooLarge
}

func (s *stopsAsItsParkIsRefused) Get(ctx context.Context, turnID string) (sandbox.PendingRun, bool, error) {
	run, found, err := s.PendingStore.Get(ctx, turnID)
	if s.refused.CompareAndSwap(true, false) {
		s.stop()
	}
	return run, found, err
}

// A STOP THAT LANDS WHILE A REFUSED PARK IS SETTLED ENDS THE TURN AS STOPPED TOO: it is the run's
// ending, and nobody but the parking frame closes a turn that never parked.
//
// Mutation: ask for a stop only before the run is ended, and the turn reads parked for good.
func TestAStopThatLandsAsARefusedParkIsSettledClosesTheTurn(t *testing.T) {
	t.Parallel()
	e, _ := spendingEngine(t)
	store := &stopsAsItsParkIsRefused{PendingStore: sandbox.NewCoordStore(e.backends.Fleet, e.FleetTime)}
	store.stop = func() {
		pause := janeStops()
		e.applySeatPause(t.Context(), coord.SeatPauseUpdate{Seat: pause.Seat, Pause: &pause})
	}
	rigRunsOn(t, e, store, halfwayPlay)
	res, err := e.runTurn(t.Context(), Request{
		Handle: "swe", WorkKey: "wk-1", RunID: "run-1", WorkSince: time.Now().UTC(),
		Events: []*events.Event{taskWake("task-9", "ENG-9")},
	})
	if !turn.Stopped(err) || res.Suspended {
		t.Fatalf("runTurn = suspended %v, %v; want the turn stopped", res.Suspended, err)
	}
	stopFinished(t, e, "run-1")
	closedAsStopped(t, e.backends.Queue.(*memory.Queue), "run-1")
}

// parkUnanswered is a run store that answers no park while silent is set.
type parkUnanswered struct {
	sandbox.PendingStore
	silent atomic.Bool
}

func (s *parkUnanswered) MarkSuspended(ctx context.Context, turnID string, sus sandbox.Suspension) (bool, error) {
	if s.silent.Load() {
		return false, coord.ErrUnavailable
	}
	return s.PendingStore.MarkSuspended(ctx, turnID, sus)
}

// parksUnanswered runs a turn to a park the store does not answer.
func parksUnanswered(t *testing.T) (*Engine, *parkUnanswered) {
	t.Helper()
	e, _ := spendingEngine(t)
	store := &parkUnanswered{PendingStore: sandbox.NewCoordStore(e.backends.Fleet, e.FleetTime)}
	store.silent.Store(true)
	rigRunsOn(t, e, store, halfwayPlay)
	res, err := e.runTurn(t.Context(), Request{
		Handle: "swe", WorkKey: "wk-1", RunID: "run-1", WorkSince: time.Now().UTC(),
		Events: []*events.Event{taskWake("task-9", "ENG-9")},
	})
	if err != nil || !res.Suspended {
		t.Fatalf("runTurn = suspended %v, %v; want the turn parked, its park kept", res.Suspended, err)
	}
	if run, found, err := store.Get(t.Context(), "run-1"); err != nil || !found || run.Status != sandbox.StatusLaunching {
		t.Fatalf("the premise: the run is %+v (found %v, %v), want it launching", run, found, err)
	}
	return e, store
}

// A TURN THAT PARKS WHILE THE STORE IS SILENT GOES ON ONCE IT ANSWERS: its run
// opens to the poll with the turn's state, and is no loss.
//
// Mutation: settle the run at the first refused park, and it is announced lost.
func TestATurnParkedOverASilentStoreOpensItsRunOnceItAnswers(t *testing.T) {
	t.Parallel()
	e, store := parksUnanswered(t)
	store.silent.Store(false)
	eventually(t, "the park to land", func() bool {
		run, found, err := store.Get(t.Context(), "run-1")
		return err == nil && found && run.Status == sandbox.StatusRunning && len(run.ExecuteState) > 0
	})
	if lost := recordsOf(e.backends.Queue.(*memory.Queue), "run-1").runLosses; len(lost) != 0 {
		t.Fatalf("the run was announced lost %d times over a store silent for one write", len(lost))
	}
}

// A SEAT LET GO TAKES ITS OWED PARK WITH IT, landed: the node writes it once more
// before the seat's next holder can find the run launching.
//
// Mutation: let the seat go without asking, and the run stays launching.
func TestASeatLetGoLandsTheParkItStillOwes(t *testing.T) {
	t.Parallel()
	e, store := parksUnanswered(t)
	store.silent.Store(false)
	e.releaseSeat(t.Context(), placement.Seat{ID: seatOf("swe"), Handle: "swe"})
	if run, found, err := store.Get(t.Context(), "run-1"); err != nil || !found || run.Status != sandbox.StatusRunning {
		t.Fatalf("after the release the run is %q (found %v, %v), want it open to the poll", run.Status, found, err)
	}
}

// A STOP OF A TURN WHOSE PARK IS STILL OWED CLOSES IT AS STOPPED, and names who
// stopped it once: the turn's frame has ended, so the park's late answer does both.
//
// Mutation: tell nobody what a late park came to, and the turn reads parked for good.
func TestAStopClosesATurnWhoseParkIsOwed(t *testing.T) {
	t.Parallel()
	e, store := parksUnanswered(t)
	store.silent.Store(false)
	pause := janeStops()
	e.applySeatPause(t.Context(), coord.SeatPauseUpdate{Seat: pause.Seat, Pause: &pause})
	stopFinished(t, e, "run-1")
	q := e.backends.Queue.(*memory.Queue)
	eventually(t, "the turn's stop to be on the record", func() bool {
		return len(recordsOf(q, "run-1").stops) > 0
	})
	if got := closedAsStopped(t, q, "run-1"); len(got.stops) != 1 {
		t.Fatalf("the turn's stop was recorded %d times, want once", len(got.stops))
	}
}

// A SEAT TAKEN WHILE A PERSON'S STOP IS ON IT ENDS THE RUNS ITS LAST HOLDER LEFT
// RUNNING, before its mailbox opens: the stop was the seat's, and a run the new
// holder recovered would otherwise go on to its end.
func TestASeatAcquiredUnderAStopEndsTheRunsItsLastHolderLeft(t *testing.T) {
	t.Parallel()
	e, _ := spendingEngine(t)
	q := e.backends.Queue.(*memory.Queue)
	rig := rigRuns(t, e, halfwayPlay)
	parkOnRun(t, e)
	rig.row(t, "run-1")
	// THE PAUSE IS ON THE SEAT AS THIS NODE TAKES IT: in its copy, with no
	// watch delivery left to act on it.
	pause := janeStops()
	e.pauses.mu.Lock()
	e.pauses.pauses = map[uuid.UUID]coord.SeatPause{pause.Seat: pause}
	e.pauses.known = true
	e.pauses.mu.Unlock()
	e.markSandboxSeat("swe", false)

	if err := e.prepareSeatSandbox(t.Context(), e.sandbox.Load(),
		placement.Seat{Handle: "swe", ID: pause.Seat}, 7, "node-b:1"); err != nil {
		t.Fatalf("prepareSeatSandbox: %v", err)
	}

	stopFinished(t, e, "run-1")
	closedAsStopped(t, q, "run-1")
}

// A COMPLETE READ OF THE PAUSES ENDS THE RUNS A STOP ASKED FOR, which is the only
// word a node whose watch was down while the pause landed ever gets of it.
func TestACompleteReadOfThePausesEndsTheRunsAStopAskedFor(t *testing.T) {
	t.Parallel()
	e, _ := spendingEngine(t)
	q := e.backends.Queue.(*memory.Queue)
	rigRuns(t, e, halfwayPlay)
	parkOnRun(t, e)
	pause := janeStops()

	e.adoptSeatPauses(t.Context(), map[uuid.UUID]coord.SeatPause{pause.Seat: pause})

	stopFinished(t, e, "run-1")
	closedAsStopped(t, q, "run-1")
}

// A PAUSE THAT DOES NOT ASK TO STOP LEAVES THE RUN RUNNING: it holds the seat's
// new work, and the run in flight is the work the person let finish.
func TestAPauseWithoutAStopLeavesTheRunRunning(t *testing.T) {
	t.Parallel()
	e, _ := spendingEngine(t)
	q := e.backends.Queue.(*memory.Queue)
	rig := rigRuns(t, e, halfwayPlay)
	parkOnRun(t, e)
	pause := janeStops()
	pause.StopRunning = false

	e.applySeatPause(t.Context(), coord.SeatPauseUpdate{Seat: pause.Seat, Pause: &pause})

	if row := rig.row(t, "run-1"); row.Status != sandbox.StatusRunning || row.Ending != nil {
		t.Fatalf("a pause without a stop moved the run to %s (ending %+v)", row.Status, row.Ending)
	}
	if got := recordsOf(q, "run-1"); len(got.runStops) != 0 {
		t.Fatal("a pause without a stop announced the run stopped")
	}
}

// attachStopsFirst is a run store whose box attach lets a person's stop land
// first — a stop that reaches the seat while its executor's launch is between
// its row and its job.
type attachStopsFirst struct {
	sandbox.PendingStore

	mu     sync.Mutex
	before func()
	done   bool
}

func (s *attachStopsFirst) AttachSandbox(ctx context.Context, turnID string, box sandbox.BoxRef,
	fence sandbox.Fence) error {
	s.mu.Lock()
	before, done := s.before, s.done
	s.done = true
	s.mu.Unlock()
	if before != nil && !done {
		before()
	}
	return s.PendingStore.AttachSandbox(ctx, turnID, box, fence)
}

// A LAUNCH A STOP ENDED UNDER IT IS THE STOP: the turn reads the person's stop,
// not a launch that broke, and no job is left running in a box.
func TestALaunchAStopEndedMidwayIsReportedAsTheStop(t *testing.T) {
	t.Parallel()
	e, _ := spendingEngine(t)
	q := e.backends.Queue.(*memory.Queue)
	store := &attachStopsFirst{PendingStore: sandbox.NewCoordStore(e.backends.Fleet, e.FleetTime)}
	rig := rigRunsOn(t, e, store, halfwayPlay)
	store.before = func() {
		pause := janeStops()
		e.applySeatPause(t.Context(), coord.SeatPauseUpdate{Seat: pause.Seat, Pause: &pause})
	}

	_, err := e.runTurn(t.Context(), Request{
		Handle: "swe", WorkKey: "wk-1", RunID: "run-1", WorkSince: time.Now().UTC(),
		Events: []*events.Event{taskWake("task-9", "ENG-9")},
	})

	if !turn.Stopped(err) {
		t.Fatalf("runTurn = %v, want the turn stopped by the person who stopped its launch", err)
	}
	if got := len(rig.started()); got != 0 {
		t.Fatalf("started %d jobs for a launch a person stopped", got)
	}
	if got := recordsOf(q, "run-1"); len(got.runLosses) != 0 {
		t.Fatal("a launch a person stopped was announced as a lost run")
	}
	completions := recordsOf(q, "run-1").completions
	if len(completions) == 0 {
		t.Fatal("the stopped turn published no completion")
	}
	if last := completions[len(completions)-1].Data.(*types.AgentTurnCompleted); !last.Stopped || last.Failed {
		t.Fatalf("the turn's completion is stopped=%v failed=%v, want stopped", last.Stopped, last.Failed)
	}
}

// A STOP THAT FINISHED BEFORE ITS TURN COULD PARK IS STILL THE TURN'S END ONCE
// THE SEAT IS RESUMED: the stop can delete the row, and the person lift the
// pause, before the turn unwinds to its park, so the frame asks the
// coordinator, which kept the stop's decision, never the row or the pause.
//
// Mutation: answer the refused park from the row and the pause alone, and the
// turn is never closed.
func TestALaunchStoppedBeforeItsParkIsClosedAsStoppedOnceTheSeatIsResumed(t *testing.T) {
	t.Parallel()
	e, _ := spendingEngine(t)
	q := e.backends.Queue.(*memory.Queue)
	store := &parkStopsFirst{PendingStore: sandbox.NewCoordStore(e.backends.Fleet, e.FleetTime)}
	rigRunsOn(t, e, store, halfwayPlay)
	store.before = func() {
		pause := janeStops()
		e.applySeatPause(t.Context(), coord.SeatPauseUpdate{Seat: pause.Seat, Pause: &pause})
		stopFinished(t, e, "run-1")
		e.applySeatPause(t.Context(), coord.SeatPauseUpdate{Seat: pause.Seat})
	}

	res, err := e.runTurn(t.Context(), Request{
		Handle: "swe", WorkKey: "wk-1", RunID: "run-1", WorkSince: time.Now().UTC(),
		Events: []*events.Event{taskWake("task-9", "ENG-9")},
	})

	if _, found, _ := e.sandbox.Load().pending.Get(t.Context(), "run-1"); found {
		t.Fatal("the stop did not finish before the park, so this case raced nothing")
	}
	if !turn.Stopped(err) || res.Suspended {
		t.Fatalf("runTurn = suspended %v, %v; want the turn stopped", res.Suspended, err)
	}
	if pause, ok := stopOf(err); !ok || pause.By != "jane" || pause.OperatorID != "pat:jane-token" {
		t.Fatalf("the turn's stop names %+v, want Jane's", pause)
	}
	closedAsStopped(t, q, "run-1")
}

// A LAUNCH A STOP ENDED UNDER IT IS THE STOP ONCE THE SEAT IS RESUMED TOO: the
// turn reads the decision the coordinator kept for it, never the pause, which
// the person may have lifted before the launch unwound.
//
// Mutation: ask the seat's fence rather than the coordinator, and the turn
// fails rather than stops.
func TestALaunchAStopEndedMidwayIsTheStopOnceTheSeatIsResumed(t *testing.T) {
	t.Parallel()
	e, _ := spendingEngine(t)
	store := &attachStopsFirst{PendingStore: sandbox.NewCoordStore(e.backends.Fleet, e.FleetTime)}
	rigRunsOn(t, e, store, halfwayPlay)
	store.before = func() {
		pause := janeStops()
		e.applySeatPause(t.Context(), coord.SeatPauseUpdate{Seat: pause.Seat, Pause: &pause})
		e.applySeatPause(t.Context(), coord.SeatPauseUpdate{Seat: pause.Seat})
	}

	_, err := e.runTurn(t.Context(), Request{
		Handle: "swe", WorkKey: "wk-1", RunID: "run-1", WorkSince: time.Now().UTC(),
		Events: []*events.Event{taskWake("task-9", "ENG-9")},
	})

	if pause, ok := stopOf(err); !turn.Stopped(err) || !ok || pause.By != "jane" {
		t.Fatalf("runTurn = %v, want the turn stopped by Jane, who stopped its launch", err)
	}
	if _, kept := e.sandbox.Load().coordinator.LaunchStopped("run-1"); kept {
		t.Fatal("the launch's stop was left for nobody to take")
	}
}
