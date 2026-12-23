package sandbox

import (
	"context"
	"errors"
	"time"

	"github.com/crewlet/crewlet/internal/backoff"
)

// launchOpening is a launch from its row's first write to the one that names
// its box. A turn's first launch opens its row at once. A relaunch RESERVES its
// job on the claim it is made under ([PendingStore.ReserveLaunch]) and opens it
// once its box is made, so one that gets no box gives the claim back with what
// the claim holds: a person's answer, or a finished round. See the package doc,
// "Launching a run".
type launchOpening struct {
	c     *Coordinator
	m     *Manager
	req   LaunchRequest
	row   PendingRun
	from  string
	fence Fence

	// reserved says the row is still the claim; false once the job is opened.
	reserved bool
	// box is the job's own box, killed where the launch goes no further; kept
	// says it is not this launch's to kill until the row names it: the turn's
	// previous box continued in, or the one its conversation's last turn left.
	// reused is the first of the two.
	box    Sandbox
	kept   bool
	reused bool
	// priorGone says the box the claim names was reclaimed for this job's.
	priorGone bool
}

// begin opens the launch's row, or reserves its job on the turn's claim.
func (o *launchOpening) begin(ctx context.Context) (PendingRun, error) {
	if o.from == StatusResumed {
		held, reserved, err := o.c.pending.ReserveLaunch(ctx, o.row, o.fence)
		if err != nil {
			return PendingRun{}, err
		}
		if reserved {
			o.reserved, o.row.Reserved = true, held.LaunchID
			o.c.keepOnlyStopOf(o.req.Turn.TurnID, held.LaunchID)
			return held, nil
		}
	}
	return o.open(ctx)
}

// open opens the job on its row, and tells what waits on it: the record holds
// the turn's notes from here ([LaunchRequest.Recorded]), and the job this one
// replaced is over, with the wakes it never read.
func (o *launchOpening) open(ctx context.Context) (PendingRun, error) {
	c, turn := o.c, o.req.Turn.TurnID
	opened, err := c.openLaunch(ctx, o.row, o.from, o.fence)
	if err != nil {
		return PendingRun{}, err
	}
	o.reserved = false
	if o.req.Recorded != nil {
		o.req.Recorded(opened.LaunchID)
	}
	if c.wakesEnded != nil && len(opened.Prior.Wakes) > 0 {
		c.wakesEnded(ctx, opened, opened.Prior.Wakes)
	}
	c.keepOnlyStopOf(turn, opened.LaunchID)
	// NOR IS A CLOCK ON THE STORE OF THE LAST JOB'S HOST this job's, nor a
	// re-fire's announcement of it this node still owes: that job's run settled
	// here, whatever it came to ([hostUnsettled], [refirePublish]).
	c.mu.Lock()
	c.runSettledLocked(turn)
	c.mu.Unlock()
	return opened, nil
}

// attach names the job's box on its row right before the job starts, answering
// the row as opened: in the write that opens a reserved job, or in one of its
// own.
//
// A WRITE THE STORE DID NOT ANSWER IS ASKED AGAIN within [openRetryBudget]: it
// goes on from whichever part of it landed, and given up on, the job's ending
// takes with it what the claim held.
func (o *launchOpening) attach(ctx context.Context, opened PendingRun, box BoxRef) (PendingRun, error) {
	if !o.reserved {
		return opened, o.c.pending.AttachSandbox(ctx, o.req.Turn.TurnID, box, o.fence)
	}
	if box.Since.IsZero() {
		box.Since = opened.LaunchOpened
	}
	o.row.Box = &box
	var (
		now PendingRun
		err error
	)
	askCtx, cancel := context.WithTimeout(ctx, openRetryBudget)
	defer cancel()
	for attempt := 1; ; attempt++ {
		now, err = o.open(askCtx)
		if _, unanswered := errors.AsType[*UnopenedLaunchError](err); !unanswered {
			break
		}
		log.InfoContext(ctx, "sandbox_launch_unanswered", "turn_id", o.req.Turn.TurnID, "launch_id", o.row.Reserved,
			"attempt", attempt, "error", err.Error())
		select {
		case <-askCtx.Done():
			return opened, err
		case <-time.After(backoff.Doubling(attempt, o.c.sessionRetry, sessionRetryCeiling)):
		}
	}
	if err != nil {
		return opened, err
	}
	now.Prior, now.OpenedAfter = opened.Prior, opened.OpenedAfter
	return now, nil
}

// openRetryBudget bounds the asks of the write that opens a reserved job on its
// row and in its log: long enough for the coordination store to elect a leader,
// as a turn's begin waits ([beginRecordBudget]), with the job's box idle.
const openRetryBudget = 15 * time.Second

