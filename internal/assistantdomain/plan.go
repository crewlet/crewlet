package assistantdomain

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"sync"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/jsoncarry"
	"github.com/crewlet/crewlet/internal/statelog"
)

// PlanState is where the person took one plan: stopped, the optional steps
// they skipped, each step's last check, and a goal plan's change steps'
// proposals and those found already so. The steps themselves are never
// stored here: a setup plan is built from the setup each time it is read,
// a goal plan's are its latest card's.
type PlanState struct {
	Stopped bool                      `json:"stopped,omitempty"`
	Skipped []string                  `json:"skipped,omitempty"`
	Checks  map[string]wire.PlanCheck `json:"checks,omitempty"`
	// Prepared is each change step's proposal, by step id, and PreparedFor
	// the change it was prepared for (plan.ChangeKey): a step carries its
	// proposal only while its change is still that one.
	Prepared    map[string]uuid.UUID `json:"prepared,omitempty"`
	PreparedFor map[string]string    `json:"prepared_for,omitempty"`
	// NotNeeded are the change steps whose preview found nothing to change.
	NotNeeded []string `json:"not_needed,omitempty"`
	// Runs are how each step's latest run in the person's desktop browser
	// ended it through browser_end, by step id (ADR-0186).
	Runs map[string]wire.PlanRun `json:"runs,omitempty"`
	// Mode is how the person chose to work the plan, empty before they choose.
	Mode wire.PlanMode `json:"mode,omitempty"`
	// Proceeded is the plan revision the person last chose Let Ask Crewlet do
	// it on, 0 before: a step a later revision adds or changes waits for
	// their press before the dashboard works it (ADR-0186).
	Proceeded int `json:"proceeded,omitempty"`
	// AwaitPress are the steps the dashboard works only at the person's
	// press: the model's own reopen made them current again, or a revision of
	// the running plan added or changed them; until their next move on one.
	AwaitPress []string `json:"await_press,omitempty"`
	// Claims are the runner acts the person's tabs took on steps not yet
	// done, by step id: the arbitrated lease that keeps two tabs, or a tab
	// reloaded, from taking one act twice. Only the person's own press on a
	// step, Let Ask Crewlet do it chosen again, or a reopen clears one
	// (ADR-0186).
	Claims map[string]wire.PlanClaim `json:"claims,omitempty"`
	// Presses counts each step's presses that asked the runner for it again,
	// by step id ([wire.PlanStep.Presses]): never lowered while the plan names
	// the step, so a tab tells a press it did not make from the count rising.
	Presses map[string]int `json:"presses,omitempty"`
	// Version counts the moves recorded on the plan, so a client draws an
	// answer only if no later move's answer was drawn already.
	Version int `json:"version,omitempty"`
	// Revision is a goal plan's latest revision as its revisions recorded it,
	// 0 before any: the one a choice of mode must have been made on.
	Revision int `json:"revision,omitempty"`
	// Reopened counts each step's reopens: a browser run records its end
	// only in the round it started in, so an end that arrives late never
	// lands on a step made current again since.
	Reopened map[string]int `json:"reopened,omitempty"`
	// CheckedAt is when each step's own check last ran (RFC 3339), which the
	// gap between checks is measured from; a reopen keeps it.
	CheckedAt map[string]string `json:"checked_at,omitempty"`
	// Extra are the keys a newer build wrote that this one has no home for,
	// written back on its next move (internal/jsoncarry): the plans are sealed
	// text no record version sees, so a move made during a rolling upgrade
	// keeps what it cannot read.
	Extra map[string]json.RawMessage `json:"-"`
}

// planStateFields are the keys a PlanState knows. Read at first use, not at
// init: Gitlet's push hook is this binary, and pays every package's init
// (cmd/crewlet's hookinit_test.go).
var planStateFields = sync.OnceValue(func() jsoncarry.Fields { return jsoncarry.Names(PlanState{}) })

// UnmarshalJSON decodes a plan state, keeping every key it does not know.
func (p *PlanState) UnmarshalJSON(data []byte) error {
	type known PlanState
	var out known
	extra, err := jsoncarry.Decode(data, &out, planStateFields())
	if err != nil {
		return err
	}
	*p = PlanState(out)
	p.Extra = extra
	return nil
}

