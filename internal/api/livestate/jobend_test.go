package livestate_test

import (
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api/livestate"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/queue"
)

// jobOver is tn-1 parked on a launch whose job ended, its run not yet
// collected: its only launch l-1, or, resumed, l-2 after l-1's own result
// resumed it.
func jobOver(t *testing.T, s *livestate.LiveState, resumed bool) {
	t.Helper()
	park := func(launch string) {
		s.Apply(env("executor_launched", turnPayload("tn-1", map[string]any{"launch_id": launch}), id("x"+launch)))
		s.Apply(env("agent_turn_completed", turnPayload("tn-1", map[string]any{"suspended": true}), id("c"+launch)))
		s.Apply(env("executor_finished", turnPayload("tn-1", map[string]any{"launch_id": launch}), id("f"+launch)))
	}
	s.Apply(env("agent_turn_started", turnPayload("tn-1", nil), id("s1")))
	park("l-1")
	if resumed {
		s.Apply(env("agent_turn_started", turnPayload("tn-1", map[string]any{"resumed": true}), id("s2")))
		park("l-2")
	}
	if turn := soleTurn(t, overlayOf(t, s, "Lead").Turns); turn == nil || turn.Stage != livestate.StageParked {
		t.Fatalf("the control: turn = %+v, want tn-1 parked", turn)
	}
	if runs := s.ActiveExecutors(); len(runs) != 0 {
		t.Fatalf("the control: runs = %+v, want none once the job ended", runs)
	}
}

// A RUN LOST OR STOPPED AFTER ITS JOB'S END IS SHOWN, once: its box could not
// be read back, or a person stopped it before its turn resumed. That says
// something new of the run, so the feed lists it, and a loss ends the turn that
// waited, its first launch or a later one, though none is on the panel by then.
//
// Mutation: know a repeat by its launch alone, and neither reaches the feed;
// forget the launch whose job ended, and a later launch's loss leaves its turn
// parked; read any launch's loss as the turn's, and an earlier one's ends it.
func TestARunLostOrStoppedAfterItsJobsEndIsShown(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		ending  string
		launch  string
		resumed bool
	}{
		"its first launch lost":    {ending: "executor_failed", launch: "l-1"},
		"a later launch lost":      {ending: "executor_failed", launch: "l-2", resumed: true},
		"its first launch stopped": {ending: "executor_stopped", launch: "l-1"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := livestate.New()
			jobOver(t, s, tc.resumed)
			lost := tc.ending == "executor_failed"
			if tc.resumed {
				s.Apply(env("executor_failed", turnPayload("tn-1", map[string]any{"launch_id": "l-1"}), id("late")))
				if turn := soleTurn(t, overlayOf(t, s, "Lead").Turns); turn == nil {
					t.Fatal("the loss of a launch the turn left ended the turn")
				}
			}
			listed := len(s.RecentEvents(0))

			ending := turnPayload("tn-1", map[string]any{
				"launch_id": tc.launch, "reason": types.ExecutorFailureCollect,
			})
			change := s.Apply(env(tc.ending, ending, id("end")))
			rows := s.RecentEvents(0)
			if len(rows) != listed+1 || rows[0].ID != "end" || rows[0].Failed != lost || !change.Events {
				t.Fatalf("the feed holds %d rows, its newest %+v; want the run's ending listed after %d",
					len(rows), rows[0], listed)
			}
			o := overlayOf(t, s, "Lead")
			if turn := soleTurn(t, o.Turns); (turn == nil) != lost {
				t.Errorf("turn = %+v, its run lost %v; want a loss alone to end it", turn, lost)
			}
			if lost && (o.LastTurn == nil || o.LastTurn.Outcome != livestate.OutcomeFailed) {
				t.Errorf("last turn = %+v, want tn-1 failed", o.LastTurn)
			}

			for _, again := range []string{tc.ending, "executor_finished"} {
				if change := s.Apply(env(again, ending, id("again"))); change.Events || change.Executors {
					t.Errorf("%s after it moved %+v, want nothing", again, change)
				}
			}
			if got := len(s.RecentEvents(0)); got != listed+1 {
				t.Errorf("the feed holds %d rows after the repeats, want %d", got, listed+1)
			}
		})
	}
}

