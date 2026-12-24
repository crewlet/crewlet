package sandbox

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/executorkeep"
)

// returnBound is how long a box is given to be cleared and to wait again. TEN MINUTES,
// twice what a take gives the same scan, since nobody waits on this one: a home it does
// not suffice for would hold up every launch of its conversation, so that box goes.
const returnBound = 10 * time.Minute

// returnRest is what a give-back may take past [returnBound]: its box deleted and its record
// written, each within its own bound ([discardGrace], a cluster's calls).
const returnRest = 5 * time.Minute

// returnTaken has r's box, which r.TakenBy took and runs no job in, wait for its
// conversation's next turn again, cleared as a turn's end clears one it keeps and scrubbed
// of all its record says it was handed. box is the box as taken, a new pod's where the
// cell moved the home. counted says the box itself may be what failed the launch
// ([KeptBox.Cut]): at [maxKeptCuts] such launches it is given up.
//
// CLEARED ONLY IN PART, it waits with its set, which the next take scrubs first, and with
// the launch counted, so that no fault is tried for ever. Where its record cannot be
// written, or the engine stops, the record stays the taker's and the node's next pass goes
// on from it ([Coordinator.watchKept]), with the launch counted: a false one of three.
func (c *Coordinator) returnTaken(ctx context.Context, m *Manager, r KeptBox, box string, counted bool) {
	keeper, store := keeperAndRecordsIn(m, r.Placement)
	if keeper == nil || store == nil {
		return // OUT OF THE CONFIGURATION since: its host's sweep finds the box
	}
	bounded, cancel := context.WithTimeout(ctx, returnBound)
	defer cancel()
	records, err := store.List(bounded)
	if err != nil {
		log.WarnContext(ctx, "sandbox_kept_not_given_back", "turn_id", r.TakenBy, "sandbox_id", box,
			"error", err.Error(), "detail", "the kept boxes could not be read; the node's next pass tries again")
		return
	}
	i := slices.IndexFunc(records, func(k KeptBox) bool { return k.Box == r.Box && k.asRead(r) })
	if i < 0 {
		return // KEPT, TAKEN OR GONE SINCE, by another launch of the same turn too
	}
	read := records[i]
	r = read.runningAs(box)
	if counted && r.Cut >= maxKeptCuts {
		c.dropKept(ctx, m, r, executorkeep.BoxUnstartable)
		return
	}
	set, err := c.openBoxHanded(r)
	if err != nil {
		log.WarnContext(ctx, "sandbox_kept_not_given_back", "turn_id", r.TakenBy, "sandbox_id", box,
			"error", err.Error(), "detail", "what the box was handed cannot be read back, so no turn could take it")
		c.dropKept(ctx, m, r, executorkeep.BoxFailed)
		return
	}
	facts, from, err := c.clearTaken(bounded, m, keeper, r, set)
	switch {
	case errors.Is(err, ErrSetupUnknown):
		c.dropKept(ctx, m, r, executorkeep.BoxSetupUnknown) // AS A TAKE WOULD
		return
	case errors.Is(err, errMarkedBox):
		log.WarnContext(ctx, "sandbox_kept_not_given_back", "turn_id", r.TakenBy, "sandbox_id", box,
			"error", err.Error(), "detail", "no launch may go on in the box, so it is deleted")
		c.dropKept(ctx, m, r, executorkeep.BoxFailed)
		return
	case ctx.Err() != nil:
		log.InfoContext(ctx, "sandbox_kept_not_given_back", "turn_id", r.TakenBy, "sandbox_id", box,
			"error", context.Cause(ctx).Error(), "detail", "the node stops; its next pass goes on")
		return
	case bounded.Err() != nil && onDisk(keeper) != nil:
		log.WarnContext(ctx, "sandbox_kept_not_given_back", "turn_id", r.TakenBy, "sandbox_id", box,
			"error", bounded.Err().Error(), "detail", "clearing the box outlasted its bound, so the box is deleted")
		c.dropKept(ctx, m, r, executorkeep.BoxFailed)
		return
	}
	if own, ok := keeper.(SelfRecording); ok && err != nil {
		// A CLAIM WAITS ONLY ONCE ITS POD IS GONE, which its keep did not end.
		c.boxBudget.Release(box)
		if backErr := own.GiveBack(ctx, read, read, box); backErr != nil {
			err = errors.Join(err, backErr)
		}
		log.WarnContext(ctx, "sandbox_kept_not_cleared", "turn_id", r.TakenBy, "sandbox_id", box, "error", err.Error(),
			"detail", "the home waits for the conversation's next turn, which clears it first")
		return
	}
	taker := r.TakenBy
	r.TakenBy = ""
	if err == nil {
		r.Handed, r.Bytes = "", cmp.Or(facts.Bytes, r.Bytes)
		r.MemoryLaunch, r.MemoryNext = from, ""
		r.Removed, r.RemovedMore = joinRemoved(r, facts.Removed)
		if !counted {
			r.Cut = max(r.Cut-1, 0)
		}
	}
	said := err
	for range keptTries {
		if err = store.Return(bounded, read, r); err == nil || errors.Is(err, errNotTaken) || bounded.Err() != nil {
			break
		}
	}
	if err != nil {
		log.WarnContext(ctx, "sandbox_kept_not_given_back", "turn_id", taker, "sandbox_id", box,
			"error", err.Error(), "detail", "its record could not be written; the node's next pass tries again")
		return
	}
	c.boxBudget.Release(box)
	log.InfoContext(ctx, "sandbox_kept_given_back", "turn_id", taker, "sandbox_id", box, "kept_turn", r.Turn,
		"cleared", said == nil, "error", errText(said), "failed_launches", r.Cut,
		"detail", "the launch that took the box started no job in it, so it waits for the conversation's next turn")
	c.meterKept(ctx)
}

