package sandbox

import (
	"context"
	"errors"
	"slices"
	"testing"
	"testing/synctest"

	"github.com/crewlet/crewlet/internal/events"
)

// errPollSilent is a box that does not say how its job is.
var errPollSilent = errors.New("exec: i/o timeout")

// collecting starts ev's collection and returns once its claim is won and it asks
// the job's box how the job is. The box answers state and err once the returned
// finish is called, which answers what the collection did.
func (r *coordRig) collecting(t *testing.T, ev *events.Event, state JobState, err error) (finish func() error) {
	t.Helper()
	asked, answer, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	r.runner.PollFunc = func(context.Context, Sandbox) (JobState, error) {
		close(asked)
		<-answer
		return state, err
	}
	ctx := delivery(t.Context(), ev)
	go func() { done <- r.coordinator.OnEvent(ctx, ev) }()
	select {
	case <-asked:
	case got := <-done:
		t.Fatalf("the completion answered %v before its job was asked for", got)
	}
	return func() error {
		r.runner.PollFunc = nil
		close(answer)
		return <-done
	}
}

// aGivenUpJob is a rig whose seat's one run, t1, works in a box that was given up
// out of reach and answers again, with the completion that gave it up.
func aGivenUpJob(t *testing.T) (*coordRig, *events.Event) {
	t.Helper()
	rig := newCoordRig(t)
	watchStops(rig)
	silent := rig.silencer()
	rig.launch("t1")
	ev, completion := rig.givenUp(t, silent)
	if !completion.Unreached {
		t.Fatal("the control: the job was not given up unreached")
	}
	silent.Store(false)
	return rig, ev
}

// stoppedAtWork fails unless t1 was stopped at work by [stopper]: ended as a stop
// once, its box reclaimed and its turn never resumed.
func (r *coordRig) stoppedAtWork(t *testing.T, box string) {
	t.Helper()
	r.fireRetries()
	if !r.gone("t1") {
		row := r.get("t1")
		t.Fatalf("the run is %s with the ending %+v, want its job stopped", row.Status, row.Ending)
	}
	if !slices.Contains(r.provider.KilledIDs(), box) {
		t.Errorf("the boxes killed are %v, want the stopped job's %s", r.provider.KilledIDs(), box)
	}
	if stops := r.stopAnnouncements(); len(stops) != 1 || stops[0].stopped.StoppedBy != stopper.By {
		t.Errorf("the stops announced are %+v, want one, by %s", stops, stopper.By)
	}
	if resumed := r.resumer.calls(); len(resumed) != 0 {
		t.Errorf("the stopped job's turn was resumed %d times", len(resumed))
	}
}

// aStopMeets runs a function of its case's once, as a stop lists the seat's runs
// or as it decides one.
type aStopMeets struct {
	PendingStore
	listing, deciding func()
}

func (s *aStopMeets) ListActiveForSeat(ctx context.Context, handle string) ([]PendingRun, error) {
	if meet := s.listing; meet != nil {
		s.listing = nil
		meet()
	}
	return s.PendingStore.ListActiveForSeat(ctx, handle)
}

func (s *aStopMeets) DecideEnding(ctx context.Context, turnID string, d Decision) (PendingRun, bool, error) {
	if meet := s.deciding; meet != nil {
		s.deciding = nil
		meet()
	}
	return s.PendingStore.DecideEnding(ctx, turnID, d)
}

// A STOP IS NOT LOST ON A JOB WHOSE CLAIM GOES BACK. A stop leaves a claimed
// completion to its turn, and a job given up out of reach may have none: its
// collection fails or finds it at work, and it goes back to its waiter. The stop
// is made then, wherever in the claim it landed.
//
// Mutations, each red: make no stop as a claim goes back; count a stop as made
// from its start, and one the claim began during is lost.
func TestAStopThatLandsDuringAGivenUpJobsCollectionStopsIt(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		poll error // what the box answers, asked of the job
		// land has the stop land, and starts the collection.
		land func(t *testing.T, rig *coordRig, collect func() func() error) (finish func() error)
	}{
		"in a collection that fails":              {poll: errPollSilent, land: stopsMidway},
		"in the collection that finds it at work": {land: stopsMidway},
		"listing the seat's runs as the claim is won": {
			land: func(t *testing.T, rig *coordRig, collect func() func() error) (finish func() error) {
				rig.coordinator.pending = &aStopMeets{PendingStore: rig.pending, listing: func() { finish = collect() }}
				rig.stop(t)
				return finish
			}},
		"deciding the run's stop as the claim is won": {
			land: func(t *testing.T, rig *coordRig, collect func() func() error) (finish func() error) {
				rig.coordinator.pending = &aStopMeets{PendingStore: rig.pending, deciding: func() { finish = collect() }}
				rig.stop(t)
				return finish
			}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig, ev := aGivenUpJob(t)
			box := rig.get("t1").SandboxID
			finish := tc.land(t, rig, func() func() error { return rig.collecting(t, ev, JobRunning, tc.poll) })
			if row := rig.get("t1"); row.Status != StatusResumed || row.Ending != nil {
				t.Fatalf("the control: the run is %s with the ending %+v as the stop is through, want it claimed",
					row.Status, row.Ending)
			}
			if err := finish(); (err != nil) != (tc.poll != nil) {
				t.Fatalf("the collection answered %v", err)
			}
			rig.stoppedAtWork(t, box)
		})
	}
}

