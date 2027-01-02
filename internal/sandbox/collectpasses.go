package sandbox

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
)

// errPassesRunning is a decided ending that waits in [StatusFinishing] for its
// job's passes ([Coordinator.passesStep]): no failure, and no retry kept for
// it, since the passes' end is announced ([Coordinator.OnPassesOver]).
var errPassesRunning = errors.New("sandbox: the run's ending waits for its harness's passes after the turn")

// errPassesBusy is a collection of a job's passes another attempt is making,
// on this node or under the claim another holds ([Coordinator.collectPasses]).
var errPassesBusy = errors.New("sandbox: another attempt is collecting the run's passes")

// passesEndOf is how an announcing ending ends its job's passes: a stop's are
// stopped, every other ending's cut, said with its reason.
func passesEndOf(run PendingRun) (PassOutcome, string) {
	if run.Stop != nil {
		return PassStopped, "its seat's work was stopped"
	}
	return PassCut, "its turn ended: " + run.Ending.Reason
}

// passesStep is a decided ending's step for a job whose harness still runs its
// passes after the turn, before the ending keeps or reclaims the box. An ending
// that announces nothing (its turn came back) moves the run to FINISHING and
// waits there, holding no slot ([PendingStore.MoveToFinishing], a counted write):
// [errPassesRunning]. A MESSAGE THE ENDING GIVES BACK waits with it, so it leaves
// the passes [PassesMailWait], as mail set aside on the run does. Every other
// ending ends the passes with its own verdict ([passesEndOf]); then, or once the
// row holds one, the passes are collected ([Coordinator.collectPasses]), a box
// read made only off the frame (mayAsk).
// THE ROW'S VERDICT FIRST: a verdict recorded is taken as it stands. fence is the
// lease the ending is finished under.
func (c *Coordinator) passesStep(ctx context.Context, run PendingRun, fence Fence, mayAsk bool) (PendingRun, error) {
	p := run.JobPasses()
	if p.Over == "" && !run.announces() {
		// BEFORE THE MOVE: a run found finishing waits for the passes' end and is
		// asked nothing more ([Coordinator.recoverRun]), so one moved and not
		// hastened would hold the message for their whole bound.
		if c.givesBack != nil && c.givesBack(run) {
			callCtx, callDone := c.endingCall(ctx)
			_, err := c.pending.HastenPasses(callCtx, run.TurnID, run.LaunchID, HasteForMail, PassesMailWait)
			callDone()
			if err != nil {
				return run, fmt.Errorf("sandbox: ending run %s, whose harness's passes hold up a message "+
					"it gives back and could not be brought forward: %w", run.TurnID, err)
			}
		}
		if run.Status != StatusFinishing {
			if err := c.moveToFinishing(ctx, run, "its harness runs its own passes after the turn in the "+
				"box, which is kept or reclaimed when they end"); err != nil {
				return run, err
			}
		}
		return run, errPassesRunning
	}
	if p.Over == "" {
		outcome, why := passesEndOf(run)
		callCtx, callDone := c.endingCall(ctx)
		_, err := c.pending.EndPasses(callCtx, run.TurnID, run.LaunchID, outcome, why)
		callDone()
		if err != nil {
			return run, fmt.Errorf("sandbox: ending run %s, whose harness's passes could not be "+
				"recorded ended: %w", run.TurnID, err)
		}
	}
	if !mayAsk {
		return run, errAskAway
	}
	return c.collectPasses(ctx, run, fence, passesAt{})
}

// moveToFinishing is [PendingStore.MoveToFinishing] as a counted write: the
// move puts the run among the seat's waiting runs, which hold no slot
// (countwrite.go). waits is what the ending waits for.
func (c *Coordinator) moveToFinishing(ctx context.Context, run PendingRun, waits string) error {
	write := c.writingCount(run, run.Status, StatusFinishing)
	defer c.settleWrite(write)
	callCtx, callDone := c.endingCall(ctx)
	moved, err := c.pending.MoveToFinishing(callCtx, run.TurnID, run.Ending.ID)
	callDone()
	c.mu.Lock()
	settle := c.wroteCountLocked(write, err == nil && moved)
	c.mu.Unlock()
	settle()
	if err != nil {
		return fmt.Errorf("sandbox: ending run %s, which could not be moved to wait without a slot: %w",
			run.TurnID, err)
	}
	if moved {
		log.InfoContext(ctx, "sandbox_run_finishing", "turn_id", run.TurnID, "agent", run.AgentHandle,
			"launch_id", run.LaunchID, "detail", "the run's turn is over and it holds no slot: "+waits)
	}
	return nil
}

