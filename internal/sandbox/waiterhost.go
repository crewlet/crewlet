package sandbox

import (
	"context"
	"errors"
	"maps"
	"slices"
	"time"
)

// What a waiter does beside its poll: it reclaims the boxes on its host that no
// run names any more, polls a run the moment it is told its work is in, and,
// while its node holds the launch-node watch, finds the launch nodes that left
// for good.

// NudgeWhy is why a waiter is told to look at a run now.
type NudgeWhy string

const (
	// NudgeSubmitted is a run whose work was just submitted over its tool
	// bridge (`submit_work`), or whose question was just asked there
	// (`ask_and_wait`): its harness is about to end its turn and exit, so
	// the waiter that drives it polls it now and on a short schedule after
	// ([nudgeOffsets]) rather than at its next pass.
	NudgeSubmitted NudgeWhy = "submitted"
	// NudgeReleased is a run whose box on another node's host a node has
	// just left to that host — an ending that would have reclaimed it, a
	// relaunch that does not continue in it — so that host's waiter looks
	// at once for a box no run names ([Waiter.sweep]).
	NudgeReleased NudgeWhy = "released"
	// NudgeEnded is a run whose job its node has just ended, to stop
	// ([Coordinator.EndHosted]): polled as a submitted one is, so that it is
	// announced, and read by its seat's holder, while the node is still there.
	NudgeEnded NudgeWhy = "ended"
)

// NudgeWhys are the three.
var NudgeWhys = []NudgeWhy{NudgeSubmitted, NudgeReleased, NudgeEnded}

// follows reports whether the nudge has its run polled on [nudgeOffsets], rather than the host
// swept for its box.
func (why NudgeWhy) follows() bool { return why == NudgeSubmitted || why == NudgeEnded }

// Valid reports whether this build knows why.
func (why NudgeWhy) Valid() bool { return slices.Contains(NudgeWhys, why) }

// Nudge tells whichever waiter drives a run to look at it now.
//
// A HINT, NEVER AN INSTRUCTION, which is why it travels unsigned on an
// ephemeral broadcast ([topics.SandboxNudge]): what the waiter it reaches does
// is read the run's row and do what its own pass would — poll a running job,
// reclaim a box no row names — so a nudge that is forged, repeated or lost
// changes only WHEN that happens, never whether. The pass is the guarantee.
type Nudge struct {
	TurnID string `json:"turn_id"`
	// LaunchID is the job the nudge is about: a job the row has moved on
	// from is not polled for it.
	LaunchID string   `json:"launch_id,omitempty"`
	Why      NudgeWhy `json:"why"`
}

// nudgeFirstGap is how long after the poll a nudge starts the next is made;
// each one after waits twice as long as the one before.
//
// ONE SECOND, from what is left of a run once it has submitted: its harness makes
// one more model call, the closing message of its turn — a few seconds, the
// time to first token of a short answer — and exits, and its wrapper writes
// the done marker the poll reads as it does. Polls at 0, 1, 3 and 7 seconds
// find most runs within a second or two of exiting; the doubling keeps a run
// whose closing call is slow from being asked more than a few times; and the
// schedule stops at the poll interval ([nudgeOffsets]), past which the
// periodic poll comes no later than the schedule would.
const nudgeFirstGap = time.Second

// nudgeOffsets is when a nudged run is polled, measured from the nudge: at
// once, then after [nudgeFirstGap] and doubling gaps, for as long as the next
// would still come before one poll interval has passed. At the default
// interval that is 0, 1, 3 and 7 seconds; at an interval of a second or less,
// the one immediate poll.
func nudgeOffsets(interval time.Duration) []time.Duration {
	offsets := []time.Duration{0}
	for gap, at := nudgeFirstGap, nudgeFirstGap; at < interval; gap, at = 2*gap, at+2*gap {
		offsets = append(offsets, at)
	}
	return offsets
}

