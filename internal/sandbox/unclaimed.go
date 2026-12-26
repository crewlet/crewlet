package sandbox

import (
	"context"
	"errors"
	"fmt"
)

// # A finished job whose turn may not go on yet
//
// A job's box is read by the claim of its completion, which waits for as long as the seat may start no
// turn: its model's limit, a pause, a spent budget, a node at its turns. Hours, or a week, in which
// what the job came to is in its box alone and goes with that box's host. So where a completion has
// brought nobody for a poll interval ([Waiter.keeps]), the host keeps the job's result itself, with
// everything a claim's read of the box does ([Coordinator.readBoxFor]) and nothing a claim does: the run
// stays running and unclaimed. Its claim reads the box again, or goes by what is kept
// ([Coordinator.jobResult]), and charges what the job spent.

// KeepUnclaimed keeps what run's job came to, its box on this node's host and nobody come for it yet
// ([WaiterOptions.Keep]). It returns at once: the read is the coordinator's own work, which its stop
// gives one grace to end ([Coordinator.Stop]).
func (c *Coordinator) KeepUnclaimed(run PendingRun) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	c.inflight.Go(func() { c.keepUnclaimed(c.life, run) })
}

// keepUnclaimed is [Coordinator.KeepUnclaimed]'s read, said once it is done. Not where it never began, or
// this node stopped: what the job came to is still in its box, and is asked for again.
func (c *Coordinator) keepUnclaimed(ctx context.Context, run PendingRun) {
	kept, err := c.readUnclaimed(ctx, run)
	switch {
	case kept:
		log.InfoContext(ctx, "sandbox_result_kept", "turn_id", run.TurnID, "launch_id", run.LaunchID,
			"agent", run.AgentHandle, "sandbox_id", run.SandboxID,
			"detail", "the run's job is over and its turn can't go on yet; what it came to is saved, so it "+
				"no longer depends on this node or its box")
	case err != nil && !errors.Is(err, errReadUnstarted) && ctx.Err() == nil:
		log.WarnContext(ctx, "sandbox_result_unkept", "turn_id", run.TurnID, "launch_id", run.LaunchID,
			"agent", run.AgentHandle, "sandbox_id", run.SandboxID, "error", err.Error(),
			"detail", "the run's job is over and its turn can't go on yet; what it came to could not be "+
				"saved, so it is in its box alone until this node's next try, a few minutes at most from now")
	}
}

// readUnclaimed reads run's job's box and keeps what it came to, reporting whether it did. Nothing is
// read where another read of the box is under way here, which keeps what it finds, where the whole
// result is kept already, or where the box is the claim's to read ([Coordinator.unclaimed]).
//
// THE READ HAS NO CLAIM TO END WITH, so it is given the time a peer would wait for it
// ([BoxReadBudget]), and once this node stops, the grace of everything it has under way ([detach]).
func (c *Coordinator) readUnclaimed(ctx context.Context, run PendingRun) (bool, error) {
	end, begun := c.readUnlessRead(run)
	if !begun {
		return false, nil
	}
	defer end()
	asking, asked := c.rowReadContext(ctx, sessionRecordBudget)
	stored, found, err := c.pending.Outcome(asking, run)
	asked()
	if err != nil || (found && !stored.Answer) {
		return false, err
	}
	collecting, err := c.collectionSlot(ctx, run.TurnID)
	if err != nil {
		return false, err
	}
	defer collecting()
	free, release := detach(ctx)
	defer release()
	reading, cancel := context.WithTimeout(free, BoxReadBudget(run, BoxReadCollect, c.threadTraits(run.Harness)))
	defer cancel()
	run, mine, err := c.unclaimed(reading, run)
	if err != nil || !mine {
		return false, err
	}
	result, ended, err := c.readBoxFor(reading, run, BoxReadCollect, nodeOf(run.Owner) != c.node)
	if err != nil {
		return false, err
	}
	keeping, kept := c.detachedRecord(ctx)
	defer kept()
	return c.pending.KeepOutcome(keeping, run, outcomeOf(run.LaunchID, result, ended))
}

// unclaimed is run as its row has it now, and whether its whole job may be read with no claim: the job and
// what its harness did after its turn are over and in its box, and nobody has claimed or ended the run.
//
// NOT ONE WHOSE HARNESS MAY HAVE CONNECTED ITS BRIDGE UNRECORDED: only the node that holds the seat can
// tell ([Coordinator.settledConnect]), and read as one that never did, the run says that it had no tools.
func (c *Coordinator) unclaimed(ctx context.Context, run PendingRun) (PendingRun, bool, error) {
	asking, asked := c.rowReadContext(ctx, sessionRecordBudget)
	now, found, err := c.pending.Get(asking, run.TurnID)
	asked()
	switch {
	case err != nil:
		return run, false, fmt.Errorf("sandbox: reading run %s to keep what its job came to: %w", run.TurnID, err)
	case !found, now.Status != StatusRunning, now.LaunchID != run.LaunchID, now.SandboxID != run.SandboxID,
		now.Ending != nil, now.Lost != nil && !now.Lost.Cause.LeavesBox(),
		now.passesRunning() && now.JobPasses().Over == "":
		return run, false, nil
	}
	if now, err = c.settledConnect(ctx, now, BoxReadCollect); err != nil {
		return run, false, err
	}
	if !now.Launch.BridgeConnected && nodeOf(now.Owner) != c.node {
		log.DebugContext(ctx, "sandbox_result_left_to_claim", "turn_id", run.TurnID, "launch_id", run.LaunchID,
			"owner", now.Owner, "detail", "the run's record doesn't say that its harness connected its bridge, "+
				"which only the node that holds the seat can tell, so the job is read by its claim")
		return run, false, nil
	}
	return now, true, nil
}