// passesPastBound is the engine's sentence for passes cut at their bound.
const passesPastBound = "past the bound its harness gave them"

// passesForMail is the engine's sentence for passes cut for a message that
// waited on them [PassesMailWait]: no failure of theirs.
const passesForMail = "a message was waiting for the run"

// passesForRoom is its sentence for passes cut for a launch that waited for the
// room they held [PassesRoomWait]: no failure of theirs either.
const passesForRoom = "a launch was waiting for room on the node"

// PassesMailWait is how long a job's passes go on once a message waits on them
// ([PendingStore.HastenPasses]). NOT AT ONCE: every quick reply would cut the
// turn before it off from its memory. THIRTY SECONDS is a judgement, not
// measured: a wait a person puts up with, against the two minutes Qwen Code
// gives one extraction and the five it gives a dream.
const PassesMailWait = 30 * time.Second

// PassesRoomWait is how long they go on once the turn's answer is found held up
// with a launch waiting for their room ([Waiter.hastenForRoom]): as long as a
// message leaves them, since a person waits for that answer too.
const PassesRoomWait = PassesMailWait

// passesAt is what a relaunch's frame found of passes it collects with no
// verdict on the row ([Coordinator.framePasses]): past their bound, and past
// the time to end them and the host grace after it (giveUp), an outer bound that no
// word of the host moves. frame says a frame asks, whose read no drain cuts
// ([drainCuts]).
type passesAt struct{ frame, pastBound, giveUp bool }