// clearTaken readies r's box to wait: its harness's shared memory brought back to the
// box's last setup, the session records its runner keeps removed, the box stopped, its
// login out, and its home scrubbed of set, what its record says it was handed. from is
// the digest of the memory record it holds, of the two its record names.
func (c *Coordinator) clearTaken(ctx context.Context, m *Manager, keeper boxKeeper, r KeptBox, set HandedSecrets) (
	facts KeptFacts, from string, err error) {

	box, _, err := m.Reconnect(ctx, r.Placement, r.runs(), r.Harness)
	if err != nil {
		return KeptFacts{}, "", fmt.Errorf("the box could not be reattached: %w", err)
	}
	defer func() {
		if err != nil { // NOTHING RUNS ON in a box that waits
			if pauseErr := box.Pause(ctx); pauseErr != nil {
				log.WarnContext(ctx, "sandbox_pause_failed", "turn_id", r.TakenBy, "error", pauseErr.Error())
			}
		}
	}()
	runner, from, _, err := revertTaken(ctx, m, r.Harness, box, r.MemoryLaunch, r.MemoryNext)
	if err != nil {
		return KeptFacts{}, "", fmt.Errorf("the box's memory could not be brought back to its last setup: %w", err)
	}
	if f, ok := runner.(SessionForgetter); ok {
		if err = f.ForgetSessions(ctx, box); err != nil {
			return KeptFacts{}, "", fmt.Errorf("the box's session records could not be removed: %w", err)
		}
	}
	facts, err = keeper.KeepBox(ctx, r.runs(), set.Values)
	return facts, from, err
}

// joinRemoved is what r's keep removed from its box and removed since, each path once, as
// its next turn is told them ([KeptBox.Removed]).
func joinRemoved(r KeptBox, removed []string) ([]string, int) {
	paths, more := slices.Clone(r.Removed), r.RemovedMore
	for _, p := range removed {
		switch {
		case slices.Contains(paths, p):
		case len(paths) < MaxKeptRemoved:
			paths = append(paths, p)
		default:
			more++
		}
	}
	return paths, more
}

// returnLater is [Coordinator.returnTaken] in the background, under the caller's hold of
// r's box ([boxClaims]), which it lets go: the conversation's next launch waits for it
// ([Coordinator.awaitReturn]), and the node's sweep leaves the box alone. A node that
// stops leaves the box to its next pass.
func (c *Coordinator) returnLater(ctx context.Context, m *Manager, r KeptBox, box string, counted bool,
	release func()) {

	if !c.joinKeeps() {
		release()
		log.InfoContext(ctx, "sandbox_kept_not_given_back", "turn_id", r.TakenBy, "sandbox_id", box,
			"detail", "the node stops; its next pass goes on")
		return
	}
	c.boxClaims.passes(r.Box, "turn "+r.TakenBy+"'s failed launch, giving it back")
	c.kept.mu.Lock()
	c.kept.keeping[box], c.kept.returning[r.Turn] = true, r.Box
	c.kept.mu.Unlock()
	go func() {
		defer c.keeping.Done()
		defer release()
		defer func() {
			c.kept.mu.Lock()
			delete(c.kept.keeping, box)
			delete(c.kept.returning, r.Turn)
			c.kept.mu.Unlock()
		}()
		c.returnTaken(c.keepLife, m, r, box, counted)
	}()
}

// awaitReturn waits for the box opened's base turn left while it is given back, before
// the launch holds any of the node's room: read before, it would be another turn's still.
// The error is the launch's own end. NOT ASKED WHERE ITS LEAD NAMES NO BOX, which that read
// waited for already and this launch takes none of.
func (c *Coordinator) awaitReturn(ctx context.Context, req LaunchRequest, opened PendingRun) error {
	if opened.Base == nil || opened.Base.Session == nil {
		return nil
	}
	if req.Session == nil || req.Session.Brief == "" {
		return nil
	}
	waiting, end := c.whileWaiting(ctx, req)
	defer end()
	err := c.settleReturn(waiting, opened.Base.Session.Turn, req.Held)
	if errors.Is(err, errStillHeld) {
		log.WarnContext(ctx, "sandbox_kept_untaken", "turn_id", req.Turn.TurnID, "error", err.Error(),
			"detail", "the launch starts in a new box")
		return nil // THE TAKE finds it another turn's still, and the turn is told
	}
	return waitedUntil(waiting, err)
}