// fail closes the launch that cannot go on because of cause. Opened, its run is
// ended ([Coordinator.abandon]). Reserved, the claim is given back: this
// launch's own box is killed, a box it only took is left, and the job goes off
// the row, for the resume that fails with it to hand back whole.
func (o *launchOpening) fail(ctx context.Context, cause error) {
	c, req := o.c, o.req
	if o.reserved {
		if unopened, ok := errors.AsType[*UnopenedLaunchError](cause); ok &&
			c.endLaunch(ctx, req, o.fence, unopened.LaunchID, false) {
			// THE JOB MAY BE ON THE ROW, and is: ended, that job alone.
			o.reserved = false
			if req.Recorded != nil {
				req.Recorded(unopened.LaunchID)
			}
			if o.box != nil {
				c.killLaunched(ctx, o.m, req, o.box.ID())
			}
			return
		}
	}
	if !o.reserved {
		id := ""
		if o.box != nil {
			id = o.box.ID()
		}
		c.abandon(ctx, o.m, req, o.fence, id)
		return
	}
	switch {
	case o.box != nil && !o.kept:
		c.killLaunched(ctx, o.m, req, o.box.ID())
	case o.reused:
		// PAUSED AGAIN, as its collection left it and its row still says.
		pauseCtx, cancel := detached(ctx)
		if err := o.box.Pause(pauseCtx); err != nil {
			log.WarnContext(ctx, "sandbox_pause_failed", "turn_id", req.Turn.TurnID, "error", err.Error())
		}
		cancel()
	}
	writeCtx, done := detachedEnding(ctx)
	defer done()
	if o.priorGone {
		c.keepOutcome(writeCtx, req.Turn.TurnID)
	}
	callCtx, callDone := c.endingCall(writeCtx)
	defer callDone()
	if _, err := c.pending.WithdrawLaunch(callCtx, req.Turn.TurnID, o.row.Reserved, o.priorGone); err != nil {
		log.WarnContext(ctx, "sandbox_launch_not_withdrawn", "turn_id", req.Turn.TurnID, "error", err.Error(),
			"detail", "the claim still names the job this launch gave up; its hand-back takes it off")
		if o.priorGone {
			c.mu.Lock()
			c.boxesLeft[req.Turn.TurnID] = true
			c.mu.Unlock()
		}
	}
	log.InfoContext(ctx, "sandbox_launch_given_back", "turn_id", req.Turn.TurnID,
		"agent", req.Turn.AgentHandle, "launch_id", o.row.Reserved, "error", cause.Error(),
		"detail", "the relaunch did not start its job, so the run keeps the answer or the finished round it "+
			"was resumed with")
}

// reclaimsBox has a launch that fails from here reclaim its box, whichever it is.
func (o *launchOpening) reclaimsBox() {
	o.kept, o.priorGone = false, o.priorGone || o.reused
}

// killLaunched reclaims a box a launch made and gave up, through the cell it was
// made in, under a context of its own.
func (c *Coordinator) killLaunched(ctx context.Context, m *Manager, req LaunchRequest, sandboxID string) {
	killCtx, cancel := detached(ctx)
	defer cancel()
	provider, err := m.Provider(req.Spec.Placement)
	if err != nil {
		log.WarnContext(ctx, "sandbox_launch_reclaim_no_backend",
			"sandbox_id", sandboxID, "placement", string(req.Spec.Placement), "error", err.Error())
		return
	}
	if err := provider.Kill(killCtx, sandboxID); err != nil {
		log.WarnContext(ctx, "sandbox_launch_reclaim_failed", "sandbox_id", sandboxID, "error", err.Error())
		return
	}
	c.boxGone(sandboxID)
}

// noteOutcome keeps in this node's memory what the box of a claimed job was
// read to hold, for as long as the turn it resumes may relaunch.
func (c *Coordinator) noteOutcome(run PendingRun, result Result, ended bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.outcomes[run.TurnID] = outcomeOf(run.LaunchID, result, ended)
}

// forgetOutcome drops what [Coordinator.noteOutcome] kept for the turn.
func (c *Coordinator) forgetOutcome(turnID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.outcomes, turnID)
}

// keepOutcome writes the collected job's result beside its row, its box gone:
// the retry reads it in the box's place ([Coordinator.collect]). Warn-only: a
// retry that finds neither carries the round on as one whose box was lost.
func (c *Coordinator) keepOutcome(ctx context.Context, turnID string) {
	c.mu.Lock()
	kept, ok := c.outcomes[turnID]
	c.mu.Unlock()
	if !ok {
		return
	}
	callCtx, done := c.endingCall(ctx)
	defer done()
	if err := c.pending.KeepOutcome(callCtx, PendingRun{TurnID: turnID, LaunchID: kept.Launch}, kept); err != nil {
		log.WarnContext(ctx, "sandbox_outcome_not_kept", "turn_id", turnID, "launch_id", kept.Launch,
			"error", err.Error(), "detail", "the job's box was reclaimed and its result could not be kept; the "+
				"round is carried on as one whose box was lost")
	}
}

// keepOnlyStopOf drops the stop kept of the turn's last launch, which is not
// this one's: the job launch is new. One decided on launch since its row or its
// claim named it is kept.
func (c *Coordinator) keepOnlyStopOf(turnID, launch string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if kept, ok := c.launchStops[turnID]; ok && kept.launch != launch {
		delete(c.launchStops, turnID)
	}
}

// forgetLaunchStop drops the stop kept for the turn's launch.
func (c *Coordinator) forgetLaunchStop(turnID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.launchStops, turnID)
}
