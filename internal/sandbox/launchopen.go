package sandbox

import (
	"context"
	"errors"
	"time"

	"github.com/crewlet/crewlet/internal/backoff"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events/types"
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
	// claim is the claim the job was reserved on, by the job it names; zero
	// for a launch that opened its row at once.
	claim PendingRun
	// prior is what the opening took off the claim, as the reservation read it and
	// then as the write that may have landed did.
	prior PriorBox
	// started says the harness's start was asked for, so its job may have run.
	started bool
	// box is the job's own box, killed where the launch goes no further; kept
	// says it is not this launch's to kill until the row names it: the turn's
	// previous box continued in, or the one its conversation's last turn left.
	// reused is the first of the two.
	box    Sandbox
	kept   bool
	reused bool
	// unfit says no job may continue in the box, so it is reclaimed where the
	// launch goes no further, kept or not.
	unfit bool
	// priorGone says the box the claim names is gone.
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
			o.claim = PendingRun{TurnID: held.TurnID, AgentHandle: held.AgentHandle, LaunchID: held.Prior.Job,
				PauseTTLSeconds: held.PauseTTLSeconds}
			o.prior = held.Prior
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
		if unopened, ok := errors.AsType[*UnopenedLaunchError](err); ok && unopened.Prior.Job != "" {
			o.prior = unopened.Prior
		}
		return PendingRun{}, err
	}
	o.reserved = false
	if o.req.Recorded != nil {
		o.req.Recorded(opened.LaunchID)
	}
	if opened.Prior.Job == "" {
		opened.Prior = o.prior // An earlier ask opened it.
	}
	c.reportWakes(ctx, opened, opened.Prior.Wakes)
	c.keepOnlyStopOf(turn, opened.LaunchID)
	// NOR IS A CLOCK ON THE STORE OF THE LAST JOB'S HOST this job's, nor a
	// re-fire's announcement of it this node still owes: that job's run settled
	// here, whatever it came to ([hostUnsettled], [refirePublish]).
	c.mu.Lock()
	c.runSettledLocked(turn)
	c.mu.Unlock()
	return opened, nil
}

// reportWakes reports the wakes a replaced job never read, off the row run.
func (c *Coordinator) reportWakes(ctx context.Context, run PendingRun, wakes []RunNote) {
	if c.wakesEnded != nil && len(wakes) > 0 {
		c.wakesEnded(ctx, run, wakes)
	}
}

// attach names the job's box on its row right before the job starts, answering
// the row as opened: in the write that opens a reserved job, or in one of its
// own.
//
// WHAT THE STORE DID NOT ANSWER IS ASKED AGAIN within [openRetryBudget], a read
// as much as the write: it goes on from whichever part landed. ONCE AN ASK MAY
// HAVE OPENED THE JOB, giving up says so whatever the last ask failed on
// ([UnopenedLaunchError]), or the row stays launching with nobody to end it.
func (o *launchOpening) attach(ctx context.Context, opened PendingRun, box BoxRef) (PendingRun, error) {
	if !o.reserved {
		return opened, o.c.pending.AttachSandbox(ctx, o.req.Turn.TurnID, box, o.fence)
	}
	if box.Since.IsZero() {
		box.Since = opened.LaunchOpened
	}
	o.row.Box = &box
	var (
		now   PendingRun
		err   error
		maybe bool
	)
	askCtx, cancel := context.WithTimeout(ctx, openRetryBudget)
	defer cancel()
	for attempt := 1; ; attempt++ {
		now, err = o.open(askCtx)
		_, unanswered := errors.AsType[*UnopenedLaunchError](err)
		maybe = maybe || unanswered
		if !unanswered && !errors.Is(err, coord.ErrUnavailable) {
			break
		}
		log.InfoContext(ctx, "sandbox_launch_unanswered", "turn_id", o.req.Turn.TurnID, "launch_id", o.row.Reserved,
			"attempt", attempt, "error", err.Error())
		wait := backoff.Doubling(attempt, o.c.sessionRetry, openRetryWait)
		if by, _ := askCtx.Deadline(); time.Until(by) < wait+openRetryWait {
			break // NO ASK THE BUDGET WOULD CUT OFF: it could land with nobody told.
		}
		select {
		case <-askCtx.Done():
		case <-time.After(wait):
		}
		if askCtx.Err() != nil {
			break
		}
	}
	switch {
	case err != nil && maybe:
		return opened, unopened(o.row.Reserved, err)
	case err != nil:
		return opened, err
	}
	now.Prior, now.OpenedAfter = opened.Prior, opened.OpenedAfter
	return now, nil
}

