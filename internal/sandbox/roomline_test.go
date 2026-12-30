package sandbox

import (
	"errors"
	"math"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"
)

// lineRig is a node with room of memory for its runs, holding seats, each as the engine
// has it ([CoordinatorOptions.SeatStart]) and capped at two runs, and the spy their mail
// is handed back on.
func lineRig(t *testing.T, memory int64, seats map[string]SeatStart) (*coordRig, *holdSpy) {
	t.Helper()
	line := &lineSeats{seats: seats, asked: map[string]RunRoom{}}
	rig := newCoordRigWith(t, func(o *CoordinatorOptions) {
		o.BoxBudget = NewBoxBudget(memoryRoom(memory), nil)
		o.SeatStart = line.start
	})
	rig.line = line
	rig.withCap(2)
	holds := rig.withHold()
	for handle := range seats {
		rig.coordinator.attachInbox(handle, rigInbox)
	}
	// COUNTED, as a pass of the waiter has it before a turn asks.
	rig.coordinator.boxBudget.Recount(0, nil)
	return rig, holds
}

// lineSeats is what the engine says of each seat's next turn: what the case has of it,
// its run needing what the seat's mail that waits for room asked for, where some does.
type lineSeats struct {
	mu    sync.Mutex
	seats map[string]SeatStart
	asked map[string]RunRoom
}

func (s *lineSeats) start(handle string) SeatStart {
	s.mu.Lock()
	defer s.mu.Unlock()
	start := s.seats[handle]
	if needs, waits := s.asked[handle]; waits {
		start.Needs = needs
	}
	return start
}

// asks has handle's mail, which waits for room, ask for needs; none of it waiting any
// more, the seat is as the case has it again.
func (s *lineSeats) asks(handle string, needs RunRoom, waits bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.asked[handle] = needs; !waits {
		delete(s.asked, handle)
	}
}

// changes has the engine say start of handle's seat from now on, whatever its mail that
// waits asked for.
func (s *lineSeats) changes(handle string, start SeatStart) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.asked, handle)
	s.seats[handle] = start
}

// hostRoom is what a run that holds memory of the node's machine needs to start.
func hostRoom(memory int64) RunRoom { return RunRoom{Host: memoryRoom(memory)} }

// toldRoom is what a caller that asks before it decides is told of room for handle's turn.
func toldRoom(t *testing.T, rig *coordRig, handle string, needs RunRoom) bool {
	t.Helper()
	room, err := rig.coordinator.HasRoom(t.Context(), handle, "", needs)
	if err != nil {
		t.Fatal(err)
	}
	return room
}

// runsIn has a run of handle's seat at work in box, holding memory of the node.
func runsIn(t *testing.T, rig *coordRig, handle, box string, memory int64) {
	t.Helper()
	c := rig.coordinator
	w, err := c.reservingCount(PendingRun{TurnID: box, AgentHandle: handle, ConversationKey: box}, "", StatusLaunching)
	if err != nil {
		t.Fatal(err)
	}
	land(c, w)
	a, err := c.boxBudget.Admit(t.Context(), memoryRoom(memory), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	a.Bind(box, "the job in "+box)
}

// jobKnownOver is the node learning that the job in box is over: its room is given back, and
// its run, not collected yet, still holds its seat.
func jobKnownOver(rig *coordRig, box string) {
	rig.coordinator.boxBudget.JobOver(box, "the job in "+box)
}

// runOver ends the run of handle's seat in box: its slot and its room are given back.
func runOver(rig *coordRig, handle, box string) {
	c := rig.coordinator
	land(c, c.writingCount(PendingRun{TurnID: box, AgentHandle: handle, ConversationKey: box}, StatusRunning, ""))
	c.boxBudget.Release(box)
}

// asksRoom is a delivery of wake asking memory for its turn on handle's seat: the room
// it was given, nil for one told to wait, and whether it had waited before.
func asksRoom(t *testing.T, rig *coordRig, handle, wake string, memory int64) (*RoomClaim, bool) {
	t.Helper()
	return asks(t, rig, handle, wake, hostRoom(memory))
}

// asks is [asksRoom] for a turn whose run needs needs, in either place.
func asks(t *testing.T, rig *coordRig, handle, wake string, needs RunRoom) (*RoomClaim, bool) {
	t.Helper()
	// SAID BEFORE IT STANDS IN LINE, as the engine always has it: judged in between, a
	// seat whose run needs no room is called at once.
	rig.line.asks(handle, needs, true)
	claim, again, err := rig.coordinator.ClaimRoom(t.Context(),
		RoomAsk{Handle: handle, Wakes: []string{wake}, Needs: needs})
	if err != nil && !errors.Is(err, ErrNoRoom) || (err == nil) != (claim != nil) {
		t.Fatalf("%s asking room for %s = %v, %v", handle, wake, claim, err)
	}
	rig.coordinator.mu.Lock()
	_, waits := rig.coordinator.room.seats[handle]
	rig.coordinator.mu.Unlock()
	rig.line.asks(handle, needs, waits)
	return claim, again
}

// later moves the rig's clock on by d, once the line has been judged on all that moved: its
// loop reads the clock beside the case.
func later(rig *coordRig, d time.Duration) {
	synctest.Wait()
	rig.now = rig.now.Add(d)
}

// calledSeats is every seat whose mail that waits for room was handed back since the
// last look, once the line has been judged on all that moved.
func calledSeats(holds *holdSpy) []string {
	synctest.Wait()
	var seats []string
	for _, readmit := range holds.readmitted() {
		if handle, ok := strings.CutSuffix(readmit, "/"+RoomKey); ok {
			seats = append(seats, handle)
		}
	}
	slices.Sort(seats)
	return seats
}

// A MESSAGE WITH NO ROOM FOR ITS RUN WAITS ON ITS AGENT'S INBOX, and is handed back as
// a job's end makes room, its run not yet collected: its turn asks again and is given
// it, and nothing is left in line.
//
// Mutations, each red: tell the line nothing as a box's room is given back; hand back
// nothing for a called seat; leave what was given room in line; take a message that
// waited for a new one.
func TestAMessageWithNoRoomWaitsUntilARunGivesItsBack(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		rig, holds := lineRig(t, 4, map[string]SeatStart{"swe": {}, "qa": {}})
		runsIn(t, rig, "swe", "box-1", 3)
		if claim, again := asksRoom(t, rig, "qa", "w1", 3); claim != nil || again {
			t.Fatalf("a run past the room was given %v, had waited %v; want none, and its first wait", claim, again)
		}
		if _, again := asksRoom(t, rig, "qa", "w1", 3); !again {
			t.Fatal("a message asking a second time reads as one that never waited")
		}
		if got := calledSeats(holds); len(got) != 0 {
			t.Fatalf("%v called with no room, want nobody", got)
		}
		jobKnownOver(rig, "box-1")
		if got := calledSeats(holds); !slices.Equal(got, []string{"qa"}) {
			t.Fatalf("%v called as the run's room came back, want qa", got)
		}
		if claim, _ := asksRoom(t, rig, "qa", "w1", 3); claim == nil {
			t.Fatal("the called seat's message was given no room")
		}
		if held := rig.coordinator.boxBudget.Held(); held != memoryRoom(3) {
			t.Errorf("%+v is held for the turn, want its 3", held)
		}
		if waits := rig.coordinator.RoomWaits(); waits != (RoomWaits{}) {
			t.Errorf("once given its room the agent still waits: %+v", waits)
		}
		if claim, _ := asksRoom(t, rig, "qa", "w2", 1); claim == nil {
			t.Error("the agent's next message waits behind the one that was given its room")
		}
	})
}

