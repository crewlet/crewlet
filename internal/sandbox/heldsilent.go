package sandbox

import (
	"context"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
)

// # A held run whose box has gone silent, or is never heard
//
// A box that asked reports within every wait it is given until it is told to
// end. One that stopped can ask its agent nothing, so no check would end its run.
// The launching node's poll times it in its own memory, so a restarted engine
// never reads its own absence as the box's. Past [Manager.HostGrace], and three
// reports at least, it asks the box when it last TRIED ([HoldAsker.HoldQuiet]): a
// report the engine turned away moved no record. One whose last try is as old is
// ended, and so is one that cannot say, after as long again. A box that goes on
// trying is ended too once no report has LANDED for a whole check interval: its
// agent could not be asked, which is a check nobody answered.

// HoldBeat is the longest a box holding a run goes without a word: often enough
// that one that stopped is missed within minutes, at one write of the run's row
// each.
const HoldBeat = 5 * time.Minute

// heldMissed is the fewest reports a box misses before it counts as silent,
// whatever a company sets its host's grace to: one or two are a slow store or a
// bridge on its way to another node.
const heldMissed = 3

// HeldEnd is why the launching node ended a run held open; empty for one it did
// not. A later build's reason is one all the same ([LaunchRecord.beingEnded]).
type HeldEnd string

// Why a held run is ended by the node that launched it.
const (
	// HeldSilent: its box stopped reporting.
	HeldSilent HeldEnd = "silent"
	// HeldUnread: its box stopped reporting and could not be read to say when it
	// last tried.
	HeldUnread HeldEnd = "unread"
	// HeldUnchecked: its box tried and no report landed for a whole check
	// interval, so its agent was not asked again.
	HeldUnchecked HeldEnd = "unchecked"
)

// Valid reports whether e is a reason this build records.
func (e HeldEnd) Valid() bool { return e == HeldSilent || e == HeldUnread || e == HeldUnchecked }

// heardFrom is what the poll has timed of a held job's box.
type heardFrom struct {
	launch string
	// heard is the report the record last held, zero for a box none of whose
	// reports has landed, and landed when the poll first read it, or first found
	// such a box trying; zero until it has.
	heard  coord.Stored[coord.InRuns]
	landed time.Time
	// tried is the latest the box is known to have tried, or, until landed, when
	// the poll last looked; unread when it first could not say.
	tried, unread time.Time
}

// forgetSilence drops every silence being timed where the waiter's listings left
// a gap as long as a report's, at listed: a store that did not answer, or a
// machine that slept. The box may have reported all through it.
func (w *Waiter) forgetSilence(listed time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if listed.Sub(w.listingAt) >= HoldBeat {
		clear(w.heard)
	}
}

// heldOver reports whether run's hold is over on what the poll has timed of its
// box, and recorded as that ([PendingStore.MarkEndedHeld]). A record that fails is
// made again by the next poll.
func (w *Waiter) heldOver(ctx context.Context, run PendingRun, box Sandbox, runner Runner, grace time.Duration) bool {
	asker, _ := runner.(HoldAsker)
	if asker != nil && !asker.AsksHold() {
		asker = nil
	}
	seen, timed := w.timeHold(run)
	if !timed {
		return false
	}
	now := w.now()
	if seen.landed.IsZero() {
		w.lookForTries(ctx, run, box, asker, seen)
		return false
	}
	why := w.heldEnd(ctx, run, box, asker, seen, max(grace, heldMissed*HoldBeat))
	if why == "" {
		return false
	}
	row, cancel := w.rowContext(ctx)
	defer cancel()
	marked, err := w.pending.MarkEndedHeld(row, run.TurnID, run.LaunchID, why)
	if err != nil {
		log.WarnContext(ctx, "sandbox_held_run_end_unrecorded", "turn_id", run.TurnID,
			"launch_id", run.LaunchID, "reason", string(why), "error", err.Error(),
			"detail", "a run held open is over for what its box no longer does, and its record could not say so; "+
				"the next poll asks again before its job is ended")
		return false
	}
	if marked {
		log.WarnContext(ctx, "sandbox_held_run_ended", "turn_id", run.TurnID, "launch_id", run.LaunchID,
			"agent", run.AgentHandle, "sandbox_id", run.SandboxID, "harness", run.Harness,
			"reason", string(why), "unheard_seconds", now.Sub(seen.landed).Seconds(),
			"detail", why.said()+"; the run is ended and its turn resumed with what it did")
	}
	return marked
}

