package sandbox

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

// memoryRoom is room of n bytes and no processors.
func memoryRoom(n int64) BoxRoom { return BoxRoom{Memory: n} }

// A LAUNCH HOLDS ITS ROOM ON THE BOX IT GETS from its admission: the row names the
// room beside the box, and the node's budget holds it for the launch's own job until
// that job is over or the box is gone, whichever is first.
//
// Mutations, each red: bind no room at the attach, bind it for no job, write none
// on the row, or give none back at the reclaim.
func TestALaunchHoldsItsRoomOnItsBoxUntilTheBoxIsGone(t *testing.T) {
	t.Parallel()
	for name, ends := range map[string]func(*coordRig, PendingRun) error{
		"its job is over": func(rig *coordRig, run PendingRun) error {
			rig.coordinator.boxBudget.JobOver(run.SandboxID, run.LaunchID)
			return nil
		},
		"its box is gone": func(rig *coordRig, run PendingRun) error {
			return rig.coordinator.reclaimBox(rig.t.Context(), rig.t.Context(), run)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			budget := NewBoxBudget(BoxRoom{Memory: 1 << 30, CPU: 4000}, nil)
			rig := newCoordRigWith(t, func(o *CoordinatorOptions) { o.BoxBudget = budget })
			req, needs := launchReq("t1"), BoxRoom{Memory: 300 << 20, CPU: 750}
			req.BoxRoom = needs
			if _, err := rig.coordinator.Launch(t.Context(), rig.manager, req); err != nil {
				t.Fatalf("launch: %v", err)
			}
			run := rig.get("t1")
			if run.BoxRoom != needs || budget.Holds(run.SandboxID) != needs || budget.Held() != needs {
				t.Fatalf("the launched box's row holds %+v and the budget %+v of %+v for it; want %+v each",
					run.BoxRoom, budget.Holds(run.SandboxID), budget.Held(), needs)
			}
			budget.JobOver(run.SandboxID, "an-earlier-job")
			if budget.Holds(run.SandboxID) != needs {
				t.Fatal("the box's room is not held for the launch's own job")
			}
			if err := ends(rig, run); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if budget.Held() != (BoxRoom{}) {
				t.Errorf("the budget holds %+v once %s, want nothing", budget.Held(), name)
			}
		})
	}
}

// budgeted is a rig whose node has room for ten, its waiter recounting it.
func budgeted(t *testing.T) *coordRig {
	t.Helper()
	rig := newCoordRigWith(t, func(o *CoordinatorOptions) { o.BoxBudget = NewBoxBudget(memoryRoom(10), nil) })
	rig.waiter.boxes = rig.coordinator
	return rig
}

// holdsMemory is run, launched on rig, holding memory of the node on its row and in
// the node's budget, as its launch's attach leaves both.
func holdsMemory(t *testing.T, rig *coordRig, run PendingRun, memory int64) PendingRun {
	t.Helper()
	if err := rig.pending.AttachSandbox(t.Context(), run.TurnID, BoxRef{
		SandboxID: run.SandboxID, CommandID: run.CommandID, Placement: run.Placement, Node: run.LaunchNode,
		Harness: run.Harness, SessionID: run.SessionID, PauseTTLSec: run.PauseTTLSeconds, BoxRoom: memoryRoom(memory),
	}, Fence{Owner: run.Owner, Epoch: run.OwnerEpoch}); err != nil {
		t.Fatalf("attach the room: %v", err)
	}
	a, err := rig.coordinator.boxBudget.Admit(t.Context(), memoryRoom(memory), nil)
	if err != nil {
		t.Fatal(err)
	}
	a.Bind(run.SandboxID, run.LaunchID)
	return rig.get(run.TurnID)
}

// waiting is an admission of memory that has to wait, handed over once let in.
func waiting(t *testing.T, budget *BoxBudget, memory int64) <-chan *BoxAdmission {
	t.Helper()
	queued, granted := make(chan struct{}), make(chan *BoxAdmission, 1)
	go func() {
		a, _ := budget.Admit(t.Context(), memoryRoom(memory), func() { close(queued) })
		granted <- a
	}()
	select {
	case <-queued:
	case a := <-granted:
		t.Fatalf("an admission of %d was let in at once (%v), want it to wait", memory, a)
	}
	return granted
}

