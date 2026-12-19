package sandbox

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
)

// # A held run whose box has gone silent, or is never heard
//
// A box that asked reports within every wait it is given until it is told to
// end. One that stopped can ask its agent nothing, so no check would end its run.
// The launching node's poll times it in its own memory, so a restarted engine
// never reads its own absence as the box's. Past [Manager.HostGrace], and three
// reports at least, it asks the box when it last TRIED ([HoldAsker.HoldTries]).
// One whose last try is as old is ended, and so is one that cannot say, after as
// long again. One that goes on trying is ended once no report has LANDED for a
// whole check interval: a check nobody answered. A try the engine turned away (its
// seat moving, its store not answering) starts that over, [heldTurnedAway] times.

// HoldBeat is the longest a box holding a run goes without a word: often enough
// that one that stopped is missed within minutes, at one write of the run's row
// each.
const HoldBeat = 5 * time.Minute

// heldMissed is the fewest reports a box misses before it counts as silent,
// whatever a company sets its host's grace to: one or two are a slow store or a
// bridge on its way to another node.
const heldMissed = 3

// heldTurnedAway is how many check intervals in a row the engine may turn a held
// run's reports away before the run ends as [HeldUnchecked]: its state and not the
// run's, so the run outlasts a seat's move or an upgrade, but nobody has asked its
// agent since either. From the first it is alarmed ([Waiter.HoldsTurnedAway]).
const heldTurnedAway = 3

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
	// HeldUnchecked: its box tried, and for a whole check interval no report
	// landed and the engine turned none away, so its agent was not asked again.
	HeldUnchecked HeldEnd = "unchecked"
	// HeldAsked: its agent asked a person what is put to them only once the run
	// ends (a held call, or a question no landed report put while it held), and
	// its box tried to report at rest since: the run parks on its question
	// though no report landed ([PendingStore.MarkEndedAsked]).
	HeldAsked HeldEnd = "asked"
)

// Valid reports whether e is a reason this build records.
func (e HeldEnd) Valid() bool {
	return e == HeldSilent || e == HeldUnread || e == HeldUnchecked || e == HeldAsked
}

// heardFrom is what the poll has timed of a held job's box.
type heardFrom struct {
	launch string
	// heard is the report the record last held, zero for a box none of whose
	// reports has landed, and landed when the poll first read it, or first found
	// such a box trying; zero until it has. away is when the engine last turned
	// one away, and seat and missed the run's and whether a whole check interval
	// passed with it turning them away.
	heard        coord.Stored[coord.InRuns]
	landed, away time.Time
	seat         string
	missed       bool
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
	if w.endedForQuestion(ctx, run, box, asker) {
		return true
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
	why, answered := w.heldEnd(ctx, run, box, asker, seen, max(grace, heldMissed*HoldBeat))
	if why == "" {
		return false
	}
	row, cancel := w.rowContext(ctx)
	defer cancel()
	marked, err := w.pending.MarkEndedHeld(row, run.TurnID, run.LaunchID, why, answered)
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
			"reason", string(why), "answered", answered, "unheard_seconds", now.Sub(seen.landed).Seconds(),
			"detail", why.said()+"; the run is ended and its turn resumed with what it did")
	}
	return marked
}

