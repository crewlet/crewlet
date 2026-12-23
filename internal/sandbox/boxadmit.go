package sandbox

import (
	"context"
	"fmt"
	"sync"
	"time"
)

// A LAUNCH WAITS FOR ROOM ON ITS NODE (docs/concepts/code-sandbox.md, "A launch
// waits for room on its node"): a launch whose room the engine reckoned
// ([LaunchRequest.BoxRoom]) is admitted against the node's before it gets a box
// ([BoxBudget]). It waits for jobs at work alone: a box whose job is over holds
// nothing, whatever it is kept for ([PendingRun.jobAtWork]).

// BoxBudget is the node's box budget, nil where it keeps no room for boxes.
func (c *Coordinator) BoxBudget() *BoxBudget { return c.boxBudget }

// admitBox holds the room req's run needs on the node, waiting in arrival order
// where it does not fit, the row marked as waiting meanwhile. The admission is
// given back unbound by its caller's release where the launch gets no box
// ([BoxAdmission.Release]). A PERSON'S STOP OF THE RUN ENDS THE WAIT, as its
// caller's end does, and is its error: the launch would else hold its turn and
// its place in the line for as long as other runs hold the room.
func (c *Coordinator) admitBox(ctx context.Context, req LaunchRequest) (*BoxAdmission, error) {
	if req.BoxRoom.Memory <= 0 || !c.boxBudget.keeps() {
		return &BoxAdmission{}, nil
	}
	if err := c.boxesCounted(ctx); err != nil {
		return nil, err
	}
	waited := false
	waiting := func() {
		waited = true
		c.roomWaits.add(req.Turn.TurnID, req.Turn.AgentHandle, c.now())
		log.InfoContext(ctx, "sandbox_launch_waits_for_room", "turn_id", req.Turn.TurnID,
			"agent", req.Turn.AgentHandle, "harness", req.Spec.Harness, "needs", req.BoxRoom,
			"held", c.boxBudget.Held(), "room", c.boxBudget.Room(),
			"detail", "the room the node has for runs is held by runs at work; the launch waits its "+
				"turn, and a run gives its room back once its job is over")
		c.markRoomWait(ctx, req)
	}
	waitCtx, stop := context.WithCancel(ctx)
	defer stop()
	defer c.launchWaits(req.Turn.TurnID, stop)()
	admission, err := c.boxBudget.Admit(waitCtx, req.BoxRoom, waiting)
	if waited {
		c.roomWaits.done(req.Turn.TurnID)
	}
	if err != nil {
		if over := c.launchOver(ctx, req); over != nil {
			return nil, over
		}
		return nil, fmt.Errorf("sandbox: waiting for room on the node for the run's box: %w", err)
	}
	return admission, nil
}

// launchWaits lets a person's stop of turn's run end its launch's wait through
// stop ([Coordinator.noteLaunchStop]), one kept already at once, until the func
// it answers is called.
func (c *Coordinator) launchWaits(turn string, stop context.CancelFunc) func() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.roomStops[turn] = stop
	if _, stopped := c.launchStops[turn]; stopped {
		stop()
	}
	return func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		delete(c.roomStops, turn)
	}
}

// RoomWaits is what this node says of the launches waiting for room on it now:
// how many, the one waiting longest, and what is short. From this coordinator's
// memory, each counted from the moment its row is marked waiting until its
// admission returns, granted or given up; internal/engine raises `box_room_held`
// on it.
func (c *Coordinator) RoomWaits() RoomWaits {
	waits := c.roomWaits.read()
	if waits.Launches > 0 {
		waits.Short = c.boxBudget.Short()
	}
	return waits
}

// RoomWaits is the launches waiting for room on the node ([Coordinator.RoomWaits]).
type RoomWaits struct {
	// Launches is how many wait; Seat is the seat of the one waiting longest
	// and Since when it began, on this coordinator's clock. Zero where none
	// waits.
	Launches int
	Seat     string
	Since    time.Time

	// Short is how much more room the first in line needs than is free
	// ([BoxBudget.Short]).
	Short BoxRoom
}

// roomWaits is the launches waiting now, by turn.
type roomWaits struct {
	mu    sync.Mutex
	turns map[string]roomWait
}

