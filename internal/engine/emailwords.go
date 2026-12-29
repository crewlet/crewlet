package engine

import (
	"context"
	"errors"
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
// WHERE THE BOOK CAN'T BE READ THE TURN DOESN'T BEGIN: what woke it comes again as anything does that a node failed, and
// a seat that a meet's call started leaves the meet, since that start is spent. Nearly all that such a turn does hands
// something on, the news for a colleague first of all, so run now it would be refused each of those, for the price of a
// turn. And to say that nobody can tell whose words it has ([types.WordsUntold]) would stay with clean work for good.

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
		return run, false, wordsUnread(run, err)
	}
	// AS THE WHOLE LOG HAS IT, since another server may have taken their email a moment ago. The newest page
	// answers it: a conversation has one other side, so where one of these is an outsider's all are.
	those, _, err := book.List(ctx, email.Filter{Thread: thread, Kinds: []email.Kind{email.KindMail}, States: email.LetIn, UpToDate: true})
	switch {
	case err != nil:
		return run, false, wordsUnread(run, err)
	case !builtin.OutsiderWrote(those):
		return run, false, nil
	}
	return with, true, nil
}

// errWordsUnread marks a turn that waits because nobody can tell now whose words it has. IT IS THE NODE'S FAILURE
// WHATEVER KEPT THEM FROM BEING READ ([nodesFailure]), a key of the emails that is gone among them: what woke the turn
// had no part in it, so it is kept for a replay once its tries are spent.
var errWordsUnread = errors.New("whether its work has the words of somebody outside the company can't be told")

// wordsUnread is [errWordsUnread] of a turn of run's agent, for err.
func wordsUnread(run sandbox.PendingRun, err error) error {
	return fmt.Errorf("engine: a turn of %s waits, since %w: %w", run.AgentHandle, errWordsUnread, err)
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