// Nudge tells this waiter to look at a run now — see [Nudge]. A nudge about a
// run this waiter does not drive, or before [Waiter.Start] or after
// [Waiter.Stop], is nothing. It returns at once: what the nudge starts runs on
// the waiter's own lifetime.
func (w *Waiter) Nudge(n Nudge) {
	if n.TurnID == "" || !n.Why.Valid() {
		return
	}
	w.mu.Lock()
	life := w.life
	if life == nil || w.closed || life.Err() != nil ||
		(n.Why.follows() && w.following[n.TurnID]) {
		w.mu.Unlock()
		return
	}
	if n.Why.follows() {
		w.following[n.TurnID] = true
	}
	// COUNTED UNDER THE LOCK the loop's end closes, so a task is counted
	// before [Waiter.Stop]'s wait or not started at all.
	w.tasks.Add(1)
	w.mu.Unlock()
	go func() {
		defer w.tasks.Done()
		if !n.Why.follows() {
			if manager := w.manager(); manager != nil {
				if run, found, err := w.pending.Get(life, n.TurnID); err == nil && found && w.kept != nil {
					w.kept.KeepHosted(life, []PendingRun{run}, false)
				}
				w.sweep(life, manager, nil, n.TurnID)
			}
			return
		}
		defer func() {
			w.mu.Lock()
			delete(w.following, n.TurnID)
			w.mu.Unlock()
		}()
		w.follow(life, n)
	}()
}

// closeTasks marks the loop as ended, after which a nudge starts nothing.
func (w *Waiter) closeTasks() {
	w.mu.Lock()
	w.closed = true
	w.mu.Unlock()
}

// follow polls a run its nudge named on the nudge's schedule ([nudgeOffsets]),
// until a poll announces its completion or the run is no longer one to poll:
// its job replaced, claimed, parked or ended, held, or another node's.
func (w *Waiter) follow(ctx context.Context, n Nudge) {
	start := time.Now()
	for _, offset := range nudgeOffsets(w.interval) {
		if wait := time.Until(start.Add(offset)); wait > 0 {
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}
		manager := w.manager()
		if manager == nil {
			return
		}
		// WHEN THE STORE WAS ASKED FOR THE ROW, which an announcement made
		// from it says ([rowAskedField]).
		read := w.now()
		run, found, err := w.pending.Get(ctx, n.TurnID)
		if err != nil {
			// The STORE did not answer, which says nothing about the run:
			// asked again at the next offset, and the pass after that.
			log.DebugContext(ctx, "sandbox_nudge_unread", "turn_id", n.TurnID, "error", err.Error())
			continue
		}
		if !found || run.LaunchID != n.LaunchID || run.Status != StatusRunning || run.Ending != nil ||
			run.SandboxID == "" || run.Held(w.fleet()) || !w.drivesRun(run) {
			return
		}
		if w.pollNow(ctx, manager, run, read) {
			return
		}
	}
}

// pollNow polls one run as a pass's task would — a slot of its own, the box
// claimed for it alone, bounded by [pollBound] — and reports whether it
// announced the run's completion; read is when the store was asked for the row
// run was read from. A run a pass's task is already polling is left to it.
func (w *Waiter) pollNow(ctx context.Context, manager *Manager, run PendingRun, read time.Time) bool {
	if !w.acquireSlot(ctx) {
		return false
	}
	defer func() { <-w.slots }()
	if !w.begin(run.TurnID) {
		return false
	}
	defer w.end(run.TurnID)
	taskCtx, stop := context.WithTimeout(ctx, w.pollBound)
	defer stop()
	if w.pollsPasses(run) {
		return w.pollPasses(ctx, taskCtx, manager, run, read)
	}
	return w.pollBounded(ctx, taskCtx, manager, run, read)
}

