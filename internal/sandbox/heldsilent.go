package sandbox

import (
	"context"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
)

// # A held run whose box has gone silent
//
// A box that asked reports within every wait it is given, its agent's turns
// included ([HoldReport.Working]), until it is told to end. One that stopped can
// ask its agent nothing, so no check would end its run. The launching node's poll
// times the silence in its own memory, so a restarted engine never reads its own
// absence as the box's. Past [Manager.HostGrace], and three reports at least, it
// asks the box when it last TRIED ([HoldAsker.HoldQuiet]): a report the engine
// turned away moved no record. One whose last try is as old is ended, as a passed
// deadline is, and so is one that cannot say, after as long again.

// HoldBeat is the longest a box holding a run goes without a word: often enough
// that one that stopped is missed within minutes, at one write of the run's row
// each.
const HoldBeat = 5 * time.Minute

// heldMissed is the fewest reports a box misses before it counts as silent,
// whatever a company sets its host's grace to: one or two are a slow store or a
// bridge on its way to another node.
const heldMissed = 3

// heardFrom is the job of a turn held, the report its record last held, when the
// poll first read it, and when it first found the box silent and unable to say
// since when; zero for a box that could.
type heardFrom struct {
	launch string
	heard  coord.Stored[coord.InRuns]
	since  time.Time
	unread time.Time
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

// heldSilent reports whether run's box, once it has asked, has said nothing for
// grace, or for [heldMissed] reports where that is longer, nor tried to, or could
// not be asked for as long again, and the run is recorded as ended for it
// ([PendingStore.MarkEndedHeldSilent], [PendingStore.MarkEndedHeldUnread]). A
// record that fails is made again by the next poll.
func (w *Waiter) heldSilent(ctx context.Context, run PendingRun, box Sandbox, runner Runner, grace time.Duration) bool {
	hold, now := run.JobHold(), w.now()
	w.mu.Lock()
	if hold.HeardAt.IsZero() {
		delete(w.heard, run.TurnID)
		w.mu.Unlock()
		return false
	}
	seen := w.heard[run.TurnID]
	if seen.launch != run.LaunchID || !seen.heard.Shown().Equal(hold.HeardAt.Shown()) {
		seen = heardFrom{launch: run.LaunchID, heard: hold.HeardAt, since: now}
		w.heard[run.TurnID] = seen
	}
	w.mu.Unlock()
	silent, bound := now.Sub(seen.since), max(grace, heldMissed*HoldBeat)
	if silent < bound {
		return false
	}
	mark, detail := w.pending.MarkEndedHeldSilent, "its box has stopped reporting"
	if asker, ok := runner.(HoldAsker); ok {
		quiet, err := asker.HoldQuiet(ctx, box, run.Handle())
		switch {
		case err == nil && quiet < bound:
			w.hear(run.TurnID, heardFrom{launch: seen.launch, heard: seen.heard, since: now.Add(-quiet)})
			return false
		case err != nil:
			if seen.unread.IsZero() {
				seen.unread = now
				w.hear(run.TurnID, seen)
			}
			log.WarnContext(ctx, "sandbox_held_box_unread", "turn_id", run.TurnID, "launch_id", run.LaunchID,
				"sandbox_id", run.SandboxID, "unread_seconds", now.Sub(seen.unread).Seconds(), "error", err.Error(),
				"detail", "no report of a run held open has landed for its bound, and its box could not say when "+
					"it last tried to make one; the next poll asks again, and the run is ended once it has not "+
					"answered for as long again")
			if now.Sub(seen.unread) < bound {
				return false
			}
			mark, detail = w.pending.MarkEndedHeldUnread, "its box has stopped reporting and cannot be read"
		}
	}
	row, cancel := w.rowContext(ctx)
	defer cancel()
	marked, err := mark(row, run.TurnID, run.LaunchID)
	if err != nil {
		log.WarnContext(ctx, "sandbox_held_run_end_unrecorded", "turn_id", run.TurnID,
			"launch_id", run.LaunchID, "error", err.Error(),
			"detail", "the box of a run held open has gone silent, and its record could not say so; the next "+
				"poll asks again before its job is ended")
		return false
	}
	if marked {
		log.WarnContext(ctx, "sandbox_held_run_silent", "turn_id", run.TurnID, "launch_id", run.LaunchID,
			"agent", run.AgentHandle, "sandbox_id", run.SandboxID, "harness", run.Harness,
			"silent_seconds", silent.Seconds(),
			"detail", "the run is held open for work its agent left running, and "+detail+
				"; the run is ended and its turn resumed with what it did")
	}
	return marked
}

// hear keeps seen as what turnID's box was last heard to do.
func (w *Waiter) hear(turnID string, seen heardFrom) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.heard[turnID] = seen
}

// endedHeldSilent is what a run ended for its box's silence reports
// ([LaunchRecord.EndedHeldSilent]).
func endedHeldSilent(result Result, asked string) Result {
	return cutShort(result, "the engine ended the run because it was held open for work still running and its box "+
		"had stopped reporting; what it had done by then is collected", asked)
}

// endedHeldUnread is what a run ended for a silent box nobody could read reports
// ([LaunchRecord.EndedHeldUnread]).
func endedHeldUnread(result Result, asked string) Result {
	return cutShort(result, "the engine ended the run because it was held open for work still running and its box "+
		"had stopped reporting and could not be read to say why; what it had done by then is collected", asked)
}
