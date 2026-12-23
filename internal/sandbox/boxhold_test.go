package sandbox

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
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
// has let the box go. The cut launch wrote its setup's credentials into the box,
// which goes with it, so the second runs in a new one.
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
			// ON THE BUBBLE'S CLOCK, which moves only once every launch waits: one
			// whose box is never let go ends there.
			ctx, cancel := context.WithTimeout(t.Context(), time.Hour)
			go func() {
				defer cancel()
				_, err := rig.coordinator.Launch(ctx, m, req)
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

// A LAUNCH CUT AFTER IT TOOK A KEPT BOX COSTS ITS CONVERSATION THE BOX, NEVER THE
// SESSION: the box holds the credentials the launch wrote and goes with it, and
// the conversation's next turn, in a new box, continues the session the box's
// own turn left.
//
// Mutation: leave the taken box when its launch is refused its row, or hand the
// next turn the record of a box that is gone, and this goes red.
func TestALaunchCutAfterItsTakeLeavesItsConversationsSession(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		slow := &slowTakes{letGo: make(chan struct{})}
		rig, logbook, _, _, _, m := keepingNodeOf(t, 32<<30, func(p *keepingProvider) Provider {
			slow.keepingProvider = p
			return slow
		})
		box := leaveBox(t, rig, logbook, m).SandboxID
		base := logbook.endedTurn(t, "t2", "s-t2", "t2's")
		cut := make(chan error, 1)
		req := continuingBase("t3", frozenReadOf(logbook, base))
		req.Session = runnerWrote(t, rig, req.Base, req.Turn.TurnID, nil)
		go func() {
			_, err := rig.coordinator.Launch(t.Context(), m, req)
			cut <- err
		}()
		synctest.Wait()
		if err := rig.recoverSeat(t.Context(), "node-a/again", rigLease.Epoch+1); err != nil {
			t.Fatalf("RecoverSeat: %v", err)
		}
		rig.fireRetries()
		synctest.Wait()
		close(slow.letGo)
		if err := <-cut; err == nil {
			t.Fatal("the launch started its job, though its seat's lease had passed on")
		}
		if !slices.Contains(rig.provider.KilledIDs(), box) {
			t.Errorf("the box %s, holding what the cut launch wrote, is still there", box)
		}
		if head := logbook.head("chat:D1"); head != "t2" {
			t.Fatalf("the conversation's next turn would continue %q, want t2", head)
		}
		next := launchBase(t, rig, m, logbook, "t4", base, nil)
		if next.Continues != "s-t2" || next.SandboxID == box {
			t.Errorf("the next turn continues session %q in %s, want s-t2 in a new box", next.Continues, next.SandboxID)
		}
	})
}

// A LAUNCH THAT LOST ITS SEAT WHILE IT WAITED MAKES NO BOX: its fence is asked
// again after the wait for the node's memory.
//
// Mutation: drop that ask, and this goes red.
func TestALaunchThatLostItsSeatWhileItWaitedMakesNoBox(t *testing.T) {
	t.Parallel()
	moved := errors.New("the seat moved")
	rig := newCoordRig(t)
	made := 0
	rig.provider.Made = func(*FakeSandbox) { made++ }
	req, asked := launchReq("t1"), 0
	req.Fence = func() error {
		if asked++; asked > 1 {
			return moved
		}
		return nil
	}
	if _, err := rig.coordinator.Launch(t.Context(), rig.manager, req); !errors.Is(err, moved) {
		t.Fatalf("Launch = %v, want the fence's own error", err)
	}
	if n := len(rig.runner.Started()); n != 0 || made != 0 {
		t.Errorf("the launch made %d boxes and started %d jobs, want none", made, n)
	}
}

// A LAUNCH OVER BY THE TIME ITS BOX IS ASKED FOR TAKES NONE: before it looks for
// one, and with the one it waited for held. Its fence is asked first, whose
// reason says more than its end.
//
// Mutation: drop either look at the launch's own end, or make it before the
// fence, and a row goes red.
func TestALaunchThatEndedWhileItWaitedTakesNoBox(t *testing.T) {
	t.Parallel()
	moved := errors.New("the seat moved")
	for name, refused := range map[string]error{"its fence passed": nil, "its fence refused": moved} {
		want := cmp.Or(refused, context.Canceled)
		t.Run("before it looks for a box, "+name, func(t *testing.T) {
			t.Parallel()
			rig := newCoordRig(t)
			made := 0
			rig.provider.Made = func(*FakeSandbox) { made++ }
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			req, asked := launchReq("t1"), 0
			req.Fence = func() error {
				if asked++; asked == 2 { // ONCE ITS NODE'S MEMORY IS ITS
					stop()
					return refused
				}
				return nil
			}
			if _, err := rig.coordinator.Launch(ctx, rig.manager, req); !errors.Is(err, want) {
				t.Errorf("Launch = %v, want %v", err, want)
			}
			if n := len(rig.runner.Started()); n != 0 || made != 0 || asked != 2 {
				t.Errorf("the launch asked its fence %d times, made %d boxes and started %d jobs; want 2, none, none",
					asked, made, n)
			}
		})
		t.Run("with the box held, "+name, func(t *testing.T) {
			t.Parallel()
			ctx, stop := context.WithCancel(t.Context())
			req := launchReq("t1")
			req.Fence = func() error { stop(); return refused }
			holds := newCoordRig(t).coordinator.holdsOf(req)
			defer holds.end()
			if err := holds.wait(ctx, "box-1"); !errors.Is(err, want) {
				t.Errorf("the box held once the launch ended = %v, want %v", err, want)
			}
		})
	}
}