// goneAfter is the holder of the launch-node watch finding the launch nodes
// that left for good, and ending what their runs were waiting on: a box goes
// with its node. Once a node a run names ([NodeRoster]) has been absent for the
// host grace ([Manager.HostGrace]), a running job is recorded lost
// ([LossLaunchNodeGone], where its result isn't kept) and announced, a job's
// passes after its turn are recorded lost ([PendingStore.EndPasses]) and their
// end announced where an ending waits on them (again, where a verdict was written
// before the node went and nobody has collected them), and a run on a question has its
// box released ([PendingStore.ExpirePause]). Never while a node merely restarts,
// nor where nobody goes on without it ([Waiter.heldElsewhere]); an unanswering roster
// changes nothing; the clock is this waiter's own ([Waiter.forgetAbsences]). See the
// package doc, "Lost jobs". listed is when the store was asked for runs.
func (w *Waiter) goneAfter(ctx context.Context, manager *Manager, runs []PendingRun, listed time.Time) {
	now := w.now()
	byNode := map[string][]PendingRun{}
	for _, run := range runs {
		passes := run.passesRunning() && (run.JobPasses().Over == "" || run.announcesOver()) &&
			(run.Ending == nil || run.Status == StatusFinishing)
		if run.LaunchNode == "" || (run.Ending != nil && !passes) {
			continue
		}
		parked := (run.Status == StatusAwaiting || run.Status == StatusAnswered) && run.HasBox()
		if run.Status != StatusRunning && !parked && !passes {
			continue
		}
		byNode[run.LaunchNode] = append(byNode[run.LaunchNode], run)
	}
	w.mu.Lock()
	for node := range w.absent {
		if _, waiting := byNode[node]; !waiting {
			delete(w.absent, node)
		}
	}
	w.mu.Unlock()
	grace := manager.HostGrace()
	for _, node := range slices.Sorted(maps.Keys(byNode)) {
		if ctx.Err() != nil {
			return
		}
		present, err := w.roster.Present(ctx, node)
		if err != nil {
			log.WarnContext(ctx, "sandbox_launch_node_unknown", "node", node, "error", err.Error(),
				"detail", "the fleet's roster could not say whether the node that launched these "+
					"runs is present; nothing is decided about them this pass")
			continue
		}
		w.mu.Lock()
		since, seen := w.absent[node]
		switch {
		case present:
			delete(w.absent, node)
		case !seen:
			since = now
			w.absent[node] = now
		}
		w.mu.Unlock()
		if present || now.Sub(since) < grace {
			continue
		}
		for _, run := range byNode[node] {
			if w.heldElsewhere(ctx, run) {
				w.endGone(ctx, run, listed, since, now)
			}
		}
	}
}

// heldElsewhere reports whether a node other than the one run was launched on holds its agent's
// seat, and so goes on without what is on that one's host.
//
// WHERE NONE DOES THE RUN STAYS AS IT IS. Its node may be the only one the agent is allowed on, and
// is then who goes on with it once it is back, from the box it finds there. Whoever takes the seat
// sooner has the run judged on the next pass.
func (w *Waiter) heldElsewhere(ctx context.Context, run PendingRun) bool {
	holder, err := w.holderOf(ctx, run.AgentHandle)
	if err != nil {
		log.WarnContext(ctx, "sandbox_seat_holder_unknown", "turn_id", run.TurnID,
			"agent", run.AgentHandle, "node", run.LaunchNode, "error", err.Error(),
			"detail", "who holds the seat of the run's agent couldn't be read, so nothing is decided about "+
				"the run this pass, though its launch node is gone")
		return false
	}
	return holder != "" && nodeOf(holder) != run.LaunchNode
}

