package sandbox

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"time"
)

// A LAUNCH WAITS FOR ITS BOX'S MEMORY (docs/concepts/code-sandbox.md, "A
// launch waits for its node's memory"): a launch the engine weighed
// ([LaunchRequest.BoxWeight]) is admitted against the node's box line before
// it gets a box ([BoxBudget]), and where the head of the queue does not fit,
// the paused boxes that hold nothing but a fast resume are reclaimed for it
// first, the longest paused first ([Coordinator.makeRoom]).

// BoxBudget is the node's box budget, nil where it keeps no line.
func (c *Coordinator) BoxBudget() *BoxBudget { return c.boxBudget }

// admitBox holds req's weight of the node's box line, waiting in arrival order
// where it does not fit, the row marked as waiting meanwhile. prior is the box
// the row names, set aside where it is on this node's host ([BoxBudget.Admit]).
// The admission is given back unbound by its caller's release where the launch
// gets no box ([BoxAdmission.Release]).
func (c *Coordinator) admitBox(ctx context.Context, req LaunchRequest, prior PriorBox) (*BoxAdmission, error) {
	if req.BoxWeight <= 0 || c.boxBudget.Line() == 0 {
		return &BoxAdmission{}, nil
	}
	if err := c.boxesCounted(ctx); err != nil {
		return nil, err
	}
	own := ""
	if prior.SandboxID != "" && prior.ReachableFrom(c.node) {
		own = prior.SandboxID
	}
	waited := false
	waiting := func() {
		waited = true
		c.memoryWaits.add(req.Turn.TurnID, req.Turn.AgentHandle, c.now())
		log.InfoContext(ctx, "sandbox_launch_waits_for_memory", "turn_id", req.Turn.TurnID,
			"agent", req.Turn.AgentHandle, "harness", req.Spec.Harness, "weight", req.BoxWeight,
			"held", c.boxBudget.Held(), "line", c.boxBudget.Line(),
			"detail", "the node's memory for its boxes' harness runs is held by other runs; the launch "+
				"waits its turn, and paused boxes whose session is kept are reclaimed for it first")
		c.markMemoryWait(ctx, req)
		c.makeRoom(ctx, nil)
	}
	admission, err := c.boxBudget.Admit(ctx, own, req.BoxWeight, waiting)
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

// boxesCounted recounts the budget from the store once before its first
// admission: boxes a run of this node's left on its host before it started
// hold their weight from the start, not from the waiter's first pass.
func (c *Coordinator) boxesCounted(ctx context.Context) error {
	c.boxStart.Lock()
	defer c.boxStart.Unlock()
	if c.boxStarted {
		return nil
	}
	mark := c.boxBudget.Mark()
	runs, err := c.pending.ListActive(ctx)
	if err != nil {
		return fmt.Errorf("sandbox: reading which boxes hold this node's memory: %w", err)
	}
	c.recountBoxes(ctx, mark, runs)
	c.boxStarted = true
	return nil
}

// BoxPass is one pass of the node's waiter over runs, listed after mark
// ([BoxBudget.Mark]): the budget recounted from them, and room made for the
// head of the queue where it waits.
func (c *Coordinator) BoxPass(ctx context.Context, mark uint64, runs []PendingRun) {
	if c.boxBudget.Line() == 0 {
		return
	}
	c.recountBoxes(ctx, mark, runs)
	c.makeRoom(ctx, runs)
}

// recountBoxes hands the budget the weight of each box on this node's host a
// run names, logging any correction: a teardown that missed its release.
func (c *Coordinator) recountBoxes(ctx context.Context, mark uint64, runs []PendingRun) {
	held := map[string]int64{}
	for _, run := range runs {
		if run.LaunchNode == c.node && run.SandboxID != "" && run.BoxWeight > 0 {
			held[run.SandboxID] = run.BoxWeight
		}
	}
	if corrected := c.boxBudget.Recount(mark, held); corrected != 0 {
		log.WarnContext(ctx, "sandbox_box_budget_corrected", "bytes", corrected, "held", c.boxBudget.Held(),
			"detail", "the node's box budget held a weight no run's row named, or missed one a row names; "+
				"a box was torn down without its weight given back, which this recount healed")
	}
}

// makeRoom reclaims the paused boxes on this node's host that hold nothing but
// a fast resume ([reclaimableForMemory]), the longest paused first, until the
// head of the box budget's queue fits; runs is a listing to choose from, nil
// to read one. Each through the pause reaper's own path ([reapPause]).
func (c *Coordinator) makeRoom(ctx context.Context, runs []PendingRun) {
	short := c.boxBudget.Short()
	if short == 0 {
		return
	}
	if runs == nil {
		listed, err := c.pending.ListActive(ctx)
		if err != nil {
			log.WarnContext(ctx, "sandbox_memory_reclaim_unread", "error", err.Error())
			return
		}
		runs = listed
	}
	type held struct {
		run   PendingRun
		since time.Time
	}
	var paused []held
	for _, run := range runs {
		if run.LaunchNode != c.node || run.BoxWeight <= 0 || !reclaimableForMemory(run) {
			continue
		}
		since, _ := run.HeldSince()
		paused = append(paused, held{run, since})
	}
	slices.SortFunc(paused, func(a, b held) int { return a.since.Compare(b.since) })
	for _, p := range paused {
		if short <= 0 {
			return
		}
		// THE FLIP UNDER A TEARDOWN'S GRACE, as the reaper's: once won, the
		// kill follows whatever the launch's own context does.
		flip := func() (bool, error) {
			write, cancel := c.rowContext(ctx, discardGrace)
			defer cancel()
			return c.pending.ExpirePause(write, p.run.TurnID)
		}
		won, killed := reapPause(ctx, c.mgr(), p.run, flip)
		if !won {
			continue
		}
		if killed {
			c.boxBudget.Release(p.run.SandboxID)
		}
		short -= p.run.BoxWeight
		c.boxBudget.reclaimed()
		log.InfoContext(ctx, "sandbox_pause_reclaimed_for_memory", "turn_id", p.run.TurnID,
			"agent", p.run.AgentHandle, "sandbox_id", p.run.SandboxID, "box_killed", killed,
			"weight", p.run.BoxWeight, "paused_for_s", c.now().Sub(p.since).Seconds(),
			"detail", "a launch waits for the node's memory, and this paused box held only a fast resume: "+
				"its session is kept, so the answer's run continues it in a fresh box")
	}
}

// reclaimableForMemory reports whether run's box is a paused one a launch
// waiting for the node's memory may reclaim before its pause TTL: parked on a
// person, as the pause reaper's are ([pauseExpired]), with its job's session
// kept whole, so the box holds nothing but a fast resume. Its job's newest
// capture is final and landed, and no save of the turn may still land: a box
// whose take was refused, or still lands, holds the only copy of the job's
// work since the turn's kept session, and keeps its weight until its TTL.
func reclaimableForMemory(run PendingRun) bool {
	if run.Ending != nil || (run.Status != StatusAwaiting && run.Status != StatusAnswered) {
		return false
	}
	if _, held := run.HeldSince(); !held {
		return false
	}
	newest := run.Capture
	return newest != nil && newest.LaunchSeq == run.LaunchSeq && newest.Final &&
		newest.State == CaptureLanded && run.savingTake() == nil
}

// reapPause reclaims a paused box as the pause reaper does: the row's flip
// first, through flip ([PendingStore.ExpirePause]), and the box killed by id
// only once the flip won, so an answer claiming the run meanwhile is never
// resumed on a box being destroyed. Reports whether the flip won and the box
// was killed; a failed kill leaves the box to its host's sweep.
func reapPause(ctx context.Context, manager *Manager, run PendingRun, flip func() (bool, error)) (won, killed bool) {
	won, err := flip()
	if err != nil || !won {
		return false, false
	}
	// THE KILL OUTLIVES ITS CALLER'S BOUND, a teardown's context of its own:
	// the flip has released the row, so a kill cut short would hold the box
	// until its host's sweep came round.
	killCtx, cancel := detached(ctx)
	defer cancel()
	// Kill by id: Connect would auto-resume the box, letting its frozen
	// processes run again purely to shut them down.
	provider, err := manager.Provider(Placement(run.Placement))
	if err != nil {
		log.WarnContext(ctx, "sandbox_pause_reap_no_backend",
			"turn_id", run.TurnID, "placement", run.Placement, "error", err.Error())
		return true, false
	}
	if err := provider.Kill(killCtx, run.SandboxID); err != nil {
		// THE ROW IS RELEASED EITHER WAY: the box keeps the record of its run,
		// which no row names now, so its host's sweep tries again.
		log.WarnContext(ctx, "sandbox_pause_reap_kill_failed",
			"turn_id", run.TurnID, "sandbox_id", run.SandboxID, "error", err.Error())
		return true, false
	}
	return true, true
}

// boxGone gives back the weight box held, killed by a teardown.
func (c *Coordinator) boxGone(box string) { c.boxBudget.Release(box) }
