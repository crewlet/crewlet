package sandbox

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/executorkeep"
)

// writingPoll starts a poll's refresh of the box of the run it is handed, which
// writes until the answer is called: a renewal the box is slow to take.
func writingPoll(t *testing.T, rig *coordRig, m *Manager) func(run PendingRun) (finish func()) {
	t.Helper()
	letGo := make(chan struct{})
	waiter, err := NewWaiter(WaiterOptions{
		Fleet: fleetOf(func() time.Time { return rig.now }),
		Queue: rig.queue, Pending: rig.pending, Manager: rig.managers, Readings: nodeReadings(t, rig.managers),
		Refresh: func(context.Context, *Manager, PendingRun, Sandbox, RecordHanded) { <-letGo },
		Record:  rig.coordinator.RecordHanded,
		Hold:    rig.coordinator.HoldBox,
	})
	if err != nil {
		t.Fatalf("NewWaiter: %v", err)
	}
	return func(run PendingRun) func() {
		go waiter.refreshBox(t.Context(), m, run, rig.provider.Box(run.SandboxID))
		synctest.Wait()
		return func() { close(letGo) }
	}
}

// startsOnlyAfter launches and checks that no job starts until finish is called,
// and that one does then.
func startsOnlyAfter(t *testing.T, rig *coordRig, finish func(), launch func() error) {
	t.Helper()
	before := len(rig.runner.Started())
	done := make(chan error, 1)
	go func() { done <- launch() }()
	synctest.Wait()
	if n := len(rig.runner.Started()); n != before {
		t.Error("a job started in the box while a poll of the last one still wrote in it")
	}
	finish()
	if err := <-done; err != nil {
		t.Errorf("the launch once the poll returned: %v", err)
	}
	if n := len(rig.runner.Started()); n != before+1 {
		t.Errorf("%d jobs started once the poll returned, want one", n-before)
	}
}

// A LAUNCH WAITS FOR ITS BOX'S LAST POLL TO FINISH WRITING, in the turn's own
// box and in the one its conversation's last turn left: the clear before the
// job removes what a cut write left, so beside a poll's write it would take
// that write's, and an older token could land over the launch's own.
//
// Mutation: drop either launch's wait, or the poll's hold, and this goes red.
func TestALaunchWaitsForItsBoxsLastPollToFinishWriting(t *testing.T) {
	t.Parallel()
	t.Run("the turn's own box", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			rig := newCoordRig(t)
			rig.now = time.Now() // THE BUBBLE'S CLOCK, which dates the reply
			var run PendingRun
			poll := writingPoll(t, rig, rig.manager)
			askAndAnswer(t, rig, false, func(ctx context.Context, r PendingRun, asked *AskedRun) {
				run = r
				startsOnlyAfter(t, rig, poll(r), func() error {
					_, err := rig.coordinator.Launch(ctx, rig.manager, continuing(asked))
					return err
				})
			})
			if got := rig.get("t1").SandboxID; got != run.SandboxID {
				t.Errorf("the job ran in %s, want its turn's box %s", got, run.SandboxID)
			}
		})
	})
	t.Run("the box its last turn left", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			rig, logbook, _, _, _, m := keepingNode(t, 32<<30)
			run := leaveBox(t, rig, logbook, m)
			startsOnlyAfter(t, rig, writingPoll(t, rig, m)(run), func() error {
				launchBase(t, rig, m, logbook, "t3", logbook.endedTurn(t, "t2", "s-t2", "t2's"), nil)
				return nil
			})
			if got := rig.get("t3").SandboxID; got != run.SandboxID {
				t.Errorf("the job ran in %s, want the kept box %s", got, run.SandboxID)
			}
		})
	})
}

