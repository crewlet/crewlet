package builtin

import (
	"context"
	"fmt"

	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/tracing"
)

// Telemetry is where a builtin's own lifecycle events go: a small consumer
// interface, satisfied by the engine over its queue.
//
// A skill sends one event per LOAD, never one per offer: that would fire for
// every skill a prompt merely listed and put the catalogue's size into the
// event stream. The
// knowledge tools (get_page, search_knowledge, load_tool_skill) publish a
// `knowledge_read` through it too, naming the pages a call reached.
type Telemetry interface {
	Publish(ctx context.Context, topic string, ev *events.Event) error

	// EmailsHeld is what turn holds of its agent's emails now, which each of its
	// events says ([events.Event.Emails]): what an agent searched for can be the
	// words of an email it read just before.
	EmailsHeld(ctx context.Context, turn *turnctx.Turn) executorkeep.EmailHeld
}

// note publishes one payload for a turn, best effort: every caller has
// already done what the event describes, so failing the tool call on a
// publish would take a working result from the model over a telemetry
// problem it cannot act on.
func note(ctx context.Context, out Telemetry, turn *turnctx.Turn, payload events.Payload) {
	if out == nil || payload == nil {
		return
	}
	ev := events.NewFrom(payload, tracing.TraceOf(ctx))
	if ev == nil {
		return
	}
	// The SEAT is the source: the activity feed groups on it, and an event
	// attributed to the engine would sit outside its turn.
	ev.Source, ev.Emails = turn.Handle(), out.EmailsHeld(ctx, turn)
	if err := out.Publish(ctx, topics.Event(ev.Type), ev); err != nil {
		log.WarnContext(ctx, "builtin_telemetry_not_published",
			"type", ev.Type, "seat", turn.Handle(), "error", err)
	}
}

// skillUsed builds a tool skill's load event, or nil when the turn cannot
// identify its seat (a tool surface built outside a turn, not a failure). page
// is the knowledge-base page the skill was read from.
func skillUsed(turn *turnctx.Turn, name string, page types.KnowledgeReadPage) events.Payload {
	agentID, why := seatAgentID(turn)
	if why != "" {
		return nil
	}
	return types.SkillUsed{
		Agent: agentID, AgentHandle: turn.Handle(), RoleName: turn.Role(),
		TurnID: turn.RunID, WorkKey: turn.WorkKey,
		SkillName: name, SourcePageID: page.ID, SourceContainer: page.Container,
	}
}

// knowledgeRead builds the read event, or nil when it is not a seat's read: a
// turn with no seat is a surface built outside a turn (the operator's, whose
// reads its own record audits), and a read that reached no page is no read
// ([types.KnowledgeRead]). A page with no id is dropped, since nothing could
// count it against its page.
func knowledgeRead(turn *turnctx.Turn, via types.KnowledgeReadVia, backend, query string,
	pages []types.KnowledgeReadPage,
) events.Payload {
	agentID, why := seatAgentID(turn)
	if why != "" {
		return nil
	}
	kept := make([]types.KnowledgeReadPage, 0, len(pages))
	for _, page := range pages {
		if page.ID != "" {
			kept = append(kept, page)
		}
	}
	if len(kept) == 0 {
		return nil
	}
	return types.KnowledgeRead{
		Agent: agentID, AgentHandle: turn.Handle(), RoleName: turn.Role(),
		TurnID: turn.RunID, WorkKey: turn.WorkKey, Phase: turn.Phase,
		Via: via, Backend: backend, Query: types.KnowledgeReadQuery(query),
		Pages: kept,
	}
}

// seatAgentID resolves the DERIVED agent id for the acting seat, never the
// handle: the events a builtin publishes are filed under it (ADR-0013).
func seatAgentID(turn *turnctx.Turn) (string, string) {
	seat, err := turn.RequireSeat()
	if err != nil {
		return "", "can only be called during a turn, on behalf of a seat."
	}
	if turn.Org == nil {
		return "", "has no organization in scope."
	}
	id, ok := turn.Org.AgentIDFor(seat)
	if !ok {
		return "", fmt.Sprintf("is not available to %s, which is a %s seat.",
			seat.Handle(), org.KindHuman)
	}
	return id.String(), ""
}
