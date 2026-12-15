package engine

import (
	"context"
	"errors"
	"fmt"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/statelog"
)

// SessionPlanResetToolDeps is reset_session_plans' half on this node: the
// engine as its resetter, or the zero value, which omits the tool, on a node
// with no estate router to write the executor log through. Who resets and the
// chart are set per call.
func SessionPlanResetToolDeps(e *Engine) builtin.SessionPlanResetDeps {
	if e == nil || e.router == nil || e.backends == nil || e.backends.Queue == nil {
		return builtin.SessionPlanResetDeps{}
	}
	return builtin.SessionPlanResetDeps{Resetter: e}
}

var _ builtin.SessionPlanResetter = (*Engine)(nil)

// ResetSessionPlans resets, as by, the plans of the conversation handle's turn
// turnID continues: the executor log's record the engine writes for the
// person, who rides as its actor and is kept on the row (ADR-0073's amendment).
// Refused for a turn in no conversation, a session whose harness keeps no plan
// files ([executor.PlansResettable]), and until every node the log counts
// reads the record ([Engine.planResetReaders]). Announced once it lands.
func (e *Engine) ResetSessionPlans(ctx context.Context, by iam.Actor, handle,
	turnID string) (builtin.PlansReset, error) {

	if e.router == nil {
		return builtin.PlansReset{}, errors.New("this node has no estate router to write the executor log through")
	}
	read, err := e.router.ExecutorReads().Session(ctx, handle, turnID,
		statelog.Freshness{Level: statelog.ReadLinearizable})
	if err != nil {
		return builtin.PlansReset{}, err
	}
	row := read.Session
	if row.ConversationKey == "" {
		return builtin.PlansReset{}, &builtin.PlanResetRefused{Reason: builtin.ErrPlansNotResettable,
			Why: "the turn is in no conversation, so no later launch continues its session"}
	}
	if ok, why := executor.PlansResettable(row.Harness); !ok {
		return builtin.PlansReset{}, &builtin.PlanResetRefused{Reason: builtin.ErrPlansNotResettable, Why: why}
	}
	if why := e.planResetReaders(ctx); why != "" {
		return builtin.PlansReset{}, &builtin.PlanResetRefused{Reason: builtin.ErrPlanResetNotYet, Why: why}
	}
	call := executordomain.Call{By: by,
		OpID: executordomain.PlansResetOpID(e.now(), handle, row.ConversationKey, by)}
	res, err := e.router.ExecutorWrites().ResetPlans(ctx, call, handle, row.ConversationKey, turnID)
	out := builtin.PlansReset{Turn: turnID, Conversation: row.ConversationKey, Harness: row.Harness,
		Outcome: res.Outcome, Position: res.Position, Recorded: res.Recorded}
	if err != nil {
		return out, err
	}
	if res.Outcome == statelog.OutcomeApplied {
		e.announcePlansReset(ctx, by, handle, out)
	}
	return out, nil
}

// announcePlansReset publishes a reset whose record landed, best effort: the
// record is the reset, and a missing feed row is not a lost one.
func (e *Engine) announcePlansReset(ctx context.Context, by iam.Actor, handle string, done builtin.PlansReset) {
	role, agent := handle, ""
	if c := e.Company(); c != nil && c.Org != nil {
		if seat := c.Org.AgentSeatByHandle(handle); seat != nil {
			role = seat.Name
			if id, ok := c.Org.AgentIDFor(seat); ok {
				agent = id.String()
			}
		}
	}
	ev := events.New(types.SessionPlansReset{Agent: agent, AgentHandle: handle, RoleName: role,
		ConversationKey: done.Conversation, Turn: done.Turn, By: by.Name, ByKind: string(by.Kind),
		OperatorID: by.OperatorID, Position: done.Position.String()}, events.TraceContext{})
	ev.Source = role
	if err := e.backends.Queue.Publish(ctx, topics.Event(ev.Type), ev); err != nil {
		log.WarnContext(ctx, "session_plans_reset_not_announced", "seat", handle, "error", err.Error(),
			"detail", "the reset itself is recorded; the feed has no row for it")
	}
}

// planResetReaders is why a plan reset may not be recorded yet, "" once every
// node the executor log counts reads its record
// ([executordomain.PlanResetRecordVersion], [Engine.executorRecordReaders]).
func (e *Engine) planResetReaders(ctx context.Context) string {
	return e.executorRecordReaders(ctx, executordomain.PlanResetRecordVersion, "a plan reset")
}

// executorRecordReaders is why a record stamped want may not be written to the
// executor log yet, "" once every node the log counts reads it: an older
// applier would defer it and hold the log back behind it. record names it
// in the answer. Read as the media gate reads the log's readers
// ([Engine.readMediaReaders]); a node that has not said is unknown, never past
// it.
func (e *Engine) executorRecordReaders(ctx context.Context, want int, record string) string {
	if e.backends == nil || e.backends.Fleet == nil || e.backends.Coord == nil {
		return "this node has no coordination store to read the executor log's readers from"
	}
	room, cancel := context.WithTimeout(ctx, sandbox.MediaReadersRoom)
	defer cancel()
	read, what, err := e.readMediaReaders(room)
	if err != nil {
		return mediaReadersUnread(ctx, room, what, err)
	}
	readers := executorLogReaders(read)
	if len(readers) == 0 {
		return "no node the executor log counts has said which record version it reads"
	}
	if node, version, ok := firstBelow(readers, 1, want); ok {
		return fmt.Sprintf("node %s reads the executor log to record version %d, below the %d %s is "+
			"recorded at", node, version, want, record)
	}
	if node, _, ok := firstBelow(readers, 0, 1); ok {
		return fmt.Sprintf("node %s has not said which record version it reads on the executor log", node)
	}
	return ""
}
