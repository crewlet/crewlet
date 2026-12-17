package sandbox

import (
	"context"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
)

// # A held run whose box has gone silent
//
// A box that has asked what to do reports again within the wait it is given, and
// goes on reporting while its agent has a turn ([HoldReport.Working]), until it is
// told to end. One that has stopped can ask its agent nothing and would be told
// nothing, so no check would ever end its run. The launching node's poll times
// the silence, in its own memory, from when it first read the report the record
// still holds: a restarted node times it anew, so an engine that was itself away
// is never read as the box's silence. Past [Manager.HostGrace], the bound on
// every other silence of a run's host, and three reports missed at least, the
// job is ended as a passed deadline is.

// HoldBeat is the longest a box holding a run goes without a word: often enough
// that one that stopped is missed within minutes, at one write of the run's row
// each.
const HoldBeat = 5 * time.Minute

// heldMissed is the fewest reports a box misses before it counts as silent,
// whatever a company sets its host's grace to: one or two are a slow store or a
// bridge on its way to another node.
const heldMissed = 3

// heardFrom is the job of a turn held, the report its record last held, and when
// the poll first read it.
type heardFrom struct {
	launch string
	heard  coord.Stored[coord.InRuns]
	since  time.Time
}

// heldSilent reports whether run's box, once it has asked, has said nothing for grace,
// or for [heldMissed] reports where that is longer, and the run is recorded as ended for it ([PendingStore.MarkEndedHeldSilent]).
// A record that fails is made again by the next poll.
func (w *Waiter) heldSilent(ctx context.Context, run PendingRun, grace time.Duration) bool {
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
	silent := now.Sub(seen.since)
	if silent < max(grace, heldMissed*HoldBeat) {
		return false
	}
	row, cancel := w.rowContext(ctx)
	defer cancel()
	marked, err := w.pending.MarkEndedHeldSilent(row, run.TurnID, run.LaunchID)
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
			"detail", "the run is held open for work its agent left running, and its box has stopped reporting; "+
				"the run is ended and its turn resumed with what it did")
	}
	return marked
}

// endedHeldSilent is what a run ended for its box's silence reports
// ([LaunchRecord.EndedHeldSilent]).
func endedHeldSilent(result Result, asked string) Result {
	return cutShort(result, "the engine ended the run because it was held open for work still running and its box "+
		"had stopped reporting; what it had done by then is collected", asked)
}
