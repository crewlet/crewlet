package builtin

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/tools"
)

// EmailRights is what the decision who sees an agent's emails is made of ([EmailSightOf]).
type EmailRights struct {
	Requesters Requesters
	Chart      authz.Chart
	Clock      fleettime.Clock
	// Said is what was written to the turn's run since that began.
	Said SaidSince
}

// EmailSightOf is THE DECISION which of its agent's emails a turn sees: in the book (emaillist.go), and in the
// agent's past, which holds them word for word, by every way there. All of them in the agent's own work and a
// schedule's, and in work for a person who may read this agent's email themselves ([authz.ActionEmailRead]). WORK
// THAT AN EMAIL STARTED SEES ITS OWN CONVERSATION AND NO OTHER ONE, and an outsider's never does: what somebody else
// wrote is not theirs to hear of. NOR DOES WORK THAT CAME WITH THEIR WORDS ([SaidSince.free]), since what it finds
// stands where theirs came from. None for anybody else. An error is that it can't be told, and never one of these.
//
// NOT WHETHER THE COMPANY HAS EMAIL: the past holds what was read while it had.
//
// BY WHOM TURN WORKS FOR ITSELF ([composeCeiling]), whoever's call the engine decides it in: a colleague's
// call into a meet asks it for a turn of the agent that they call.
func EmailSightOf(ctx context.Context, turn *turnctx.Turn, r EmailRights) (executorkeep.EmailSight, error) {
	sight, _, err := r.sight(ctx, turn, composeCeiling)
	return sight, err
}

// sight is [EmailSightOf] with why there is less than all, as the agent is told it, by the ceiling that of
// answers for turn: [ceilingOf] for a call of turn's own, whose decisions all read one.
func (r EmailRights) sight(ctx context.Context, turn *turnctx.Turn, of func(context.Context, *turnctx.Turn, string,
	Requesters) (authz.Ceiling, error)) (_ executorkeep.EmailSight, why string, err error) {

	seat, err := turn.RequireSeat()
	if err != nil {
		return executorkeep.EmailSight{}, "", err
	}
	sees := executorkeep.EmailSight{Scope: executorkeep.EmailsNone, Turn: turn.RunID}
	if thread, _, isMail := mailThread(turn); isMail {
		sees.Scope, sees.Conversation = executorkeep.EmailsOfThread, types.EmailConversation(thread)
		return sees, "an email started this work, and in it you see that conversation and no other one.", nil
	}
	ceiling, err := of(ctx, turn, seat.Handle(), r.Requesters)
	switch {
	case err != nil:
		return executorkeep.EmailSight{}, "", err
	case types.InEmail(turn.ConversationKey), ceiling.Kind != authz.CeilingNone && ceiling.Kind != authz.CeilingRequester:
		return sees, "somebody the company doesn't know started this turn.", nil
	case ceiling.Kind == authz.CeilingRequester:
		if r.Chart == nil {
			return executorkeep.EmailSight{}, "", errNoChart
		}
		theirs := authz.Decide(ctx, ceiling.Principal, authz.ActionEmailRead,
			authz.Object{Kind: authz.KindPerson, ID: seat.Handle(), Owner: seat.Handle()}, r.Chart, r.Clock)
		switch {
		case theirs.Unknown():
			return executorkeep.EmailSight{}, "", theirs.Err
		case !theirs.Allowed:
			return sees, "only the people who lead you may read your email, and this turn works for somebody else.", nil
		}
	}
	free, err := r.Said.free(ctx, turn, ceiling)
	switch {
	case err != nil:
		return executorkeep.EmailSight{}, "", err
	case free:
		sees.Scope = executorkeep.EmailsAll
		return sees, "", nil
	case ceiling.WordsOf == types.WordsUntold:
		return sees, "it can't be told whether the words of somebody outside the company are in this work, and with those in it " +
			"you see no email. " + aPersonOpens, nil
	}
	sees.Scope, sees.Conversation = executorkeep.EmailsOfThread, ceiling.WordsOf
	return sees, "the words of somebody outside the company are in this work, and in it you see their conversation and no other " +
		"one. " + aPersonOpens, nil
}

// aPersonOpens ends why work with an outsider's words sees less of the agent's emails with what helps.
const aPersonOpens = "If you need another one, ask one of the company's people: once they have written to you here, you see all."

// errNoChart is the decision asked of a surface that was wired with no chart.
var errNoChart = errors.New("builtin: this surface knows no chart to decide by who reads an agent's email")