// settleReturn waits until the box turn left is given back, where one of its failed
// launches still does. The error is ctx's end, or [errStillHeld].
func (c *Coordinator) settleReturn(ctx context.Context, turn string, waited *HeldWait) error {
	c.kept.mu.Lock()
	box, returning := c.kept.returning[turn]
	c.kept.mu.Unlock()
	if !returning {
		return nil
	}
	return c.letGo(ctx, box, turn, waited)
}

// letGo waits until nothing writes in box, which turn left; waited is the next turn's.
func (c *Coordinator) letGo(ctx context.Context, box, turn string, waited *HeldWait) error {
	log.InfoContext(ctx, "sandbox_launch_waits_for_box", "sandbox_id", box, "kept_turn", turn, "detail",
		"an earlier launch that failed gives the conversation's box back; the next turn goes on once it has")
	release, err := c.boxClaims.wait(ctx, box, "the turn after "+turn, waited)
	if err != nil {
		return err
	}
	release()
	return nil
}

// settleDead has the box of r, as a next turn's lead read it, given back where the launch
// that took it died and no pass came to it yet, and waits for it: a turn told its box was
// taken would start in a new one, and leave its work behind. settled says to read r again.
// Judged by what the lead read, so no cell is asked that its launch does not run in.
func (c *Coordinator) settleDead(ctx context.Context, r KeptBox, waited *HeldWait) (settled bool, err error) {
	if !r.unstarted() {
		return false, nil
	}
	m := c.mgr()
	_, store := keeperAndRecordsIn(m, r.Placement)
	if store == nil || !c.takerLeft(ctx, store, r) {
		return false, nil
	}
	if release, free := c.boxClaims.try(r.Box, ""); free {
		c.returnLater(ctx, m, r, cmp.Or(r.pod, r.Box), true, release)
	}
	return true, c.letGo(ctx, r.Box, r.Turn, waited)
}

// recordStarted has the record of the box run took say a job started in it, as its row
// does, where that write failed as the job did ([launchHanded.started]): the record alone
// tells whoever ends a kubernetes box whether its home is this turn's.
func (c *Coordinator) recordStarted(ctx context.Context, run PendingRun) {
	own, ok := c.keeperOf(Placement(run.Placement)).(SelfRecording)
	if !ok || !run.Launch.Started || run.Base == nil {
		return
	}
	records, err := own.KeptRecords().List(ctx)
	i := slices.IndexFunc(records, func(r KeptBox) bool { return r.TakenBy == run.TurnID && r.unstarted() })
	if err == nil && i >= 0 {
		err = own.KeptRecords().Change(ctx, records[i], func(r *KeptBox) { r.Cut = 0 })
	}
	if err != nil {
		log.WarnContext(ctx, "sandbox_kept_unrecorded", "sandbox_id", run.SandboxID, "turn_id", run.TurnID,
			"error", err.Error())
	}
}

// returnsUnstarted has the box run took given back where its launch started no job in it,
// reporting whether the box is not run's ending's to reclaim: an engine that died in the
// launch left its row naming the box. A launch of the turn still at work here holds the
// box, and gives it back itself.
func (c *Coordinator) returnsUnstarted(ctx context.Context, run PendingRun) bool {
	if run.SandboxID == "" || run.Launch.Started || run.Base == nil || !c.hosts(run) {
		return false
	}
	m := c.mgr()
	_, store := keeperAndRecordsIn(m, Placement(run.Placement))
	if store == nil {
		return false
	}
	records, err := store.List(ctx)
	if err != nil {
		log.WarnContext(ctx, "sandbox_kept_unread", "turn_id", run.TurnID, "sandbox_id", run.SandboxID, "error",
			err.Error(), "detail", "whether the box is its conversation's is not known; its host's sweep asks again")
		return true
	}
	i := slices.IndexFunc(records, func(r KeptBox) bool { return r.TakenBy == run.TurnID && r.unstarted() })
	if i < 0 {
		return false
	}
	// A STOP SAYS WHY the launch ended, so it is not counted. One whose row another node
	// closed while this one was down is, on purpose: the stop went with the row, and the
	// box's record is no second place that says why.
	if release, free := c.boxClaims.try(records[i].Box, ""); free {
		c.returnLater(ctx, m, records[i], run.SandboxID, run.Stop == nil, release)
	}
	return true
}

// unstarted reports whether k was taken and no job of its taker started in it.
func (k KeptBox) unstarted() bool { return k.TakenBy != "" && k.Cut > 0 && k.Gone == "" }
