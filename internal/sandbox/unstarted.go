package sandbox

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/crewlet/crewlet/internal/executorkeep"
)

// A SESSION NO RUN CAN START IN, AND NO WORDS SAY SO: a harness that refuses a
// resume in words this build does not know. Two questions, each its own answer.
// DOES A RUN COUNT AGAINST ITS SESSION? Only one that never began its turn
// ([Result.NotStarted]), on the turn's end ([executorkeep.Ending.Unstarted]): the
// second in a row sets the session ASIDE and relaunches the round in a fresh one,
// and so does one alone whose harness refused for what a person can undo
// ([Result.ResumeWithheld]), which the next run would only meet again.
// IS THE SESSION SET ASIDE RETIRED, and the fresh one kept in its place? Only if
// the fresh run's model ANSWERED ([Result.reached]); one that ends as the two did
// clears the session. A run between the two, its turn begun and no answer, does
// neither, so an outage or a wrong key never costs a conversation.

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

	// Entry is the providers.llm entry the run that set it aside ran under. Only
	// a fresh run on the same one says anything of the session: another's works,
	// or fails, for reasons of its own.
	Entry string `json:"entry,omitempty"`

	// Answered says a fresh run's model answered, so its session is kept, whichever
	// entry it ran under.
	Answered bool `json:"answered,omitempty"`
}

// reached reports whether a run shows its model ANSWERED it: it succeeded, wrote
// tokens, or its stream holds the model's words or a tool call, which is all most
// harnesses show of a run killed before its end. Never the requests it made
// ([Result.Turns]): one refused for its key or its plan is one.
func (r Result) reached() bool { return r.Success || r.wrote() || r.ModelAnswered }

// wrote reports whether the run's model wrote output, whatever was written beside it.
func (r Result) wrote() bool { return r.OutputTokens > r.OutputBeside }

// didNotStart reports whether a job FAILED before its turn began, for no cause
// its result names: one whose model was not reached, stopped, lost, parked on a
// question, killed for memory or ended on request says nothing of its session.
func didNotStart(run PendingRun, result Result) bool {
	return result.NotStarted && !result.ModelUnreached && !result.reached() &&
		sessionSpent(run, result) == "" && !result.OutOfMemory && result.JobEnd == "" &&
		!result.Unbridged && !result.TurnCapExceeded &&
		run.Stop == nil && run.Lost == nil && !run.askedItself()
}

// startedIn is the session the row's job ran in, or was to: a harness that
// refused may never have dialled ([PendingRun.SessionRan]).
func (r PendingRun) startedIn() string {
	if session := r.SessionRan(); session != "" {
		return session
	}
	return r.SessionID
}

// besideSetAside reports whether the row's job ran in another session than the
// one its turn set aside.
func (r PendingRun) besideSetAside() bool {
	return r.Unstarted != nil && r.Unstarted.Aside && r.startedIn() != r.Unstarted.Session
}

