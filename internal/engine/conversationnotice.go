package engine

import (
	"context"
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/statelog"
)

// A turn's conversation is told what its runs' sessions lost, once per turn and
// in the engine's sentence alone ([sandbox.PendingRun.ConversationNotice]): a
// conversation on the engine's own chat, by the engine, in a line of its own in
// the thread the turn answers, which wakes nobody. A reply the seat posts
// elsewhere is the seat's words, composed in its box and posted by its own
// tool, which the engine adds none to; the turn's page and the seat's Sessions
// say it there.

// conversationNotice says it on the engine's own chat ([sandbox.ConversationTeller]).
type conversationNotice struct{ engine *Engine }

var _ sandbox.ConversationTeller = conversationNotice{}

// NotContinued tells run's conversation verdict, where the conversation is on
// this company's chat and this node writes it; logged where it cannot be told.
func (n conversationNotice) NotContinued(ctx context.Context, run sandbox.PendingRun,
	verdict executorkeep.NotContinued) {

	n.engine.tellTurnsConversation(ctx, run.TurnID, run.WorkKey, run.WorkSince, run.ConversationKey,
		continuedNotice(verdict))
}

// conversationSaying is one thing a turn's conversation is told: the sentence, what the
// log says was not told where it can't be, and the facts its operation is named by.
type conversationSaying struct {
	sentence, what string
	facts          []string
}

func continuedNotice(v executorkeep.NotContinued) conversationSaying {
	return conversationSaying{sentence: v.Sentence(), what: "its run did not continue a session", facts: verdictFacts(v)}
}

// tooLongNotice is said of a turn whose messages take more than a turn can keep: whoever
// wrote them waits for an answer that no turn will give.
var tooLongNotice = conversationSaying{
	sentence: "This was too long to work on, so nothing was done about it. Please send it again in a shorter " +
		"form, for example with the long part as a file.",
	what:  "it was too long to work on",
	facts: []string{"too-long"},
}

// tellTurnsConversation says it where turnID's conversation is on this company's chat and
// this node writes it; logged where it cannot be told.
func (e *Engine) tellTurnsConversation(ctx context.Context, turnID, workKey string, workSince time.Time,
	conversation string, say conversationSaying) {

	if _, _, ok := chatlet.ConversationPlace(conversation); !ok {
		return
	}
	rooms, ok := e.chatUsedOrNot()
	if !ok {
		log.WarnContext(ctx, "conversation_notice_unsaid", "turn_id", turnID,
			"detail", "this node writes nothing now, so the turn's conversation is not told that "+say.what+
				"; the turn's page says so")
		return
	}
	// MINTED AS THE TURN'S OTHER OPERATIONS ARE, rebased past the ledger's
	// horizon, so a second ask of the turn's end is the same line, never two.
	at, err := e.turnMintedAt(ctx, turnID, workKey, workSince)
	if err != nil {
		log.WarnContext(ctx, "conversation_notice_unsaid", "turn_id", turnID, "error", err.Error(),
			"detail", "the turn's operations could not be dated, so its conversation is not told that "+say.what+
				"; the turn's page says so")
		return
	}
	tellConversation(ctx, rooms, at, turnID, conversation, say)
}

// conversationWriter is the half of the chat's write side a notice is said
// through.
type conversationWriter interface {
	Post(ctx context.Context, actor chatlet.Actor, channelID string, in chatlet.NewMessage) (chatlet.Written, error)
	Reply(ctx context.Context, actor chatlet.Actor, channelID, replyTo string,
		in chatlet.NewMessage) (chatlet.Written, error)
}

// tellConversation says it where conversation is on the engine's chat
// ([chatlet.ConversationPlace]): in the thread it names, or in its direct room.
// AS THE ENGINE ([chatlet.AuthorSystem]), never the seat: a line the seat never
// wrote would read as its answer. UNDER ONE OPERATION the turn derives from at
// and what it states ([conversationSaying]), never its words, which chat leaves
// out of the engine's line's id: asked again, by this build or one that words
// it anew, it is the same line.
func tellConversation(ctx context.Context, rooms conversationWriter, at time.Time, turnID, conversation string,
	say conversationSaying) {

	room, anchor, ok := chatlet.ConversationPlace(conversation)
	if !ok {
		return
	}
	actor := chatlet.Actor{Handle: conversationNoticeActor, Kind: chatlet.AuthorSystem, TurnID: turnID,
		OpKey: statelog.DeriveOpID(at, "", append([]string{conversationNoticeNamespace, turnID},
			say.facts...)...)}
	said := chatlet.NewMessage{Body: say.sentence}
	var err error
	if anchor == "" {
		_, err = rooms.Post(ctx, actor, room, said)
	} else {
		_, err = rooms.Reply(ctx, actor, room, anchor, said)
	}
	if err != nil {
		log.WarnContext(ctx, "conversation_notice_unsaid", "turn_id", turnID, "channel", room,
			"error", err.Error(), "detail", "the conversation is not told that "+say.what+"; the turn's page says so")
	}
}

// verdictFacts is what a verdict states, as the notice's operation names it:
// the loss, what the run did instead and the turns or capture either side.
// Never the detail, which the line does not say.
func verdictFacts(v executorkeep.NotContinued) []string {
	older := ""
	if v.Older != nil {
		older = fmt.Sprintf("%d.%d", v.Older.LaunchSeq, v.Older.CaptureSeq)
	}
	return []string{string(v.Loss), string(v.Instead), v.LostTurn, v.OlderTurn, older}
}

// conversationNoticeActor is the name the engine says a turn's lost session
// under, beside [chatAutoJoinActor]: a name no seat takes.
const conversationNoticeActor = iam.EngineSessions

// conversationNoticeNamespace scopes the notice's operation. FIXED for the
// life of the format: a new one would make a second ask a second line.
const conversationNoticeNamespace = "crewlet.engine.conversation-notice"