// A STALE LAUNCH NEVER TAKES THE BOX ITS TURN'S NEW LAUNCH RUNS IN: it passed its
// fence, and the seat then left, came back and launched the turn again before it
// asked for the box. Its fence is asked with the box held, so it leaves the box,
// its home and the job in it as they are.
//
// Mutation: ask the fence only before the wait for the box, and this goes red:
// the stale launch takes the box, is refused its row, and deletes the box under
// the new launch's job.
func TestAStaleLaunchLeavesTheBoxItsTurnsNewLaunchRunsIn(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, logbook, _, _, _, m := keepingNodeOf(t, 32<<30, func(p *keepingProvider) Provider { return p })
		box := leaveBox(t, rig, logbook, m).SandboxID
		base := frozenReadOf(logbook, logbook.endedTurn(t, "t2", "s-t2", "t2's"))
		request := func() LaunchRequest {
			req := continuingBase("t3", base)
			req.Session = runnerWrote(t, rig, req.Base, req.Turn.TurnID, nil)
			return req
		}
		before := len(rig.runner.Started())
		moved := errors.New("the seat moved")
		stale, asked := request(), 0
		stale.Fence = func() error {
			switch asked++; asked {
			case 1, 2:
				return nil
			case 3: // PASSED right before it asks for the box, and the seat moves right after
				if err := rig.recoverSeat(t.Context(), "node-a/again", rigLease.Epoch+1); err != nil {
					t.Fatalf("RecoverSeat: %v", err)
				}
				rig.fireRetries()
				if synctest.Wait(); !rig.gone("t3") {
					t.Fatalf("the stale launch's row is still there: %+v", rig.get("t3"))
				}
				if _, err := rig.coordinator.Launch(t.Context(), m, request()); err != nil {
					t.Fatalf("the turn launched again: %v", err)
				}
				if got := rig.get("t3").SandboxID; got != box {
					t.Fatalf("the new launch's job runs in %s, want the kept box %s", got, box)
				}
				return nil
			}
			return moved
		}
		if _, err := rig.coordinator.Launch(t.Context(), m, stale); !errors.Is(err, moved) {
			t.Errorf("the stale launch = %v, want the fence's own error", err)
		}
		if killed := rig.provider.KilledIDs(); slices.Contains(killed, box) {
			t.Errorf("the stale launch deleted box %s, in which the new launch's job runs", box)
		}
		if run := rig.get("t3"); run.SandboxID != box || run.CommandID == "" {
			t.Errorf("the turn's row names box %q and job %q, want the new launch's own", run.SandboxID, run.CommandID)
		}
		if n := len(rig.runner.Started()); n != before+1 {
			t.Errorf("%d jobs started, want the new launch's alone", n-before)
		}
	})
}

// A LAUNCH A PERSON STOPPED WHILE IT WAITED FOR ITS BOX TAKES NONE, the seat
// resumed before the wait was over, so its fence is open again: taken, the home
// would be deleted as the stopped run's row refuses the box.
//
// Mutation: ask the fence alone with the box held, and this goes red.
func TestALaunchStoppedWhileItWaitedForItsBoxLeavesTheHome(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, logbook, _, store, _, m := keepingNodeOf(t, 32<<30, func(p *keepingProvider) Provider { return p })
		box := leaveBox(t, rig, logbook, m).SandboxID
		before := len(rig.runner.Started())
		req := continuingBase("t3", frozenReadOf(logbook, logbook.endedTurn(t, "t2", "s-t2", "t2's")))
		req.Session = runnerWrote(t, rig, req.Base, req.Turn.TurnID, nil)
		release, held := rig.coordinator.HoldBox(box)
		if !held {
			t.Fatal("the box is held already")
		}
		ended := make(chan error, 1)
		go func() {
			_, err := rig.coordinator.Launch(t.Context(), m, req)
			ended <- err
		}()
		synctest.Wait()
		if len(ended) != 0 {
			t.Fatalf("the launch waited for no box: %v", <-ended)
		}
		if err := rig.coordinator.StopSeat(t.Context(), "swe", RunStop{By: "founder"}); err != nil {
			t.Fatalf("StopSeat: %v", err)
		}
		release()
		if err := <-ended; !errors.Is(err, ErrRunEnding) {
			t.Errorf("the stopped launch = %v, want %v", err, ErrRunEnding)
		}
		records, err := store.List(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if r, found := recordFor(records, "t2"); !found || r.Gone != "" || r.TakenBy != "" {
			t.Errorf("the record of the home it waited for = %+v, %v; want it waiting, taken by nobody", r, found)
		}
		if killed := rig.provider.KilledIDs(); slices.Contains(killed, box) || len(rig.runner.Started()) != before {
			t.Errorf("the stopped launch deleted %v and started %d jobs, want neither", killed, len(rig.runner.Started())-before)
		}
	})
}

