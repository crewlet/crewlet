package sandbox

import (
	"cmp"
	"context"
	"time"
)

// # A script that outlives its harness
//
// A harness works as long as its task takes, so nothing times it. Its script's
// way out has an expected length, [JobEndWait], but may also make calls an end
// request skips (OpenCode's context pages), each bounded but not their sum. So
// the launching node's poll times a job from when it first answers [JobClosing],
// in its own memory (a restarted node times it anew): past JobEndWait it asks
// the script to end, and past JobEndWait more, or at once where it cannot be
// asked, it ends the job as a passed deadline does: recorded, announced, then
// killed and failed by its collection, unless the script finished first. Left
// running, it would hold the run, seat and box until a person stopped it. See
// docs/concepts/code-sandbox.md, "What ends a run".

// closingSince is the job of a turn the poll found closing, when first, and
// when its script was asked to end (zero before), its passes' end included
// ([Waiter.askPassesEnd]).
type closingSince struct {
	launch       string
	since, asked time.Time
}

// beingEnded reports whether the launching node recorded that it is ending the
// job, whose collection then ends it before it reads it.
func (l LaunchRecord) beingEnded() bool {
	return l.EndedAtTurnCap || l.EndedPastHarness || l.EndedHeld != ""
}

// beingEnded is [LaunchRecord.beingEnded], or the job was lost: what a lost one
// still does counts for nothing, as its round is carried on.
func (r PendingRun) beingEnded() bool { return r.Launch.beingEnded() || r.Lost != nil }

// endedToAsk reports whether the launching node ended the job for the person it
// asked ([HeldAsked]): its question is kept, so it parks on it.
func (l LaunchRecord) endedToAsk() bool { return l.EndedHeld == HeldAsked }

// engineEnd is why the engine ended a collected job, as its collection reads
// it, in the order the reasons are judged ([Coordinator.collect]).
type engineEnd string

const (
	// endNone is a job the engine did not end.
	endNone engineEnd = ""
	// endTurnCap is a job its stream took past its turn cap ([endedAtTurnCap]).
	endTurnCap engineEnd = "turn_cap"
	// endHeld is a held job the launching node ended ([endedHeld]).
	endHeld engineEnd = "held"
	// endPastHarness is a script still running past its harness ([endedPastHarness]).
	endPastHarness engineEnd = "past_harness"
	// endUnexplained is an end no record this node read explains ([endedByEngine]).
	endUnexplained engineEnd = "unexplained"
	// endDeadline is a job its turn's wall-clock cap ended ([endedAtDeadline]).
	endDeadline engineEnd = "deadline"
)

// engineEndOf is why the engine ended run's job, read with result, if ended:
// the deadline only where the read judged it so ([Result.EndedAtDeadline]),
// recorded or passed, so a turn that has one and was ended for a reason this
// build does not know is no deadline's.
func engineEndOf(run PendingRun, result Result, ended bool) engineEnd {
	l := run.Launch
	switch {
	case !ended:
		return endNone
	case l.EndedAtTurnCap:
		return endTurnCap
	case l.EndedHeld != "":
		return endHeld
	case l.EndedPastHarness || result.AskedPastHarness:
		return endPastHarness
	case l.EndedAtDeadline || result.EndedAtDeadline:
		return endDeadline
	default:
		return endUnexplained
	}
}

// spendsTurn reports whether the end spent what the run's turn may do, its cap
// or its deadline: no resume could act on a person's answer, so a question put
// to one is withdrawn rather than parked on (ADR-0213).
func (e engineEnd) spendsTurn() bool { return e == endTurnCap || e == endDeadline }

// keepsQuestion reports whether run's job, ended by the engine (end), parks on
// its question: one it ended to ask, or one put to a person while held (claimed,
// so its announcement may be out), at every end but one that spent the turn.
// Never one a collection withdrew ([RunHold.Withdrawn]), however a retry reads
// the end. Any other question parks nothing ([Coordinator.withdrawAsked]); a put
// one is said withdrawn in the run's report ([askedSaid]) and to the person.
func keepsQuestion(run PendingRun, end engineEnd) bool {
	h := run.JobHold()
	return h.Withdrawn == "" && (run.Launch.endedToAsk() || h.putClaimed() && !end.spendsTurn())
}

// askedSaid is the question run's report names as asked when the engine ended
// it (end, [cutShort]), the row's or the one a collection withdrew, saying a
// question put to a person is withdrawn.
func askedSaid(run PendingRun, end engineEnd) string {
	h := run.JobHold()
	asked := cmp.Or(run.Question, h.Withdrawn)
	if asked == "" || !h.putClaimed() || keepsQuestion(run, end) {
		return asked
	}
	return asked + " (put to a person while the run was held, and withdrawn as it ended)"
}

