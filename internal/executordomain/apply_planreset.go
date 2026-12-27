package executordomain

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
)

// A CONVERSATION'S PLAN RESET (package doc, "A person's plan reset"): one row
// per conversation in executor_plan_resets, its newest reset, which every read
// of a session of it joins ([withJoined]) and [Session.Kept] weighs against
// the session's own read.

const (
	// planResetKey is the index executor_plan_resets' primary key builds: one
	// conversation's reset, and a seat's resets by its prefix.
	planResetKey = "sqlite_autoindex_executor_plan_resets_1"

	// planResetStatement is one conversation's reset.
	planResetStatement = `
		SELECT position, by_kind, by_id, at FROM executor_plan_resets INDEXED BY ` + planResetKey + `
		WHERE agent_handle = ? AND conversation_key = ?`

	// putPlanResetStatement keeps a conversation's newest reset.
	putPlanResetStatement = `
		INSERT INTO executor_plan_resets (agent_handle, conversation_key, position, by_kind, by_id, at)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT (agent_handle, conversation_key) DO UPDATE SET
			position = excluded.position, by_kind = excluded.by_kind, by_id = excluded.by_id, at = excluded.at
		WHERE excluded.position > executor_plan_resets.position`

	// conversationRowStatement is whether a conversation still has a turn's
	// row: what a reset is kept for.
	conversationRowStatement = `
		SELECT turn_id FROM executor_sessions INDEXED BY ` + conversationIdx + `
		WHERE agent_handle = ? AND conversation_key = ? LIMIT 1`

	// dropPlanResetStatement takes a conversation's reset off with its last
	// row; seatPlanResetsStatement every reset a removed seat held.
	dropPlanResetStatement  = `DELETE FROM executor_plan_resets INDEXED BY ` + planResetKey + ` WHERE agent_handle = ? AND conversation_key = ?`
	seatPlanResetsStatement = `DELETE FROM executor_plan_resets WHERE agent_handle = ?`
)

// PlanReset is a conversation's newest reset of its plans: where it landed,
// who made it (as iam.ActorFor records a principal) and the broker's instant.
// Its zero is a conversation never reset.
type PlanReset struct {
	Position statelog.Position
	ByKind   string
	By       string `untrusted:"name"`
	At       time.Time
}

// readPlanReset is one conversation's reset, its zero where it has none.
func readPlanReset(ctx context.Context, tx *sql.Tx, handle, conversationKey string) (PlanReset, error) {
	var (
		r          PlanReset
		packed, at int64
	)
	err := tx.QueryRowContext(ctx, planResetStatement, handle, conversationKey).Scan(&packed, &r.ByKind, &r.By, &at)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return PlanReset{}, nil
	case err != nil:
		return PlanReset{}, fmt.Errorf("executordomain: read %s's plan reset of conversation %s: %w",
			handle, conversationKey, err)
	}
	r.Position, r.At = statelog.Unpack(Domain{}.Stream().Name, packed), store.DecodeTime(at)
	return r, nil
}

// conversationHeld reports whether a conversation still has a turn's row.
func conversationHeld(ctx context.Context, tx *sql.Tx, handle, conversationKey string) (bool, error) {
	var turn string
	switch err := tx.QueryRowContext(ctx, conversationRowStatement, handle, conversationKey).Scan(&turn); {
	case errors.Is(err, sql.ErrNoRows):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("executordomain: read whether %s's conversation %s holds a row: %w",
			handle, conversationKey, err)
	}
	return true, nil
}

// applyPlansReset keeps the conversation's newest reset, AS the record's
// actor, writing nothing where the conversation holds no row any more (the
// package's rule 2): its last row went since the decide, and the reset with it.
func applyPlansReset(ctx context.Context, tx *sql.Tx, c applyContext, p PlansReset) (int, error) {
	if !present(p.Handle) || !present(p.ConversationKey) {
		return c.refused(p.Handle, p.Turn, "it names no seat, or no conversation")
	}
	switch held, err := conversationHeld(ctx, tx, p.Handle, p.ConversationKey); {
	case err != nil:
		return 0, err
	case !held:
		return 0, nil
	}
	res, err := tx.ExecContext(ctx, putPlanResetStatement, p.Handle, p.ConversationKey, c.packed,
		string(c.record.ActorKind), c.record.Actor, c.at())
	if err != nil {
		return 0, fmt.Errorf("executordomain: reset %s's plans of conversation %s at %s: %w",
			p.Handle, p.ConversationKey, c.position, err)
	}
	return affected(res), nil
}

// dropPlanReset takes a conversation's reset off once its last row has gone
// ([removeTurn]).
func dropPlanReset(ctx context.Context, tx *sql.Tx, c applyContext, handle, conversationKey string) (int, error) {
	if conversationKey == "" {
		return 0, nil
	}
	switch held, err := conversationHeld(ctx, tx, handle, conversationKey); {
	case err != nil:
		return 0, err
	case held:
		return 0, nil
	}
	res, err := tx.ExecContext(ctx, dropPlanResetStatement, handle, conversationKey)
	if err != nil {
		return 0, fmt.Errorf("executordomain: drop %s's plan reset of conversation %s at %s: %w",
			handle, conversationKey, c.position, err)
	}
	return affected(res), nil
}