// endedForQuestion ends run's job once its box has tried to report at rest since
// its agent asked, whether or not the report landed, where only the run's end
// puts the question: a report the engine turned away would hold it. A question
// put while the run held waits for its answer as the run goes on, and the hold
// parks the run once nothing runs (ADR-0213). The store judges the order on its
// own clock ([PendingStore.MarkEndedAsked]).
func (w *Waiter) endedForQuestion(ctx context.Context, run PendingRun, box Sandbox, asker HoldAsker) bool {
	hold := run.JobHold()
	if asker == nil || !hold.Asked() || hold.Put || run.EngineAnswers() || hold.AskedAt.IsZero() || hold.Ended != "" {
		return false
	}
	read := time.Now()
	tries, err := asker.HoldTries(ctx, box, run.Handle())
	if err != nil || tries.Rested == nil {
		return false
	}
	row, cancel := w.rowContext(ctx)
	defer cancel()
	marked, err := w.pending.MarkEndedAsked(row, run.TurnID, run.LaunchID, max(*tries.Rested, 0), read)
	if err != nil {
		log.WarnContext(ctx, "sandbox_held_run_end_unrecorded", "turn_id", run.TurnID, "launch_id", run.LaunchID,
			"reason", string(HeldAsked), "error", err.Error(),
			"detail", "a run held open asked a person and its box has rested since, and its record could not say "+
				"it is over; the next poll asks again")
		return false
	}
	if marked {
		log.InfoContext(ctx, "sandbox_held_run_ended", "turn_id", run.TurnID, "launch_id", run.LaunchID,
			"agent", run.AgentHandle, "sandbox_id", run.SandboxID, "harness", run.Harness, "reason", string(HeldAsked),
			"detail", HeldAsked.said()+"; the run is ended and parks on its question")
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
		seen = heardFrom{launch: run.LaunchID, seat: run.AgentHandle, heard: hold.HeardAt, tried: now}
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
	if tries, err := asker.HoldTries(ctx, box, run.Handle()); err == nil && tries.Last != nil {
		seen.landed, seen.tried = now, now.Add(-max(*tries.Last, 0))
	}
	w.hear(run.TurnID, seen)
}

// heldEnd is why run's hold is over, or empty for one that goes on, and for
// [HeldUnchecked] what the engine last answered its box: bound is how long the box
// may be silent.
func (w *Waiter) heldEnd(ctx context.Context, run PendingRun, box Sandbox, asker HoldAsker, seen heardFrom,
	bound time.Duration) (HeldEnd, int) {

	now := w.now()
	var interval time.Duration // zero where none is checked
	if w.holdCheck != nil {
		interval = max(w.holdCheck(run.AgentHandle), bound)
	}
	unchecked := func() bool {
		since := seen.landed
		if seen.away.After(since) {
			since = seen.away
		}
		return interval > 0 && (now.Sub(since) >= interval || now.Sub(seen.landed) >= heldTurnedAway*interval)
	}
	missed := interval > 0 && now.Sub(seen.landed) >= interval
	if now.Sub(seen.tried) < bound && !unchecked() && missed == seen.missed {
		return "", 0
	}
	if asker == nil {
		return HeldSilent, 0
	}
	tries, err := asker.HoldTries(ctx, box, run.Handle())
	switch {
	case err == nil && (tries.Last == nil || *tries.Last >= bound):
		return HeldSilent, 0
	case err == nil:
		seen.tried, seen.unread = now.Add(-max(*tries.Last, 0)), time.Time{}
		if tries.TurnedAway != nil {
			seen.away = now.Add(-max(*tries.TurnedAway, 0))
		}
		if unchecked() {
			if tries.Answered < 100 || tries.Answered > 599 {
				tries.Answered = 0 // the box's own word, and no status
			}
			return HeldUnchecked, tries.Answered
		}
		seen.missed = missed
	case seen.unread.IsZero():
		seen.unread = now
		log.WarnContext(ctx, "sandbox_held_box_unread", "turn_id", run.TurnID, "launch_id", run.LaunchID,
			"sandbox_id", run.SandboxID, "error", err.Error(),
			"detail", "no report of a run held open has landed for its bound, and its box could not say when it "+
				"last tried to make one; every poll asks again, and the run is ended once it has not answered "+
				"for as long again")
	case now.Sub(seen.unread) >= bound:
		return HeldUnread, 0
	default:
		return "", 0
	}
	w.hear(run.TurnID, seen)
	return "", 0
}

// HoldsTurnedAway is the runs held open whose reports the engine has turned away
// for a whole check interval: how many, and of the one longest without a report
// landed, its seat and since when. Zero where there is none.
type HoldsTurnedAway struct {
	Runs  int
	Seat  string
	Since time.Time
}

// HoldsTurnedAway is this node's, off what its poll has timed.
func (w *Waiter) HoldsTurnedAway() HoldsTurnedAway {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out HoldsTurnedAway
	for _, seen := range w.heard {
		if !seen.missed {
			continue
		}
		out.Runs++
		if out.Since.IsZero() || seen.landed.Before(out.Since) {
			out.Seat, out.Since = seen.seat, seen.landed
		}
	}
	return out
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
	case HeldSilent:
		return "the run was held open for work still running, and its box had stopped reporting"
	case HeldUnread:
		return "the run was held open for work still running, and its box had stopped reporting and could not be read to say why"
	case HeldUnchecked:
		return "the run was held open for work still running, and no report of its box had reached the engine for a whole " +
			"check interval, so its agent could not be asked again"
	case HeldAsked:
		return "the run was held open for work still running, and its agent asked a person what is put to them once it ends"
	}
	// A later build's reason, which this one cannot say.
	return "the run was held open for work still running, and the node that launched it could not go on holding it"
}

// endedHeld is what a run the launching node ended while it was held reports
// ([LaunchRecord.EndedHeld]).
func endedHeld(result Result, job LaunchRecord, asked string) Result {
	answered := ""
	if code := job.EndedHeldAnswer; code != 0 {
		answered = strings.TrimSuffix(fmt.Sprintf(" (the engine last answered one with HTTP %d %s", code, http.StatusText(code)), " ") + ")"
	}
	return cutShort(result, "the engine ended the run because "+job.EndedHeld.said()+answered+"; what it had done by then is collected", asked)
}
