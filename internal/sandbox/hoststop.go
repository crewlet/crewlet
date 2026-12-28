package sandbox

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

	"golang.org/x/sync/errgroup"
)

// # A node stopped while its boxes hold work
//
// Only the host a box is on reaches it, and a job outlives its engine. A node that restarts leaves
// its jobs at work for the engine that follows in seconds. One that is stopped has none to leave
// them to: they would work on unwatched, their tools closed, until the host grace calls them lost
// and their rounds are done again beside them. So the engine waits for them before it goes
// ([Waiter.Hosted]), or has them ended ([Coordinator.EndHosted]).

// HostedJob is a job that needs its box, which is on this node's host, before the node may go.
type HostedJob struct {
	Run PendingRun
	// AtWork says that the job runs on. One that doesn't is over, and nobody has what it came to yet.
	AtWork bool
	// Ending says that the end of the job is decided, by its turn's cap or a person's stop say, and
	// carried out by its collection: nothing of it is waited for, and nothing is cut by ending it.
	Ending bool
}

// Hosted is every job that needs a box of this node, as the store has the runs now.
//
// A JOB THAT IS OVER NEEDS ITS BOX UNTIL ITS RESULT IS KEPT ([Coordinator.jobResult]), whatever its
// row says of a read: the host of the box writes that as it reads, before the node that asked has
// the answer. What is left of the job then, its turn's resume, may wait hours for a budget or a
// model's limit, and a run parked on a person may wait for days. Both go on without the box.
func (w *Waiter) Hosted(ctx context.Context) ([]HostedJob, error) {
	manager := w.manager()
	if manager == nil {
		return nil, errors.New("sandbox: the waiter's manager source answered no manager")
	}
	runs, err := w.pending.ListActive(ctx)
	if err != nil {
		return nil, fmt.Errorf("sandbox: list the runs whose boxes are on this node: %w", err)
	}
	runs = slices.DeleteFunc(runs, func(run PendingRun) bool { return !w.drivesRun(run) || !run.needsBox() })
	asked := make([]*HostedJob, len(runs))
	var group errgroup.Group
	group.SetLimit(MaxConcurrentPolls)
	for i, run := range runs {
		group.Go(func() (err error) {
			asked[i], err = w.hosted(ctx, manager, run)
			return err
		})
	}
	if err := group.Wait(); err != nil {
		return nil, err
	}
	var jobs []HostedJob
	for _, job := range asked {
		if job != nil {
			jobs = append(jobs, *job)
		}
	}
	return jobs, nil
}

// hosted is run's job in its box on this node's host, nil where its result is kept and the box holds
// nothing more of it.
func (w *Waiter) hosted(ctx context.Context, manager *Manager, run PendingRun) (*HostedJob, error) {
	job := &HostedJob{Run: run, Ending: w.ending(run)}
	switch {
	case run.boxRead():
		// OVER, and its box, asleep perhaps, isn't asked again.
	case !job.Ending && run.Status != StatusResumed && !w.saidOver(run):
		// AT WORK, or the waiter's own poll of it would have said otherwise: only a job somebody
		// ends or reads is asked after here.
		job.AtWork = true
	default:
		job.AtWork = w.worksOn(ctx, manager, run)
	}
	if job.AtWork || run.Ending != nil {
		return job, nil
	}
	kept, found, err := w.pending.Outcome(ctx, run)
	switch {
	case err != nil:
		return nil, fmt.Errorf("sandbox: whether the result of run %s's job is kept: %w", run.TurnID, err)
	case found && (!kept.Answer || !run.passesRunning()):
		// THE TURN'S ANSWER ALONE leaves out what its harness's passes did, which are still to be read.
		return nil, nil
	}
	return job, nil
}

// needsBox reports whether run's box may hold something still to come: a job at work, its harness's
// passes after its turn, or what a job came to.
func (r PendingRun) needsBox() bool {
	switch {
	case !r.HasBox():
		return false
	case r.passesRunning():
		return true
	case r.Status != StatusRunning && r.Status != StatusResumed:
		return false
	case r.Stop != nil:
		return !r.Stop.Collected
	}
	// NOBODY TAKES THE RESULT of a run whose ending is decided, which needs no more than its read.
	return r.Ending == nil || !r.boxRead()
}

// boxRead reports whether the row says that the box of run's job was read, by how its harness ended,
// by the box put to sleep or by the claim that collected it: the job is over.
func (r PendingRun) boxRead() bool {
	return !r.passesRunning() && (r.Launch.Collected || r.Launch.HarnessEnd != "" || r.Paused())
}

// ending reports whether the end of run's job, or of its passes, is decided on the row.
func (w *Waiter) ending(run PendingRun) bool {
	if run.passesRunning() {
		return run.JobPasses().Over != ""
	}
	return run.Ending != nil || run.beingEnded() || run.Launch.EndedAtDeadline || run.PastDeadline(w.fleet())
}

