package builtin

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/tools"
)

// ResetSessionPlansTool is the wire name of a person's reset of the plans a
// seat's conversation carries into its next launch.
const ResetSessionPlansTool = "reset_session_plans"

// SessionPlanResetter carries out a person's reset of the plans of the
// conversation a seat's turn continues: internal/engine, which keeps the
// executor log's write its own and records the person beside it (ADR-0073).
// Declared here, by the consumer.
type SessionPlanResetter interface {
	// ResetSessionPlans resets them as by. A turn the log holds no row of is
	// [executordomain.ErrNotFound]; a session no reset can reach, and a fleet
	// a node of which reads no reset yet, a [*PlanResetRefused].
	ResetSessionPlans(ctx context.Context, by iam.Actor, handle, turnID string) (PlansReset, error)
}

// PlansReset is a reset as its writer answers it.
type PlansReset struct {
	// Turn is the turn named, Conversation the conversation it continues,
	// and Harness the harness that wrote its session.
	Turn, Conversation, Harness string
	// Outcome is the log's; Position where the reset landed, where applied.
	Outcome  statelog.Outcome
	Position statelog.Position
	// Recorded says the conversation's reset is this one or a newer one.
	Recorded bool
}

// PlanResetRefused is a resetter's refusal: Reason is its sentinel, Why the
// reason in a person's words, which the tool's sentence carries.
type PlanResetRefused struct {
	Reason error
	Why    string
}

func (e *PlanResetRefused) Error() string { return e.Reason.Error() + ": " + e.Why }

func (e *PlanResetRefused) Unwrap() error { return e.Reason }

// The reasons of a [*PlanResetRefused].
var (
	// ErrPlansNotResettable is a session whose harness keeps no plans a reset
	// can drop (in its record, which is never rewritten, or nowhere), or a
	// turn in no conversation, whose session nothing continues.
	ErrPlansNotResettable = errors.New("builtin: the session's harness keeps no plan files a reset drops")
	// ErrPlanResetNotYet is a fleet a node of which does not read a plan
	// reset yet: recorded now, that node would hold its log back.
	ErrPlanResetNotYet = errors.New("builtin: a node of the fleet does not read a plan reset yet")
)

// SessionPlanResetDeps are reset_session_plans' dependencies.
type SessionPlanResetDeps struct {
	// Resetter is this node's engine. Nil omits the tool.
	Resetter SessionPlanResetter

	// Org is the company, resolved per call: a reset names a seat of it.
	// Required with Resetter.
	Org func() *org.Organization

	// Actor is who resets, off the caller's own credential ([PrincipalActor]).
	// Required with Resetter.
	Actor func(ctx context.Context, turn *turnctx.Turn) (Actor, error)
}

func (d SessionPlanResetDeps) serves() bool {
	return d.Resetter != nil && d.Org != nil && d.Actor != nil
}

// resetSessionPlans drops the plans and task lists a seat's conversation
// carries: every later launch continuing it starts without them, on every
// node. Decided by the seat's lead or an admin ([authz.ActionSessionPlansReset])
// on the seat's CURRENT handle, as a pause is. A running job keeps what its
// harness holds until it ends.
type resetSessionPlans struct {
	deps      SessionPlanResetDeps
	authorize Authorizer
}

var _ tools.SeatCallable = (*resetSessionPlans)(nil)

func (t *resetSessionPlans) Name() string { return ResetSessionPlansTool }

func (t *resetSessionPlans) Description() string {
	return "Reset the plans and task lists an agent seat's conversation carries: the next " +
		"launch continuing it, on any node, starts without them, while its transcript is " +
		"kept. Name the conversation by one of its turns. A job running now keeps what its " +
		"harness holds until it ends. Only a harness keeping its plans as files beside its " +
		"session can be reset; any other is refused, saying why."
}

