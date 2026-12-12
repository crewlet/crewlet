package engine

import (
	"context"

	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/iam"
)

// applyAutoJoinRooms hands the activated chart's whole seat list to every
// auto-join room ([chatlet.Channel.AutoJoin]); the room takes in each seat it
// has not accounted for ([chatlet.Store.AutoJoin]). Turning the setting on
// accounted for every seat then, and a seat put in is accounted for by the
// same record, so a newcomer who leaves is not put back.
//
// No lease, and every node runs it, for [Engine.applyUnitRooms]' reason: each
// write arbitrates on the room, so a second node costs a refused record.
// Chatlet only, and only for an activated company: a vendor-chat company
// writes nothing into this log, and an unactivated chart is not the company's.
func (e *Engine) applyAutoJoinRooms(ctx context.Context, c *Company, run *followRun) {
	rooms := e.ChatStore()
	if rooms == nil || c == nil || c.Org == nil || c.Config == nil ||
		c.Config.ChatBackendFor() != config.ChatChatlet || c.ActivatedAt.IsZero() {
		return
	}
	applyAutoJoin(ctx, rooms, run, chartSeats(c.Org))
}

// pendingAutoJoin notes a room's newcomers' write refused for now in the
// step's run ([followRun.note]), under a fresh operation per call as the store
// mints it: a refusal for now appended nothing, and a second landing finds
// them accounted for, so it puts nobody in twice.
type pendingAutoJoin struct {
	autoJoinWriter
	run *followRun
}

func (r pendingAutoJoin) AutoJoin(ctx context.Context, actor chatlet.Actor, channelID string,
	seats []string) (chatlet.Written, []string, error) {

	written, added, err := r.autoJoinWriter.AutoJoin(ctx, actor, channelID, seats)
	return written, added, r.run.note(err)
}

// autoJoinWriter is the half of [chatlet.Store] the pass writes through.
type autoJoinWriter interface {
	AutoJoinRooms(ctx context.Context) ([]string, error)
	AutoJoin(ctx context.Context, actor chatlet.Actor, channelID string,
		seats []string) (chatlet.Written, []string, error)
}

// applyAutoJoin puts the chart's newcomers in every auto-join room. BEST
// EFFORT, as for the unit rooms: a write refused for now keeps the step pending
// ([pendingAutoJoin]), and a room whose write failed otherwise takes them in at
// the next activation or restart, because they are still not accounted for.
func applyAutoJoin(ctx context.Context, writer autoJoinWriter, run *followRun,
	seats []string) {

	rooms := pendingAutoJoin{autoJoinWriter: writer, run: run}
	ids, err := rooms.AutoJoinRooms(ctx)
	if err != nil {
		log.WarnContext(ctx, "chat_auto_join_unreadable", "error", err.Error(),
			"detail", "the rooms that take in everybody the company takes on "+
				"could not be listed; the next config apply or restart retries")
		return
	}
	// THE ENGINE NARRATES, as for the unit rooms: attributing the join to a
	// seat or a token would make it a participant in a room it only staffed.
	actor := chatlet.Actor{Handle: chatAutoJoinActor, Kind: chatlet.AuthorSystem}
	for _, id := range ids {
		_, added, err := rooms.AutoJoin(ctx, actor, id, seats)
		switch {
		case refusedForNow(err):
			// The step is pending, and says so once ([pendingStep]).
		case err != nil:
			log.WarnContext(ctx, "chat_auto_join_failed", "channel", id,
				"error", err.Error(), "detail", "the newcomers to the company "+
					"are not in this room yet; the next config apply or restart "+
					"retries")
		case len(added) > 0:
			log.InfoContext(ctx, "chat_auto_join_added", "channel", id,
				"members", added)
		}
	}
}

// chatAutoJoinActor is the name the engine writes an auto-join room's
// newcomers under, beside [chatUnitActor]: a name no seat takes.
const chatAutoJoinActor = iam.EngineAutoJoin