// saidOver reports whether this waiter announced run's job, seen over or given up.
func (w *Waiter) saidOver(run PendingRun) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	last, said := w.announced[run.TurnID]
	return said && last.launch == run.LaunchID && last.over == run.announcesOver() && !run.passesRunning()
}

// worksOn asks run's box whether its job works in it. Not where the box is gone, asleep or in a
// container runtime this node doesn't run, nor once it hasn't answered for as long as a poll waits
// for one ([ConnectGiveUp]): what this node can't reach, it can't wait for either.
func (w *Waiter) worksOn(ctx context.Context, manager *Manager, run PendingRun) bool {
	ctx, cancel := context.WithTimeout(ctx, w.pollBound)
	defer cancel()
	box, runner, err := manager.Attach(ctx, Placement(run.Placement), run.SandboxID, run.Harness)
	if err == nil {
		var state JobState
		if state, err = runner.Poll(ctx, box, run.Handle()); err == nil {
			w.succeed(run.TurnID)
			return !state.Over()
		}
	}
	switch {
	case errors.Is(err, ErrBoxGone), errors.Is(err, ErrBoxPaused), errors.Is(err, errRuntimeElsewhere):
		return false
	case errors.Is(ctx.Err(), context.Canceled):
		return true
	}
	_, givenUp := w.fail(run.TurnID, err)
	return !givenUp
}

// passesForStop is the engine's sentence for passes cut with their node's stop.
const passesForStop = "the node it ran on was stopped"

// EndHosted ends each of jobs that works on, side by side, for the stop of the node that hosts them,
// and returns once each is over or killed ([Coordinator.endJob]): the launches of those that work on
// after their kill too, which nothing here can end.
//
// THE CUT IS RECORDED BEFORE THE JOB IS ASKED TO END, where its end wasn't decided. Read as a job
// that ended by itself, a cut one would be its round's result; lost with its node it is none, and its
// round is carried on ([Coordinator.carryOnLost]). One whose record or box can't be reached works on,
// for the caller to ask again.
func (c *Coordinator) EndHosted(ctx context.Context, jobs []HostedJob) (unended []string) {
	manager := c.mgr()
	if manager == nil {
		return nil
	}
	var mu sync.Mutex
	var group errgroup.Group
	group.SetLimit(MaxConcurrentPolls)
	for _, job := range jobs {
		if !job.AtWork {
			continue
		}
		group.Go(func() error {
			if run := job.Run; (job.Ending || c.cutHosted(ctx, run)) && !c.endHosted(ctx, manager, run) {
				mu.Lock()
				defer mu.Unlock()
				unended = append(unended, run.LaunchID)
			}
			return nil
		})
	}
	_ = group.Wait()
	return unended
}

// cutHosted records that run's job, or what its harness does after its turn, ends with this node's
// stop, and reports whether this call did: not where the run moved on meanwhile, or its job was read.
func (c *Coordinator) cutHosted(ctx context.Context, run PendingRun) bool {
	recordCtx, done := c.stopHeld(ctx, sessionRecordBudget, LossBudget(c.pending, sessionRecordBudget))
	defer done()
	line := []any{"turn_id", run.TurnID, "agent", run.AgentHandle, "launch_id", run.LaunchID,
		"sandbox_id", run.SandboxID}
	var cut bool
	var err error
	if passes := run.passesRunning(); passes {
		line = append(line, "over", string(PassCut), "why", passesForStop)
		if cut, err = c.pending.EndPasses(recordCtx, run.TurnID, run.LaunchID, PassCut, passesForStop); cut {
			log.InfoContext(ctx, "sandbox_passes_over", line...)
		}
	} else {
		line = append(line, "node", c.node, "cause", string(LossNodeStopped))
		if cut, err = c.pending.MarkLost(recordCtx, run.TurnID, run.LaunchID,
			JobLoss{Cause: LossNodeStopped, Node: c.node, At: c.now()}); cut {
			log.WarnContext(ctx, "sandbox_run_lost", append(line,
				"detail", "the node is stopped without waiting for the run, so its job is ended; the "+
					"seat's holder carries its round on")...)
		}
	}
	if err != nil && !errors.Is(err, ErrOutcomeKept) {
		log.WarnContext(ctx, "sandbox_hosted_job_uncut", append(line, "error", err.Error(),
			"detail", "the node is stopped without waiting for the run, whose record could not say so: its "+
				"job works on, and is asked after again")...)
	}
	return cut && err == nil
}

// endHosted ends run's job in its box, its end recorded, and reports whether it is over as far as
// this node can tell. A box that doesn't answer is asked after again ([Waiter.Hosted]).
func (c *Coordinator) endHosted(ctx context.Context, manager *Manager, run PendingRun) bool {
	box, runner, err := manager.Attach(ctx, Placement(run.Placement), run.SandboxID, run.Harness)
	if err != nil {
		log.InfoContext(ctx, "sandbox_hosted_job_unreached", "turn_id", run.TurnID, "launch_id", run.LaunchID,
			"sandbox_id", run.SandboxID, "error", err.Error())
		return true
	}
	return c.endJob(ctx, run, box, runner, nil)
}