// A TURN'S LAUNCH TAKES THE ROOM THE TURN WAS GIVEN, without waiting for it again and
// never held twice, and from then it is the launch's: the turn's own release gives
// nothing back. A turn that launches nothing gives it back itself.
//
// Mutations, each red: ask the launch's room anew beside the turn's; leave the claim
// with the turn once its launch has it; give nothing back at the turn's release.
func TestATurnsLaunchTakesTheRoomTheTurnWasGiven(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		rig, _ := lineRig(t, 4, map[string]SeatStart{"swe": {}})
		budget := rig.coordinator.boxBudget
		idle, _ := asksRoom(t, rig, "swe", "w1", 3)
		idle.Bind("t0")
		idle.Release()
		if held := budget.Held(); held != (BoxRoom{}) {
			t.Fatalf("%+v is held after a turn that launched nothing, want nothing", held)
		}

		claim, _ := asksRoom(t, rig, "swe", "w2", 3)
		claim.Bind("t1")
		req := launchReq("t1")
		req.BoxRoom = memoryRoom(3)
		room, err := rig.coordinator.admitBox(t.Context(), req)
		if err != nil || room.Holds() != memoryRoom(3) || budget.Held() != memoryRoom(3) {
			t.Fatalf("the launch holds %+v of %+v held (%v), want the turn's 3", room.Holds(), budget.Held(), err)
		}
		claim.Release()
		if held := budget.Held(); held != memoryRoom(3) {
			t.Errorf("%+v is held once the turn let go of what its launch took, want the launch's 3", held)
		}
	})
}

// A LAUNCH THAT NEEDS MORE THAN ITS TURN WAS GIVEN WAITS HOLDING NOTHING, or two could
// each wait for what the other holds; one that needs less gives the rest back.
//
// Mutations, each red: keep the turn's room while the launch waits; hold the turn's
// room for a launch that needs less.
func TestALaunchThatNeedsMoreThanItsTurnWasGivenWaitsHoldingNothing(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		rig, _ := lineRig(t, 10, map[string]SeatStart{"swe": {}, "qa": {}})
		budget := rig.coordinator.boxBudget
		runsIn(t, rig, "qa", "box-1", 6)
		claim, _ := asksRoom(t, rig, "swe", "w1", 3)
		granted := make(chan *BoxAdmission, 1)
		go func() {
			a, _ := budget.Admit(t.Context(), memoryRoom(5), claim.room, nil)
			granted <- a
		}()
		synctest.Wait()
		if held := budget.Held(); held != memoryRoom(6) {
			t.Fatalf("%+v is held while the launch waits, want the other run's 6 alone", held)
		}
		runOver(rig, "qa", "box-1")
		heavy := <-granted
		if heavy.Holds() != memoryRoom(5) || budget.Held() != memoryRoom(5) {
			t.Fatalf("the launch holds %+v of %+v held, want its 5", heavy.Holds(), budget.Held())
		}
		light, err := budget.Admit(t.Context(), memoryRoom(2), heavy, func() { t.Error("a launch that needs less waited") })
		if err != nil || light.Holds() != memoryRoom(2) || budget.Held() != memoryRoom(2) {
			t.Errorf("a launch of 2 on a turn's 5 holds %+v of %+v held (%v), want 2", light.Holds(), budget.Held(), err)
		}
	})
}

