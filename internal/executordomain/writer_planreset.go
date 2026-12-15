package executordomain

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/statelog"
)

// PlansResetOpID is the operation one person's reset of a conversation's plans
// is published under: the seat, the conversation, the person and the instant
// they asked at, which every retry of that ask shares and no later ask does.
func PlansResetOpID(asked time.Time, handle, conversationKey string, by iam.Actor) string {
	return statelog.DeriveOpID(asked, "executor-plans-reset", "crewlet.executor",
		handle, ConversationID(conversationKey, ""), string(by.Kind), by.Name,
		asked.UTC().Format(time.RFC3339Nano))
}

// PlanResetResult is a reset's answer: the write's, and where it was read
// back.
type PlanResetResult struct {
	statelog.Result

	// Reset is the conversation's reset as the writer's node read it back
	// once the record applied, and Recorded whether it is this record's:
	// false on an applied result means the apply wrote nothing (the
	// conversation's last row went since the decide).
	Reset    PlanReset
	Recorded bool
}

// ResetPlans records a person's reset of the plans of the conversation turn
// belongs to, AS the person (package doc, "A person's plan reset"): every
// session a turn of it read before the record restores without its plans.
// Refused at the decide: a call naming no person ([ErrInvalid]: the engine
// and a seat never reset a conversation's plans); a turn with no conversation
// ([ErrInvalid]: nothing continues it); and a turn whose row names another
// conversation, or none ([ErrNotFound]).
func (w *Writer) ResetPlans(ctx context.Context, c Call, handle, conversationKey, turn string) (PlanResetResult, error) {
	if err := c.validate(); err != nil {
		return PlanResetResult{}, err
	}
	if c.By.Kind != iam.ActorHuman && c.By.Kind != iam.ActorOperator {
		return PlanResetResult{}, invalid("a plan reset is a person's, and the call names %s %q",
			c.By.Kind, c.By.Name)
	}
	if err := checkTurn(handle, turn, conversationKey, ""); err != nil {
		return PlanResetResult{}, err
	}
	if conversationKey == "" {
		return PlanResetResult{}, invalid("%s's turn %s is in no conversation: no later turn continues "+
			"its session, so it has no plans to reset", handle, turn)
	}
	p := PlansReset{V: baseRecordVersion, Handle: handle, ConversationKey: conversationKey, Turn: turn}
	subject := ConversationSubject(handle, conversationKey, turn)
	scope := seatScope(handle)
	res, err := publish(ctx, w.publisher, request(subject, scope, c.OpID,
		func(tx *sql.Tx, stamp statelog.Stamp) (statelog.Decision, error) {
			row, found, readErr := readSession(ctx, tx, handle, turn)
			switch {
			case readErr != nil:
				return statelog.Decision{}, readErr
			case !found || row.conversationKey != conversationKey:
				return statelog.Decision{}, fmt.Errorf("%w: %s's turn %s is not one of conversation %s",
					ErrNotFound, handle, turn, conversationKey)
			}
			return decision(stamp, c.By, subject, OpPlansReset, scope, c.OpID, p, w.now())
		}))
	out := PlanResetResult{Result: res}
	if err != nil || res.Outcome != statelog.OutcomeApplied {
		return out, err
	}
	err = w.db.Read(ctx, func(tx *sql.Tx) (readErr error) {
		out.Reset, readErr = readPlanReset(ctx, tx, handle, conversationKey)
		return readErr
	})
	out.Recorded = err == nil && out.Reset.Position.Packed() >= res.Position.Packed()
	return out, err
}