// roomWait is one waiting launch: its seat, and since when.
type roomWait struct {
	seat  string
	since time.Time
}

func (w *roomWaits) add(turn, seat string, since time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.turns == nil {
		w.turns = map[string]roomWait{}
	}
	w.turns[turn] = roomWait{seat: seat, since: since}
}

func (w *roomWaits) done(turn string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.turns, turn)
}

// read is the count and the longest wait, ties to the lower seat.
func (w *roomWaits) read() RoomWaits {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out RoomWaits
	for _, m := range w.turns {
		out.Launches++
		if out.Launches == 1 || m.since.Before(out.Since) || (m.since.Equal(out.Since) && m.seat < out.Seat) {
			out.Seat, out.Since = m.seat, m.since
		}
	}
	return out
}

// markRoomWait records on the launch's row that it waits for room on the node
// ([PendingRun.RoomWaitSince]), which every reader of the run shows;
// warn-only, as the wait goes on whether or not it is shown.
func (c *Coordinator) markRoomWait(ctx context.Context, req LaunchRequest) {
	if err := c.pending.MarkRoomWait(ctx, req.Turn.TurnID, c.now()); err != nil {
		log.WarnContext(ctx, "sandbox_room_wait_unmarked", "turn_id", req.Turn.TurnID, "error", err.Error())
	}
}

// boxesCounted counts the budget from the store before its first admission,
// where no pass of the waiter has: the jobs at work on this node's host from
// before it started hold their room from the start.
func (c *Coordinator) boxesCounted(ctx context.Context) error {
	c.boxStart.Lock()
	defer c.boxStart.Unlock()
	if c.boxBudget.Counted() {
		return nil
	}
	mark := c.boxBudget.Mark()
	runs, err := c.pending.ListActive(ctx)
	if err != nil {
		return fmt.Errorf("sandbox: reading which boxes hold room on this node: %w", err)
	}
	c.recountBoxes(ctx, mark, runs)
	return nil
}

// BoxPass is one pass of the node's waiter over runs, listed after mark
// ([BoxBudget.Mark]): the budget recounted from them.
func (c *Coordinator) BoxPass(ctx context.Context, mark uint64, runs []PendingRun) {
	if !c.boxBudget.keeps() {
		return
	}
	c.recountBoxes(ctx, mark, runs)
}

// recountBoxes hands the budget what each box on this node's host a run names
// holds for that run's job, logging any correction ([BoxBudget.Recount]).
func (c *Coordinator) recountBoxes(ctx context.Context, mark uint64, runs []PendingRun) {
	held := map[string]BoxHold{}
	for _, run := range runs {
		if run.LaunchNode == c.node && run.SandboxID != "" {
			hold := BoxHold{Launch: run.LaunchID}
			if run.jobAtWork() {
				hold.Room = run.BoxRoom
			}
			held[run.SandboxID] = hold
		}
	}
	if corrected := c.boxBudget.Recount(mark, held); corrected != 0 {
		log.WarnContext(ctx, "sandbox_box_budget_corrected", "bytes", corrected, "held", c.boxBudget.Held(),
			"detail", "the node's box budget held room for a job no run's row names, or missed one at "+
				"work; a job's end did not give its room back, which this recount healed")
	}
}

// jobAtWork reports whether run's row has its job at work in its box, which is
// what holds the box's room ([BoxBudget]): launched into it and not claimed, or
// in its harness's own passes, which run on whatever the turn does. Claimed,
// parked, read back or paused, the job is over: a collection ends what is left of
// it before it reads the box ([Coordinator.readBox]). A job its node found over
// under a row still reading as running is the budget's to know
// ([BoxBudget.JobOver]).
func (r PendingRun) jobAtWork() bool {
	if p := r.JobPasses(); p != nil {
		return p.Over == "" && !p.Collected
	}
	switch r.Status {
	case StatusLaunching, StatusRunning:
		return !r.Launch.Collected && !r.Paused()
	}
	return false
}

// boxGone gives back the room box held, killed by a teardown.
func (c *Coordinator) boxGone(box string) { c.boxBudget.Release(box) }