// leaveBox runs turn t2 to its settled end, its box kept, and answers its row.
func leaveBox(t *testing.T, rig *coordRig, logbook *conversationLog, m *Manager) PendingRun {
	t.Helper()
	launchBase(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-base", "b1's"), nil)
	run := rig.get("t2")
	if stamped, err := rig.pending.StampCapture(t.Context(), "t2",
		SessionCapture{LaunchSeq: run.LaunchSeq, CaptureSeq: 1, Launch: run.LaunchID,
			State: CaptureLanded, Final: true}); err != nil || !stamped {
		t.Fatalf("StampCapture = %v, %v", stamped, err)
	}
	run = rig.get("t2")
	if !rig.coordinator.settleNoted(t.Context(), run, nil) || !rig.gone("t2") {
		t.Fatal("the turn's settled ending did not finish")
	}
	return run
}

// slowTakes is a cell whose first take of a kept box is held until let go.
type slowTakes struct {
	*keepingProvider
	taken atomic.Int32
	letGo chan struct{}
}

func (p *slowTakes) TakeBox(ctx context.Context, kept KeptBox, spec Spec) (Sandbox, executorkeep.BoxOutcome, error) {
	if p.taken.Add(1) == 1 {
		<-p.letGo
	}
	return p.keepingProvider.TakeBox(ctx, kept, spec)
}

// A TURN LAUNCHED AGAIN ON ITS NODE WAITS FOR ITS CUT LAUNCH TO LEAVE THE BOX: a
// seat that left and came back while a launch was readying a kept box starts
// the turn again, and the record lets the same turn take the box twice. The cut
// launch, its lease passed on, runs nothing; the second starts only once that
// has let the box go.
//
// Mutation: take the box without waiting for its holder, or keep a launch's
// boxes held once it returned, and this goes red.
func TestATurnLaunchedAgainWaitsForItsCutLaunchToLeaveTheBox(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		slow := &slowTakes{letGo: make(chan struct{})}
		rig, logbook, _, _, _, m := keepingNodeOf(t, 32<<30, func(p *keepingProvider) Provider {
			slow.keepingProvider = p
			return slow
		})
		box := leaveBox(t, rig, logbook, m).SandboxID
		base := frozenReadOf(logbook, logbook.endedTurn(t, "t2", "s-t2", "t2's"))
		launch := func() <-chan error {
			req := continuingBase("t3", base)
			req.Session = runnerWrote(t, rig, req.Base, req.Turn.TurnID, nil)
			done := make(chan error, 1)
			// ON THE BUBBLE'S CLOCK, which moves only once every launch waits: a box
			// never let go outlasts it, whatever the launch did after.
			ctx, cancel := context.WithTimeout(t.Context(), time.Hour)
			go func() {
				defer cancel()
				_, err := rig.coordinator.Launch(ctx, m, req)
				if over := ctx.Err(); over != nil {
					err = fmt.Errorf("it waited for a box nobody let go: %w", errors.Join(over, err))
				}
				done <- err
			}()
			synctest.Wait()
			return done
		}
		before := len(rig.runner.Started())
		cut := launch()
		if err := rig.recoverSeat(t.Context(), "node-a/again", rigLease.Epoch+1); err != nil {
			t.Fatalf("RecoverSeat: %v", err)
		}
		// THE RECOVERY'S ENDING of the cut launch's row, its retry included,
		// before the turn makes its own.
		rig.fireRetries()
		if synctest.Wait(); !rig.gone("t3") {
			t.Fatalf("the cut launch's row is still there: %+v", rig.get("t3"))
		}
		again := launch()
		if n := slow.taken.Load(); n != 1 {
			t.Errorf("the box was taken %d times while the cut launch still had it, want once", n)
		}
		close(slow.letGo)
		if err := <-cut; err == nil {
			t.Error("the cut launch started its job, though its seat's lease had passed on")
		}
		if err := <-again; err != nil {
			t.Fatalf("the turn launched again: %v", err)
		}
		if n := len(rig.runner.Started()); n != before+1 {
			t.Errorf("%d jobs started, want the second launch's alone", n-before)
		}
		if got := rig.get("t3").SandboxID; rig.provider.Box(got) == nil || slices.Contains(rig.provider.KilledIDs(), got) {
			t.Errorf("the second launch's job runs in %s, a box that is gone (the kept one was %s)", got, box)
		}
	})
}

// A LAUNCH THAT LOST ITS SEAT WHILE IT WAITED TAKES NO BOX AND STARTS NOTHING:
// its fence is asked again after the wait for the node's memory, before it takes
// a home another launch of its turn may have, and again before the start clears
// that home.
//
// Mutation: drop either ask, and its row goes red.
func TestALaunchThatLostItsSeatTakesNoBoxAndStartsNothing(t *testing.T) {
	t.Parallel()
	moved := errors.New("the seat moved")
	for name, tc := range map[string]struct{ passes, boxes int }{
		"before the box":   {passes: 1, boxes: 0},
		"before the start": {passes: 2, boxes: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newCoordRig(t)
			made := 0
			rig.provider.Made = func(*FakeSandbox) { made++ }
			req, asked := launchReq("t1"), 0
			req.Fence = func() error {
				if asked++; asked > tc.passes {
					return moved
				}
				return nil
			}
			if _, err := rig.coordinator.Launch(t.Context(), rig.manager, req); !errors.Is(err, moved) {
				t.Fatalf("Launch = %v, want the fence's own error", err)
			}
			if n := len(rig.runner.Started()); n != 0 || made != tc.boxes {
				t.Errorf("the launch made %d boxes and started %d jobs, want %d and none", made, n, tc.boxes)
			}
			// EACH ONCE: a launch's own box is ended by it and by its row's ending.
			if killed := slices.Compact(slices.Sorted(slices.Values(rig.provider.KilledIDs()))); len(killed) != tc.boxes {
				t.Errorf("the boxes %v were reclaimed, want %d", killed, tc.boxes)
			}
		})
	}
}

// A LAUNCH NEVER WAITS FOR ITSELF: one that failed to take the box its turn's
// row names already holds it when it goes to continue in it, and gives it back
// once for both.
//
// Mutation: wait for a box the launch holds, and this goes red.
func TestALaunchNeverWaitsForABoxItHolds(t *testing.T) {
	t.Parallel()
	over, cancel := context.WithCancel(t.Context())
	cancel() // A WAIT ENDS AT ONCE, so one that is made fails
	var claims boxClaims
	launch := launchHolds{of: &claims}
	for range 2 {
		if err := launch.wait(over, "box-1"); err != nil {
			t.Fatalf("holding the box: %v", err)
		}
	}
	if _, ok := claims.try("box-1"); ok {
		t.Error("the box is free while the launch holds it")
	}
	launch.end()
	if _, ok := claims.try("box-1"); !ok {
		t.Error("the box is still held once its launch ended")
	}
}