// endGone ends what one run of a gone launch node was waiting on — see
// [Waiter.goneAfter].
//
// EACH WRITE OF THE RUN'S ROW IS GIVEN THE ROW'S CROSSING beyond the claim's
// window ([Waiter.rowContext]): both are compare-and-sets, which a peer's pass
// after the window makes beside it harmlessly.
func (w *Waiter) endGone(ctx context.Context, run PendingRun, listed, since, now time.Time) {
	if run.announcesOver() && run.passesRunning() {
		// ENDED BEFORE THE NODE WENT, and announced by nobody else now.
		w.announce(ctx, run, listed)
		return
	}
	if p := run.JobPasses(); p != nil && !p.Collected && p.Over == "" {
		if !w.passesGone(ctx, run, since, now) || run.Status != StatusRunning {
			return
		}
	}
	if run.Status != StatusRunning {
		releaseCtx, releaseDone := w.rowContext(ctx)
		released, err := w.pending.ExpirePause(releaseCtx, run.TurnID)
		releaseDone()
		if err != nil {
			log.WarnContext(ctx, "sandbox_launch_node_gone_unrecorded", "turn_id", run.TurnID,
				"node", run.LaunchNode, "error", err.Error())
			return
		}
		if released {
			log.WarnContext(ctx, "sandbox_launch_node_gone_box_released", "turn_id", run.TurnID,
				"agent", run.AgentHandle, "node", run.LaunchNode, "sandbox_id", run.SandboxID,
				"absent_for_s", now.Sub(since).Seconds(),
				"detail", "the run's box was on the host of a node that left the fleet; the run "+
					"waits for its answer without it, and resumes from its pushed branch")
		}
		return
	}
	// WHEN THE STORE WAS ASKED TO RECORD THE LOSS, which the announcement made
	// once it answered says ([rowAskedField]): a write of the run's row it
	// answered, as a read is.
	read := w.now()
	markCtx, markDone := w.lossContext(ctx)
	marked, err := w.pending.MarkLost(markCtx, run.TurnID, run.LaunchID,
		JobLoss{Cause: LossLaunchNodeGone, Node: run.LaunchNode, At: now})
	markDone()
	switch {
	case errors.Is(err, ErrOutcomeKept):
		// READ BEFORE ITS NODE WENT, so its turn goes on with what it came to.
	case err != nil:
		log.WarnContext(ctx, "sandbox_launch_node_gone_unrecorded", "turn_id", run.TurnID,
			"node", run.LaunchNode, "error", err.Error())
		return
	case !marked:
		// The row moved on since the listing — a claim, a relaunch, an
		// ending — and what it holds now was not judged.
		return
	case run.Lost == nil || run.Lost.boxWentSince(LossLaunchNodeGone):
		log.WarnContext(ctx, "sandbox_launch_node_gone", "turn_id", run.TurnID,
			"agent", run.AgentHandle, "node", run.LaunchNode, "sandbox_id", run.SandboxID,
			"absent_for_s", now.Sub(since).Seconds(),
			"detail", "the run's box was on the host of a node that left the fleet and did not "+
				"come back within the host grace; its completion is announced so the seat's "+
				"holder carries its round on in a box of its own")
	}
	if run.Held(w.fleet()) {
		// Its resume is held back for now ([PendingRun.Held]): announced
		// once the hold lifts, by a later pass.
		return
	}
	_, first, due := w.announcing(run, false)
	if !due {
		return
	}
	if err := w.publishCompletion(ctx, run, first, read, false); err != nil {
		w.unannounce(run.TurnID)
		log.WarnContext(ctx, "sandbox_completion_publish_failed", "turn_id", run.TurnID,
			"error", err.Error())
	}
}

