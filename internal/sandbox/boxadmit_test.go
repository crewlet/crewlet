package sandbox

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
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
	a, err := rig.coordinator.boxBudget.Admit(t.Context(), memoryRoom(memory), nil, nil)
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
		a, _ := budget.Admit(t.Context(), memoryRoom(memory), nil, func() { close(queued) })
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

// A JOB ENTERING ITS HARNESS'S PASSES KEEPS ITS ROOM, though the poll that finds
// it there announces its turn's answer: its harness works on until the passes are
// over, and then the launch waiting for that room gets it with no collection.
//
// Mutation: give a job's room back with every answer a poll announces, and it
// goes red.
func TestAJobEnteringItsPassesKeepsItsRoomUntilTheyAreOver(t *testing.T) {
	t.Parallel()
	rig := budgeted(t)
	budget := rig.coordinator.boxBudget
	run := holdsMemory(t, rig, rig.launch("t1"), 7)
	next := waiting(t, budget, 7)
	state := JobFinishing
	rig.polls(&state)
	rig.finishesWithin(time.Hour)
	if fired := rig.tick(); fired != 1 || rig.get("t1").JobPasses() == nil {
		t.Fatalf("the premise: the poll fired %d with the passes %+v, want the answer announced and them recorded",
			fired, rig.get("t1").JobPasses())
	}
	// THE POLL THAT FOUND THEM, then one whose recount reads the row in them.
	for _, when := range []string{"entering its passes", "in its passes"} {
		if budget.Holds(run.SandboxID) != memoryRoom(7) || budget.Held() != memoryRoom(7) {
			t.Fatalf("%s the job holds %+v of the %+v held, want its 7 alone", when,
				budget.Holds(run.SandboxID), budget.Held())
		}
		rig.tick()
	}
	state = JobEnded
	if rig.tick(); budget.Holds(run.SandboxID) != memoryRoom(0) {
		t.Fatalf("its passes over, the job holds %+v still", budget.Holds(run.SandboxID))
	}
	if a := <-next; a == nil || a.Holds() != memoryRoom(7) {
		t.Fatalf("the waiting launch was handed %v, want its 7", a)
	}
	if n := len(rig.runner.Collected()); n != 0 {
		t.Fatalf("the premise: the box was read %d times; want the room given back with no collection", n)
	}
}

// AN ANSWER AND A LAUNCH NEVER WAIT FOR EACH OTHER PAST A SHORT WHILE. t2's launch
// waits for the room t1's passes hold, its seat's control topic with it, so t1's
// answer is delivered only once t2 is in: the passes come forward, t2 gets the
// room, and the answer is read, long before the passes' own hour.
//
// Mutation: leave the passes their whole bound, and it goes red.
func TestAnAnswerBehindALaunchWaitingForItsPassesRoomIsReadSoon(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		rig := budgeted(t)
		rig.withCap(4)
		run := holdsMemory(t, rig, rig.launch("t1"), 7)
		req := launchReq("t2")
		req.Turn.PartitionKey, req.Turn.ConversationKey = "chat:t2", "chat:t2"
		req.BoxRoom = memoryRoom(7)
		topic := make(chan error, 1)
		go func() {
			_, err := rig.coordinator.Launch(t.Context(), rig.manager, req)
			topic <- err
		}()
		synctest.Wait()
		if got := rig.coordinator.RoomWaits(); got.Launches != 1 {
			t.Fatalf("the premise: %+v wait for room, want t2's launch", got)
		}
		state := JobRunning
		rig.polls(&state)
		rig.finishesWithin(time.Hour)
		state = JobFinishing
		start := rig.now
		for {
			rig.tick()
			synctest.Wait()
			if rig.coordinator.RoomWaits().Launches == 0 {
				break
			}
			if rig.now = rig.now.Add(rig.waiter.interval); rig.now.Sub(start) > 2*time.Minute {
				t.Fatalf("t2 waits %s for the room of t1's passes, which read %+v", rig.now.Sub(start), rig.get("t1").JobPasses())
			}
		}
		if err := <-topic; err != nil {
			t.Fatalf("t2's launch: %v", err)
		}
		if p := rig.get("t1").JobPasses(); p.Over != PassCut || p.Why != passesForRoom {
			t.Errorf("t1's passes read %+v, want them cut for the waiting launch", p)
		}
		rig.runner.Finish(Result{Success: true, Text: "fixed it"})
		if err := rig.complete("t1"); err != nil {
			t.Fatalf("t1's answer, delivered once t2 was in: %v", err)
		}
		if n := len(rig.runner.Collected()); n != 1 || rig.coordinator.boxBudget.Holds(run.SandboxID) != (BoxRoom{}) {
			t.Errorf("t1's box was read %d times and holds %+v, want one read and nothing", n,
				rig.coordinator.boxBudget.Holds(run.SandboxID))
		}
	})
}