// THE LINE IS THE AGENT WITH THE FEWEST RUNS FIRST, THEN THE LONGEST WAIT, whichever
// asked first, and room for one calls one.
//
// Mutations, each red: order the line by its waits alone; by its runs alone; call
// every seat in line.
func TestTheLineIsTheFewestRunsThenTheLongestWait(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		rig, holds := lineRig(t, 6, map[string]SeatStart{"swe": {}, "busy": {}, "late": {}, "zoe": {}})
		runsIn(t, rig, "swe", "box-1", 3)
		runsIn(t, rig, "busy", "box-2", 3)
		for _, handle := range []string{"busy", "zoe", "late"} {
			if claim, _ := asksRoom(t, rig, handle, "a message to "+handle, 3); claim != nil {
				t.Fatalf("%s was given room on a full node", handle)
			}
			later(rig, time.Minute)
		}
		runOver(rig, "swe", "box-1")
		for _, want := range []string{"zoe", "late", "busy"} {
			if got := calledSeats(holds); !slices.Equal(got, []string{want}) {
				t.Fatalf("%v called with room for one, want %s", got, want)
			}
			claim, _ := asksRoom(t, rig, want, "a message to "+want, 3)
			if claim == nil {
				t.Fatalf("%s was called and given no room", want)
			}
			claim.Release()
		}
	})
}

// A HEAVY RUN IN LINE IS NEVER PASSED: room too small for it goes to nobody behind it,
// whether that one waits or has only now asked, and those that fit together are called
// together.
//
// Mutations, each red: skip a seat that does not fit; judge a new ask on the room
// alone; call the head alone.
func TestAHeavyRunInLineIsNeverPassed(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		rig, holds := lineRig(t, 10, map[string]SeatStart{"swe": {}, "qa": {}, "heavy": {}, "light": {}, "new": {}})
		runsIn(t, rig, "swe", "box-1", 5)
		runsIn(t, rig, "qa", "box-2", 5)
		asksRoom(t, rig, "heavy", "w1", 8)
		later(rig, time.Minute)
		asksRoom(t, rig, "light", "w2", 2)
		runOver(rig, "qa", "box-2")
		if got := calledSeats(holds); len(got) != 0 {
			t.Fatalf("%v called past a heavier run ahead, want nobody", got)
		}
		later(rig, time.Minute)
		if toldRoom(t, rig, "new", hostRoom(2)) {
			t.Error("a turn is told it has the room a heavier run ahead waits for")
		}
		if claim, _ := asksRoom(t, rig, "new", "w3", 2); claim != nil {
			t.Fatal("a new message took the room a heavier run ahead waits for")
		}
		runOver(rig, "swe", "box-1")
		if got := calledSeats(holds); !slices.Equal(got, []string{"heavy", "light"}) {
			t.Fatalf("%v called with room for the first two, want both", got)
		}
	})
}

// A CALLED SEAT KEEPS ITS PLACE UNTIL ITS MAIL ASKS, so nobody behind it takes the room
// it was called for meanwhile, FOR AS LONG AS A CALL LASTS: mail held up on its way
// gives its place up, and asks when it comes.
//
// Mutations, each red: take a called seat out of line; let no call lapse; call a seat
// again while its mail is on its way.
func TestACalledSeatKeepsItsPlaceForAsLongAsACallLasts(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		rig, holds := lineRig(t, 4, map[string]SeatStart{"swe": {}, "qa": {}, "pm": {}})
		runsIn(t, rig, "swe", "box-1", 4)
		asksRoom(t, rig, "qa", "w1", 3)
		runOver(rig, "swe", "box-1")
		if got := calledSeats(holds); !slices.Equal(got, []string{"qa"}) {
			t.Fatalf("%v called, want qa", got)
		}
		later(rig, roomCallLife-time.Second)
		if claim, _ := asksRoom(t, rig, "pm", "w2", 3); claim != nil {
			t.Fatal("a message behind took the room qa was called for")
		}
		unread := BoxRoom{Memory: math.MaxInt64, CPU: math.MaxInt64}
		rig.coordinator.boxBudget.Observe(unread, nil)
		if got := calledSeats(holds); len(got) != 0 {
			t.Fatalf("%v called with qa's mail on its way, want nobody", got)
		}
		later(rig, time.Second)
		rig.coordinator.boxBudget.Observe(unread, nil)
		if got := calledSeats(holds); !slices.Equal(got, []string{"pm"}) {
			t.Fatalf("%v called once qa's call lapsed, want pm", got)
		}
		if claim, _ := asksRoom(t, rig, "pm", "w2", 3); claim == nil {
			t.Fatal("pm was called and given no room")
		}
		if claim, _ := asksRoom(t, rig, "qa", "w1", 3); claim != nil {
			t.Fatal("qa's late mail was given room there is not")
		}
		if waits := rig.coordinator.RoomWaits(); waits.Agents != 1 || waits.Seat != "qa" {
			t.Errorf("qa's late mail stands in line as %+v, want its wait", waits)
		}
	})
}