// A JOB'S MEMORY GOES TO THE LAUNCH WAITING FOR IT ON THE NODE'S OWN WORD THAT
// THE JOB IS OVER, however it ended, with no collection made: a collection takes a
// turn's slot and its seat's control topic, both of which the waiting launch may
// hold, so one waiting for a collection would wait for itself. No pass after takes
// the memory again while the row still reads as running.
//
// Mutations, each red: give nothing back on a poll's verdict, at the turn cap's
// end, or at the end of the harness's passes.
func TestAJobsMemoryGoesToAWaitingLaunchOnceItsNodeKnowsItIsOver(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		launch func(*testing.T, *coordRig) PendingRun
		ends   func(*coordRig)
	}{
		"finished": {ends: func(rig *coordRig) {
			rig.runner.Finish(Result{Success: true})
			rig.tick()
		}},
		"lost": {ends: func(rig *coordRig) {
			rig.runner.Lose(Result{})
			rig.tick()
		}},
		"past its turn cap": {
			launch: func(_ *testing.T, rig *coordRig) PendingRun { return rig.launchCapped("t1", 3) },
			ends: func(rig *coordRig) {
				rig.runner.Show(RequestCount{Requests: 5})
				rig.waiter.WatchTick(rig.t.Context())
			},
		},
		"its harness's passes over": {
			launch: func(t *testing.T, rig *coordRig) PendingRun { return inItsPasses(t, rig) },
			ends: func(rig *coordRig) {
				ended := JobEnded
				rig.polls(&ended)
				rig.tick()
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := budgeted(t)
			budget := rig.coordinator.boxBudget
			launch := tc.launch
			if launch == nil {
				launch = func(_ *testing.T, rig *coordRig) PendingRun { return rig.launch("t1") }
			}
			run := holdsMemory(t, rig, launch(t, rig), 7)
			next := waiting(t, budget, 7)
			if rig.tick(); budget.Holds(run.SandboxID) != memoryRoom(7) || budget.Held() != memoryRoom(7) {
				t.Fatalf("the premise: with its job at work the run holds %+v of the %+v held, want its 7 alone",
					budget.Holds(run.SandboxID), budget.Held())
			}
			if tc.ends(rig); budget.Holds(run.SandboxID) != memoryRoom(0) || budget.Held() != memoryRoom(7) {
				t.Fatalf("once its job is over the run holds %+v of the %+v held, want the waiting launch's 7 alone",
					budget.Holds(run.SandboxID), budget.Held())
			}
			if a := <-next; a == nil || a.Holds() != memoryRoom(7) {
				t.Fatalf("the waiting launch was handed %v, want its 7", a)
			}
			if got := rig.get("t1"); got.Status != StatusRunning || len(rig.runner.Collected()) != 0 {
				t.Fatalf("the premise: the run reads %q, read %d times; want it uncollected", got.Status,
					len(rig.runner.Collected()))
			}
			if rig.tick(); budget.Holds(run.SandboxID) != memoryRoom(0) {
				t.Errorf("a later pass gave the finished job its %+v back", budget.Holds(run.SandboxID))
			}
		})
	}
}

// ONLY A JOB AT WORK HOLDS ITS NODE'S MEMORY, which a node that has just started
// reads off the rows alone: launched and not yet claimed, or in its harness's
// passes, which run on whatever its turn does. Whatever a box is kept for past its
// job, it holds none.
//
// Mutations, each red: hold for any run naming a box; hold for none in its passes;
// hold for a job read back, or a paused one.
func TestOnlyAJobAtWorkHoldsItsNodesMemory(t *testing.T) {
	t.Parallel()
	paused := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	for name, tc := range map[string]struct {
		run  PendingRun
		want int64
	}{
		"launching":                    {PendingRun{Status: StatusLaunching}, 4},
		"running":                      {PendingRun{Status: StatusRunning}, 4},
		"running, an earlier's passes": {PendingRun{Status: StatusRunning, Passes: &RunPasses{Launch: "job-0"}}, 4},
		"finishing, its passes at work": {PendingRun{Status: StatusFinishing,
			Passes: &RunPasses{Launch: "job"}}, 4},
		"claimed, its passes at work": {PendingRun{Status: StatusResumed, Passes: &RunPasses{Launch: "job"}}, 4},
		"another node's":              {PendingRun{Status: StatusRunning, LaunchNode: "node-b"}, 0},
		"claimed":                     {PendingRun{Status: StatusResumed}, 0},
		"given back once read":        {PendingRun{Status: StatusRunning, Launch: LaunchRecord{Collected: true}}, 0},
		"paused, its park unwritten":  {PendingRun{Status: StatusRunning, PausedAt: paused}, 0},
		"parked on a person":          {PendingRun{Status: StatusAwaiting, PausedAt: paused}, 0},
		"parked, its box not paused":  {PendingRun{Status: StatusAwaiting}, 0},
		"answered":                    {PendingRun{Status: StatusAnswered}, 0},
		"finishing, its passes over": {PendingRun{Status: StatusFinishing,
			Passes: &RunPasses{Launch: "job", Over: PassDone}}, 0},
		"claimed, its passes read": {PendingRun{Status: StatusResumed,
			Passes: &RunPasses{Launch: "job", Collected: true}}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := budgeted(t)
			budget := rig.coordinator.boxBudget
			tc.run.TurnID, tc.run.LaunchID, tc.run.SandboxID, tc.run.BoxRoom = "t1", "job", "box", memoryRoom(4)
			rig.coordinator.BoxPass(t.Context(), budget.Mark(), []PendingRun{tc.run})
			if budget.Holds("box") != memoryRoom(tc.want) {
				t.Errorf("the box holds %+v, want %d", budget.Holds("box"), tc.want)
			}
		})
	}
}