// finishesWithin has the box of every finishing job of r name the memory pass,
// bound to bound.
func (r *waiterRig) finishesWithin(bound time.Duration) {
	r.runner.PassCeiling = bound
	r.runner.Finishes(PassMark{Passes: []HarnessPass{PassMemory}, Bound: bound})
}

// ONLY AN ANSWER HELD UP WITH A LAUNCH WAITING FOR ITS ROOM BRINGS ITS PASSES
// FORWARD, however late that launch comes: one claimed in time, one nobody waits
// behind, one whose passes hold no room, one just announced (a nudge polls again
// within seconds) and one held keep their passes whole.
//
// Mutations, each red: ask whether a launch waits only at the first poll, or drop
// any one condition.
func TestOnlyAnAnswerHeldUpBringsItsPassesForwardForRoom(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		roomless, claimed, held, alone, young bool
		waitsAfter                            int
		hastened                              PassHaste
	}{
		"held up, a launch waiting":               {hastened: HasteForRoom},
		"held up, a launch waiting only later":    {waitsAfter: 4, hastened: HasteForRoom},
		"claimed in time":                         {claimed: true},
		"nobody waiting":                          {alone: true},
		"passes younger than a poll's interval":   {young: true},
		"a launch waiting for another run's room": {roomless: true},
		"held by its seat's gate":                 {held: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := budgeted(t)
			budget := rig.coordinator.boxBudget
			var run PendingRun
			if tc.held {
				run = inItsPasses(t, rig, func(run *PendingRun) {
					run.HeldFor, run.HeldUntil = "budget", deadlineAt(rig.now.Add(24*time.Hour))
				})
			} else {
				run = rig.launch("t1")
			}
			if tc.roomless {
				if _, err := budget.Admit(t.Context(), memoryRoom(7), nil, nil); err != nil {
					t.Fatal(err)
				}
			} else {
				run = holdsMemory(t, rig, run, 7)
			}
			state := JobFinishing
			rig.polls(&state)
			rig.finishesWithin(time.Hour)
			if tc.waitsAfter == 0 && !tc.alone {
				waiting(t, budget, 7)
			}
			rig.tick()
			before := rig.get("t1").JobPasses()
			if before == nil || before.Hastened != "" {
				t.Fatalf("the poll that announced the answer left the passes %+v, want their whole bound", before)
			}
			if tc.claimed {
				if _, won, err := rig.pending.ClaimForResume(t.Context(), "t1", CompletionTail(run.LaunchID), rigLease); err != nil || !won {
					t.Fatalf("ClaimForResume = %v, %v", won, err)
				}
			}
			step := rig.waiter.interval
			if tc.young {
				step /= 10
			}
			for i := range 6 {
				if tc.waitsAfter != 0 && i == tc.waitsAfter {
					if p := rig.get("t1").JobPasses(); p.Hastened != "" {
						t.Fatalf("with nobody waiting yet the passes read %+v", p)
					}
					waiting(t, budget, 7)
				}
				rig.now = rig.now.Add(step)
				rig.tick()
			}
			after := rig.get("t1").JobPasses()
			if after.Hastened != tc.hastened || after.Until.Before(before.Until) != (tc.hastened != "") {
				t.Errorf("the passes read %+v, want them hastened for %q, from %v", after, tc.hastened, before.Until)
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
	gone, err := budget.Admit(t.Context(), memoryRoom(7), nil, nil)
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
				held, err := budget.Admit(t.Context(), memoryRoom(4), nil, nil)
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

// A LAUNCH'S WAIT FOR ROOM ENDS WITH THE LAUNCH, though the room never comes: at a
// person's stop of its run, once its seat moved, once its node drains and as its
// turn's own context ends (a drain cut short), each told as what it is and as no failure of the box's cell. It is waiting nowhere after,
// makes no box, and the next in line is let in where it alone stood in the way. One
// that nothing ends waits on for its room and gets it.
//
// Mutations, each red: wait under the turn's own context, or under none that ends with
// it; ask after the stop and the fence alone, or after the drain alone; tell the end as the context's alone; or
// leave the launch let go in the line.
func TestALaunchsWaitForRoomEndsWithTheLaunch(t *testing.T) {
	t.Parallel()
	moved, drains := errors.New("the seat moved"), errors.New("the node drains")
	for name, want := range map[string]error{
		"a person's stop": ErrRunEnding, "its seat moved": moved, "its node drains": drains,
		"its turn was cut": context.Canceled, "nothing": nil,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				var over atomic.Bool
				once := func(why error) func() error {
					return func() error {
						if errors.Is(want, why) && over.Load() {
							return why
						}
						return nil
					}
				}
				rig, free, cut, ended := waitingForMemoryWith(t, func(req *LaunchRequest) {
					req.Fence, req.Draining = once(moved), once(drains)
				}, func() {})
				budget := rig.coordinator.BoxBudget()
				// THE NEXT IN LINE FITS beside what is held; the launch before it does not.
				budget.Recount(budget.Mark(), map[string]BoxHold{
					"another-box": {Launch: "another-job", Room: memoryRoom(2)}})
				next := waiting(t, budget, 2)

				over.Store(true)
				if errors.Is(want, context.Canceled) {
					cut()
				}
				if errors.Is(want, ErrRunEnding) {
					if err := rig.coordinator.StopSeat(t.Context(), "swe", RunStop{By: "founder"}); err != nil {
						t.Fatalf("StopSeat: %v", err)
					}
				}
				if want == nil {
					time.Sleep(time.Minute)
					if waits := rig.coordinator.RoomWaits(); waits.Launches != 1 {
						t.Fatalf("after a minute the launch waits %+v, want it still in line", waits)
					}
					free()
				}
				var err error
				select {
				case err = <-ended:
				case <-time.After(time.Minute):
					t.Fatal("the launch waits on a minute after it was over")
				}
				if want == nil {
					if err != nil || len(rig.runner.Started()) != 1 {
						t.Errorf("the launch given its room ended %v with %d jobs started, want one", err,
							len(rig.runner.Started()))
					}
					return
				}
				if !errors.Is(err, want) || !errors.Is(err, context.Canceled) ||
					!strings.Contains(err.Error(), "waiting for room on the node for the run's box") {
					t.Errorf("the launch ended %v, want its wait for room ended by %q", err, want)
				}
				if why, classed := WhyOf(err); classed {
					t.Errorf("the wait's end is told as its cell's failure, %q", why)
				}
				if waits := rig.coordinator.RoomWaits(); waits != (RoomWaits{}) {
					t.Errorf("the launch is still counted waiting: %+v", waits)
				}
				if run, found, readErr := rig.pending.Get(t.Context(), "t1"); readErr != nil || found {
					t.Errorf("its run is still on record: %+v (%v)", run, readErr)
				}
				if rig.provider.Box("box-1") != nil || len(rig.runner.Started()) != 0 {
					t.Error("a launch that was over made its box")
				}
				synctest.Wait()
				select {
				case a := <-next:
					if a == nil || budget.Held() != memoryRoom(4) {
						t.Errorf("the next in line was handed %v with %+v held, want its room and nothing beside", a, budget.Held())
					}
				default:
					t.Error("the next in line still waits behind a launch that was let go")
				}
			})
		})
	}
}