// lostTakes is a cell whose take finds its home another launch's.
type lostTakes struct{ *keepingProvider }

func (p lostTakes) TakeBox(context.Context, KeptBox, Spec) (Sandbox, executorkeep.BoxOutcome, error) {
	return nil, "", homeTakenMeanwhile{errors.New("the home is another launch's")}
}

// A TAKE THAT LOST ITS HOME TO ANOTHER LAUNCH OF THE TURN DROPS NOTHING: the
// record names the turn both are of, so forgetting it would delete the home
// under the launch that has it.
//
// Mutation: drop the kept box whatever the loss, and this goes red.
func TestATakeThatLostItsHomeLeavesItsRecord(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, logbook, _, store, _, m := keepingNodeOf(t, 32<<30,
			func(p *keepingProvider) Provider { return lostTakes{p} })
		box := leaveBox(t, rig, logbook, m).SandboxID
		launchBase(t, rig, m, logbook, "t3", logbook.endedTurn(t, "t2", "s-t2", "t2's"), nil)
		if got := rig.get("t3").SandboxID; got == box {
			t.Errorf("the job runs in %s, the box another launch has", got)
		}
		records, err := store.List(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if r, found := recordFor(records, "t2"); !found || r.Gone != "" || r.TakenBy != "t3" {
			t.Errorf("the record of the home another launch has = %+v, %v; want it as taken", r, found)
		}
		if slices.Contains(rig.provider.KilledIDs(), box) {
			t.Errorf("the box %s another launch has was deleted", box)
		}
	})
}

// A LAUNCH NEVER WAITS FOR ITSELF: one that failed to take the box its turn's
// row names already holds it when it goes to continue in it, and gives it back
// once for both.
//
// Mutation: wait for a box the launch holds, and this goes red.
func TestALaunchNeverWaitsForABoxItHolds(t *testing.T) {
	t.Parallel()
	var claims boxClaims
	launch := launchHolds{of: &claims}
	if err := launch.wait(t.Context(), "box-1"); err != nil {
		t.Fatalf("holding the box: %v", err)
	}
	over, cancel := context.WithCancel(t.Context())
	cancel() // A WAIT ENDS AT ONCE, so one that is made fails
	if err := launch.wait(over, "box-1"); err != nil {
		t.Fatalf("holding the box the launch holds: %v", err)
	}
	if _, ok := claims.try("box-1"); ok {
		t.Error("the box is free while the launch holds it")
	}
	launch.end()
	if _, ok := claims.try("box-1"); !ok {
		t.Error("the box is still held once its launch ended")
	}
}

// A BOX IS MADE UNDER ITS LAUNCH'S LEASE, which a kept home several nodes reach
// is judged by ([homeTaker]).
//
// Mutation: hand the spec no epoch, and this goes red.
func TestALaunchsBoxNamesItsSeatsLease(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	if _, err := rig.coordinator.Launch(t.Context(), rig.manager, launchReq("t1")); err != nil {
		t.Fatal(err)
	}
	if got := rig.provider.SpecOf(rig.get("t1").SandboxID).SeatEpoch; got != rigLease.Epoch || got == 0 {
		t.Errorf("the box was made under epoch %d, want the seat's lease's %d", got, rigLease.Epoch)
	}
}

// A LAUNCH THAT WAITS FOR A BOX SAYS SO, naming its turn and the box, as it may
// wait as long as the launch that has it takes; one whose box is free says
// nothing.
//
// Not parallel: it captures the process-wide logger ([captureLogs]).
//
// Mutation: log no wait, or every one, and this goes red.
func TestALaunchThatWaitsForABoxSaysSo(t *testing.T) {
	logs := captureLogs(t)
	over, cancel := context.WithCancel(t.Context())
	cancel()
	var claims boxClaims
	launch := launchHolds{of: &claims, turn: "t1"}
	defer launch.end()
	if _, ok := claims.try("held"); !ok {
		t.Fatal("a box nobody has is held")
	}
	if err := launch.wait(t.Context(), "free"); err != nil {
		t.Fatalf("holding a free box: %v", err)
	}
	if err := launch.wait(over, "held"); !errors.Is(err, context.Canceled) {
		t.Fatalf("a stopped launch's wait = %v, want its stop", err)
	}
	said := logs.String()
	if strings.Count(said, "sandbox_launch_waits_for_box") != 1 || !strings.Contains(said, "sandbox_id=held") ||
		!strings.Contains(said, "turn_id=t1") {
		t.Errorf("the launch said %q; want its one wait, naming the turn and the box", said)
	}
}
