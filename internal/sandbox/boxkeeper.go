package sandbox

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/executorkeep"
)

// # A box kept by its host while another node holds the seat
//
// THE BOX STEP OF A SETTLED ENDING IS ITS HOST'S, EVERY OTHER STEP THE SEAT'S HOLDER'S. Only the
// host reaches the box, and a seat may move in the minutes its home takes to read: the turn's
// uncommitted files, all that is at stake here, went with every such move. So the holder waits at
// the box step, holding the run's slot and its conversation alone, until the row says that the box
// is done with ([PendingRun.BoxDone]) and where it is kept ([PendingRun.BoxKeptOn]).

// BoxKeeper is the process of a box's host that makes its keep ([PendingRun.BoxKeeper]).
type BoxKeeper struct {
	Node string `json:"node"`
	// Boot is the process, as the node's presence names it: one that ended makes no keep.
	Boot string `json:"boot"`
	// At is when it last said so, on the runs bucket's clock.
	At coord.Stored[coord.InRuns] `json:"at,omitzero"`
}

const (
	// boxKeeperWait is how long a holder waits, over looks that were answered, for a living host
	// that says nothing of the keep: twelve of the host's passes ([DefaultPollInterval]), each of
	// which starts one it finds, or says again that it is at it.
	boxKeeperWait = 3 * time.Minute
	// boxKeeperSays is how often a host at work says so again, and boxKeeperSilent the age at which
	// it is counted as one that says nothing: three renewals missed, and the time a slow pass takes.
	boxKeeperSays   = 5 * time.Minute
	boxKeeperSilent = 20 * time.Minute
	// boxHostLook is how often a holder looks: a few small reads, and at most this much added to
	// what the conversation's next message waits.
	boxHostLook = 10 * time.Second
	// boxHostGap is how far apart two answered looks may lie and still be of one count: six looks.
	// In a longer gap nobody heard whether the host said anything, and a store that kept its word
	// from the holder most likely took none from the host either.
	boxHostGap = 6 * boxHostLook
)

// errHostKeeps is a settled ending whose box its host still has to decide on.
var errHostKeeps = errors.New("sandbox: the run's box is its host's to keep, which has not said yet that it did")

// BoxHost is what the fleet says of a node that hosts a box ([CoordinatorOptions.BoxHost]). The
// zero value is one that is gone: evicted, stopped, or without an engine for the host grace.
type BoxHost struct {
	// Boot is the process running its engine, "" where none does.
	Boot string
	// Awaited is why the node is waited for though none does, as said after its name: it is
	// started again or silent, and neither for long.
	Awaited string
}

// hostWait is a holder's wait for a box's host: since when, and why as last looked, "" until it was
// said; the count of a living process that says nothing of the keep, from the first answered look
// that found it so to the last (heard); and since when no look was answered in a row (unread), the
// row naming keeper each time.
type hostWait struct {
	handle, process string
	since, heard    time.Time
	began           time.Time
	why             string
	unread          time.Time
	keeper          BoxKeeper
}

// HostWaits is the boxes of this node's seats whose hosts still have to keep them: how many, the
// seat of the one waited for longest, since when, and what the last look at it found.
type HostWaits struct {
	Boxes     int
	Seat, Why string
	Since     time.Time
}

// HostWaits is the node's, zero where none is waited for. internal/engine raises
// `sealed_box_waits` on it.
func (c *Coordinator) HostWaits() HostWaits {
	c.mu.Lock()
	defer c.mu.Unlock()
	var waits HostWaits
	for _, w := range c.hostWaits {
		if w.why == "" {
			continue
		}
		waits.Boxes++
		if waits.Boxes == 1 || w.began.Before(waits.Since) {
			waits.Seat, waits.Why, waits.Since = w.handle, w.why, w.began
		}
	}
	return waits
}

// hostedKeep is a keep this node makes for a seat it doesn't hold. silent is who has given it no
// answer, as [answerRetry] has it for a seat held here.
type hostedKeep struct{ silent keepSilences }

// unsaidKeep is a box kept here that the run's row hasn't been seen to name: whose it is, the turn's
// end says once the row is gone ([Coordinator.settleUnsaid]).
type unsaidKeep struct {
	handle, turn, box string
	placement         Placement
}

