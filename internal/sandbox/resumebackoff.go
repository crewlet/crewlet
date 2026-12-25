package sandbox

import (
	"context"
	"errors"
	"time"

	"github.com/crewlet/crewlet/internal/backoff"
	"github.com/crewlet/crewlet/internal/events"
)

// ResumeFailing is what a completion's failed resume waits out: the instant its
// next attempt is due ([Coordinator.backOffResume]). Nothing says the failure's
// cause has cleared, so it is signalled ([Coordinator.Readmit]) by what may have
// changed it: a person resuming the seat, a published company.
const ResumeFailing Condition = "resume_failing"

// The wait after a completion's failed resume: one second after the first,
// doubled by each one after it, five minutes at most.
//
// DOUBLED, so no job waits longer than about what its resumes have already been
// failing for: a blip costs a second. FIVE MINUTES is how often a waiter announces
// a job again at its slowest ([reannounceCeilingPolls]), and leaves
// [ResumeGiveUp] a dozen attempts to end a run on.
const (
	resumeRetryBase    = time.Second
	resumeRetryCeiling = 5 * time.Minute
)

// backsOff reports whether run's resume, which failed under ctx, waits before its
// next attempt: a completion's, since an answer's has its own series
// ([MaxAnswerAttempts]), on a node still able to make it. One this node's stop or
// the loss of the seat cut short says nothing of the next holder's, which
// makes it at once.
func (c *Coordinator) backsOff(ctx context.Context, run PendingRun) bool {
	if resumedFromWait(run) || errors.Is(ctx.Err(), context.Canceled) {
		return false
	}
	_, held := c.leaseOf(run.AgentHandle)
	return held
}

// backOffResume hands back the claim of a completion whose resume failed with
// cause, its next attempt due once the job's wait is over
// ([LaunchRecord.ResumeBackoffs]). ONE WAIT FOR THE JOB, on its row, whichever
// copy of the completion comes round: each copy's own backoff in the queue, with
// a new copy at every re-announcement, made the attempts come faster the longer
// they failed.
//
// A failure another node can get past ([ErrResumeElsewhere]) waits in this
// node's memory instead ([Coordinator.keepRefused]): on the row it would hold
// off the holder that can resume the run.
func (c *Coordinator) backOffResume(ctx context.Context, run PendingRun, trigger *events.Event, cause error,
	failed failure, seen map[signal]uint64,
) (AnswerDisposition, error) {
	failed.backedOff = true
	wait := Refusal{Condition: ResumeFailing, Reason: "the last attempt to resume the turn failed",
		Until: windowClock(c.fleet()).DeadlineIn(
			backoff.Doubling(run.Launch.ResumeBackoffs+1, resumeRetryBase, resumeRetryCeiling))}
	if errors.Is(cause, ErrResumeElsewhere) {
		if err := c.unclaimAt(ctx, run, resumeUnrevertedDetail, failed, nil, BudgetWindow{}); err != nil {
			//nolint:nilerr // The run was ended in its place: nothing is left to come back to.
			return AnswerNotMine, nil
		}
		return AnswerDeferred, &TurnRefused{Cause: cause, Refusal: wait}
	}
	return c.holdResume(ctx, run, trigger, wait, failed, seen)
}

// holdResume hands back the claim of a completion whose resume waits for
// refusal, held on its row ([Coordinator.unclaimHeld]), with failed counted onto
// the job. THE COMPLETION IS SPENT: the poll announces it again once the hold
// lifts, and where no poll can (the clock on its box's host running) the caller
// hands the delivery back (renew.go). AND KEPT HERE for a re-fire at the hold's
// instant and at the signal that lifts it, since the poll reads through the
// host's store, whose silence is unbounded. seen is what was signalled before
// the admission: a signal since would find no hold to lift. See the package doc,
// "Holding a refused resume".
func (c *Coordinator) holdResume(ctx context.Context, run PendingRun, trigger *events.Event, refusal Refusal,
	failed failure, seen map[signal]uint64,
) (AnswerDisposition, error) {
	hold, err := c.unclaimHeld(ctx, run, refusal, failed)
	if err != nil {
		//nolint:nilerr // The run was ended in its place: nothing is left to come back to.
		return AnswerNotMine, nil
	}
	// The release numbered its hold next after the claimed row's
	// ([CoordStore.ReleaseClaim]).
	c.keepHeldOnRow(run, trigger, hold, run.Holds+1, seen, false)
	return AnswerConsumed, nil
}
