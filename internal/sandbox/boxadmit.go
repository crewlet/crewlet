package sandbox

import (
	"context"
	"fmt"
	"sync"
	"time"
)

// A LAUNCH WAITS FOR ITS BOX'S MEMORY (docs/concepts/code-sandbox.md, "A
// launch waits for its node's memory"): a launch the engine weighed
// ([LaunchRequest.BoxWeight]) is admitted against the node's box line before
// it gets a box ([BoxBudget]). It waits for jobs at work alone: a box whose job
// is over holds nothing, whatever it is kept for ([PendingRun.jobAtWork]).

// BoxBudget is the node's box budget, nil where it keeps no line.
func (c *Coordinator) BoxBudget() *BoxBudget { return c.boxBudget }

// admitBox holds req's weight of the node's box line, waiting in arrival order
// where it does not fit, the row marked as waiting meanwhile. The admission is
// given back unbound by its caller's release where the launch gets no box
// ([BoxAdmission.Release]).
func (c *Coordinator) admitBox(ctx context.Context, req LaunchRequest) (*BoxAdmission, error) {
	if req.BoxWeight <= 0 || c.boxBudget.Line() == 0 {
		return &BoxAdmission{}, nil
	}
	if err := c.boxesCounted(ctx); err != nil {
		return nil, err
	}
	waited := false
	waiting := func() {
		waited = true
		c.memoryWaits.add(req.Turn.TurnID, req.Turn.AgentHandle, c.now())
		log.InfoContext(ctx, "sandbox_launch_waits_for_memory", "turn_id", req.Turn.TurnID,
			"agent", req.Turn.AgentHandle, "harness", req.Spec.Harness, "weight", req.BoxWeight,
			"held", c.boxBudget.Held(), "line", c.boxBudget.Line(),
			"detail", "the node's memory for its boxes' harness runs is held by runs at work; the launch "+
				"waits its turn, and a run gives its memory back once its job is over")
		c.markMemoryWait(ctx, req)
	}
	admission, err := c.boxBudget.Admit(ctx, req.BoxWeight, waiting)
	if waited {
		c.memoryWaits.done(req.Turn.TurnID)
	}
	if err != nil {
		return nil, fmt.Errorf("sandbox: waiting for the node's memory for the run's box: %w", err)
	}
	return admission, nil
}

// MemoryWaits is what this node says of the launches waiting for its box line
// now: how many, and the one waiting longest. From this coordinator's memory,
// each counted from the moment its row is marked waiting until its admission
// returns, granted or given up; internal/engine raises `box_memory_held` on it.
func (c *Coordinator) MemoryWaits() MemoryWaits { return c.memoryWaits.read() }

// MemoryWaits is the launches waiting for the node's box line
// ([Coordinator.MemoryWaits]).
type MemoryWaits struct {
	// Launches is how many wait; Seat is the seat of the one waiting longest
	// and Since when it began, on this coordinator's clock. Zero where none
	// waits.
	Launches int
	Seat     string
	Since    time.Time
}

// memoryWaits is the launches waiting now, by turn.
type memoryWaits struct {
	mu    sync.Mutex
	turns map[string]memoryWait
}

// memoryWait is one waiting launch: its seat, and since when.
type memoryWait struct {
	seat  string
	since time.Time
}

func (w *memoryWaits) add(turn, seat string, since time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.turns == nil {
		w.turns = map[string]memoryWait{}
	}
	w.turns[turn] = memoryWait{seat: seat, since: since}
}

func (w *memoryWaits) done(turn string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.turns, turn)
}

// read is the count and the longest wait, ties to the lower seat.
func (w *memoryWaits) read() MemoryWaits {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out MemoryWaits
	for _, m := range w.turns {
		out.Launches++
		if out.Launches == 1 || m.since.Before(out.Since) || (m.since.Equal(out.Since) && m.seat < out.Seat) {
			out.Seat, out.Since = m.seat, m.since
		}
	}
	return out
}

// markMemoryWait records on the launch's row that it waits for the node's
// memory ([PendingRun.MemoryWaitSince]), which every reader of the run shows;
// warn-only, as the wait goes on whether or not it is shown.
func (c *Coordinator) markMemoryWait(ctx context.Context, req LaunchRequest) {
	if err := c.pending.MarkMemoryWait(ctx, req.Turn.TurnID, c.now()); err != nil {
		log.WarnContext(ctx, "sandbox_memory_wait_unmarked", "turn_id", req.Turn.TurnID, "error", err.Error())
	}
}

// boxesCounted counts the budget from the store before its first admission,
// where no pass of the waiter has: the jobs at work on this node's host from
// before it started hold their weight from the start.
func (c *Coordinator) boxesCounted(ctx context.Context) error {
	c.boxStart.Lock()
	defer c.boxStart.Unlock()
	if c.boxBudget.Counted() {
		return nil
	}
	mark := c.boxBudget.Mark()
	runs, err := c.pending.ListActive(ctx)
	if err != nil {
		return fmt.Errorf("sandbox: reading which boxes hold this node's memory: %w", err)
	}
	c.recountBoxes(ctx, mark, runs)
	return nil
}

// BoxPass is one pass of the node's waiter over runs, listed after mark
// ([BoxBudget.Mark]): the budget recounted from them.
func (c *Coordinator) BoxPass(ctx context.Context, mark uint64, runs []PendingRun) {
	if c.boxBudget.Line() == 0 {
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
				hold.Weight = run.BoxWeight
			}
			held[run.SandboxID] = hold
		}
	}
	if corrected := c.boxBudget.Recount(mark, held); corrected != 0 {
		log.WarnContext(ctx, "sandbox_box_budget_corrected", "bytes", corrected, "held", c.boxBudget.Held(),
			"detail", "the node's box budget held a weight for a job no run's row names, or missed one at "+
				"work; a job's end did not give its weight back, which this recount healed")
	}
}

// jobAtWork reports whether run's row has its job at work in its box, which is
// what holds the box's weight ([BoxBudget]): launched into it and not claimed, or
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

// boxGone gives back the weight box held, killed by a teardown.
func (c *Coordinator) boxGone(box string) { c.boxBudget.Release(box) }