// closing is the poll's answer for run's job in box, found closing: running
// until [JobEndWait] has passed since this waiter first found it so, then
// asked to end through runner, and running until JobEndWait more has passed,
// then recorded as ended for it ([PendingStore.MarkEndedPastHarness]) and
// done. A script that cannot be asked is ended at once. An ask or a record
// that fails is made again by the next poll; a row that moved on is left to
// whatever moved it.
func (w *Waiter) closing(ctx context.Context, run PendingRun, box Sandbox, runner Runner) pollState {
	w.mu.Lock()
	seen := w.closings[run.TurnID]
	if seen.launch != run.LaunchID {
		seen = closingSince{launch: run.LaunchID, since: w.now()}
		w.closings[run.TurnID] = seen
	}
	w.mu.Unlock()
	now := w.now()
	switch {
	case now.Sub(seen.since) < JobEndWait:
		return pollRunning
	case seen.asked.IsZero():
		switch heard, err := w.askClosing(ctx, run, box, runner); {
		case err != nil:
			log.WarnContext(ctx, "sandbox_closing_end_unasked", "turn_id", run.TurnID, "launch_id", run.LaunchID,
				"error", err.Error(), "detail", "the run's script is still running past its bound after its "+
					"harness, and could not be asked to end; the next poll asks again")
			return pollRunning
		case heard:
			w.mu.Lock()
			if cur := w.closings[run.TurnID]; cur.launch == run.LaunchID {
				cur.asked = now
				w.closings[run.TurnID] = cur
			}
			w.mu.Unlock()
			log.InfoContext(ctx, "sandbox_closing_asked_to_end", "turn_id", run.TurnID,
				"launch_id", run.LaunchID, "sandbox_id", run.SandboxID, "harness", run.Harness,
				"detail", "the run's harness is over and its script still running past its bound; it is "+
					"asked to end, which leaves it only its end path")
			return pollRunning
		}
	case now.Sub(seen.asked) < JobEndWait:
		return pollRunning
	}
	row, cancel := w.rowContext(ctx)
	marked, err := w.pending.MarkEndedPastHarness(row, run.TurnID, run.LaunchID)
	cancel()
	if err != nil {
		log.WarnContext(ctx, "sandbox_closing_end_unrecorded", "turn_id", run.TurnID,
			"launch_id", run.LaunchID, "error", err.Error(),
			"detail", "the run's script outlived its harness past its bound, and its record could not say so; "+
				"the next poll asks again before its job is ended")
		return pollRunning
	}
	if !marked {
		return pollUnsaid
	}
	log.WarnContext(ctx, "sandbox_run_past_harness", "turn_id", run.TurnID, "launch_id", run.LaunchID,
		"agent", run.AgentHandle, "sandbox_id", run.SandboxID, "harness", run.Harness,
		"waited_seconds", now.Sub(seen.since).Seconds(), "asked", !seen.asked.IsZero(),
		"detail", "the run's harness is over and its script is still running past its bound; the run is "+
			"ended and its turn resumed with what it did")
	return pollDone
}

// askClosing asks the script of run's job to end, reporting whether it heard:
// false, with no error, where it cannot be asked (a runner with no end
// protocol, a script that records none, a pid that is no longer the job's).
func (w *Waiter) askClosing(ctx context.Context, run PendingRun, box Sandbox, runner Runner) (bool, error) {
	ender, ok := runner.(JobEnder)
	if !ok {
		return false, nil
	}
	ask, err := ender.AskEnd(ctx, box, run.Handle())
	return err == nil && ask == EndAsked, err
}

// notClosing forgets that run's job was found closing: its script launched its
// harness again.
func (w *Waiter) notClosing(run PendingRun) {
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.closings, run.TurnID)
}

// finishedItself reports whether a job whose end past its harness, or for its
// box's silence, was recorded finished before its collection could end it, so that its result is its own:
// its wrapper recorded its exit, this read never saw it working, and no request
// cut it off. The wrapper's record, and not a job found over, since one an
// earlier read killed and did not collect is over too.
func (l LaunchRecord) finishedItself(result Result, working bool) bool {
	return (l.EndedPastHarness || l.EndedHeld != "") && !working && result.ScriptFinished && result.JobEnd == ""
}

// endedPastHarness is what a run whose script outlived its harness reports
// ([LaunchRecord.EndedPastHarness], [Result.AskedPastHarness]): cut off
// ([cutShort]), since what the script had left to do (its spend read, its session
// packed) may not have been done. It names no figure and no request: a script
// that cannot be asked is ended at its first bound.
func endedPastHarness(result Result, asked string) Result {
	return cutShort(result, "the engine ended the run because its script was still running past its bound after "+
		"its harness had finished; what it had done by then is collected", asked)
}

// endedByEngine is what a run ended for a reason this build does not know
// reports: no cap is named, since none is known to have ended it. Reached only
// where the box's host says it ended the job and the row says why in a key this
// build does not read: a newer build's reason. Never a cap or held end recorded
// after the row was read, since the claim moved the run off running, which
// those marks need ([CoordStore.markBeingEnded]). Nor a person's stop: one
// decided before the claim reads the box for its spend and never collects it
// ([BoxReadStop]), and one decided while the claim holds the job rides that
// collection as no end of the engine's ([endNone]). An engine-side end, so a
// question put to a person is kept, as a silent box keeps it.
func endedByEngine(result Result, asked string) Result {
	return cutShort(result, "the engine ended the run before it finished; what it had done by then is collected",
		asked)
}