// A MESSAGE NEVER PASSES ITS AGENT'S OLDER MAIL: one that comes while that waits for
// room, or is on its way back, joins it, and all of it is handed back again, in the
// order it came.
//
// Mutations, each red: give a newer message the room its agent's older mail was called
// for; leave the seat uncalled with the newer one aside.
func TestAMessageNeverPassesItsAgentsOlderMail(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		rig, holds := lineRig(t, 10, map[string]SeatStart{"swe": {}, "qa": {}})
		runsIn(t, rig, "swe", "box-1", 9)
		asksRoom(t, rig, "qa", "older", 3)
		runOver(rig, "swe", "box-1")
		if got := calledSeats(holds); !slices.Equal(got, []string{"qa"}) {
			t.Fatalf("%v called, want qa", got)
		}
		if claim, _ := asksRoom(t, rig, "qa", "newer", 3); claim != nil {
			t.Fatal("a newer message started before its agent's older one")
		}
		if got := calledSeats(holds); !slices.Equal(got, []string{"qa"}) {
			t.Fatalf("%v called with the newer message aside beside the older, want qa again", got)
		}
		for _, wake := range []string{"older", "newer"} {
			if claim, _ := asksRoom(t, rig, "qa", wake, 3); claim == nil {
				t.Fatalf("the %s message was given no room, with room for both", wake)
			}
		}
	})
}

// AN AGENT WITH A RUN GOING LEAVES AN IDLE ONE ROOM TO START, the most any idle seat's
// first run would take now: one that could not start for another reason, or has no
// room as it is, or has a run already, keeps nothing free. A first run asks for no
// more than its own.
//
// Mutations, each red: leave nothing free; leave room for a paused seat, for one whose
// run would not fit, or for one with a run; ask a first run to leave any.
func TestAnAgentWithARunLeavesAnIdleOneRoomToStart(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		qa    SeatStart
		qaRun int64
		asker string
		given bool
	}{
		"what is left is an idle agent's":    {qa: SeatStart{Needs: hostRoom(4)}, asker: "swe"},
		"room for both":                      {qa: SeatStart{Needs: hostRoom(3)}, asker: "swe", given: true},
		"the other agent is paused":          {qa: SeatStart{Needs: hostRoom(4), Held: true}, asker: "swe", given: true},
		"the other agent has no room anyway": {qa: SeatStart{Needs: hostRoom(8)}, asker: "swe", given: true},
		"the other agent has a run":          {qa: SeatStart{Needs: hostRoom(3)}, qaRun: 1, asker: "swe", given: true},
		"an idle agent asks":                 {qa: SeatStart{Needs: hostRoom(4)}, asker: "pm", given: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				rig, _ := lineRig(t, 10, map[string]SeatStart{"swe": {}, "pm": {}, "qa": tc.qa})
				runsIn(t, rig, "swe", "box-1", 3)
				if tc.qaRun > 0 {
					runsIn(t, rig, "qa", "box-2", tc.qaRun)
				}
				if got := toldRoom(t, rig, tc.asker, hostRoom(4)); got != tc.given {
					t.Errorf("%s is told it has room: %v, want %v", tc.asker, got, tc.given)
				}
				if claim, _ := asksRoom(t, rig, tc.asker, "w1", 4); (claim != nil) != tc.given {
					t.Errorf("%s was given %v, want room given: %v", tc.asker, claim, tc.given)
				}
			})
		})
	}
}

// A SEAT THAT COULD NOT START HOLDS NOBODY BACK: its mail keeps waiting, uncalled, and
// the room goes to whoever is behind it.
//
// Mutation: call a seat whatever holds it, and it goes red.
func TestASeatThatCouldNotStartHoldsNobodyBack(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		rig, holds := lineRig(t, 4, map[string]SeatStart{"swe": {}, "held": {Held: true}, "qa": {}})
		runsIn(t, rig, "swe", "box-1", 3)
		asksRoom(t, rig, "held", "w1", 3)
		later(rig, time.Minute)
		asksRoom(t, rig, "qa", "w2", 3)
		runOver(rig, "swe", "box-1")
		if got := calledSeats(holds); !slices.Equal(got, []string{"qa"}) {
			t.Fatalf("%v called, want qa, with the seat before it held", got)
		}
	})
}

// MAIL THAT NO LONGER WAITS FOR ROOM LEAVES THE LINE: gone, waiting for something else,
// or its seat handed on, it keeps no place, and the one behind it is called.
//
// Mutations, each red: leave the wakes in line; judge the line at no leaving.
func TestMailThatNoLongerWaitsForRoomLeavesTheLine(t *testing.T) {
	t.Parallel()
	for name, leaves := range map[string]func(*Coordinator){
		"the mail is gone":   func(c *Coordinator) { c.LeaveRoomLine("first", []string{"w1"}) },
		"the seat is let go": func(c *Coordinator) { c.ReleaseSeat("first") },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				rig, holds := lineRig(t, 10, map[string]SeatStart{"swe": {}, "first": {}, "second": {}})
				runsIn(t, rig, "swe", "box-1", 5)
				asksRoom(t, rig, "first", "w1", 9)
				later(rig, time.Minute)
				asksRoom(t, rig, "second", "w2", 5)
				if got := calledSeats(holds); len(got) != 0 {
					t.Fatalf("%v called past the first in line, want nobody", got)
				}
				leaves(rig.coordinator)
				if got := calledSeats(holds); !slices.Equal(got, []string{"second"}) {
					t.Fatalf("%v called once the first left the line, want the second", got)
				}
			})
		})
	}
}