// waitsForHost reports whether run's box is another node's to keep, so that its ending waits here
// for what that node makes of it. Not for a box no node keeps, by what the row says.
func (c *Coordinator) waitsForHost(run PendingRun) bool {
	return c.boxHost != nil && run.KeepingBox() && !c.hosts(run) && c.continuesNoKept() == "" &&
		run.Capture != nil && run.Capture.State != CaptureRefused && !run.BoxSince.IsZero()
}

// awaitHost is one look at what run's host makes of its box: nil lets the box go, [errHostKeeps]
// waits. run is the row as just read. A LOOK WITHOUT AN ANSWER counts as no silence of the host's
// ([Coordinator.hostWaited]), and is made again for as long as a keep's own tries ([Coordinator.hostUnread]).
func (c *Coordinator) awaitHost(ctx context.Context, run PendingRun) error {
	// THE SESSION FIRST, as a keep's: nothing in the box acts as the seat meanwhile.
	if c.ended != nil {
		c.ended(run.TurnID)
	}
	readCtx, done := c.endingRead(ctx)
	defer done()
	now, err := c.pending.RunsNow(readCtx)
	if err != nil {
		return c.hostUnread(ctx, run, fmt.Errorf("the runs bucket's clock: %w", err))
	}
	host, err := c.boxHost(readCtx, run.LaunchNode)
	if err != nil {
		return c.hostUnread(ctx, run, fmt.Errorf("where node %s is: %w", run.LaunchNode, err))
	}
	c.hostRead(run.TurnID)
	var why string
	keeper := run.BoxKeeper
	switch {
	case run.BoxSince.StoodFor(now, KeptBoxMaxAge):
		why = "the box is past the age a box is continued in"
	case host.Boot == "" && host.Awaited != "":
		return c.hostStill(ctx, run, fmt.Errorf("node %s, which is to keep the box, %s (evicting it ends the "+
			"wait, without the box)", run.LaunchNode, host.Awaited))
	case host.Boot == "":
		why = "its node, which alone keeps it, is gone or has run no engine for the host grace"
	case keeper != nil && keeper.Boot == host.Boot && !keeper.At.StoodFor(now, boxKeeperSilent):
		return c.hostStill(ctx, run, fmt.Errorf("node %s is at it", run.LaunchNode))
	default:
		// A SILENT KEEPER ONLY STARTS THE COUNT: its word is as old after a silence of the store,
		// in which it could renew none.
		began := keeper != nil && keeper.Boot == host.Boot
		waited, first := c.hostWaited(run, host.Boot)
		if first {
			c.tellHost(ctx, run) // AT ONCE, not at its next pass
		}
		switch {
		case waited < boxKeeperWait && began:
			return c.hostStill(ctx, run, fmt.Errorf("node %s has said nothing of it for %s", run.LaunchNode, boxKeeperSilent))
		case waited < boxKeeperWait:
			return c.hostStill(ctx, run, fmt.Errorf("node %s has yet to begin", run.LaunchNode))
		case began:
			why = fmt.Sprintf("its node runs and has said nothing of the keep for more than %s", boxKeeperSilent)
		default:
			why = fmt.Sprintf("its node runs and did not begin to keep it within %s", boxKeeperWait)
		}
	}
	c.forgetHostWait(run.TurnID)
	log.WarnContext(ctx, "sandbox_box_not_kept", "turn_id", run.TurnID, "sandbox_id", run.SandboxID,
		"node", run.LaunchNode, "detail", why+"; its conversation's next turn starts in a new one, without "+
			"what the turn left uncommitted")
	return nil
}

// hostUnread is a look that got no answer, for why: one more to wait for, or nil, which lets the box
// go, once none came for [keepUnlookedFor]. FOR [boxKeeperSilent] WHERE THE ROW NAMES A KEEPER, each
// time anew as that one says again that it is at it, since the row is read and no clock says how old
// its word is. The wait is forgotten once the row takes that the box went, not here: until then the
// next look decides the same.
func (c *Coordinator) hostUnread(ctx context.Context, run PendingRun, why error) error {
	var keeper BoxKeeper
	within := keepUnlookedFor
	if run.BoxKeeper != nil {
		keeper, within = *run.BoxKeeper, boxKeeperSilent
	}
	c.mu.Lock()
	w, now := c.hostWaits[run.TurnID], c.now()
	if w.unread.IsZero() || w.keeper.Boot != keeper.Boot || w.keeper.At.Before(keeper.At) {
		w.unread, w.keeper = now, keeper
	}
	c.hostWaits[run.TurnID] = w
	c.mu.Unlock()
	if now.Sub(w.unread) < within {
		return c.hostStill(ctx, run, why)
	}
	log.WarnContext(ctx, "sandbox_box_not_kept", "turn_id", run.TurnID, "sandbox_id", run.SandboxID,
		"node", run.LaunchNode, "error", why.Error(), "detail", fmt.Sprintf("the coordination store has not said "+
			"for %s whether the box's node still keeps it; its conversation's next turn starts in a new one, "+
			"without what the turn left uncommitted", within))
	return nil
}