// passesGone records a job's passes lost with the gone host that ran its box,
// announcing their end where its ending waits on them, and reports whether the
// row records them over. The row moved on since the listing (collected, ended
// by another) is no failure: what it holds now was not judged.
func (w *Waiter) passesGone(ctx context.Context, run PendingRun, since, now time.Time) bool {
	read := w.now()
	endCtx, endDone := w.rowContext(ctx)
	ended, err := w.pending.EndPasses(endCtx, run.TurnID, run.LaunchID, PassLost, "the host running its box is gone")
	endDone()
	if err != nil {
		log.WarnContext(ctx, "sandbox_launch_node_gone_unrecorded", "turn_id", run.TurnID,
			"node", run.LaunchNode, "error", err.Error())
		return false
	}
	if !ended {
		return false
	}
	log.WarnContext(ctx, "sandbox_launch_node_gone_passes", "turn_id", run.TurnID, "agent", run.AgentHandle,
		"node", run.LaunchNode, "sandbox_id", run.SandboxID, "absent_for_s", now.Sub(since).Seconds(),
		"detail", "the run's box was on the host of a node that left the fleet; its harness's passes "+
			"after the turn are recorded lost, and what they wrote with it")
	lost := *run.JobPasses()
	lost.Over, lost.Why = PassLost, "the host running its box is gone"
	run.Passes = &lost
	if run.announcesOver() {
		w.announce(ctx, run, read)
	}
	return true
}

// lose records on a running job's row that a poll found it lost with the host
// it ran on ([PendingStore.MarkLost]), and answers what the poll goes on as: the
// loss it found, where the row carries one for the job now, so that its
// completion may be announced; a job read back already, where its result is kept
// and nothing of it is lost; or nothing learnt of it.
//
// THE WAITER THAT DRIVES THE BOX IS THE ONE THAT CAN TELL: its poll asked the
// box ([JobState]) or found it gone. The seat's holder, wherever it is, acts on
// the row. A row that moved on since the listing — claimed, relaunched, ended —
// holds a job this poll did not judge, and nothing is announced for it; a
// store that did not answer is asked again by the next pass.
func (w *Waiter) lose(ctx context.Context, run PendingRun, found pollState) pollState {
	cause := lossOf(found)
	loss := JobLoss{Cause: cause, Node: run.LaunchNode, At: w.now()}
	marked, err := w.pending.MarkLost(ctx, run.TurnID, run.LaunchID, loss)
	switch {
	case errors.Is(err, ErrOutcomeKept):
		return pollCollected
	case err != nil:
		log.WarnContext(ctx, "sandbox_run_lost_unrecorded", "turn_id", run.TurnID,
			"launch_id", run.LaunchID, "cause", string(cause), "error", err.Error())
		return pollUnsaid
	case !marked:
		return pollUnsaid
	}
	if run.Lost == nil {
		log.WarnContext(ctx, "sandbox_run_lost", "turn_id", run.TurnID,
			"agent", run.AgentHandle, "launch_id", run.LaunchID, "sandbox_id", run.SandboxID,
			"node", loss.Node, "cause", string(cause),
			"detail", "the run's job was lost before anything saw it end: "+cause.Why()+
				"; its completion is announced so the seat's holder carries its round on")
	}
	return found
}