// A SEAT THAT COMES BACK TO THE NODE HAS NOTHING IN LINE. What waited when it was let go went
// with it, and new mail behind that would wait for what never comes back.
//
// Mutation: keep a released seat's place.
func TestASeatThatComesBackHasNothingInLine(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		rig, _ := lineRig(t, 10, map[string]SeatStart{"swe": {}, "qa": {}})
		runsIn(t, rig, "swe", "box-1", 5)
		if claim, _ := asksRoom(t, rig, "qa", "w1", 9); claim != nil {
			t.Fatal("the premise: the first message was given room beside a run it does not fit")
		}
		rig.coordinator.ReleaseSeat("qa")
		runOver(rig, "swe", "box-1")
		rig.coordinator.attachInbox("qa", rigInbox)
		if claim, _ := asksRoom(t, rig, "qa", "w2", 9); claim == nil {
			t.Error("a new message waits behind one the seat took with it, on a node with room for it")
		}
	})
}

// A WAITING AGENT IS JUDGED BY WHAT ITS RUN NEEDS NOW, whatever its message asked for:
// its company may have made its boxes smaller since, or larger, or moved them off this
// machine. One whose run needs none of it any more is called at once, unless something
// else holds it, and keeps nobody behind it waiting.
//
// Mutations, each red: judge the line by what each message asked for; leave a seat that
// needs none in line; call none but those there is room for; call it whatever holds it.
func TestAWaitingAgentIsJudgedByWhatItsRunNeedsNow(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		qa      SeatStart
		called  []string
		waiting int
	}{
		"as much as it asked for":      {qa: SeatStart{Needs: hostRoom(5)}, waiting: 2},
		"less":                         {qa: SeatStart{Needs: hostRoom(2)}, called: []string{"qa"}, waiting: 2},
		"none of this machine":         {called: []string{"pm", "qa"}, waiting: 1},
		"none, but a person paused it": {qa: SeatStart{Held: true}, called: []string{"pm"}, waiting: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				rig, holds := lineRig(t, 10, map[string]SeatStart{"swe": {}, "qa": {}, "pm": {}})
				runsIn(t, rig, "swe", "box-1", 7)
				asksRoom(t, rig, "qa", "w1", 5)
				later(rig, time.Minute)
				asksRoom(t, rig, "pm", "w2", 3)
				if got := calledSeats(holds); len(got) != 0 {
					t.Fatalf("the premise: %v called behind a run that does not fit, want nobody", got)
				}
				rig.line.changes("qa", tc.qa)
				rig.coordinator.boxBudget.Observe(BoxRoom{Memory: math.MaxInt64, CPU: math.MaxInt64}, nil)
				if got := calledSeats(holds); !slices.Equal(got, tc.called) {
					t.Errorf("%v called once qa's run needs %+v, want %v", got, tc.qa.Needs, tc.called)
				}
				if got := rig.coordinator.RoomWaits().Agents; got != tc.waiting {
					t.Errorf("%d agents wait for room once qa's run needs %+v, want %d", got, tc.qa.Needs, tc.waiting)
				}
			})
		})
	}
}

// AN INBOX FULL OF MAIL WAITING FOR ROOM IS HELD, though no run of the seat's holds it,
// until the seat is called: what came after it waits on the broker, in order.
//
// Mutation: hold an inbox for its runs alone, and it goes red.
func TestAnInboxFullOfMailWaitingForRoomIsHeldUntilItIsCalled(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		rig, holds := lineRig(t, 4, map[string]SeatStart{"swe": {}, "qa": {}})
		runsIn(t, rig, "swe", "box-1", 3)
		asksRoom(t, rig, "qa", "w1", 3)
		if !rig.coordinator.HoldForAside(t.Context(), "qa", RoomKey, func() bool { return true }) || !holds.holding("qa") {
			t.Fatal("an inbox holding as many waiting for room as it keeps was left open")
		}
		runOver(rig, "swe", "box-1")
		if got := calledSeats(holds); !slices.Equal(got, []string{"qa"}) || holds.holding("qa") {
			t.Fatalf("%v called, qa's inbox held %v; want qa called and its inbox open", got, holds.holding("qa"))
		}
	})
}

// WHO WAITS FOR ROOM IS COUNTED WITH THE LAUNCHES THAT DO, by agent and from its oldest
// message, but not an agent with a run going: it is at work, and waits for the sharing
// of the room.
//
// Mutations, each red: count an agent with a run; date an agent's wait by its newest
// message; say nothing is short.
func TestAnAgentWithNoRunWaitingForRoomIsCounted(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		rig, _ := lineRig(t, 4, map[string]SeatStart{"swe": {}, "qa": {}, "pm": {}})
		runsIn(t, rig, "swe", "box-1", 3)
		asksRoom(t, rig, "swe", "w0", 3)
		began := rig.now.Add(time.Minute)
		for _, ask := range [][2]string{{"qa", "w1"}, {"pm", "w2"}, {"qa", "w3"}} {
			later(rig, time.Minute)
			asksRoom(t, rig, ask[0], ask[1], 3)
		}
		if got, want := rig.coordinator.RoomWaits(),
			(RoomWaits{Agents: 2, Seat: "qa", Since: began, Short: memoryRoom(2)}); got != want {
			t.Errorf("two idle agents waiting read %+v, want %+v", got, want)
		}
	})
}