// hostRead is a look that was answered, which ends the count of those that weren't.
func (c *Coordinator) hostRead(turnID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if w, waits := c.hostWaits[turnID]; waits {
		w.unread = time.Time{}
		c.hostWaits[turnID] = w
	}
}

// hostWaited is how long run's holder has found the given process of its host saying nothing of the
// keep, and whether this look is the first that did. ONLY ANSWERED LOOKS COUNT, each at most
// [boxHostGap] after the one before, whichever read of a look failed in between, and wherever; so
// nothing has to start the count over, a host that said something in between included.
func (c *Coordinator) hostWaited(run PendingRun, process string) (waited time.Duration, first bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	w := c.hostWaits[run.TurnID]
	now := c.now()
	first = w.process != process || now.Sub(w.heard) > boxHostGap
	if first {
		w.handle, w.process, w.since = run.AgentHandle, process, now
	}
	w.heard = now
	c.hostWaits[run.TurnID] = w
	return now.Sub(w.since), first
}

// hostStill is a look that waits on, for why. A WAIT IS SAID ONCE, with its node and its way out: one for
// a node that never starts lasts the host grace, the conversation's next message waiting.
func (c *Coordinator) hostStill(ctx context.Context, run PendingRun, why error) error {
	c.mu.Lock()
	w := c.hostWaits[run.TurnID]
	said := w.why != ""
	if !said {
		w.began = c.now()
	}
	w.handle, w.why = run.AgentHandle, why.Error()
	c.hostWaits[run.TurnID] = w
	c.mu.Unlock()
	if !said {
		log.InfoContext(ctx, "sandbox_box_host_awaited", "turn_id", run.TurnID, "sandbox_id", run.SandboxID,
			"agent", run.AgentHandle, "node", run.LaunchNode, "why", why.Error(), "detail", "the box is its node's to "+
				"keep, and its conversation's next message waits until it has; evicting a node that isn't coming "+
				"back ends the wait and lets the box go, with what the turn left uncommitted")
	}
	return fmt.Errorf("%w: %w", errHostKeeps, why)
}

func (c *Coordinator) forgetHostWait(turnID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.hostWaits, turnID)
}

// KeepHosted makes the keeps this node owes as a box's host, for seats other nodes hold, and says
// of each at work that it is ([PendingStore.MarkBoxKeeper]). runs is the waiter's listing of every
// run, or with whole false the one a nudge names. Each keep runs on the coordinator's own lifetime,
// one per turn beside whatever else finishes that turn's ending here ([Coordinator.finishOnce]).
func (c *Coordinator) KeepHosted(ctx context.Context, runs []PendingRun, whole bool) {
	if whole {
		c.pruneHosted(runs)
		// LAST: a log slow to answer delays no word of a keep at work.
		defer c.settleUnsaid(ctx, runs)
	}
	for _, run := range runs {
		if ctx.Err() != nil {
			return
		}
		if !run.KeepingBox() || c.mgr() == nil || !c.hosts(run) {
			continue
		}
		if _, held := c.leaseOf(run.AgentHandle); held {
			continue // ITS OWN ENDING KEEPS IT, by this node's retry
		}
		begun := c.beginHosted(run.TurnID)
		if !begun && !c.saysAgain(ctx, run) {
			continue
		}
		// BEFORE ANYTHING IS WAITED FOR: a holder lets the box of a host that says nothing go.
		marked, err := c.pending.MarkBoxKeeper(ctx, run.TurnID, run.Ending.ID, c.node, c.incarnation)
		if err != nil {
			log.WarnContext(ctx, "sandbox_box_keeper_unrecorded", "turn_id", run.TurnID,
				"sandbox_id", run.SandboxID, "error", err.Error(), "detail", "the next pass says it again")
		}
		switch {
		case !begun:
		case err != nil || !marked:
			c.endFinishing(run.TurnID)
			c.inflight.Done()
		default:
			go func() {
				defer c.inflight.Done()
				defer c.endFinishing(run.TurnID)
				c.keepForHolder(c.life, run)
			}()
		}
	}
}

