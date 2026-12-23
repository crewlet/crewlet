package sandbox

import (
	"context"
	"fmt"
	"sync"
	"time"
)

// A LAUNCH IS ADMITTED TO ITS NODE'S ROOM (docs/concepts/code-sandbox.md, "A message
// waits for room on its node"): one whose room the engine reckoned
// ([LaunchRequest.BoxRoom]) is admitted against the node's before it gets a box
// ([BoxBudget]). A turn's first launch takes what the turn was given as it started
// (roomline.go); a turn's later one, and one that needs more than that, waits here. It
// waits for jobs at work alone: a box whose job is over holds nothing, whatever it is
// kept for ([PendingRun.jobAtWork]).

// BoxBudget is the node's box budget, nil where it keeps no room for boxes.
func (c *Coordinator) BoxBudget() *BoxBudget { return c.boxBudget }

// admitBox holds the room req's run needs on the node, waiting in arrival order
// where it does not fit, the row marked as waiting meanwhile. The admission is
// given back unbound by its caller's release where the launch gets no box
// ([BoxAdmission.Release]). A PERSON'S STOP OF THE RUN ENDS THE WAIT, as its
// caller's end does, and is its error: the launch would else hold its turn and
// its place in the line for as long as other runs hold the room.
func (c *Coordinator) admitBox(ctx context.Context, req LaunchRequest) (*BoxAdmission, error) {
	had := c.roomGiven(req.Turn.TurnID, req.Spec.Placement)
	if req.BoxRoom.Memory <= 0 || !c.boxBudget.keeps() {
		had.Release()
		return &BoxAdmission{}, nil
	}
	if err := c.boxesCounted(ctx); err != nil {
		had.Release()
		return nil, err
	}
	waitCtx, stop := context.WithCancel(ctx)
	defer stop()
	defer c.launchWaits(req.Turn.TurnID, stop)()
	waited := false
	waiting := func() {
		if waitCtx.Err() != nil {
			return // Over already: it says nothing of a wait it does not make.
		}
		waited = true
		c.roomWaits.add(req.Turn.TurnID, req.Turn.AgentHandle, c.now())
		log.InfoContext(ctx, "sandbox_launch_waits_for_room", "turn_id", req.Turn.TurnID,
			"agent", req.Turn.AgentHandle, "harness", req.Spec.Harness, "needs", req.BoxRoom,
			"held", c.boxBudget.Held(), "room", c.boxBudget.Room(),
			"detail", "the room the node has for runs is held by runs at work; the launch waits its "+
				"turn, and a run gives its room back once its job is over")
		c.markRoomWait(ctx, req, c.now())
	}
	admission, err := c.boxBudget.Admit(waitCtx, req.BoxRoom, had, waiting)
	if waited {
		c.roomWaits.done(req.Turn.TurnID)
		if err == nil {
			c.markRoomWait(ctx, req, time.Time{})
		}
	}
	if err != nil {
		if over := c.launchOver(ctx, req); over != nil {
			return nil, over
		}
		return nil, fmt.Errorf("sandbox: waiting for room on the node for the run's box: %w", err)
	}
	admission.For(req.Turn.TurnID)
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

// RoomWaits is what this node says of the launches and the agents waiting for room on
// it now: how many, the one waiting longest, and what is short. From this
// coordinator's memory, a launch counted from the moment its row is marked waiting
// until its admission returns, granted or given up, and an agent while its mail is in
// line and it has no run: one with a run going is at work, and its next waiting is
// the sharing of the room. internal/engine raises `box_room_held` on it.
func (c *Coordinator) RoomWaits() RoomWaits {
	waits := c.roomWaits.read()
	j := &roomJudge{c: c, starts: c.seatStarts(), now: c.now()}
	c.mu.Lock()
	defer c.mu.Unlock()
	line := j.line()
	waits.agents(line)
	switch {
	case waits.Launches > 0:
		waits.Short = c.boxBudget.Short()
	case waits.Agents > 0:
		waits.Short = c.boxBudget.lacks(line[0].asks(nil, RunRoom{}))
	}
	return waits
}

// PodWaits is what this node says of the agents waiting for room in the boxes'
// namespace now, those [Coordinator.RoomWaits] would count and as the quota was last read
// (kube_room.go). internal/engine raises `box_quota_held` on it.
func (c *Coordinator) PodWaits() RoomWaits {
	j := &roomJudge{c: c, starts: c.seatStarts(), now: c.now(), pod: true}
	c.mu.Lock()
	defer c.mu.Unlock()
	var waits RoomWaits
	if waits.agents(j.line()); waits.Agents > 0 {
		waits.QuotaShort = c.room.podsLack.String()
	}
	return waits
}

// RoomWaits is what waits for room in one place ([Coordinator.RoomWaits],
// [Coordinator.PodWaits]).
type RoomWaits struct {
	// Launches is how many launches wait, and Agents how many agents with no run
	// whose mail does; Seat is the seat of the one waiting longest and Since when it
	// began, on this coordinator's clock. Zero where none waits.
	Launches, Agents int
	Seat             string
	Since            time.Time

	// Short is how much more room the first in line needs than is free on the node, and
	// QuotaShort what the namespace's quota lacks for its box, in words.
	Short      BoxRoom
	QuotaShort string
}

// agents takes in the seats at the head of line with no run, which come first in it.
func (w *RoomWaits) agents(line []roomTurn) {
	for _, turn := range line {
		if turn.running > 0 {
			return
		}
		w.add(turn.handle, turn.since)
		w.Agents++
	}
}

// add takes one more wait, of seat since at, into the longest; ties to the lower seat.
func (w *RoomWaits) add(seat string, at time.Time) {
	if w.Since.IsZero() || at.Before(w.Since) || (at.Equal(w.Since) && seat < w.Seat) {
		w.Seat, w.Since = seat, at
	}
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

// read is the count and the longest wait.
func (w *roomWaits) read() RoomWaits {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := RoomWaits{Launches: len(w.turns)}
	for _, m := range w.turns {
		out.add(m.seat, m.since)
	}
	return out
}

// markRoomWait records on the launch's row since when it waits for room on the
// node ([PendingRun.RoomWaitSince]), zero once it no longer does, which every
// reader of the run shows; warn-only, as the launch goes on whether or not it is
// shown.
func (c *Coordinator) markRoomWait(ctx context.Context, req LaunchRequest, since time.Time) {
	if err := c.pending.MarkRoomWait(ctx, req.Turn.TurnID, since); err != nil {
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
// it before it reads the box ([Coordinator.readBox]), or hands its claim back
// where it finds the job at work ([errJobAtWork]). A job its node found over under
// a row still reading as running is the budget's to know ([BoxBudget.JobOver]).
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
