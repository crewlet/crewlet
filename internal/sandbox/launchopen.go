package sandbox

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/agent/turn"
	"github.com/crewlet/crewlet/internal/backoff"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executorkeep"
)

// launchOpening is a launch from its row's first write to the one that names its
// box, the last thing before the job's process starts ([RunRequest.Begin]). A
// turn's first launch opens its row at once. A relaunch RESERVES its job on the
// claim it is made under ([PendingStore.ReserveLaunch]) and opens it in that last
// write, so one whose job never ran gives the claim back with what the claim
// holds: a person's answer, or a finished round. See the package doc, "Launching
// a run".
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
	// begun says the row names the job and its box, right before the job's process
	// starts, so the job may have run.
	begun bool
	// mu has either the job begun or its start cut short, never both
	// ([launchOpening.whilePreparing]).
	mu sync.Mutex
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
	// taken is the record of the job's box, taken from its conversation's last turn, as the
	// launch last read or wrote it, nil for another: never killed, but given back
	// ([launchOpening.giveBack]), holds being the launch's hold of it. returned says it was.
	taken    *KeptBox
	holds    *launchHolds
	returned bool
	// beside is the kept box this launch made its own beside, nil for none
	// ([launchOpening.retryBeside]).
	beside *KeptBox
	// sealed is the sealed box the job's own was restored from, until the job has begun, and
	// besideSealed the one this launch made its own beside; nil for none (sealedtry.go).
	sealed, besideSealed *executorkeep.BoxArchiveRow
	// waits is what the launch's error says of the box it leaves waiting, nil for none.
	waits *keptWait
	// fault says the launch failed on something in its box, and refused that the start did
	// on the write that names the box ([launchOpening.begins]), which says nothing of it.
	fault, refused bool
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

// begins is what the runner calls with the box ready and right before the job's
// process starts ([RunRequest.Begin]): the row names the job and box, and the job
// holds its room. Refused where the launch is over, before the write or by the time
// it was answered: no process starts.
func (o *launchOpening) begins(ctx context.Context, opened *PendingRun, box BoxRef, admission *BoxAdmission) (err error) {
	defer func() { o.refused = err != nil }()
	if o.begun {
		return errBegunTwice
	}
	if err = o.over(ctx, false); err != nil {
		return err
	}
	now, err := o.attach(ctx, *opened, box)
	if err != nil {
		return fmt.Errorf("sandbox: attaching the box: %w", err)
	}
	*opened = now
	o.mu.Lock()
	defer o.mu.Unlock()
	if ctx.Err() != nil {
		return fmt.Errorf("sandbox: the launch ended before its job started: %w", context.Cause(ctx))
	}
	o.begun = true
	admission.Bind(box.SandboxID, now.LaunchID)
	return nil
}

// errBegunTwice and errNeverBegun refuse a runner that breaks [RunRequest.Begin].
var (
	errBegunTwice = errors.New("sandbox: the runner began its job a second time")
	errNeverBegun = errors.New("sandbox: the runner started its job without beginning it, so no row names it")
)

// over is why the launch opens no job any more, nil while it may: a stop, its
// turn's fence or its caller's end ([Coordinator.launchOver]); and, where it waits
// for the store, its node draining ([Coordinator.waitOver]) or its turn's
// wall-clock cap, which cut no other part short: the rest is bounded, and a job
// opened past the cap is ended by its poll as the cap's, not as a failed launch.
func (o *launchOpening) over(ctx context.Context, waiting bool) error {
	ends := o.c.launchOver
	if waiting {
		ends = o.c.waitOver
	}
	if err := ends(ctx, o.req); err != nil {
		return err
	}
	if waiting && o.row.PastDeadline(o.c.fleet()) {
		past := fmt.Errorf("sandbox: the turn is past its wall-clock cap: %w", context.DeadlineExceeded)
		if o.claim.LaunchID == "" {
			// A FIRST LAUNCH'S TURN IS OVER WITH IT: run again from its trigger, it would
			// begin on a cap of its own. A relaunch's claim is ended by its deadline
			// ([Coordinator.endAtDeadline]).
			past = fmt.Errorf("%w: %w", past, turn.ErrPermanent)
		}
		return past
	}
	return nil
}