// beginHosted takes run's ending for a hosted keep, false where an attempt here has it or the
// coordinator stops. Taken, it is one of the calls [Coordinator.Stop] waits for.
func (c *Coordinator) beginHosted(turnID string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || c.finishing[turnID] {
		return false
	}
	c.finishing[turnID] = true
	if _, on := c.hosted[turnID]; !on {
		c.hosted[turnID] = &hostedKeep{}
	}
	c.inflight.Add(1)
	return true
}

// saysAgain reports whether a keep at work here is due to say so: another process is named, or none,
// or this one was long enough ago.
func (c *Coordinator) saysAgain(ctx context.Context, run PendingRun) bool {
	c.mu.Lock()
	working := c.finishing[run.TurnID] && !c.closed
	c.mu.Unlock()
	switch {
	case !working:
		return false
	case run.BoxKeeper == nil || run.BoxKeeper.Boot != c.incarnation:
		return true
	}
	now, err := c.pending.RunsNow(ctx)
	return err == nil && run.BoxKeeper.At.StoodFor(now, boxKeeperSays)
}

// keepForHolder decides on the box of run, whose seat another node holds, and says on its row what
// became of it. What fails is made again by a later pass, off the row as it then stands.
func (c *Coordinator) keepForHolder(ctx context.Context, run PendingRun) {
	readCtx, done := c.endingRead(ctx)
	current, found, err := c.pending.Get(readCtx, run.TurnID)
	done()
	if err != nil || !found || current.Ending == nil || current.Ending.ID != run.Ending.ID || !current.KeepingBox() {
		return
	}
	kept, err := c.keepBox(ctx, current)
	if err != nil {
		c.mu.Lock()
		if h := c.hosted[run.TurnID]; h != nil {
			h.silent.tried(err, c.now())
		}
		c.mu.Unlock()
		return // SAID by the keep itself ([Coordinator.notKept])
	}
	settled, err := c.sayBoxDone(ctx, current, kept)
	if err != nil {
		log.WarnContext(ctx, "sandbox_box_done_unrecorded", "turn_id", run.TurnID, "sandbox_id", run.SandboxID,
			"kept", kept, "error", err.Error(), "detail", "the next pass says it again")
		return
	}
	c.mu.Lock()
	delete(c.hosted, run.TurnID)
	c.mu.Unlock()
	if !kept && settled.BoxKeptOn == "" {
		killCtx, cancel := detached(ctx)
		defer cancel()
		_ = c.reclaimBox(ctx, killCtx, current) // one refused is the sweep's to try again
	}
}

// sayBoxDone records on run's row that its box is kept here, or let go, and answers run as the row
// has it then. A BOX KEPT HERE THAT ANOTHER NODE LET GO MEANWHILE GOES, since no turn is told of it.
//
// A REFUSED MARK ISN'T YET THAT: this call's own first try may have landed with its answer lost. So
// the row says who decided, and where it is gone too, or took no mark before it went, the turn's end
// ([Coordinator.settleUnsaid]).
func (c *Coordinator) sayBoxDone(ctx context.Context, run PendingRun, kept bool) (PendingRun, error) {
	on := ""
	if kept {
		on = c.node
		c.mu.Lock()
		c.unsaid[run.TurnID] = unsaidOf(run)
		c.mu.Unlock()
	}
	markCtx, markDone := c.endingCall(ctx)
	marked, err := c.pending.MarkBoxDone(markCtx, run.TurnID, run.Ending.ID, on)
	markDone()
	if err != nil {
		return run, err
	}
	if marked {
		c.forgetUnsaid(run.TurnID)
		run.BoxDone, run.BoxKeptOn = true, on
		return run, nil
	}
	readCtx, readDone := c.endingRead(ctx)
	row, found, err := c.pending.Get(readCtx, run.TurnID)
	readDone()
	switch {
	case err != nil:
		return run, err
	case found && row.Ending != nil && row.Ending.ID == run.Ending.ID && !row.BoxDone:
		return run, errors.New("the row took no mark, and says of none")
	case found && row.Ending != nil && row.Ending.ID == run.Ending.ID:
		if !kept || row.BoxKeptOn == c.node || c.dropUnclaimed(ctx, unsaidOf(run)) {
			c.forgetUnsaid(run.TurnID)
		}
		run.BoxDone, run.BoxKeptOn = true, row.BoxKeptOn
		return run, nil
	}
	run.BoxDone, run.BoxKeptOn = true, on
	return run, nil
}

