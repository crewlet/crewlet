package engine

import (
	"context"
	"fmt"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// WHOSE WORDS STAND IN THE CONVERSATION OF AN EMAIL. A turn there that works for a colleague, or for the agent
// itself, goes on with what stands in it, and once the outsider on its other side has written those are their words
// too. So its own carrier says so ([types.WithWords]), and its run's row, its joins, its meets, its delegated
// requests and all else that it hands on follow from that one (ADR-0109).
//   - AS IT BEGINS, and as its run goes on after a wait, the book is asked ([Engine.wordsThere]).
//   - WHILE IT WORKS, the tool that shows it their email has its row say so first ([Engine.holdWords]).
//
// WHERE THE BOOK CAN'T BE READ THE TURN DOESN'T BEGIN, and what woke it comes again. Nearly all that such a turn does
// hands something on, the news it has for a colleague first of all: run now, each of those would be refused, for the
// price of a turn. And to say that nobody can tell whose words it has ([types.WordsUntold]) would stay with clean
// work for good.

// wordsThere puts the words of the outsider who has written in run's conversation with run's work
// ([sandbox.PendingRun.AddWords]). came is false where run has them already, works for that outsider, or is about no
// email or one that nobody outside has answered.
func (e *Engine) wordsThere(ctx context.Context, run sandbox.PendingRun) (_ sandbox.PendingRun, came bool, err error) {
	with := run
	thread, ok := types.EmailThread(run.ConversationKey)
	if !ok || !with.AddWords(types.EmailConversation(thread)) {
		return run, false, nil
	}
	book, err := e.allEmails()
	if err != nil {
		return run, false, theirsUnread(run, err)
	}
	// AS THE WHOLE LOG HAS IT, since another server may have taken their email a moment ago. The newest page
	// answers it: a conversation has one other side, so where one of these is an outsider's all are.
	those, _, err := book.List(ctx, email.Filter{Thread: thread, Kinds: []email.Kind{email.KindMail}, States: email.LetIn, UpToDate: true})
	switch {
	case err != nil:
		return run, false, theirsUnread(run, err)
	case !builtin.OutsiderWrote(those):
		return run, false, nil
	}
	return with, true, nil
}

// theirsUnread is that nobody can tell now whether run has the words of somebody outside the company.
func theirsUnread(run sandbox.PendingRun, err error) error {
	return fmt.Errorf("engine: whether somebody outside the company has written in the email conversation that a turn of %s "+
		"is about can't be read, and it doesn't work without that: %w", run.AgentHandle, err)
}

// wordsSince is [Engine.wordsThere] for a run that goes on after a wait, in which another one can have worked its
// conversation. Its row says it first.
func (e *Engine) wordsSince(ctx context.Context, run sandbox.PendingRun) (sandbox.PendingRun, error) {
	with, came, err := e.wordsThere(ctx, run)
	if err != nil || !came {
		return run, err
	}
	if err := e.holdWords(ctx, run.TurnID, run.ConversationKey); err != nil {
		return run, err
	}
	return with, nil
}

// asRun is whom turn, of the seat handle, works for as the row of a run has it.
func asRun(turn *turnctx.Turn, handle string) sandbox.PendingRun {
	return sandbox.PendingRun{AgentHandle: handle, ConversationKey: turn.ConversationKey, Requester: turn.Requester,
		RequesterLogin: turn.RequesterLogin, RequesterApps: turn.RequesterApps, WorkingFor: turn.WorkingFor,
		CeilingKind: builtin.TurnCeilingKind(turn, handle)}
}