// collectPasses is the collection at OVER of the passes of run's job: the box
// read whole ([BoxReadPasses], which ends a job still running gracefully), the
// spend charged past the launch's charges ([Coordinator.charge]), the launch's
// record published with the job's whole spend, all recorded in one write
// ([PendingStore.CollectPasses]): a step of run's decided ending or, with none,
// of a run whose turn resumed while its box ran on. THE ROW'S VERDICT FIRST:
// passes recorded lost are not read, their record the answer's spend, a lower
// bound; at says what a frame found of passes with none. It returns the row as
// left, read again where the write found it moved. ONE ATTEMPT AT A TIME across
// the fleet: the row's claim is taken under the seat's lease before the box is
// read ([PendingStore.ClaimPasses]); an attempt that cannot is [errPassesBusy].
func (c *Coordinator) collectPasses(ctx context.Context, run PendingRun, fence Fence, at passesAt,
) (PendingRun, error) {
	c.mu.Lock()
	if c.passesCollecting[run.TurnID] {
		c.mu.Unlock()
		return run, errPassesBusy
	}
	if c.passesCollecting == nil {
		c.passesCollecting = map[string]bool{}
	}
	c.passesCollecting[run.TurnID] = true
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.passesCollecting, run.TurnID)
		c.mu.Unlock()
	}()

	readCtx, readDone := c.endingRead(ctx)
	current, found, err := c.pending.Get(readCtx, run.TurnID)
	readDone()
	switch {
	case err != nil:
		return run, fmt.Errorf("sandbox: reading run %s to collect its harness's passes: %w", run.TurnID, err)
	case !found:
		c.passesSettled(run.TurnID)
		return run.passesGone(), nil
	case current.LaunchID != run.LaunchID || !current.passesRunning():
		c.passesSettled(run.TurnID)
		return current, nil
	}
	// UNDER THE CALLER'S FENCE, never this node's own lease of the seat: a retired
	// seat's runs are ended under the retirement's, which no seat host holds.
	collector := PassCollector{ID: c.incarnation, Owner: fence.Owner, Epoch: fence.Epoch}
	claimCtx, claimDone := c.endingCall(ctx)
	claimed, won, err := c.pending.ClaimPasses(claimCtx, run.TurnID, current.LaunchID, collector)
	claimDone()
	switch {
	case err != nil:
		return current, fmt.Errorf("sandbox: claiming run %s's harness's passes to collect them: %w", run.TurnID, err)
	case !won:
		return current, errPassesBusy
	}
	run = claimed
	p := *run.JobPasses()
	collection := PassCollection{Launch: run.LaunchID, Over: p.Over, Why: p.Why, Collector: collector.ID}
	wrote := false
	defer func() {
		// WHAT IT CHARGED AND PUBLISHED GOES BACK WITH THE CLAIM, so the next
		// collection counts and publishes none of it again.
		if !wrote {
			c.releasePasses(ctx, run.TurnID, PassRelease{Launch: run.LaunchID, Collector: collector.ID,
				Charge: collection.Charge, Published: collection.Published})
		}
	}()
	if run.Ending != nil {
		collection.Ending = run.Ending.ID
	}
	var result Result
	read, unread := p.Over != PassLost, fmt.Errorf("the job's passes were lost: %s", p.Why)
	if read {
		asked := c.now()
		result, _, err = c.boxResult(ctx, run, BoxReadPasses, drainCuts(!at.frame))
		switch {
		case errors.Is(err, ErrBoxGone):
			read, unread = false, err
			if collection.Over == "" {
				collection.Over, collection.Why = PassLost, "its box was gone when they were collected"
			}
		case err != nil && (at.giveUp || c.passesGivenUp(run, asked, err)):
			read, unread = false, err
			sayPassesGivenUp(ctx, run, err)
			if collection.Over == "" {
				collection.Over, collection.Why = PassLost, "its box could not be read past their bound"
			}
		case errors.Is(err, ErrBoxHostSilent), errors.Is(err, ErrStoreSilent) && !c.hosts(run):
			return run, fmt.Errorf("sandbox: collecting run %s's harness's passes: %w", run.TurnID, hostGraceWait{err})
		case err != nil:
			return run, fmt.Errorf("sandbox: collecting run %s's harness's passes: %w", run.TurnID, err)
		}
	}
	if !read {
		result = answerOnly(p)
		// WHAT THEY CHANGED OF ITS HARNESS'S MEMORY IS NAMED, untaken, while the
		// row is there to say it ([Coordinator.memoryUnread]).
		if err = c.memoryUnread(ctx, run, fmt.Errorf("the box its harness's passes ran in was not read: %w",
			unread)); err != nil {
			return run, fmt.Errorf("sandbox: collecting run %s's harness's passes: %w", run.TurnID, err)
		}
	}
	// THE LAUNCH'S ONE RECORD NAMES ITS PUSHES, box or no box: the push record is
	// Gitlet's. Nothing is opened: the answer's read decided that. Then held to
	// the record's bounds, as every collected result is.
	if result, err = c.readPushesOf(ctx, run, result, false); err != nil {
		return run, fmt.Errorf("sandbox: collecting run %s's harness's passes: %w", run.TurnID, err)
	}
	result = fitText(result)
	if read {
		switch {
		case collection.Over != "":
		case at.pastBound:
			collection.Over, collection.Why = PassCut, p.pastBound()
		default:
			collection.Over = PassDone
		}
		collection.Charge = c.charge(ctx, run, result)
		charged := run
		charged.Charge = collection.Charge
		collection.Published = c.publishCollected(ctx, charged, result).Published
	} else {
		collection.Charge = run.Charge
		collection.Published = c.publishUnread(ctx, run, result).Published
	}
	writeCtx, writeDone := c.endingCall(ctx)
	written, won, err := c.pending.CollectPasses(writeCtx, run.TurnID, collection)
	writeDone()
	if err != nil {
		return run, fmt.Errorf("sandbox: recording run %s's harness's passes collected: %w", run.TurnID, err)
	}
	if won {
		wrote = true
		c.passesSettled(run.TurnID)
		return written, nil
	}
	// THE CLAIM WAS LOST (a newer lease's collection took it): passes still
	// running are that collection's, so this one is [errPassesBusy] and its
	// caller neither keeps nor reclaims the box under it. Otherwise what the
	// row holds now is what the caller goes on from, never this attempt's view.
	readCtx, readDone = c.endingRead(ctx)
	current, found, err = c.pending.Get(readCtx, run.TurnID)
	readDone()
	switch {
	case err != nil:
		return run, fmt.Errorf("sandbox: reading run %s after collecting its harness's passes: %w", run.TurnID, err)
	case !found:
		return run.passesGone(), nil
	case current.LaunchID == run.LaunchID && current.passesRunning():
		return current, errPassesBusy
	}
	return current, nil
}

// passesGone is run as a collection leaves it where its record is gone, with
// nothing left of its passes to collect.
func (r PendingRun) passesGone() PendingRun {
	if p := r.JobPasses(); p != nil {
		gone := *p
		gone.Collected = true
		r.Passes = &gone
	}
	return r
}