func (c *Coordinator) forgetUnsaid(turnID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.unsaid, turnID)
}

func unsaidOf(run PendingRun) unsaidKeep {
	return unsaidKeep{handle: run.AgentHandle, turn: run.TurnID, box: run.SandboxID,
		placement: Placement(run.Placement)}
}

// settleUnsaid drops each unsaid box the turn's end leaves to nobody, and forgets those that are
// settled or gone. THE RUN'S ROW, among runs, DECIDES BEFORE THE LOG, which may hold nothing of the
// turn yet: one still to say has its keep made again, which says it, and one that names this node is
// what the turn's end will name. The log settles both once the row is gone. One of a cell that records
// its boxes itself is named by no end, and none is while a reader of the log reads no such name.
func (c *Coordinator) settleUnsaid(ctx context.Context, runs []PendingRun) {
	c.mu.Lock()
	asked := maps.Clone(c.unsaid)
	c.mu.Unlock()
	for _, run := range runs {
		if run.KeepingBox() || run.BoxDone && run.BoxKeptOn == c.node {
			delete(asked, run.TurnID)
		}
	}
	if len(asked) == 0 || c.restore == nil || !c.keptOnRead(ctx) {
		return
	}
	for _, box := range asked {
		if _, own := c.keeperOf(box.placement).(SelfRecording); own {
			c.forgetUnsaid(box.turn)
			continue
		}
		_, waits, err := c.unsaidRecord(ctx, box)
		if err != nil {
			continue
		}
		if waits {
			ours, said := c.endNames(ctx, box)
			if !said || !ours && !c.dropUnclaimed(ctx, box) {
				continue
			}
		}
		c.forgetUnsaid(box.turn)
	}
}

// endNames reports whether box's turn ended naming this node, and whether that is known: an end not
// read, or not there yet, decides nothing, and a turn the log holds no row of is named by nobody. THE
// COPY FIRST, since each read of the log itself writes it a record; the log before a box goes, as for
// a session's ([Coordinator.sessionReleased]).
func (c *Coordinator) endNames(ctx context.Context, box unsaidKeep) (ours, said bool) {
	for _, read := range []func(context.Context, string, string) (executorkeep.TurnRow, error){
		c.restore.CopiedSession, c.restore.Session} {
		readCtx, done := c.endingRead(ctx)
		row, err := read(readCtx, box.handle, box.turn)
		done()
		switch {
		case errors.Is(err, ErrTurnRowNotFound):
		case err != nil || row.EndedAt.IsZero():
			return false, false
		case row.KeptOn == c.node:
			return true, true
		}
	}
	return false, true
}

// unsaidRecord is box's record as this node kept it, false where it is gone or another turn has it.
func (c *Coordinator) unsaidRecord(ctx context.Context, box unsaidKeep) (r KeptBox, waits bool, err error) {
	_, store := keeperAndRecordsIn(c.mgr(), box.placement)
	if store == nil {
		return KeptBox{}, false, nil
	}
	r, found, err := recordOf(ctx, store, box.turn)
	return r, found && r.Box == box.box && r.waiting(), err
}

// dropUnclaimed deletes a box this node kept that no turn's end names, its record with it, and
// reports whether that is settled: not where the record can't be read or written, or something of this
// node writes in the box. One another turn took since is that turn's.
func (c *Coordinator) dropUnclaimed(ctx context.Context, box unsaidKeep) bool {
	r, waits, err := c.unsaidRecord(ctx, box)
	if err != nil || !waits {
		return err == nil
	}
	closed, _ := c.dropAsRead(ctx, c.mgr(), r, "")
	if closed {
		log.InfoContext(ctx, "sandbox_kept_unclaimed", "turn_id", box.turn, "sandbox_id", box.box,
			"detail", "the seat's holder had let the box go before this node had kept it")
	}
	return closed
}

// pruneHosted forgets what this node held for keeps of runs that are gone.
func (c *Coordinator) pruneHosted(runs []PendingRun) {
	live := make(map[string]bool, len(runs))
	for _, run := range runs {
		live[run.TurnID] = true
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	gone := func(turnID string) bool { return !live[turnID] && !c.finishing[turnID] }
	maps.DeleteFunc(c.hosted, func(turnID string, _ *hostedKeep) bool { return gone(turnID) })
	maps.DeleteFunc(c.scanned, func(turnID string, _ keptScan) bool { return gone(turnID) })
}