// A MEET'S TURN TAKES ITS ROOM WITH ITS SLOT, OR SAYS THERE IS NONE: refused, the seat
// has no slot reserved and stands in no line, since the meet's callers wait for the
// answer. Given, the claim is one run of the seat's, its turn's launch takes the room
// over, and every way the claim ends gives it back.
//
// Mutations, each red: claim a slot with no room; put a refused seat in line; count the
// claim as two runs; leave the room held at the lapse, the release, the seat's handing
// on, or the binder's release of a launch that got as far as its row.
func TestAMeetsTurnTakesItsRoomWithItsSlotOrSaysThereIsNone(t *testing.T) {
	t.Parallel()
	ask := func(conversation string) MeetAsk {
		return MeetAsk{Handle: "swe", Conversation: conversation, Meet: uuid.New(), Needs: hostRoom(3)}
	}
	synctest.Test(t, func(t *testing.T) {
		// Needing room, or the line would not count swe though it stood there.
		rig, _ := lineRig(t, 4, map[string]SeatStart{"swe": {Needs: hostRoom(3)}, "qa": {}})
		c, budget := rig.coordinator, rig.coordinator.boxBudget
		runsIn(t, rig, "qa", "box-1", 3)
		if _, err := c.ClaimMeet(t.Context(), ask("full")); !errors.Is(err, ErrNoRoom) {
			t.Fatalf("a meet's claim on a full node = %v, want ErrNoRoom", err)
		}
		if got, waits := c.SeatCount("swe"), c.RoomWaits(); got.Reserved != 0 || waits != (RoomWaits{}) {
			t.Fatalf("a refused claim left %+v reserved and %+v in line, want neither", got, waits)
		}
		runOver(rig, "qa", "box-1")

		bind := func(id uuid.UUID, turn string) func() {
			release, err := c.BindMeetClaim(id, turn)
			if err != nil {
				t.Fatal(err)
			}
			return release
		}
		for _, end := range []struct {
			name string
			ends func(id uuid.UUID)
		}{
			{"its lapse", func(uuid.UUID) { rig.fireRetries() }},
			{"its caller's release", func(id uuid.UUID) { c.ReleaseMeetClaim(id) }},
			{"its binder's release", func(id uuid.UUID) { bind(id, "tb")() }},
			{"the release of a launch that got no box", func(id uuid.UUID) {
				release := bind(id, "tr")
				if err := enter(c, "tr", "the release of a launch that got no box"); err != nil {
					t.Fatal(err)
				}
				release()
				leave(c, "tr", "the release of a launch that got no box")
			}},
			{"its seat's handing on", func(uuid.UUID) { c.ReleaseSeat("swe") }},
		} {
			id, err := c.ClaimMeet(t.Context(), ask(end.name))
			if err != nil || budget.Held() != memoryRoom(3) {
				t.Fatalf("%s: the claim = %v with %+v held, want its 3", end.name, err, budget.Held())
			}
			c.mu.Lock()
			running := c.runningLocked("swe")
			c.mu.Unlock()
			if running != 1 {
				t.Errorf("%s: the seat has %d runs with one claimed, want 1", end.name, running)
			}
			end.ends(id)
			if held := budget.Held(); held != (BoxRoom{}) {
				t.Fatalf("%+v is held after %s, want nothing", held, end.name)
			}
		}
	})
	synctest.Test(t, func(t *testing.T) {
		rig, _ := lineRig(t, 4, map[string]SeatStart{"swe": {}})
		c := rig.coordinator
		id, err := c.ClaimMeet(t.Context(), ask("work"))
		if err != nil {
			t.Fatal(err)
		}
		release, err := c.BindMeetClaim(id, "t1")
		if err != nil {
			t.Fatal(err)
		}
		req := launchReq("t1")
		req.BoxRoom = memoryRoom(3)
		if room, err := c.admitBox(t.Context(), req); err != nil || room.Holds() != memoryRoom(3) {
			t.Fatalf("the meet's launch holds %+v (%v), want its claim's 3", room.Holds(), err)
		}
		release()
		if held := c.boxBudget.Held(); held != memoryRoom(3) {
			t.Errorf("%+v is held once the claim's binder let go, want the launch's 3", held)
		}
	})
}

// THE ROOM OF A TURN SOMEBODY WAITS FOR IS GIVEN NOW OR NOT AT ALL: refused, its seat
// stands in no line, and nobody hands it anything back once there is room. It passes no
// agent in line before it. Given, the room is its turn's until its launch takes it.
//
// Mutations, each red: put a refused one in line; judge it on the room alone; hold the
// room beside what its launch asks for; take room given to no turn yet for anybody's.
func TestTheRoomOfATurnSomebodyWaitsForIsGivenNowOrNotAtAll(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		rig, holds := lineRig(t, 4, map[string]SeatStart{"swe": {}, "qa": {}, "pm": {}})
		c, budget := rig.coordinator, rig.coordinator.boxBudget
		now := func(memory int64) (*RoomClaim, error) { return c.RoomNow(t.Context(), "swe", "", hostRoom(memory)) }
		runsIn(t, rig, "qa", "box-1", 3)
		if claim, err := now(3); claim != nil || !errors.Is(err, ErrNoRoom) {
			t.Fatalf("on a full node it was given %v, %v; want ErrNoRoom", claim, err)
		}
		if waits := c.RoomWaits(); waits != (RoomWaits{}) {
			t.Errorf("refused, its seat waits for room: %+v", waits)
		}
		asksRoom(t, rig, "pm", "w1", 3)
		runOver(rig, "qa", "box-1")
		if got := calledSeats(holds); !slices.Equal(got, []string{"pm"}) {
			t.Fatalf("%v called as room came, want pm alone", got)
		}
		if claim, err := now(2); claim != nil || !errors.Is(err, ErrNoRoom) {
			t.Errorf("it was given %v, %v of the room pm was called for", claim, err)
		}
		given, _ := asksRoom(t, rig, "pm", "w1", 3)
		given.Release()

		claim, err := now(3)
		if err != nil || budget.Held() != memoryRoom(3) {
			t.Fatalf("with room it was given %v, %v and the node holds %+v, want its 3", claim, err, budget.Held())
		}
		if c.LetRoomGo("") {
			t.Error("room given to a turn not named yet was let go by one with no name")
		}
		claim.Bind("t1")
		req := launchReq("t1")
		req.BoxRoom = memoryRoom(3)
		if room, err := c.admitBox(t.Context(), req); err != nil || room.Holds() != memoryRoom(3) ||
			budget.Held() != memoryRoom(3) {
			t.Errorf("its launch holds %+v of %+v held (%v), want its turn's 3", room.Holds(), budget.Held(), err)
		}
		if claim, err := c.RoomNow(t.Context(), "qa", "", RunRoom{}); claim != nil || err != nil {
			t.Errorf("a run needing none was given %v, %v on a full node; want it to start", claim, err)
		}
	})
}