// timeHold is what the poll has timed of run's box, begun anew for another job or
// a report it had not read, and whether there is anything to time: a box told to
// end is done with.
func (w *Waiter) timeHold(run PendingRun) (heardFrom, bool) {
	hold, now := run.JobHold(), w.now()
	w.mu.Lock()
	defer w.mu.Unlock()
	if hold.Ended != "" {
		delete(w.heard, run.TurnID)
		return heardFrom{}, false
	}
	seen, held := w.heard[run.TurnID]
	if !held || seen.launch != run.LaunchID || !seen.heard.Shown().Equal(hold.HeardAt.Shown()) {
		seen = heardFrom{launch: run.LaunchID, heard: hold.HeardAt, tried: now}
		if !hold.HeardAt.IsZero() {
			seen.landed = now
		}
		w.heard[run.TurnID] = seen
	}
	return seen, true
}

// lookForTries asks the box of a run none of whose reports has landed, once a
// [HoldBeat], whether it has tried to make one: from then it is timed as any
// other, or a box turned away from its first report on would hold its run for good.
func (w *Waiter) lookForTries(ctx context.Context, run PendingRun, box Sandbox, asker HoldAsker, seen heardFrom) {
	now := w.now()
	if asker == nil || now.Sub(seen.tried) < HoldBeat {
		return
	}
	seen.tried = now
	// A box that cannot be read has not been seen to hold anything: what bounds
	// any other run's box bounds it.
	if quiet, err := asker.HoldQuiet(ctx, box, run.Handle()); err == nil && quiet < NeverTried {
		seen.landed, seen.tried = now, now.Add(-max(quiet, 0))
	}
	w.hear(run.TurnID, seen)
}

// heldEnd is why run's hold is over, or empty for one that goes on: bound is how
// long its box may be silent.
func (w *Waiter) heldEnd(ctx context.Context, run PendingRun, box Sandbox, asker HoldAsker, seen heardFrom,
	bound time.Duration) HeldEnd {

	now := w.now()
	switch {
	case w.holdCheck != nil && now.Sub(seen.landed) >= max(w.holdCheck(run.AgentHandle), bound):
		return HeldUnchecked
	case now.Sub(seen.tried) < bound:
		return ""
	case asker == nil:
		return HeldSilent
	}
	quiet, err := asker.HoldQuiet(ctx, box, run.Handle())
	switch {
	case err == nil && quiet >= bound:
		return HeldSilent
	case err == nil:
		seen.tried, seen.unread = now.Add(-max(quiet, 0)), time.Time{}
	case seen.unread.IsZero():
		seen.unread = now
		log.WarnContext(ctx, "sandbox_held_box_unread", "turn_id", run.TurnID, "launch_id", run.LaunchID,
			"sandbox_id", run.SandboxID, "error", err.Error(),
			"detail", "no report of a run held open has landed for its bound, and its box could not say when it "+
				"last tried to make one; every poll asks again, and the run is ended once it has not answered "+
				"for as long again")
	case now.Sub(seen.unread) >= bound:
		return HeldUnread
	default:
		return ""
	}
	w.hear(run.TurnID, seen)
	return ""
}

// hear keeps seen as what turnID's box was last heard to do.
func (w *Waiter) hear(turnID string, seen heardFrom) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.heard[turnID] = seen
}

// said is e as a log line and a run's result say it.
func (e HeldEnd) said() string {
	switch e {
	case HeldUnread:
		return "the run was held open for work still running, and its box had stopped reporting and could not be read to say why"
	case HeldUnchecked:
		return "the run was held open for work still running, and no report of its box had reached the engine for a whole " +
			"check interval, so its agent could not be asked again"
	}
	return "the run was held open for work still running, and its box had stopped reporting"
}

// endedHeld is what a run the launching node ended while it was held reports
// ([LaunchRecord.EndedHeld]).
func endedHeld(result Result, why HeldEnd, asked string) Result {
	return cutShort(result, "the engine ended the run because "+why.said()+"; what it had done by then is collected", asked)
}