// A READ THAT ENDS A JOB GIVES ITS MEMORY BACK, for a job no poll found over: a
// stop's, or one that cuts its harness's passes. The turn's answer is read with the
// passes at work, which hold it on.
//
// Mutations, each red: give nothing back at the read; give it back at every read.
func TestAReadThatEndsAJobGivesItsMemoryBack(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		read BoxRead
		want int64
	}{
		"a stop's":        {BoxReadStop, 0},
		"its passes'":     {BoxReadPasses, 0},
		"the turn answer": {BoxReadAnswer, 7},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := budgeted(t)
			run := holdsMemory(t, rig, inItsPasses(t, rig), 7)
			rig.runner.Answers(Result{Success: true, Text: "fixed it"})
			if _, _, err := rig.coordinator.readBox(t.Context(), run, tc.read); err != nil {
				t.Fatalf("read the box: %v", err)
			}
			if got := rig.coordinator.boxBudget.Held(); got != memoryRoom(tc.want) {
				t.Errorf("%+v is held after the read, want %d", got, tc.want)
			}
		})
	}
}

// A PASS HEALS A BOX TORN DOWN WITHOUT ITS RELEASE: the budget is
// recounted from the runs the pass listed, so room no row names is given
// back and a waiting launch let in, rather than held for good.
//
// Mutation: recount nothing in the pass, and it goes red.
func TestAPassHealsABoxTornDownWithoutItsRelease(t *testing.T) {
	t.Parallel()
	rig := budgeted(t)
	budget := rig.coordinator.boxBudget
	run := holdsMemory(t, rig, rig.launch("t1"), 3)
	gone, err := budget.Admit(t.Context(), memoryRoom(7), nil)
	if err != nil {
		t.Fatal(err)
	}
	gone.Bind("box-gone", "job-gone")
	granted := waiting(t, budget, 7)
	mark := budget.Mark()
	runs, err := rig.pending.ListActive(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	rig.coordinator.BoxPass(t.Context(), mark, runs)
	if a := <-granted; a == nil {
		t.Fatal("the launch waiting on a box nothing names was not let in")
	}
	if budget.Holds("box-gone") != (BoxRoom{}) || budget.Holds(run.SandboxID) != memoryRoom(3) {
		t.Errorf("after the pass the budget holds %+v for the gone box and %+v for the run's, want nothing and 3",
			budget.Holds("box-gone"), budget.Holds(run.SandboxID))
	}
}

// A LAUNCH WAITING FOR ROOM IS COUNTED UNTIL ITS ADMISSION RETURNS,
// granted or given up: `box_room_held` reads the count and the longest wait
// off it, so a launch left counted once admitted or abandoned would hold the
// alarm up for good, and one never counted would leave it down.
//
// Mutations, each red: count none at the wait, or forget none when the
// admission returns.
func TestALaunchWaitingForRoomIsCountedUntilItsAdmissionReturns(t *testing.T) {
	t.Parallel()
	for name, admitted := range map[string]bool{"admitted": true, "given up": false} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				budget := NewBoxBudget(memoryRoom(4), nil)
				rig := newCoordRigWith(t, func(o *CoordinatorOptions) { o.BoxBudget = budget })
				held, err := budget.Admit(t.Context(), memoryRoom(4), nil)
				if err != nil {
					t.Fatal(err)
				}
				held.Bind("box-1", "job-1")
				budget.Recount(budget.Mark(), map[string]BoxHold{"box-1": {Launch: "job-1", Room: memoryRoom(4)}})
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				req := launchReq("t2")
				req.BoxRoom, req.Turn.AgentHandle = memoryRoom(3), "qa"
				done := make(chan error, 1)
				go func() {
					a, err := rig.coordinator.admitBox(ctx, req)
					if a != nil {
						a.Release()
					}
					done <- err
				}()
				synctest.Wait()
				if got := rig.coordinator.RoomWaits(); got.Launches != 1 || got.Seat != "qa" ||
					!got.Since.Equal(rig.now) || got.Short != memoryRoom(3) {
					t.Fatalf("a launch queued on a full node reads %+v, want qa's one wait since %s, short of 3",
						got, rig.now)
				}
				if admitted {
					budget.Release("box-1")
				} else {
					cancel()
				}
				if err := <-done; (err == nil) != admitted {
					t.Fatalf("the admission returned %v", err)
				}
				if got := rig.coordinator.RoomWaits(); got != (RoomWaits{}) {
					t.Errorf("the launch is still counted waiting once its admission returned: %+v", got)
				}
			})
		})
	}
}