// A LAUNCH ASKS WHETHER ITS WAIT FOR ROOM IS OVER ONLY WHILE IT WAITS: one admitted
// at once never does, and one that waited stops asking with its room.
//
// Mutations, each red: ask from before the admission, or go on once it is made.
func TestALaunchAsksAfterItsWaitForRoomOnlyWhileItWaits(t *testing.T) {
	t.Parallel()
	for name, waits := range map[string]bool{"admitted at once": false, "after a wait": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				budget := NewBoxBudget(memoryRoom(4), nil)
				rig := newCoordRigWith(t, func(o *CoordinatorOptions) { o.BoxBudget = budget })
				if waits {
					held, err := budget.Admit(t.Context(), memoryRoom(4), nil, nil)
					if err != nil {
						t.Fatal(err)
					}
					time.AfterFunc(time.Minute, held.Release)
				}
				var asked atomic.Int64
				req := launchReq("t1")
				req.BoxRoom, req.Draining = memoryRoom(4), func() error { asked.Add(1); return nil }
				admission, err := rig.coordinator.admitBox(t.Context(), req)
				if err != nil {
					t.Fatalf("admitBox: %v", err)
				}
				defer admission.Release()
				before := asked.Load()
				if (before > 0) != waits {
					t.Errorf("the admission asked %d times whether its wait was over, waited %v", before, waits)
				}
				time.Sleep(time.Minute)
				if after := asked.Load(); after != before {
					t.Errorf("it asked %d times more once admitted", after-before)
				}
			})
		})
	}
}