// keepsNothing reports whether nothing of the session a job ran in is kept: it
// holds its brief alone, and kept it would be the conversation's head, over the
// one that holds its work. Beside a session set aside only a run whose model
// answered is kept, WHATEVER ended it: a limit, a refused key or a kill decides
// nothing of the session set aside, which has to be there for the next turn.
func keepsNothing(run PendingRun, result Result) bool {
	if run.besideSetAside() {
		return !result.reached() && !run.Unstarted.Answered
	}
	return didNotStart(run, result) && !result.Continued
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
// its ending names a cause of its own, or its round called a tool: neither says
// anything of the session, and nor does a run whose harness was never asked for it
// ([Result.SessionUnasked]).
func startMark(run PendingRun, result Result, known bool) (mark *UnstartedMark, retire string) {
	if m := run.Unstarted; m != nil && m.Launch == run.LaunchID {
		return nil, "" // this collection, asked again
	}
	failed := didNotStart(run, result) && !known && !result.SessionUnasked
	if m := run.Unstarted; m != nil && m.Aside {
		// THE FRESH RUN, after two in the session set aside.
		next, same := *m, m.Entry == run.Launch.ProviderKey
		next.Launch, next.Answered = run.LaunchID, m.Answered || result.reached()
		switch {
		case result.reached() && same:
			next.Times, next.Aside = 0, false
			return &next, m.Session
		case result.reached():
			return &next, ""
		case failed && same && !m.Answered:
			next.Times, next.Aside = 0, false
			return &next, ""
		}
		return nil, ""
	}
	session := run.startedIn()
	if session == "" || !result.Continued || run.Launch.SessionStart == SessionStartFresh {
		return nil, ""
	}
	next := run.unstartedBefore(session)
	before := next.Times
	next.Launch = run.LaunchID
	switch {
	case failed:
		next.Times = min(before+1, executorkeep.UnstartedLimit)
		if result.ResumeWithheld {
			next.Times = executorkeep.UnstartedLimit
		}
		next.Aside, next.Entry = next.Times == executorkeep.UnstartedLimit, run.Launch.ProviderKey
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
	if !known && didNotStart(run, result) {
		// A ROUND THAT ACTED is never relaunched for this, or it acts twice: the
		// round's log says so where a stream this build cannot read did not.
		calls, err := c.pending.BridgeLog(ctx, run)
		if err != nil {
			return run, err
		}
		known = len(calls.Calls) > 0 || calls.Elided > 0
	}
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

// asksAnswer reports whether a read of the row's job outside its collection, a
// loss's, a stop's or a save's, has to say whether its model answered: beside a
// session set aside, where the answer decides whether its own is kept, and in one
// with runs counted against it, which the answer clears.
func (r PendingRun) asksAnswer() bool {
	if r.besideSetAside() {
		return !r.Unstarted.Answered
	}
	return r.unstartedBefore(r.startedIn()).Times > 0
}

// markAnswered is [Coordinator.markStart] for such a read. result is what the job
// shows so far, so one with no answer in it decides nothing.
func (c *Coordinator) markAnswered(ctx context.Context, run PendingRun, result Result) (PendingRun, error) {
	if !run.asksAnswer() || !result.reached() {
		return run, nil
	}
	return c.markStart(ctx, run, result)
}

// saveAnswered is row as a save of its job finds it, and [errNoAnswerYet] beside a
// session set aside, where NO SAVE IS TAKEN BEFORE THE MODEL HAS ANSWERED. It would
// take that session's place on the turn's row, whose first capture gives up the
// hold on the one the turn began on, and hold a brief alone. Any other error is an
// answer that could not be read or recorded: the next save asks again.
func (c *Coordinator) saveAnswered(ctx, phase context.Context, row PendingRun, box Sandbox, runner Runner) (PendingRun, error) {
	if !row.asksAnswer() {
		return row, nil
	}
	shown, err := runner.Collect(phase, box, row.Handle(), c.answerBudget)
	countWithheld(c.collectMeter, shown.Withheld)
	if err == nil {
		row, err = c.markAnswered(ctx, row, shown)
	}
	switch {
	case !row.besideSetAside() || row.Unstarted.Answered:
		return row, nil
	case err != nil:
		return row, fmt.Errorf("sandbox: whether the fresh run's model has answered could not be read or recorded, "+
			"and until it is no save of the run is taken: %w", err)
	}
	return row, errNoAnswerYet
}

// errNoAnswerYet is a save of a fresh run no model has answered.
var errNoAnswerYet = errors.New("sandbox: no model has answered the fresh run yet, and until one does the " +
	"session set aside for it is the one kept")

// passedOver is why no launch of the turn continues session, with its loss, ""
// where one may: a job spent it ([PendingRun.spentBy]), or it is set aside.
func (r PendingRun) passedOver(session string) (executorkeep.Loss, string) {
	if loss := r.spentBy(session); loss != "" {
		return loss, executorkeep.SpentWhy(session, r.TurnID, loss)
	}
	if m := r.Unstarted; m != nil && m.Aside && session != "" && m.Session == session {
		return executorkeep.LossResumeUnstarted, "session " + session + " is set aside: " +
			executorkeep.LossResumeUnstarted.Words() + ", so the round is tried in a fresh one, and the session " +
			"is retired only if that one's model answers"
	}
	return "", ""
}

// endUnstarted is what the turn's end says of a session its jobs could not
// start in. Where they learned nothing it is the count the turn began on, said
// again: the end absorbs the one that said it. Nil where there was none. A turn
// the retention duty ends as lost has no row to say it, so its count starts
// again: one more failed turn, never a conversation.
func (r PendingRun) endUnstarted() *executorkeep.Unstarted {
	if r.Unstarted != nil {
		said := r.Unstarted.Unstarted
		return &said
	}
	if r.Base == nil || r.Base.Session == nil || r.Base.Session.Unstarted <= 0 {
		return nil
	}
	return &executorkeep.Unstarted{Session: r.Base.Session.SessionID,
		Times: min(r.Base.Session.Unstarted, executorkeep.UnstartedLimit)}
}