// releasePasses drops this coordinator's claim on turnID's passes, taken by a
// collection that recorded nothing, with what it charged and published, past
// its context's end: a claim left stands until this coordinator's next attempt,
// or the seat's next holder, takes it.
func (c *Coordinator) releasePasses(ctx context.Context, turnID string, r PassRelease) {
	callCtx, callDone := c.endingCall(context.WithoutCancel(ctx))
	defer callDone()
	if _, err := c.pending.ReleasePasses(callCtx, turnID, r); err != nil {
		log.WarnContext(ctx, "sandbox_passes_claim_kept", "turn_id", turnID, "launch_id", r.Launch,
			"error", err.Error(), "detail", "the claim on the passes' collection stands until this node's "+
				"next attempt or the seat's next holder takes it")
	}
}

// answerOnly is the spend of a job whose passes' box was never read: what the
// read of its turn's answer found ([RunPasses.Answer]), a lower bound.
func answerOnly(p RunPasses) Result {
	var result Result
	if a := p.Answer; a != nil {
		result.InputTokens, result.OutputTokens = a.InputTokens, a.OutputTokens
		result.CacheReadTokens, result.CacheWriteTokens = a.CacheReadTokens, a.CacheWriteTokens
		result.Turns = a.Turns
	}
	result.SpendGap, result.SpendGapWhy = types.SpendCut, types.SpendWhyBoxLost
	return result
}

// OnPassesOver handles the announcement that a job's passes ended
// ([types.ExecutorPassesOver]), on the node that holds the seat: the passes the
// ending in [StatusFinishing] waits for are collected ([Coordinator.passesStep]),
// and the ending goes on ([Coordinator.endRecord]). A turn that resumed while its
// box ran on is announced nothing: its frame reads the row
// ([Coordinator.awaitPasses]). The ROW'S VERDICT is the authority and the
// announcement only a nudge: a row gone, of another job or not waiting spends it.
// THE ANNOUNCEMENT CARRIES THE COLLECTION ALONE: a step that fails after it is
// this node's own retry's, as every ending's is. Passes found collected are an
// earlier copy's whose answer was lost before the ending was kept, so it goes on.
func (c *Coordinator) OnPassesOver(ctx context.Context, over types.ExecutorPassesOver, _ *events.Event) error {
	run, found, err := c.pending.Get(ctx, over.TurnID)
	switch {
	case err != nil:
		return fmt.Errorf("sandbox: reading run %s whose harness's passes ended: %w", over.TurnID, err)
	case !found || run.AgentID != over.Agent || run.LaunchID != over.LaunchID ||
		run.Status != StatusFinishing || run.Ending == nil:
		return nil
	}
	fence, held := c.leaseOf(run.AgentHandle)
	if !held {
		return notHeld(ctx, run.AgentHandle, run.TurnID, "finishing the run once its passes ended")
	}
	if run.passesRunning() {
		run, err = c.passesStep(ctx, run, fence, true)
	}
	switch {
	case errors.Is(err, errPassesRunning):
		return nil
	case errors.Is(err, ErrBoxHostSilent):
		// ANNOUNCED AGAIN, by that host or, once it has left the fleet, by the
		// launch-node watch ([Waiter.goneAfter]), until it answers or is given up
		// ([Coordinator.passesGivenUp]): handed back, this copy would only be spent.
		log.InfoContext(ctx, "sandbox_passes_read_waits", "turn_id", run.TurnID, "launch_id", run.LaunchID,
			"node", run.LaunchNode, "error", err.Error())
		return nil
	case err != nil:
		return fmt.Errorf("sandbox: finishing run %s once its harness's passes ended: %w", over.TurnID, err)
	}
	if _, err := c.endRecord(ctx, run, ending{fence: fence, whileIn: Active, launch: EveryLaunch,
		counted: true}); err != nil {
		log.WarnContext(ctx, "sandbox_ending_kept", "turn_id", over.TurnID, "error", err.Error(),
			"detail", "the run's harness's passes are collected and its ending could not be finished yet; "+
				"this node finishes it, and the seat's mail waits behind it")
	}
	return nil
}