// stopsMidway has the stop land once the claim is out.
func stopsMidway(t *testing.T, rig *coordRig, collect func() func() error) func() error {
	finish := collect()
	rig.stop(t)
	return finish
}

// NOR WHERE THE CLAIM GOES BACK LATER, the store having answered nothing to its
// hand-back: the stop is made as the hand-back lands, whether it came during the
// collection or while the hand-back was owed. A claim of the job won just before
// that stop is decided hands it on.
//
// Mutations, each red: ask for no stop at an owed hand-back; let the attempt go
// before the stop is decided, or count a new one's stops from its own start.
func TestAStopIsMadeAsAnOwedHandBackLands(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ whileOwed, claimedAgain bool }{
		"it landed during the collection":                 {},
		"it landed while the hand-back was owed":          {whileOwed: true},
		"the job is claimed again as the stop is decided": {claimedAgain: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig, ev := aGivenUpJob(t)
			box := rig.get("t1").SandboxID
			store := &unansweredRelease{silentStore: &silentStore{PendingStore: rig.pending}}
			store.silence("ReleaseClaim")
			meets := &aStopMeets{PendingStore: store}
			rig.coordinator.pending = meets

			finish := rig.collecting(t, ev, JobRunning, nil)
			if !tc.whileOwed {
				rig.stop(t)
			}
			if err := finish(); err != nil {
				t.Fatalf("the collection that found the job at work answered %v", err)
			}
			if tc.whileOwed {
				rig.stop(t)
			}
			if row := rig.get("t1"); row.Status != StatusResumed || row.Ending != nil {
				t.Fatalf("the control: the run is %s with the ending %+v, want its claim's hand-back owed",
					row.Status, row.Ending)
			}

			var again func() error
			if tc.claimedAgain {
				meets.deciding = func() { again = rig.collecting(t, ev, JobRunning, nil) }
			}
			store.answer()
			rig.fireRetries()
			if tc.claimedAgain {
				if row := rig.get("t1"); row.Status != StatusResumed || row.Ending != nil {
					t.Fatalf("the control: the run is %s with the ending %+v, want it claimed again",
						row.Status, row.Ending)
				}
				if err := again(); err != nil {
					t.Fatalf("the second collection answered %v", err)
				}
			}
			rig.stoppedAtWork(t, box)
		})
	}
}

// ATTEMPTS LIVE TOGETHER COUNT THE SEAT'S STOPS FROM THE EARLIEST: a completion
// refused as an owed hand-back lands is one of them for that instant, and a claim
// after it would otherwise count from its start and lose the stop handed on.
//
// Mutation: let the first attempt's count stand, and it goes red.
func TestAttemptsLiveTogetherCountStopsFromTheEarliest(t *testing.T) {
	t.Parallel()
	c := newCoordRig(t).coordinator
	c.stopBegins("swe", stopper)()
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, err := c.claimGateLocked("swe", "t1"); err != nil {
		t.Fatal(err)
	}
	if got := c.live["t1"].stops; got != 1 {
		t.Fatalf("the control: an attempt after one stop counts from %d, want 1", got)
	}
	c.attemptLocked("swe", "t1", 0)
	if got := c.live["t1"].stops; got != 0 {
		t.Errorf("attempts live together count from %d, want the earliest's 0", got)
	}
}

// A HAND-BACK MAKES NO STOP BUT THE ONE ITS CLAIM HID ITS RUN FROM: not one made
// whole before the claim began, which may be older than the job; not of a job
// that is over, whose turn hears it; and not once the seat has left the node.
//
// Mutations, each red: count the stops from none; ask whatever became of the job;
// stop it with no lease on its seat.
func TestAHandBackMakesNoStopThatIsNotItsRuns(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		before, over, left bool
	}{
		"the stop came before the claim": {before: true},
		"the job is over":                {over: true},
		"its seat left the node":         {left: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newCoordRig(t)
			watchStops(rig)
			silent := rig.silencer()
			if tc.before {
				rig.stop(t)
			}
			rig.launch("t1")
			var ev *events.Event
			if tc.over {
				_, ev = rig.completion("t1")
			} else {
				ev, _ = rig.givenUp(t, silent)
				silent.Store(false)
			}

			if tc.over {
				rig.runner.Finish(Result{Success: true})
				land := func() { rig.stop(t) }
				rig.runner.CollectFunc = func(context.Context) error {
					land()
					return errPollSilent
				}
				if err := rig.coordinator.OnEvent(delivery(t.Context(), ev), ev); err == nil {
					t.Fatal("the control: the collection did not fail")
				}
			} else {
				finish := rig.collecting(t, ev, JobRunning, nil)
				if tc.left {
					rig.stop(t)
					rig.coordinator.lease = notLeased
				}
				if err := finish(); err != nil {
					t.Fatalf("the collection that found the job at work answered %v", err)
				}
			}
			rig.fireRetries()
			if row := rig.get("t1"); row.Status != StatusRunning || row.Ending != nil {
				t.Errorf("the run is %s with the ending %+v, want it running and nothing decided", row.Status, row.Ending)
			}
			if stops := rig.stopAnnouncements(); len(stops) != 0 {
				t.Errorf("a stop was announced: %+v", stops)
			}
		})
	}
}