// openRetryBudget bounds the asks of the write that opens a reserved job on its
// row and in its log: long enough for the coordination store to elect a leader,
// as a turn's begin waits ([beginRecordBudget]), with the job's box idle.
//
// openRetryWait is the longest wait between two of them and the least of the
// budget the last is left with. TWO SECONDS: doubling on, the asks go out at 0, 1,
// 3 and 7 seconds and the budget ends before the next, so a store back after 8
// would not be asked. This way the last goes out at 13, and a store that is up
// answers it well within what is left.
const (
	openRetryBudget = 15 * time.Second
	openRetryWait   = 2 * time.Second
)

// fail closes the launch that cannot go on because of cause. Opened, its run is
// ended ([Coordinator.abandon]), and announced where it was a claim's
// ([launchOpening.lost]). Reserved, the claim is given back: this launch's own
// box is killed, a box it only took is left, and the job goes off the row with
// what the claim took for it to tell unheard, for the resume that fails with it
// to hand back whole.
func (o *launchOpening) fail(ctx context.Context, cause error) {
	c, req := o.c, o.req
	if o.reserved {
		if unopened, ok := errors.AsType[*UnopenedLaunchError](cause); ok &&
			c.endLaunch(ctx, o, unopened.LaunchID, false) {
			// THE JOB MAY BE ON THE ROW, and is: ended, that job alone.
			o.reserved = false
			if req.Recorded != nil {
				req.Recorded(unopened.LaunchID)
			}
			o.reclaimBox(ctx)
			return
		}
	}
	if !o.reserved {
		c.abandon(ctx, o)
		return
	}
	switch {
	case o.box != nil && (!o.kept || o.unfit):
		// GONE ONLY WHERE ITS KILL WORKED ([Coordinator.reclaimPrior]): refused,
		// the box the claim names stays named, so its host finds it.
		o.priorGone = o.reclaimBox(ctx) && o.reused || o.priorGone
	case o.box != nil:
		// PAUSED AGAIN: as its collection left it and its row still says, or as
		// the turn that left it for this one did.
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
	withdrew, err := c.pending.WithdrawLaunch(callCtx, req.Turn.TurnID, Withdrawal{Launch: o.row.Reserved,
		Fence: o.fence, Unheard: true, BoxGone: o.priorGone})
	if err != nil {
		log.WarnContext(ctx, "sandbox_launch_not_withdrawn", "turn_id", req.Turn.TurnID, "error", err.Error(),
			"detail", "the claim still names the job this launch gave up; its hand-back takes it off")
	}
	if o.priorGone && !withdrew {
		// REFUSED, OR A STOP'S FIRST: the claim still names the box, until its release.
		c.mu.Lock()
		c.boxesLeft[req.Turn.TurnID] = true
		c.mu.Unlock()
	}
	log.InfoContext(ctx, "sandbox_launch_given_back", "turn_id", req.Turn.TurnID,
		"agent", req.Turn.AgentHandle, "launch_id", o.row.Reserved, "error", cause.Error(),
		"detail", "the relaunch did not start its job, so the run keeps the answer or the finished round it "+
			"was resumed with")
}

// ending is how this launch's run ends, licensed to the job launch alone or to
// [EveryLaunch]. THE RUN IS THE CLAIM IT WAS, by the job it named: an ending the
// store does not confirm is retried, and where the opening never landed that
// retry finds the claim's answer and goes on with it ([Coordinator.retryOwed]).
func (o *launchOpening) ending(launch string, counted bool) (PendingRun, ending) {
	run := o.claim
	if run.LaunchID == "" {
		run = PendingRun{TurnID: o.req.Turn.TurnID, AgentHandle: o.req.Turn.AgentHandle}
	}
	e := ending{fence: o.fence, whileIn: Active, launch: launch, reclaim: true, note: o.lost(),
		giveBack: o.givesBack(), counted: counted}
	if o.reserved { // Else reported as the job opened ([launchOpening.open]).
		e.wakes = o.prior.Wakes
	}
	return run, e
}

// givesBack is the person's answer the ending of this launch's run hands back to
// the seat, nil for none: ONLY WHILE NO JOB CAN HAVE HEARD IT, before the
// harness's start is asked for, and only a chat reply, the one answer the seat
// takes as an ordinary message ([RecordedAnswer.Via]).
func (o *launchOpening) givesBack() *RecordedAnswer {
	if a := o.prior.Answer; !o.started && a != nil && a.Via == types.AnswerViaChat && len(a.Events) > 0 {
		return a
	}
	return nil
}

// lost is what the end of a relaunch's run announces: its opening took what the
// claim held off the row, so nobody else says it is gone. Nil for a turn's first
// launch, whose own turn says it failed.
func (o *launchOpening) lost() *failureNote {
	detail := relaunchLostDetail
	switch {
	case o.claim.LaunchID == "":
		return nil
	case o.givesBack() != nil: // The announcement says that itself ([replyReturnedDetail]).
	case o.prior.Answer != nil && o.started:
		detail += relaunchLostHeardDetail
	case o.prior.Answer != nil:
		detail += relaunchLostAnswerDetail
	default:
		detail += relaunchLostRoundDetail
	}
	return &failureNote{reason: types.ExecutorFailureRelaunchFailed, detail: detail}
}

// What a relaunch's lost run is announced with ([launchOpening.lost]).
const (
	relaunchLostDetail       = "the run's next job could not be started, so the run ended"
	relaunchLostAnswerDetail = "; the answer a person gave it was not used and has to be given again"
	relaunchLostHeardDetail  = "; the answer a person gave it has to be given again, once it is checked that the " +
		"job did not act on it before it was ended"
	relaunchLostRoundDetail = "; what its last job pushed is on its branch, and the work has to be asked for again"
)

// reclaimBox kills the job's box, reporting whether it is gone. One no job may
// continue in is remembered where its kill is refused, so the turn's next launch
// does not ([Coordinator.unfitBox]).
func (o *launchOpening) reclaimBox(ctx context.Context) bool {
	if o.box == nil {
		return false
	}
	gone := o.c.killLaunched(ctx, o.m, o.req, o.box.ID())
	if !gone && o.unfit && o.kept {
		o.c.leftUnfit(o.box.ID())
	}
	return gone
}

// leftUnfit remembers a box no job may continue in, whose kill was refused.
func (c *Coordinator) leftUnfit(box string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.unfit[box] = true
}

// unfitBox reports whether no job may continue in box ([launchOpening.unfit]).
func (c *Coordinator) unfitBox(box string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.unfit[box]
}

// killLaunched reclaims a box a launch made and gave up, through the cell it was
// made in, under a context of its own, reporting whether it is gone.
func (c *Coordinator) killLaunched(ctx context.Context, m *Manager, req LaunchRequest, sandboxID string) bool {
	killCtx, cancel := detached(ctx)
	defer cancel()
	provider, err := m.Provider(req.Spec.Placement)
	if err != nil {
		log.WarnContext(ctx, "sandbox_launch_reclaim_no_backend",
			"sandbox_id", sandboxID, "placement", string(req.Spec.Placement), "error", err.Error())
		return false
	}
	if err := provider.Kill(killCtx, sandboxID); err != nil {
		log.WarnContext(ctx, "sandbox_launch_reclaim_failed", "sandbox_id", sandboxID, "error", err.Error())
		return false
	}
	c.boxGone(sandboxID)
	return true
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