// grantedHook is a meter that runs granted as a launch's room is granted, before
// the launch is told.
type grantedHook struct{ granted func() }

func (m *grantedHook) BoxWaited(granted bool, _ time.Duration) {
	if granted && m.granted != nil {
		m.granted()
	}
}
func (*grantedHook) BoxHeld(BoxRoom)    {}
func (*grantedHook) BoxCorrected(int64) {}

// A PERSON'S STOP ENDS A LAUNCH'S WAIT FOR ROOM with no room coming: the launch
// returns as stopped and leaves the line, so the one behind it that fits gets in.
// A stop that lands as its room is granted makes no box either.
//
// Mutations, each red: leave the wait to its caller's context; answer the wait's
// own end in place of the stop; go on without asking after the room is granted.
func TestAStopEndsALaunchsWaitForRoom(t *testing.T) {
	t.Parallel()
	for name, asGranted := range map[string]bool{"with no room coming": false, "as its room is granted": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				hook := &grantedHook{}
				budget := NewBoxBudget(memoryRoom(4), hook)
				rig := newCoordRigWith(t, func(o *CoordinatorOptions) { o.BoxBudget = budget })
				held, err := budget.Admit(t.Context(), memoryRoom(3), nil)
				if err != nil {
					t.Fatal(err)
				}
				held.Bind("another-box", "another-job")
				budget.Recount(budget.Mark(), map[string]BoxHold{"another-box": {Launch: "another-job", Room: memoryRoom(3)}})
				req := launchReq("t1")
				req.BoxRoom = memoryRoom(3)
				ended, behind := make(chan error, 1), make(chan error, 1)
				go func() {
					_, err := rig.coordinator.Launch(t.Context(), rig.manager, req)
					ended <- err
				}()
				synctest.Wait()
				if rig.coordinator.RoomWaits().Launches != 1 {
					t.Fatal("the premise: the launch waits for the node's room")
				}
				by := RunStop{By: "Ada"}
				stop := func() {
					if err := rig.coordinator.StopSeat(t.Context(), "swe", by); err != nil {
						t.Errorf("StopSeat: %v", err)
					}
				}
				if asGranted {
					hook.granted = stop
					budget.Release("another-box")
				} else {
					go func() {
						a, err := budget.Admit(t.Context(), memoryRoom(1), nil)
						if a != nil {
							defer a.Release()
						}
						behind <- err
					}()
					synctest.Wait()
					if len(behind) != 0 {
						t.Fatal("the premise: the launch behind it waits its turn")
					}
					stop()
				}
				synctest.Wait()
				select {
				case err := <-ended:
					if !errors.Is(err, ErrRunEnding) {
						t.Errorf("the stopped launch ended %v, want ErrRunEnding", err)
					}
				default:
					t.Fatal("the launch still waits for room after its seat's work was stopped")
				}
				if !asGranted {
					select {
					case err := <-behind:
						if err != nil {
							t.Errorf("the launch behind the stopped one ended %v, want it admitted", err)
						}
					default:
						t.Error("the launch behind the stopped one still waits, though its room is free")
					}
				}
				if got := rig.coordinator.RoomWaits(); got != (RoomWaits{}) {
					t.Errorf("the stopped launch is still counted waiting: %+v", got)
				}
				if stop, told := rig.coordinator.LaunchStopped("t1"); !told || stop.By != by.By {
					t.Errorf("the launching frame is told of %+v, %v; want Ada's stop", stop, told)
				}
				if rig.provider.Box("box-1") != nil || len(rig.runner.Started()) != 0 {
					t.Error("a stopped launch made its box")
				}
			})
		})
	}
}

// THE LONGEST WAIT IS THE ONE NAMED, ties to the lower seat, so the alarm
// names one launch however the turns iterate.
func TestTheLongestWaitingLaunchIsTheOneNamed(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	var w roomWaits
	w.add("t1", "swe", base.Add(time.Minute))
	w.add("t2", "qa", base)
	w.add("t3", "pm", base)
	if got := w.read(); got.Launches != 3 || got.Seat != "pm" || !got.Since.Equal(base) {
		t.Errorf("three waits read %+v, want three, pm's the longest since %s", got, base)
	}
	w.done("t3")
	if got := w.read(); got.Launches != 2 || got.Seat != "qa" {
		t.Errorf("once pm's launch is admitted the waits read %+v, want two, qa's the longest", got)
	}
}
