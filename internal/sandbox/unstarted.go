package sandbox

import (
	"context"
	"log/slog"

	"github.com/crewlet/crewlet/internal/executorkeep"
)

// A SESSION NO RUN CAN START IN, AND NO WORDS SAY SO. A harness that refuses a
// resume in words this build does not know ends a run with no model request
// and no known cause, and the conversation's every later turn would end the
// same way. So such runs are counted per session, over the turn's end
// ([executorkeep.Ending.Unstarted]): the second in a row sets the session ASIDE
// and has the round relaunched at once in a fresh one. Only a fresh run that
// reaches the model shows the session was at fault, and retires it; one that
// does not shows it was not, and the count starts again, the session kept: a
// wrong key or an unreachable model never costs a conversation.

// UnstartedMark is what a turn's jobs learned of a session they could not start
// in ([PendingRun.Unstarted]).
type UnstartedMark struct {
	executorkeep.Unstarted

	// Launch is the job whose collection wrote the mark, so one asked again
	// counts its run once.
	Launch string `json:"launch"`

	// Aside says no launch of the turn continues the session, which is not
	// retired: what the fresh run does decides.
	Aside bool `json:"aside,omitempty"`
}

// reached reports whether a run shows it reached its model.
func (r Result) reached() bool { return r.Success || r.Turns > 0 || r.OutputTokens > 0 }

// didNotStart reports whether a job FAILED having made no model request, for
// no cause its result names: one whose model was not reached, stopped, lost, parked on a question, killed for
// memory or ended on request says nothing of its session.
func didNotStart(run PendingRun, result Result) bool {
	return result.NoRequest && !result.ModelUnreached && !result.reached() && sessionSpent(run, result) == "" && !result.OutOfMemory &&
		result.JobEnd == "" && !result.Unbridged && !result.TurnCapExceeded &&
		run.Stop == nil && run.Lost == nil && !run.asked()
}

// unstartedBefore is the mark run's row holds of session, or the one its
// conversation left on the base the turn continued.
func (r PendingRun) unstartedBefore(session string) UnstartedMark {
	if m := r.Unstarted; m != nil && m.Session == session {
		return *m
	}
	mark := UnstartedMark{Unstarted: executorkeep.Unstarted{Session: session}}
	if r.Base != nil && r.Base.Session != nil && r.Base.Session.SessionID == session {
		mark.Times = r.Base.Session.Unstarted
	}
	return mark
}

// startMark is what a collected job says of a session: the mark its row takes,
// nil for no change, and the session it retires, "" for none. known is whether
// its ending names a cause of its own, which says nothing of the session.
func startMark(run PendingRun, result Result, known bool) (mark *UnstartedMark, retire string) {
	if m := run.Unstarted; m != nil && m.Launch == run.LaunchID {
		return nil, "" // this collection, asked again
	}
	failed := didNotStart(run, result) && !known
	if m := run.Unstarted; m != nil && m.Aside {
		// THE FRESH RUN, after two in the session set aside.
		next := UnstartedMark{Unstarted: executorkeep.Unstarted{Session: m.Session}, Launch: run.LaunchID}
		switch {
		case result.reached():
			return &next, m.Session
		case failed:
			return &next, ""
		}
		return nil, ""
	}
	session := run.SessionRan()
	if session == "" {
		session = run.SessionID // a harness that refused may never have dialled
	}
	if session == "" || !result.Continued || run.Launch.SessionStart == SessionStartFresh {
		return nil, ""
	}
	next := run.unstartedBefore(session)
	before := next.Times
	next.Launch = run.LaunchID
	switch {
	case failed:
		next.Times = min(before+1, executorkeep.UnstartedLimit)
		next.Aside = next.Times == executorkeep.UnstartedLimit
	case result.reached() && before > 0:
		next.Times = 0
	default:
		return nil, ""
	}
	return &next, ""
}

// markStart records on run's row what its job says of the session it could not,
// or could, start in ([startMark]), before the turn resumes, since its relaunch
// reads the row. It answers the row as it stands after.
func (c *Coordinator) markStart(ctx context.Context, run PendingRun, result Result) (PendingRun, error) {
	known := !result.Success && c.endingKnown != nil && c.endingKnown(ctx, run, runEnding(run, result))
	mark, retire := startMark(run, result, known)
	if mark == nil {
		return run, nil
	}
	if retire != "" {
		sessions := []string{retire}
		if err := c.pending.RetireSessions(ctx, run.TurnID, executorkeep.LossResumeUnstarted, sessions); err != nil {
			return run, err
		}
		run.SpentSessions = withSpent(run.SpentSessions, executorkeep.LossResumeUnstarted, sessions)
	}
	if err := c.pending.MarkUnstarted(ctx, run.TurnID, *mark); err != nil {
		return run, err
	}
	run.Unstarted = mark
	level := slog.LevelInfo
	if mark.Times > 0 {
		level = slog.LevelWarn
	}
	log.Log(ctx, level, "executor_session_start", "turn_id", run.TurnID, "agent", run.AgentHandle,
		"launch_id", run.LaunchID, "session", mark.Session, "unstarted_in_a_row", mark.Times,
		"set_aside", mark.Aside, "retired", retire != "")
	return run, nil
}

// passedOver is why no launch of the turn continues session, with its loss, ""
// where one may: a job spent it ([PendingRun.spentBy]), or it is set aside.
func (r PendingRun) passedOver(session string) (executorkeep.Loss, string) {
	if loss := r.spentBy(session); loss != "" {
		return loss, executorkeep.SpentWhy(session, r.TurnID, loss)
	}
	if m := r.Unstarted; m != nil && m.Aside && session != "" && m.Session == session {
		return executorkeep.LossResumeUnstarted, "session " + session + " is set aside: " +
			executorkeep.LossResumeUnstarted.Words() + ", so the round is tried in a fresh one, and the session " +
			"is retired only if that one reaches the model"
	}
	return "", ""
}

// endUnstarted is what the turn's end says of a session its jobs could not
// start in, nil where they learned nothing.
func (r PendingRun) endUnstarted() *executorkeep.Unstarted {
	if r.Unstarted == nil {
		return nil
	}
	said := r.Unstarted.Unstarted
	return &said
}