// A MEET'S START THAT LET ITS ROOM GO KEEPS ITS SLOT, AND ASKS AGAIN AS THE RUN THAT SLOT
// IS FOR: it is no run beside itself, so its agent's first run leaves an idle one no
// room, and what it is given counts as no second run. Another turn of the seat is one
// beside it.
//
// Mutations, each red: count the claim's slot as a run beside its own turn, as room is
// asked after or taken; take any turn of the seat for the claim's; count what the start
// is given as another run; say it had room it had let go already.
func TestAMeetsStartAsksAgainAsTheRunItsClaimReserved(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		rig, _ := lineRig(t, 4, map[string]SeatStart{"swe": {}, "qa": {Needs: hostRoom(4)}})
		c, budget := rig.coordinator, rig.coordinator.boxBudget
		id, err := c.ClaimMeet(t.Context(), MeetAsk{Handle: "swe", Conversation: "work", Meet: uuid.New(), Needs: hostRoom(3)})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.BindMeetClaim(id, "t-meet"); err != nil {
			t.Fatal(err)
		}
		if !c.LetRoomGo("t-meet") || c.LetRoomGo("t-meet") {
			t.Error("a start with room said it had none, or one that let it go that it had some")
		}
		if held, count := budget.Held(), c.SeatCount("swe"); held != (BoxRoom{}) || count.Reserved != 1 {
			t.Fatalf("the start let go of its room: %+v is held and %+v reserved, want nothing and its slot", held, count)
		}
		for turn, want := range map[string]bool{"another": false, "t-meet": true} {
			if room, err := c.HasRoom(t.Context(), "swe", turn, hostRoom(3)); err != nil || room != want {
				t.Errorf("turn %s is told of room: %v, %v; want %v", turn, room, err, want)
			}
		}
		if claim, err := c.RoomNow(t.Context(), "swe", "another", hostRoom(3)); claim != nil {
			t.Errorf("a turn beside the start took the room an idle agent needs (%v)", err)
		}
		if claim, err := c.RoomNow(t.Context(), "swe", "t-meet", hostRoom(3)); claim == nil {
			t.Fatalf("the start asking again was given no room: %v", err)
		}
		c.mu.Lock()
		running := c.runningLocked("swe")
		c.mu.Unlock()
		if running != 1 {
			t.Errorf("the seat has %d runs with its start alone, want 1", running)
		}
	})
}

// AN ASK FOR ROOM NAMES ITS MESSAGES, or a refused one could never be called, and a
// run that takes none of the node's room asks for none.
//
// Mutations, each red: put an ask with no messages in line; refuse a run that needs
// nothing on a full node.
func TestAnAskForRoomNamesItsMessages(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		rig, _ := lineRig(t, 4, map[string]SeatStart{"swe": {}, "qa": {}})
		runsIn(t, rig, "swe", "box-1", 4)
		if _, _, err := rig.coordinator.ClaimRoom(t.Context(), RoomAsk{Handle: "qa", Needs: hostRoom(1)}); err == nil ||
			errors.Is(err, ErrNoRoom) {
			t.Errorf("an ask naming no messages = %v, want it refused as one", err)
		}
		claim, _, err := rig.coordinator.ClaimRoom(t.Context(), RoomAsk{Handle: "qa", Wakes: []string{"w1"}})
		if claim != nil || err != nil || !toldRoom(t, rig, "qa", RunRoom{}) {
			t.Errorf("a run needing no room was given %v, %v on a full node; want it to start", claim, err)
		}
	})
}