// EmailPast is what a tool that reads or writes an agent's past does about the emails in it: it asks
// whose turn sees which, and says on the run's own row what that holds of them now.
type EmailPast struct {
	EmailRights

	// Holds says on run's row that it holds held too, and answers all that it holds then
	// ([executorkeep.EmailHeld]). BEFORE A TOOL HANDS ANY OUT: the kept session of a run that has them
	// and doesn't say so would show them to everybody ([sandbox.PendingStore.HoldEmails]).
	Holds func(ctx context.Context, run string, held executorkeep.EmailHeld) (executorkeep.EmailHeld, error)
	// Words says on run's row that the words of the outsider that of names came with its work, just as
	// early: whatever the run hands on goes by that row ([sandbox.PendingStore.HoldWords]).
	Words func(ctx context.Context, run, of string) error
}

// sees is which of its agent's emails the turn sees in what tool shows of its past, or why tool shows nothing.
func (p EmailPast) sees(ctx context.Context, turn *turnctx.Turn, tool string) (executorkeep.EmailSight, *tools.Result) {
	sight, _, err := p.sight(ctx, turn, ceilingOf)
	if err != nil {
		return executorkeep.EmailSight{}, undecided(tool, "the emails in it", err)
	}
	return sight, nil
}

// undecided is why tool shows nothing now: that whoever the turn works for may see it can't be told.
func undecided(tool, what string, err error) *tools.Result {
	r := refusedBy(tools.RefusalUnavailable, fmt.Errorf("%w: %w", ErrUndecidable, err), tool+" shows nothing now: whether "+
		"whoever this turn works for may see "+what+" can't be told. Try again shortly.")
	return &r
}

// OutsiderWrote reports whether somebody outside the company has written one of emails that its agent was
// given, by which their words stand in that conversation. THE ONE ANSWER to that, as a turn there begins, as it
// is shown an email, and as it wants to write one to somebody else.
func OutsiderWrote(emails []email.Message) bool {
	return slices.ContainsFunc(emails, func(m email.Message) bool {
		return !m.Out && shownToAgent(m) && m.Party.Who == email.WhoOutsider
	})
}

// comes has the words of the outsider that of names come with the turn's work, whose email tool is to hand out,
// or says why tool can't go on. A TURN THAT IS ABOUT THEIR EMAIL AND WORKS FOR SOMEBODY ELSE hands them on from
// then with all that it writes (ADR-0109): its row says so, and each call that it makes ([turnctx.OutsideWords]).
// The outsider's own turn has them anyway, and one that they came with already said it.
func (p EmailPast) comes(ctx context.Context, turn *turnctx.Turn, of, tool string) *tools.Result {
	if have := turn.WordsOf(); turn.WorkingFor.IsOutsiders() || have == of || have == types.WordsUntold {
		return nil
	}
	err := errNoEmailRow
	if p.Words != nil && turn.OutsideWords != nil {
		err = p.Words(ctx, turn.RunID, of)
	}
	if err != nil {
		return unnoted(tool, err)
	}
	turn.OutsideWords.Came(of)
	return nil
}

// hold says on the turn's row that it holds held too, or why tool can't go on. The conversation that an
// email started says so by its own key.
func (p EmailPast) hold(ctx context.Context, turn *turnctx.Turn, held executorkeep.EmailHeld, tool string) *tools.Result {
	if held == executorkeep.EmailNone || held == executorkeep.EmailOf(turn.ConversationKey) {
		return nil
	}
	err := errNoEmailRow
	if p.Holds != nil {
		_, err = p.Holds(ctx, turn.RunID, held)
	}
	if err != nil {
		return unnoted(tool, err)
	}
	return nil
}

// unnoted is why tool does nothing now: the turn's row can't say what the turn would have of its agent's emails.
func unnoted(tool string, err error) *tools.Result {
	r := refusedBy(tools.RefusalUnavailable, err, tool+" did nothing: that this run holds emails could not be noted just now, "+
		"and without that it gets none and sends none. Try again shortly.")
	return &r
}

// held is all that the turn's run holds now.
func (p EmailPast) held(ctx context.Context, turn *turnctx.Turn) (executorkeep.EmailHeld, error) {
	if p.Holds == nil {
		return "", errNoEmailRow
	}
	return p.Holds(ctx, turn.RunID, executorkeep.EmailNone)
}

// errNoEmailRow is a tool that holds emails, on a surface that was wired with no row to say so on.
var errNoEmailRow = errors.New("builtin: this surface keeps no record of what a run holds of emails")
