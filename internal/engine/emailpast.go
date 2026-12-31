package engine

import (
	"context"
	"errors"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// WHAT AN AGENT'S PAST HOLDS OF ITS EMAILS (internal/executorkeep's EmailHeld): each run says it on its
// row, and one decision says which of it a turn sees ([builtin.EmailSightOf]).

// emailRights is what that decision is made of on this node.
func (e *Engine) emailRights() builtin.EmailRights {
	return builtin.EmailRights{Requesters: turnRequesters{engine: e}, Chart: ChartAuthorityOf(e), Clock: e.FleetTime(), Said: e.saidSince}
}

// emailPast is what the tools ask about their agent's past.
func (e *Engine) emailPast() builtin.EmailPast {
	return builtin.EmailPast{EmailRights: e.emailRights(), Holds: e.holdEmails, Words: e.holdWords}
}

// emailSight is which of its agent's emails turn sees, for what the engine tells a turn of its agent's
// past unasked, or hands its harness. WHERE THAT CAN'T BE TOLD IT SEES NONE, said in the log: there is
// nobody here to be told to try again.
func (e *Engine) emailSight(ctx context.Context, turn *turnctx.Turn) executorkeep.EmailSight {
	sight, err := builtin.EmailSightOf(ctx, turn, e.emailRights())
	if err != nil {
		log.WarnContext(ctx, "agent_past_emails_undecided", "turn_id", turn.RunID, "seat", turn.Handle(),
			"error", err.Error(), "detail", "whether whoever this turn works for may see its agent's emails can't be told now, "+
				"so it is told of no earlier turn that holds one")
		return executorkeep.EmailSight{Scope: executorkeep.EmailsNone, Turn: turn.RunID}
	}
	return sight
}

// goesOnWithRun is [Engine.goesOnWith] for run's turn, off its row, as its first launch read its conversation: one that
// a meet started in another than its own is held to the words of its work for as long as it goes on.
func (e *Engine) goesOnWithRun(ctx context.Context, run sandbox.PendingRun) executordomain.HeadSight {
	seen := headSight(e.emailSight(ctx, e.turnOfRow(run)), run)
	if run.Base != nil && run.Base.Elsewhere {
		seen = goesOnElsewhere(seen, run)
	}
	return seen
}

// turnOfRow is run's turn off its row, as far as the decision who sees its agent's emails reads it.
func (e *Engine) turnOfRow(run sandbox.PendingRun) *turnctx.Turn {
	turn := &turnctx.Turn{RunID: run.TurnID, ConversationKey: run.ConversationKey, Requester: run.Requester,
		RequesterLogin: run.RequesterLogin, RequesterApps: run.RequesterApps, WorkingFor: run.WorkingFor}
	if company := e.Company(); company != nil && company.Org != nil {
		turn.Org, turn.Seat = company.Org, company.Org.AgentSeatByHandle(run.AgentHandle)
	}
	if run.CeilingKind == authz.CeilingStranger { // who sent its wake is on no row, but that nobody knows them is
		turn.Senders = []types.CanonicalIdentity{{}}
	}
	return turn
}

// goesOnWith is which turns of its conversation turn goes on with, and is told of.
func (e *Engine) goesOnWith(ctx context.Context, turn *turnctx.Turn) executordomain.HeadSight {
	return headSight(e.emailSight(ctx, turn), asRun(turn, turn.Handle()))
}

// headSight is what a turn goes on with that sees emails and works for whom run does. WHERE AN OUTSIDER'S WORDS CAME
// WITH ITS WORK it sees their conversation at most, so not what its agent wrote to somebody else for the same either.
func headSight(emails executorkeep.EmailSight, run sandbox.PendingRun) executordomain.HeadSight {
	out := executordomain.HeadSight{Emails: emails}
	if _, worked := sandbox.WorkedOn(run); worked != nil && worked.Name != "" && worked.WordsOf == "" {
		out.WorksFor = executorkeep.WorkedFor{Kind: worked.Kind, Name: worked.Name}
	}
	return out
}

// goesOnElsewhere is seen for a turn that a meet starts for run's work in another conversation than its own: only from
// work that came with the same words from outside the company ([executordomain.HeadSight.CameWith]).
func goesOnElsewhere(seen executordomain.HeadSight, run sandbox.PendingRun) executordomain.HeadSight {
	// One past what an end records goes on from nothing, as an outsider's of no thread does.
	seen.CameWith = executorkeep.WorkedFor{Kind: executorkeep.WorkedForOutsider}
	if _, worked := sandbox.WorkedOn(run); worked != nil {
		seen.CameWith = executorkeep.WorkedFor{Kind: worked.Kind, WordsOf: worked.WordsOf}
	}
	return seen
}

// holdEmails says on run's row that it holds held too ([builtin.EmailPast.Holds]).
func (e *Engine) holdEmails(ctx context.Context, run string, held executorkeep.EmailHeld) (executorkeep.EmailHeld, error) {
	rt := e.sandbox.Load()
	if rt == nil || rt.pending == nil {
		return executorkeep.EmailNone, errNoRunRows
	}
	return rt.pending.HoldEmails(ctx, run, held)
}

// holdWords says on run's row that the words of the outsider that of names came with its work
// ([builtin.EmailPast.Words]).
func (e *Engine) holdWords(ctx context.Context, run, of string) error {
	rt := e.sandbox.Load()
	if rt == nil || rt.pending == nil {
		return errNoRunRows
	}
	return rt.pending.HoldWords(ctx, run, of)
}

// toolEvents is the queue as a turn's tools publish their own events on it.
type toolEvents struct{ *Engine }

func (t toolEvents) Publish(ctx context.Context, topic string, ev *events.Event) error {
	return t.backends.Queue.Publish(ctx, topic, ev)
}

// EmailsHeld is what turn's run holds of its agent's emails, off its row. WHERE THE ROW CAN'T BE READ IT
// HOLDS SOME: its event then has no words for whoever may not read them, which costs less than what an
// agent looked up of an email shown to everybody.
func (t toolEvents) EmailsHeld(ctx context.Context, turn *turnctx.Turn) executorkeep.EmailHeld {
	held, err := t.holdEmails(ctx, turn.RunID, executorkeep.EmailNone)
	if err != nil && !errors.Is(err, errNoRunRows) {
		held = executorkeep.EmailOfMany
	}
	return executorkeep.EmailOf(turn.ConversationKey).With(held)
}

// errNoRunRows is a node that keeps no runs, and so has none to say anything of.
var errNoRunRows = errors.New("engine: this node keeps no record of runs, so none can say what it has of emails")

// emailsWoken is what a turn that evs start holds of its agent's emails before it has read any: those of its
// conversation, and what evs bring. For a record of the turn that is written where nobody has its run's row.
func emailsWoken(evs []*events.Event) executorkeep.EmailHeld {
	return executorkeep.EmailOf(conversationIdentityOf(evs)).With(emailsBrought(evs))
}

// emailsBrought is what a turn holds of its agent's emails by the wakes that started it, beyond the
// conversation that its key names. WHAT A SITE SENT IS TOLD APART: it is for no other turn at all. And a
// follow-up brings what the turn that planned it held, whose words its task has.
func emailsBrought(evs []*events.Event) executorkeep.EmailHeld {
	var held executorkeep.EmailHeld
	for _, ev := range evs {
		if about, ok := emailOf(ev); ok && about.Who == email.WhoSite {
			held = held.With(executorkeep.EmailOfSite)
		}
		if fire, ok := events.DataAs[*types.TaskAssigned](ev); ok && fire != nil && fire.FollowUp != nil {
			held = held.With(fire.FollowUp.Emails)
		}
	}
	return held
}