// NOR WHERE THE NODE HOLDING THE CLAIM IS GONE before it hands it back: the run
// still reads as claimed, so the seat's next holder ends it, its box reclaimed,
// and the lost node's hand-back, landing late, puts nothing back to work.
//
// Mutation: have recovery leave a dead claim be, and the job a person stopped
// works on.
func TestAStoppedJobIsEndedWhereItsClaimsNodeIsGone(t *testing.T) {
	t.Parallel()
	rig, _ := aGivenUpJob(t)
	run := rig.get("t1")
	if _, won, err := rig.pending.ClaimForResume(t.Context(), "t1", CompletionTail(run.LaunchID), rigLease); err != nil || !won {
		t.Fatalf("ClaimForResume = %v, %v", won, err)
	}
	rig.stop(t)
	if row := rig.get("t1"); row.Status != StatusResumed || row.Ending != nil {
		t.Fatalf("the control: the run is %s with the ending %+v, want the stop to leave it claimed",
			row.Status, row.Ending)
	}

	next := rig.peer(t)
	fence := Fence{Owner: "node-b:1", Epoch: rigLease.Epoch + 1}
	next.lease = leased(fence)
	if err := next.RecoverSeat(t.Context(), "swe", fence.Owner, fence.Epoch, rigInbox, nil); err != nil {
		t.Fatalf("RecoverSeat: %v", err)
	}
	if !rig.gone("t1") {
		t.Errorf("the run is %s, want it ended by the seat's next holder", rig.get("t1").Status)
	}
	if !slices.Contains(rig.provider.KilledIDs(), run.SandboxID) {
		t.Errorf("the boxes killed are %v, want the stopped job's %s", rig.provider.KilledIDs(), run.SandboxID)
	}
	back := Release{Launch: run.LaunchID, Fence: rigLease, To: StatusRunning}
	if landed, err := rig.pending.ReleaseClaim(t.Context(), "t1", back); err != nil || landed {
		t.Errorf("the lost node's late hand-back = %v, %v, want it refused", landed, err)
	}
}

// NOR WHERE MESSAGES WAIT FOR THE ROOM THE JOB HOLDS. The stop is made as the
// claim goes back, and the room of the job it ends calls the agent that waited for
// it. The stopped agent's own message stays on its inbox, held by its pause.
//
// Mutations, each red: make no stop as a claim goes back; call an agent that
// something else holds.
func TestAStopDuringACollectionGivesTheJobsRoomToTheMessageWaitingForIt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		rig, holds := lineRig(t, 8, map[string]SeatStart{"swe": {}, "qa": {}})
		rig.waiter.boxes = rig.coordinator
		watchStops(rig)
		silent := rig.silencer()
		run := holdsMemory(t, rig, rig.launch("t1"), 6)
		ev, _ := rig.givenUp(t, silent)
		silent.Store(false)
		rig.now = rig.now.Add(DefaultPollInterval)
		rig.tick()
		if held := rig.coordinator.boxBudget.Held(); held != memoryRoom(6) {
			t.Fatalf("the control: %+v is held for the job seen at work, want its 6", held)
		}
		for handle, wake := range map[string]string{"qa": "w1", "swe": "w2"} {
			if claim, _ := asksRoom(t, rig, handle, wake, 3); claim != nil {
				t.Fatalf("the control: %s was given room beside the job at work", handle)
			}
		}

		finish := rig.collecting(t, ev, JobRunning, nil)
		rig.line.changes("swe", SeatStart{Needs: hostRoom(3), Held: true})
		rig.stop(t)
		if got := calledSeats(holds); len(got) != 0 {
			t.Fatalf("%v called with the job's claim still out, want nobody", got)
		}
		if err := finish(); err != nil {
			t.Fatalf("the collection answered %v", err)
		}
		rig.stoppedAtWork(t, run.SandboxID)
		if got := calledSeats(holds); !slices.Equal(got, []string{"qa"}) {
			t.Errorf("%v called once the stopped job's room came back, want qa", got)
		}
		if held := rig.coordinator.boxBudget.Held(); held != (BoxRoom{}) {
			t.Errorf("%+v is held with the job stopped, want nothing", held)
		}
	})
}