// awaitPasses is a relaunch's wait, on its turn's frame, for the harness's
// passes of the turn's previous job, which still run in the box the relaunch
// would take ([ErrPassesRunning]). THE FRAME WAITS ON THE ROW: read on the
// capture tick, or on [silentHostTick] after a host that gave no account, until
// the passes are collected, by this frame once they are over or past their bound
// ([Coordinator.framePasses]), or by an ending decided since, whose own step they
// are. It occupies the seat's control loop as a
// resumed turn's run does; a read that fails is the next tick's to retry, and
// only the turn's deadline fails the relaunch, with [ErrPassesRunning], as any
// launch fails. MAIL SET ASIDE ON THE RUN IS HANDED BACK as the wait begins, as
// it is when a run moves to [StatusFinishing]: what the run did not read waits
// on the passes now, and hastens them ([Coordinator.FinishingOn]).
func (c *Coordinator) awaitPasses(ctx context.Context, m *Manager, turnID string) error {
	defer c.passesAwaitEnds(turnID)
	for {
		again := c.captureTick
		run, found, err := c.pending.Get(ctx, turnID)
		switch {
		case err != nil:
			log.WarnContext(ctx, "sandbox_passes_unread", "turn_id", turnID, "error", err.Error())
		case !found || !run.passesRunning():
			return nil
		case run.PastDeadline(c.fleet()):
			return fmt.Errorf("sandbox: relaunching run %s: its harness's passes after the turn did "+
				"not end by the turn's deadline: %w", turnID, ErrPassesRunning)
		case run.Ending == nil:
			c.passesAwaitBegins(ctx, run)
			if c.framePasses(ctx, m, run) {
				again = silentHostTick
			}
		}
		tick := time.NewTimer(again)
		select {
		case <-ctx.Done():
			tick.Stop()
			return fmt.Errorf("sandbox: waiting for run %s's harness's passes: %w", turnID, ctx.Err())
		case <-tick.C:
		}
	}
}

// silentHostTick is how long a frame waits before it asks a host that gave no account
// again: as long as a check of a read in hand takes (internal/engine's
// boxReadCheckEvery), since a host gone a moment ago is not back two seconds later.
const silentHostTick = 15 * time.Second

// passesAwaitBegins records that run's relaunch waits here on its job's passes,
// and hands back what is set aside on the run, once per wait.
func (c *Coordinator) passesAwaitBegins(ctx context.Context, run PendingRun) {
	c.mu.Lock()
	if c.passesAwaited[run.TurnID] == run.LaunchID {
		c.mu.Unlock()
		return
	}
	if c.passesAwaited == nil {
		c.passesAwaited = map[string]string{}
	}
	c.passesAwaited[run.TurnID] = run.LaunchID
	if held, ok := c.heldRuns[run.TurnID]; ok {
		c.resumedLocked(run.TurnID, held)
	}
	c.mu.Unlock()
	c.readmitFreed(ctx, run.AgentHandle)
}

func (c *Coordinator) passesAwaitEnds(turnID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.passesAwaited, turnID)
}

// framePasses is one look of a relaunch's frame at run's passes: collected once
// the row holds their verdict or they are past their bound, whose box read ends
// a job still running them, and recorded lost where the box stays out of reach
// past that bound, [JobEndBudget] and the host grace. A collection that fails is
// the next tick's to retry; hostSilent says that the box's host gave no account.
func (c *Coordinator) framePasses(ctx context.Context, m *Manager, run PendingRun) (hostSilent bool) {
	p := run.JobPasses()
	now, err := c.pending.RunsNow(ctx)
	if err != nil {
		log.WarnContext(ctx, "sandbox_passes_unread", "turn_id", run.TurnID, "error", err.Error())
		return false
	}
	at := passesAt{frame: true, pastBound: p.Until.StoodFor(now, 0), giveUp: p.Until.StoodFor(now, JobEndBudget+m.HostGrace())}
	if p.Over == "" && !at.pastBound {
		return false
	}
	fence, held := c.leaseOf(run.AgentHandle)
	if !held {
		_ = notHeld(ctx, run.AgentHandle, run.TurnID, "collecting the run's passes")
		return false
	}
	_, err = c.collectPasses(ctx, run, fence, at)
	if err != nil && !errors.Is(err, errPassesBusy) {
		log.WarnContext(ctx, "sandbox_passes_uncollected", "turn_id", run.TurnID,
			"launch_id", run.LaunchID, "error", err.Error())
	}
	return errors.Is(err, ErrBoxHostSilent)
}