// A TURN THAT RESUMED HAS LEFT THE LAUNCH IT RESUMED FROM, so a loss of that
// launch, arriving late, says nothing of the segment running now: not once its
// harness's own passes ended either, which they do after the turn went on. Nor
// does a loss that names no launch.
//
// Mutations, each red: keep the launch whose job ended past the turn's resume;
// note it as its passes end; take a loss that names none for the launch of a
// turn that has none.
func TestAResumedTurnIsNotFailedByTheLaunchItResumedFrom(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		passes bool
		lost   string
	}{
		"its job over before the turn resumed": {lost: "l-1"},
		"its passes over since":                {passes: true, lost: "l-1"},
		"a loss that names no launch":          {},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := livestate.New()
			launch := map[string]any{"launch_id": "l-1"}
			s.Apply(env("agent_turn_started", turnPayload("tn-1", nil), id("s1")))
			s.Apply(env("executor_launched", turnPayload("tn-1", launch), id("x1")))
			s.Apply(env("agent_turn_completed", turnPayload("tn-1", map[string]any{"suspended": true}), id("c1")))
			s.Apply(env("executor_finished", turnPayload("tn-1", with(launch, map[string]any{"finishing": tc.passes})),
				id("f1")))
			s.Apply(env("agent_turn_started", turnPayload("tn-1", map[string]any{"resumed": true}), id("s2")))
			if tc.passes {
				s.Apply(env("executor_passes_over", turnPayload("tn-1", launch), id("p1")))
			}
			if runs := s.ActiveExecutors(); len(runs) != 0 {
				t.Fatalf("the control: runs = %+v, want none once the launch is over", runs)
			}

			s.Apply(env("executor_failed", turnPayload("tn-1", map[string]any{"launch_id": tc.lost}), id("late")))
			s.Apply(env("agent_turn_completed", turnPayload("tn-1", nil), id("c2")))
			if last := overlayOf(t, s, "Lead").LastTurn; last == nil || last.Outcome != livestate.OutcomeCompleted {
				t.Errorf("last turn = %+v, want tn-1 completed: the loss was of no launch it is on", last)
			}
		})
	}
}

// A LOST RUN STAYS OFF THE PANEL FOR ITS OWN LOSS'S TIME, not its job's end's:
// a record read before it caught up does not put it back.
//
// Mutation: ask the reconcile for the job's end alone, and the lost run is
// drawn as running again.
func TestALostRunIsKeptOffThePanelFromItsLoss(t *testing.T) {
	t.Parallel()
	const lease = 40 * time.Second
	now := fixtureNow
	s := livestate.New(livestate.WithClock(func() time.Time { return now }), livestate.WithLeaseTTL(lease))
	jobOver(t, s, false)
	now = fixtureNow.Add(lease + queue.EventRepeatWindow)
	s.Apply(env("executor_failed", turnPayload("tn-1", map[string]any{"launch_id": "l-1"}), id("end")))
	now = now.Add(time.Second)
	s.ReconcileExecutors([]livestate.ExecutorRecord{record("tn-1", livestate.ExecutorRunning, "l-1")}, now)
	if runs := s.ActiveExecutors(); len(runs) != 0 {
		t.Errorf("runs = %+v, want the lost run kept off the panel", runs)
	}
}

// A JOB GIVEN UP WITH ITS BOX OUT OF REACH STAYS WHERE IT WAS: it may still be
// at work, and its record says running. The feed lists it, its seat works on,
// the panel and its turn stay as they were, and nothing marks it as ended: its
// real end is the one that takes it off.
//
// Mutation: read it as the job's end, and a run at work is off the panel, its
// seat idle, for as long as an ending is remembered.
func TestAJobGivenUpUnreachedStaysInTheLiveSet(t *testing.T) {
	t.Parallel()
	s := sandboxState(t)
	s.SetPlacement(map[string]bool{"Lead": true})
	run := func(over map[string]any) map[string]any {
		return turnPayload("tn-1", with(map[string]any{"launch_id": "l-1"}, over))
	}
	s.Apply(env("agent_turn_started", turnPayload("tn-1", nil), id("s1")))
	s.Apply(env("executor_launched", run(nil), id("x1")))
	s.Apply(env("agent_turn_completed", turnPayload("tn-1", map[string]any{"suspended": true}), id("c1")))
	before := overlayOf(t, s, "Lead").Activity

	change := s.Apply(env("executor_finished", run(map[string]any{"unreached": true}), id("e1")))
	if change.Executors || len(change.Agents) != 0 || !change.Events {
		t.Errorf("it moved %+v, want its feed row alone", change)
	}
	if rows := s.RecentEvents(1); len(rows) != 1 || rows[0].ID != "e1" {
		t.Errorf("the feed's newest is %+v, want it listed", rows)
	}
	if after := overlayOf(t, s, "Lead").Activity; after != before || after != livestate.ActivityWorking {
		t.Errorf("the seat went from %q to %q, want it working on", before, after)
	}
	atWork := record("tn-1", livestate.ExecutorRunning, "l-1")
	atWork.Entry.LaunchID = "l-1"
	s.ReconcileExecutors([]livestate.ExecutorRecord{atWork}, fixtureNow.Add(time.Second))
	if runs := s.ActiveExecutors(); len(runs) != 1 {
		t.Fatalf("runs = %+v, want the run its record says is running", runs)
	}

	if change := s.Apply(env("executor_finished", run(nil), id("e2"))); !change.Events || !change.Executors {
		t.Errorf("its real end moved %+v, want it listed and the panel moved", change)
	}
	if runs := s.ActiveExecutors(); len(runs) != 0 {
		t.Errorf("runs = %+v, want none once the job ended", runs)
	}
}