func (t *resetSessionPlans) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"handle": map[string]any{
				"type":        "string",
				"description": "The handle of the agent seat whose conversation it is.",
			},
			"turn_id": map[string]any{
				"type":        "string",
				"description": "A turn of the conversation, as the seat's sessions list it.",
			},
		},
		"required": []any{"handle", "turn_id"},
	}
}

func (t *resetSessionPlans) Call(ctx context.Context, args map[string]any) (tools.Result, error) {
	return t.CallForTurn(ctx, nil, args)
}

func (t *resetSessionPlans) CallForTurn(ctx context.Context, turn *turnctx.Turn,
	args map[string]any) (tools.Result, error) {

	if !t.deps.serves() {
		return refusedBy(tools.RefusalUnavailable, waitless(),
			ResetSessionPlansTool+" is unavailable: this surface was built without the executor log's writer."), nil
	}
	actor, err := t.deps.Actor(ctx, turn)
	if err != nil {
		return refusedBy(tools.RefusalForbidden, err, ResetSessionPlansTool+
			" acts as the person whose credential calls it, and this call carries none."), nil
	}
	handle := strings.TrimPrefix(strings.TrimSpace(argString(args, "handle")), "@")
	turnID := strings.TrimSpace(argString(args, "turn_id"))
	switch {
	case handle == "":
		return failedArg("handle", ResetSessionPlansTool+" needs a `handle` — the agent seat's handle."), nil
	case turnID == "":
		return failedArg("turn_id", ResetSessionPlansTool+" needs a `turn_id` — a turn of the conversation."), nil
	}
	// DECIDED ON THE SEAT'S RESOLVED HANDLE, a handle naming none as typed,
	// which nobody leads, so the refusal never says whether the seat exists.
	var seat *org.Role
	if company := t.deps.Org(); company != nil {
		seat = company.AgentSeatByHandle(handle)
	}
	owner := handle
	if seat != nil {
		owner = seat.Handle()
	}
	if refusal := askAuthority(ctx, t.authorize, authz.ActionSessionPlansReset,
		authz.Object{Kind: authz.KindPerson, Owner: owner}); refusal != nil {
		return *refusal, nil
	}
	if seat == nil {
		return refused(tools.RefusalNotFound, fmt.Sprintf("No agent seat has the handle %q, so it has "+
			"no conversation to reset.", clip(handle))), nil
	}
	by := iam.Actor{Name: actor.Handle, Kind: iam.ActorKind(actor.Kind), OperatorID: actor.OperatorID}
	done, err := t.deps.Resetter.ResetSessionPlans(ctx, by, seat.Handle(), turnID)
	var refusal *PlanResetRefused
	errors.As(err, &refusal)
	switch {
	case errors.Is(err, executordomain.ErrNotFound):
		return refusedBy(tools.RefusalNotFound, err, fmt.Sprintf("%s has no turn %s on the executor log, "+
			"nothing was reset: name a turn its sessions list.", seat.Handle(), clip(turnID))), nil
	case refusal != nil && errors.Is(err, ErrPlansNotResettable):
		return refusedBy(tools.RefusalInvalid, err, fmt.Sprintf("%s's conversation was not reset: %s.",
			seat.Handle(), refusal.Why)), nil
	case refusal != nil && errors.Is(err, ErrPlanResetNotYet):
		return refusedBy(tools.RefusalUnavailable, waits(), fmt.Sprintf("%s's conversation was not reset: "+
			"%s. Try again once every node is upgraded.", seat.Handle(), refusal.Why)), nil
	case err != nil:
		return nodeFailure(ctx, ResetSessionPlansTool, err, "Could not reset "+seat.Handle()+
			"'s conversation's plans", "Whether it was reset is unknown; resetting it again is safe."), nil
	}
	return jsonResult(map[string]any{
		"handle": seat.Handle(), "turn_id": done.Turn, "conversation": done.Conversation,
		"harness": done.Harness, "outcome": string(done.Outcome), "recorded": done.Recorded,
		"applies": "It applies from the conversation's next launch; a job running now keeps its plans until it ends.",
	})
}