// MarshalJSON encodes a plan state with the keys it carried.
func (p PlanState) MarshalJSON() ([]byte, error) {
	type known PlanState
	return jsoncarry.Encode(known(p), p.Extra)
}

// Moved is state after move, counted on its version first, so the move sees
// the version it records: every store records a plan's move by this one rule,
// and a move that refuses records nothing.
func Moved(state PlanState, move func(*PlanState) error) (PlanState, error) {
	state.Version++
	if err := move(&state); err != nil {
		return PlanState{}, err
	}
	return state, nil
}

// Skips reports whether the person skipped step.
func (p PlanState) Skips(step string) bool { return slices.Contains(p.Skipped, step) }

// Plans are a conversation's plan states, by plan id ([wire.PlanCard.PlanID]).
type Plans map[uuid.UUID]PlanState

// PlansMaxBytes bounds a conversation's plan states as stored: a few dozen
// plans of a dozen steps each, every check a sentence. A step's reopen round
// and check time are kept only while a goal plan's latest revision names it
// (plan.PruneMarks, and a revision never names a dropped id again), and a
// setup plan's step ids are bounded by its guide and its seats: a seat goal's
// revision drops every mark of the seat steps it replaces (plan.ForgetSteps),
// so they grow with the steps, never with the moves, and add a few dozen
// bytes a step.
const PlansMaxBytes = 32 << 10

// readPlans is conversation id's plan states, opened.
func readPlans(ctx context.Context, tx *sql.Tx, s *Sealer, id uuid.UUID) (Plans, error) {
	var sealed string
	if err := tx.QueryRowContext(ctx, `SELECT plans_sealed FROM assistant_conversations WHERE id = ?`,
		id.String()).Scan(&sealed); err != nil {
		return nil, fmt.Errorf("assistantdomain: conversation %s's plans: %w", id, err)
	}
	text, err := s.openString(sealed, AAD(id, RecordConversation, id, ColumnPlans))
	if err != nil {
		return nil, fmt.Errorf("conversation %s's plans: %w", id, err)
	}
	plans := Plans{}
	if text != "" {
		if err := json.Unmarshal([]byte(text), &plans); err != nil {
			return nil, fmt.Errorf("assistantdomain: conversation %s's plans: %w", id, err)
		}
	}
	return plans, nil
}

// MovePlan records move made to plan in one of the owner's conversations,
// read and written in one arbitrated decision so two moves made at once both
// land; a move that refuses on the plan as stored records nothing.
func (w *Writer) MovePlan(ctx context.Context, c Call, id, plan uuid.UUID,
	move func(*PlanState) error) (statelog.Result, error) {

	if err := c.validate(true); err != nil {
		return statelog.Result{}, err
	}
	subject, scope := ConversationSubject(id), ScopeSet{Subject: true}
	return w.publish(ctx, request(subject, scope, c.OpID, statelog.PatternArbitrated,
		func(tx *sql.Tx, stamp statelog.Stamp) (statelog.Decision, error) {
			if _, err := owned(ctx, tx, c.Owner, id.String()); err != nil {
				return statelog.Decision{}, err
			}
			plans, err := readPlans(ctx, tx, w.sealer, id)
			if err != nil {
				return statelog.Decision{}, err
			}
			moved, err := Moved(plans[plan], move)
			if err != nil {
				return statelog.Decision{}, err
			}
			plans[plan] = moved
			text, err := json.Marshal(plans)
			if err != nil {
				return statelog.Decision{}, fmt.Errorf("assistantdomain: encode plans: %w", err)
			}
			if len(text) > PlansMaxBytes {
				return statelog.Decision{}, invalid("a conversation's plans are at most %d bytes", PlansMaxBytes)
			}
			sealed, err := w.sealer.sealString(string(text), AAD(id, RecordConversation, id, ColumnPlans))
			if err != nil {
				return statelog.Decision{}, err
			}
			return decision(stamp, c.By, subject, OpConversationPlanned, scope, c.OpID,
				ConversationPlanned{PlansSealed: sealed}, w.now())
		}))
}