// whilePreparing is ctx for the runner's start, ended with why the launch is over
// ([Coordinator.launchOver]) while its job is not begun: preparing a box may take
// minutes, and a stop kills no box its row does not name. From the job's start on a
// stop finds the box on the row, so nothing here cuts the start short. The func it
// answers ends the asking and the context.
func (o *launchOpening) whilePreparing(ctx context.Context) (context.Context, func()) {
	ctx, end := context.WithCancelCause(ctx)
	req := o.req
	req.Draining = nil // Bounded, and cut short it costs the box ([launchOpening.over]).
	go o.c.endOnceOver(ctx, req, func(why error) {
		o.mu.Lock()
		defer o.mu.Unlock()
		if !o.begun {
			end(why)
		}
	})
	return ctx, func() { end(context.Canceled) }
}

// preparing says the runner is about to prepare the box: from here on no other job
// continues in it ([launchOpening.unfit]). The box the claim's last job ran in is
// recorded so FIRST ([RunRelaunch.Box]), after what that job's collection read is
// kept beside the row, since the preparation clears it and this node may stop
// meanwhile. Refused, nothing in the box was touched.
func (o *launchOpening) preparing(ctx context.Context) error {
	if o.reserved && o.reused {
		if err := o.c.keepOutcome(ctx, o.req.Turn.TurnID); err != nil {
			return err
		}
		writeCtx, done := o.c.rowContext(ctx, openAskBudget)
		defer done()
		if err := o.c.pending.MarkRelaunchBox(writeCtx, o.req.Turn.TurnID, o.row.Reserved, o.box.ID(),
			o.fence); err != nil {
			return err
		}
	}
	o.unfit = true
	return nil
}

// attach names the job's box on its row, answering the row as opened: in the write
// that opens a reserved job, or in one of its own.
//
// WHAT THE STORE DOES NOT ANSWER IS ASKED AGAIN until the launch is over
// ([launchOpening.over]), a read as much as the write: it goes on from whichever part
// landed. A seat's lease lapses in the same silence, so a store gone for good ends
// this too. ONCE AN ASK MAY HAVE OPENED THE JOB, giving up says so whatever the last
// ask failed on ([UnopenedLaunchError]), or the row stays launching with nobody to
// end it.
func (o *launchOpening) attach(ctx context.Context, opened PendingRun, box BoxRef) (PendingRun, error) {
	if o.reserved && box.Since.IsZero() {
		box.Since = opened.LaunchOpened
	}
	o.row.Box = &box
	maybe := false
	for attempt := 1; ; attempt++ {
		now, err := o.ask(ctx, opened, box)
		if err == nil {
			// WHAT THE RESERVATION READ, on which the job's box was made: the claim's
			// own, and where the bridge numbers the job's calls from.
			now.Prior, now.OpenedAfter = opened.Prior, opened.OpenedAfter
			return now, nil
		}
		_, unanswered := errors.AsType[*UnopenedLaunchError](err)
		maybe = maybe || unanswered
		if unanswered || errors.Is(err, coord.ErrUnavailable) {
			log.InfoContext(ctx, "sandbox_launch_unanswered", "turn_id", o.req.Turn.TurnID, "launch_id",
				opened.LaunchID, "attempt", attempt, "error", err.Error())
			select {
			case <-ctx.Done():
			case <-time.After(backoff.Doubling(attempt, o.c.sessionRetry, openRetryWait)):
			}
			why := o.over(ctx, true)
			if why == nil {
				continue
			}
			// BY WHAT ENDED THE WAIT the turn is answered, not the store's silence alone.
			err = fmt.Errorf("%w: %w", why, err)
		}
		if maybe {
			err = unopened(opened.LaunchID, err)
		}
		return opened, err
	}
}

