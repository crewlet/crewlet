package builtin

import (
	"context"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/tools"
)

// A message is one of the ways a person is asked ([inAMessage]), so in a turn that asks
// nobody ([turnctx.Turn.AsksNobody]) one that asks (`asks`) is refused where it asks a
// person ([nobodyAsked]). News for them, and a question to agents alone, go as ever.

// checkAsk is that refusal of said, actor's message to the room id channel, or why this
// node cannot tell whom it asks; nil where it may be posted.
//
// WHOM A MESSAGE ASKS is who owes it an answer (internal/chatlet's askedOf): the seats it
// names, and everybody else in a direct conversation; and, since whoever reads it knows
// it is theirs to answer, everybody in a room it addresses whole and the person whose
// message, answers, it answers ("" for none).
func (d ChatDeps) checkAsk(ctx context.Context, tool string, turn *turnctx.Turn, actor chatlet.Actor,
	channel, answers string, said chatlet.NewMessage) *tools.Result {

	if !said.Asks || !turn.AsksNobody() {
		return nil
	}
	if d.Reader == nil {
		return refusalOf(failed(tool + " cannot read the room here to say whom this asks, so nothing was posted."))
	}
	room, err := d.Reader.Channel(ctx, actor.Name(), channel, seatRead)
	if err != nil {
		return refusalOf(chatReadFailure(ctx, tool, err))
	}
	var asked []string
	if said.Collective || room.Channel.Kind.Direct() {
		for _, m := range room.Members {
			asked = append(asked, m.Handle)
		}
	}
	if answers != "" {
		thread, err := d.Reader.Thread(ctx, actor.Name(),
			chatlet.ThreadQuery{ChannelID: channel, RootID: answers, Limit: 1}, seatRead)
		if err != nil {
			return refusalOf(chatReadFailure(ctx, tool, err))
		}
		if m := thread.Root.Message; m.AuthorKind == chatlet.AuthorHuman {
			asked = append(asked, m.Author)
		}
	}
	return asksAPerson(tool, turn, actor, said, asked...)
}

// asksAPerson is the refusal of said, actor's message that reaches the seats of asked and
// those it names, where it asks one the chart does not name an agent: anybody not known
// to be one is asked as a person, as on a work item ([WorkDeps.checkAskOfPerson]).
func asksAPerson(tool string, turn *turnctx.Turn, actor chatlet.Actor, said chatlet.NewMessage,
	asked ...string) *tools.Result {

	if !said.Asks || !turn.AsksNobody() {
		return nil
	}
	kindOf := kindIn(turn.Org)
	if !slices.ContainsFunc(slices.Concat(said.Mentions, asked), func(handle string) bool {
		handle = strings.TrimSpace(handle)
		return handle != actor.Name() && kindOf(handle) != iam.ActorAgent
	}) {
		return nil
	}
	return nobodyAskedInWords(tool, turn)
}