// WHAT ELSE USES THE MACHINE COUNTS AGAINST A NEW TURN, since a run's word is only on
// what it may take itself: its memory against every turn, and its processors only
// against an agent's further run, since a busy machine slows runs and ends none. What
// was not measured holds nothing back, and with no run at work one can always start.
//
// Mutations, each red: count what runs use as something else's; take all a run uses as
// its own, past what it holds; count busy processors against a first run, or none
// against a further one; take unlisted boxes as using nothing; count something else
// with nothing at work.
func TestWhatElseUsesTheMachineCountsAgainstANewTurn(t *testing.T) {
	t.Parallel()
	unread := BoxRoom{Memory: math.MaxInt64, CPU: math.MaxInt64}
	uses := func(memory, cpu int64) []BoxUsed {
		return []BoxUsed{{Box: "box-1", Turn: "t1", Uses: BoxRoom{Memory: memory, CPU: cpu}}}
	}
	for name, tc := range map[string]struct {
		free    BoxRoom
		used    []BoxUsed
		further bool
		idle    bool
		fits    bool
	}{
		"the rest is free":                        {free: BoxRoom{Memory: 8, CPU: 3500}, used: uses(2, 500), further: true, fits: true},
		"something else holds memory":             {free: BoxRoom{Memory: 4, CPU: 3500}, used: uses(2, 500)},
		"the run holds more than its word":        {free: BoxRoom{Memory: 3, CPU: 3500}, used: uses(7, 500)},
		"busy processors, an agent's first run":   {free: BoxRoom{Memory: 8}, used: uses(2, 500), fits: true},
		"busy processors, its further run":        {free: BoxRoom{Memory: 8}, used: uses(2, 500), further: true},
		"busy with the run's own work":            {free: BoxRoom{Memory: 8, CPU: 3000}, used: uses(2, 1000), further: true, fits: true},
		"nothing measured":                        {free: unread, further: true, fits: true},
		"boxes not listed":                        {free: BoxRoom{Memory: 5, CPU: 3000}, further: true, fits: true},
		"a full machine with none of its at work": {idle: true, further: true, fits: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := NewBoxBudget(BoxRoom{Memory: 10, CPU: 4000}, nil)
			if !tc.idle {
				a, err := b.Admit(t.Context(), BoxRoom{Memory: 3, CPU: 1000}, nil, nil)
				if err != nil {
					t.Fatal(err)
				}
				a.Bind("box-1", "job-1")
			}
			b.Observe(tc.free, tc.used)
			turn := turnRoom{needs: RunRoom{Host: BoxRoom{Memory: 4, CPU: 1000}}, further: tc.further}
			if got := b.fits(turn); got != tc.fits {
				t.Errorf("a turn beside %+v of others' fits: %v (short of %+v), want %v", b.Others(), got, b.lacks(turn),
					tc.fits)
			}
		})
	}
}

// A BOX BEING SET UP IS ITS LAUNCH'S, found by the turn it was made for: the node knows it
// by its id only once its job starts, and what its set-up uses would count twice until
// then, as the launch's room and as something else's. No more of it than the launch
// holds, no other turn's box, and none a job holds already. The room is 10 of memory and
// 4 cores; the run at work holds 3 and 1, and the launch 4 and 1.
//
// Mutations, each red: count no box for a launch; count one whatever its turn; count a
// box its turn's job holds twice; or all that a box uses past what its launch holds.
func TestABoxBeingSetUpIsItsLaunchs(t *testing.T) {
	t.Parallel()
	box := func(id, turn string, memory, cpu int64) BoxUsed {
		return BoxUsed{Box: id, Turn: turn, Uses: BoxRoom{Memory: memory, CPU: cpu}}
	}
	for name, tc := range map[string]struct {
		launch string
		used   []BoxUsed
		others BoxRoom
	}{
		"its own box":                {launch: "t2", used: []BoxUsed{box("box-1", "t1", 2, 500), box("box-2", "t2", 1, 300)}},
		"more than the launch holds": {launch: "t2", used: []BoxUsed{box("box-1", "t1", 2, 500), box("box-2", "t2", 6, 1200)}, others: BoxRoom{Memory: 2, CPU: 200}},
		"another turn's box":         {launch: "t2", used: []BoxUsed{box("box-1", "t1", 2, 500), box("box-2", "t3", 1, 300)}, others: BoxRoom{Memory: 1, CPU: 300}},
		"a turn whose job is at work": {launch: "t1", used: []BoxUsed{box("box-1", "t1", 2, 500), box("box-2", "t3", 1, 300)},
			others: BoxRoom{Memory: 1, CPU: 300}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := NewBoxBudget(BoxRoom{Memory: 10, CPU: 4000}, nil)
			admits := func(turn string, memory int64) *BoxAdmission {
				a, err := b.Admit(t.Context(), BoxRoom{Memory: memory, CPU: 1000}, nil, nil)
				if err != nil {
					t.Fatal(err)
				}
				a.For(turn)
				return a
			}
			admits("t1", 3).Bind("box-1", "job-1")
			admits(tc.launch, 4)
			free := b.Room()
			for _, u := range tc.used {
				free = free.minus(u.Uses)
			}
			b.Observe(free, tc.used)
			if got := b.Others(); got != tc.others {
				t.Errorf("%+v is counted as something else's, want %+v", got, tc.others)
			}
		})
	}
}

// A LAUNCH WAITING FOR ROOM GOES BEFORE A TURN NOT STARTED: it holds its seat and the
// node's turn, where a turn not started holds nothing.
//
// Mutation: judge a turn on what is held alone, and it goes red.
func TestALaunchWaitingForRoomGoesBeforeATurn(t *testing.T) {
	t.Parallel()
	b := NewBoxBudget(memoryRoom(10), nil)
	first, err := b.Admit(t.Context(), memoryRoom(6), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	first.Bind("box-1", "job-1")
	launch, turn := waiting(t, b, 5), turnRoom{needs: hostRoom(2)}
	if b.fits(turn) || b.take(turn) != nil {
		t.Fatal("a turn took room a launch waits for")
	}
	b.Release("box-1")
	<-launch
	if a := b.take(turn); a == nil || a.Holds() != memoryRoom(2) {
		t.Errorf("a turn was given %v once the launch was let in, want its 2", a)
	}
}