// ask is one ask of [launchOpening.attach]'s write, within [openAskBudget] and the
// time the row takes to cross. THAT CROSSING IS MINUTES at its bound, so an ask past
// the budget alone goes on only while the launch may ([launchOpening.over]), a
// draining node's included.
func (o *launchOpening) ask(ctx context.Context, opened PendingRun, box BoxRef) (_ PendingRun, err error) {
	ctx, done := o.c.rowContext(ctx, openAskBudget)
	defer done()
	ctx, end := context.WithCancelCause(ctx)
	defer end(nil)
	defer func() {
		if why := context.Cause(ctx); err != nil && why != nil && !errors.Is(err, why) {
			err = fmt.Errorf("%w: %w", why, err)
		}
	}()
	go func() {
		for wait := openAskBudget; ; wait = waitAsksEvery {
			select {
			case <-ctx.Done():
				return
			case <-time.After(wait):
				if why := o.over(ctx, true); why != nil {
					end(why)
					return
				}
			}
		}
	}()
	if o.reserved {
		return o.open(ctx)
	}
	return opened, o.c.pending.AttachSandbox(ctx, o.req.Turn.TurnID, box, o.fence)
}

// openAskBudget bounds one ask of the write that names a job's box: long enough for
// the coordination store to elect a leader, as a turn's begin waits
// ([beginRecordBudget]).
//
// openRetryWait is the longest wait between two asks. TWO SECONDS: the job's box and
// its room stand idle meanwhile, and one more ask costs a store that is up nothing.
const (
	openAskBudget = 15 * time.Second
	openRetryWait = 2 * time.Second
)

// fail closes the launch that cannot go on because of cause. Opened, its run is
// ended ([Coordinator.abandon]), and announced where it was a claim's
// ([launchOpening.lost]). Reserved, the claim is given back: this launch's own
// box is killed, its turn's own earlier one is left, and the job goes off the row with
// what the claim took for it to tell unheard, for the resume that fails with it
// to hand back whole.
func (o *launchOpening) fail(ctx context.Context, cause error) {
	c, req := o.c, o.req
	o.giveBack(ctx, cause)
	o.retryBeside(ctx, cause)
	o.returnSealed(ctx, cause)
	o.retryBesideSealed(ctx, cause)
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
	case o.returned:
	case o.box != nil && (!o.kept || o.unfit):
		// GONE ONLY WHERE ITS KILL WORKED ([Coordinator.reclaimPrior]): refused, the
		// box the claim names stays named, unless this launch prepared it
		// ([launchOpening.preparing]); unnamed, it is its host's to find.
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
		if err := c.keepOutcome(writeCtx, req.Turn.TurnID); err != nil {
			log.WarnContext(ctx, "sandbox_outcome_not_kept", "turn_id", req.Turn.TurnID, "error", err.Error(),
				"detail", "the job's box was reclaimed and its result could not be kept; the round is carried on as "+
					"one whose box was lost")
		}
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

// giveBack has the box the launch took from its conversation's last turn wait for the next
// one, with the work in it, the launch over for cause ([Coordinator.returnLater]). The box
// is at fault where something in it failed, while the launch was to go on and its cell
// answered.
func (o *launchOpening) giveBack(ctx context.Context, cause error) {
	if o.taken == nil || o.returned {
		return
	}
	o.returned = true
	counted := o.fault && !unasked(ctx, cause) && o.c.launchOver(ctx, o.req) == nil
	o.waits = &keptWait{}
	if counted {
		o.waits.failed = o.taken.Cut // THIS LAUNCH'S with it, as the take wrote it
	}
	o.c.returnLater(ctx, o.m, *o.taken, o.box.ID(), counted, o.holds.handOver(o.taken.Box))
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
	e := ending{fence: o.fence, whileIn: Active, launch: launch, reclaim: !o.returned, note: o.lost(),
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
	if a := o.prior.Answer; !o.begun && a != nil && a.Via == types.AnswerViaChat && len(a.Events) > 0 {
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
	case o.prior.Answer != nil && o.begun:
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
	if o.box == nil || o.returned {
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
	if err := EndBox(killCtx, provider, sandboxID); err != nil {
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

// keepOutcome writes the collected job's result beside its row, its box gone
// or about to be prepared for another job:
// the retry reads it in the box's place ([Coordinator.collect]). A retry that
// finds neither carries the round on as one whose box was lost.
func (c *Coordinator) keepOutcome(ctx context.Context, turnID string) error {
	c.mu.Lock()
	kept, ok := c.outcomes[turnID]
	c.mu.Unlock()
	if !ok {
		return nil
	}
	callCtx, done := c.endingCall(ctx)
	defer done()
	return c.pending.KeepOutcome(callCtx, PendingRun{TurnID: turnID, LaunchID: kept.Launch}, kept)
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
