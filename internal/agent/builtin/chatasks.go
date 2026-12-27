package builtin

import (
	"context"
	"slices"

	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/tools"
)

// checkAsk is the refusal of said, actor's message to the room id channel, where it asks a
// person in a turn that asks nobody ([wordsAskAPerson]), or why this node cannot tell whom
// it asks; nil where it may be posted.
//
// WHOM A MESSAGE ASKS is who owes it an answer (internal/chatlet's askedOf), the seats it
// names and everybody in a direct conversation; and, since whoever reads it knows that it
// is theirs to answer, the person whose message, answers, it answers ("" for none), and
// everybody in a room that it addresses whole or puts to nobody.
func (d ChatDeps) checkAsk(ctx context.Context, tool string, turn *turnctx.Turn, actor chatlet.Actor,
	channel, answers string, said chatlet.NewMessage) *tools.Result {

	if !said.Asks || !turn.AsksNobody() {
		return nil
	}
	if d.Reader == nil {
		return refusalOf(failed(tool + " cannot read the room here to say whom this asks, so nothing was posted."))
	}
	asked := slices.Clone(said.Mentions)
	if answers != "" {
		thread, err := d.Reader.Thread(ctx, actor.Name(),
			chatlet.ThreadQuery{ChannelID: channel, RootID: answers, Limit: 1}, seatRead)
		if err != nil {
			return refusalOf(chatReadFailure(ctx, tool, err))
		}
		// NEVER THE ENGINE'S OWN LINE, which nobody wrote and nobody answers for.
		if m := thread.Root.Message; m.AuthorKind != chatlet.AuthorSystem {
			asked = append(asked, m.Author)
		}
	}
	room, err := d.Reader.Channel(ctx, actor.Name(), channel, seatRead)
	if err != nil {
		return refusalOf(chatReadFailure(ctx, tool, err))
	}
	if said.Collective || room.Channel.Kind.Direct() || len(othersAsked(turn, asked)) == 0 {
		for _, m := range room.Members {
			asked = append(asked, m.Handle)
		}
	}
	return wordsAskAPerson(tool, "asks", turn, asked...)
}