// sweep is a node's own waiter reclaiming the boxes on its host that no run
// names any more: each box recording its run ([HostBox]) is looked up by that
// run and reclaimed where the row no longer names it ([hostBoxFree]). With only
// set, the boxes of that one turn ([NudgeReleased]); otherwise every box on the
// host, once per pass.
//
// THE HOST IS THE ONE PARTY THAT CAN: no other node reaches a box here
// ([Coordinator.reclaimBox]). Asking of the box, not of remembered runs, also
// reclaims one whose run ended while this node was stopped. RECLAIMED ONLY ON A
// FRESH READ of the run: the listing is a moment old, and a row naming the box
// again since (a relaunch continuing in it) keeps it. A listing or row that
// cannot be read reclaims nothing of its own ([Manager.HostBoxes]).
func (w *Waiter) sweep(ctx context.Context, manager *Manager, runs []PendingRun, only string) {
	if only == "" {
		w.mu.Lock()
		if w.sweeping {
			w.mu.Unlock()
			return
		}
		w.sweeping = true
		w.mu.Unlock()
		defer func() {
			w.mu.Lock()
			w.sweeping = false
			w.mu.Unlock()
		}()
		manager.RetryLogins(ctx)
	}
	boxes, err := manager.HostBoxes(ctx)
	if err != nil {
		log.WarnContext(ctx, "sandbox_host_boxes_unlisted", "error", err.Error(),
			"detail", "some of this node's boxes could not be listed, so none of those is reclaimed "+
				"this pass; every box that was listed is swept as usual")
	}
	listed := make(map[string]PendingRun, len(runs))
	for _, run := range runs {
		listed[run.TurnID] = run
	}
	for _, box := range boxes {
		if (only != "" && box.TurnID != only) || ctx.Err() != nil {
			continue
		}
		if run, ok := listed[box.TurnID]; ok && !hostBoxFree(run, box) {
			continue
		}
		run, found, err := w.pending.Get(ctx, box.TurnID)
		if err != nil {
			log.WarnContext(ctx, "sandbox_host_box_unchecked", "turn_id", box.TurnID,
				"sandbox_id", box.SandboxID, "error", err.Error())
			continue
		}
		if found && !hostBoxFree(run, box) {
			continue
		}
		if w.kept != nil {
			// A KEPT BOX is its watch's to reclaim (keptbox.go), and one whose
			// record cannot be read is left to the next pass.
			if kept, err := w.kept.KeepsBox(ctx, manager, box, run); err != nil || kept {
				continue
			}
		}
		w.reclaimHostBox(ctx, manager, box, run, found)
	}
}

// hostBoxFree reports whether a run's row no longer names a box on this host
// that was made for it, so the box is its host's to reclaim:
//
//   - not while a launch of the run is under way, which may be about to
//     continue in it, or made it for a job its row does not name yet;
//   - not while its job's harness runs its passes after the turn in it, until
//     their collection reads it ([PendingRun.passesRunning]);
//   - where the row names another box, or none;
//   - where its ending is decided to reclaim the box and nothing of the ending
//     reads it any more — a stop's read of what the run spent is done — which
//     is the moment the ending's own reclaim would have killed it.
func hostBoxFree(run PendingRun, box HostBox) bool {
	switch {
	case run.launching():
		return false
	case run.SandboxID == box.SandboxID && run.passesRunning():
		return false
	case run.SandboxID != box.SandboxID:
		return true
	case run.Ending != nil && run.Ending.Reclaim && (run.Stop == nil || run.Stop.Collected):
		return true
	}
	return false
}

// reclaimHostBox kills one box on this host that no run names, through the
// backend its own record names, under a context of its own, so a pass's end
// does not cut it short. A kill that fails leaves the box listed, its record
// kept ([Provider.Kill]), for the next pass to try again.
func (w *Waiter) reclaimHostBox(ctx context.Context, manager *Manager, box HostBox, run PendingRun, found bool) {
	provider, err := manager.Provider(box.Placement)
	if err != nil {
		log.WarnContext(ctx, "sandbox_host_box_no_backend", "turn_id", box.TurnID,
			"sandbox_id", box.SandboxID, "placement", string(box.Placement), "error", err.Error())
		return
	}
	killCtx, cancel := detached(ctx)
	defer cancel()
	if err := EndBox(killCtx, provider, box.SandboxID); err != nil {
		log.WarnContext(ctx, "sandbox_host_box_reclaim_failed", "turn_id", box.TurnID,
			"sandbox_id", box.SandboxID, "error", err.Error())
		return
	}
	w.budget().Release(box.SandboxID)
	named := ""
	if found {
		named = run.SandboxID
	}
	log.InfoContext(ctx, "sandbox_host_box_reclaimed", "turn_id", box.TurnID,
		"sandbox_id", box.SandboxID, "placement", string(box.Placement),
		"run_found", found, "run_box", named,
		"detail", "the box is on this node's host and its run no longer names it")
}
