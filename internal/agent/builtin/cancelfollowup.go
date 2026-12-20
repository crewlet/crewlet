package builtin

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/tools"
	"github.com/crewlet/crewlet/internal/worklet"
)

// CancelFollowUpTool is the tool a person, or the seat itself, takes a seat's
// pending follow-up off with, its authority row's action.
const CancelFollowUpTool = string(authz.ActionFollowUpCancel)

// ErrFollowUpsNotYet is a follow-up's record refused because a node the
// executor log counts does not read it yet: written now, that node would hold
// its log back.
var ErrFollowUpsNotYet = errors.New("builtin: a node of the fleet does not read a follow-up's record yet")

// FollowUpCanceller takes a seat's pending follow-up off, as by: the engine,
// which writes the executor log's record (ADR-0212). A follow-up not pending
// is [executordomain.ErrNotFound]; a fleet a node of which reads no follow-up
// yet, [ErrFollowUpsNotYet].
type FollowUpCanceller interface {
	CancelFollowUp(ctx context.Context, by iam.Actor, handle string, id uuid.UUID) (statelog.Result, error)

	// FollowUps is handle's pending follow-ups, soonest first: whom one
	// works for joins the decision to cancel it.
	FollowUps(ctx context.Context, handle string, fresh statelog.Freshness) ([]executordomain.FollowUp, error)
}

// FollowUpCancelDeps are cancel_followup's dependencies.
type FollowUpCancelDeps struct {
	// Canceller is this node's engine. Nil omits the tool.
	Canceller FollowUpCanceller

	// Org is the company, resolved per call: a cancel names a seat of it.
	// Nil on a seat's registry, which reads the turn's chart.
	Org func() *org.Organization

	// Actor is who cancels: off the caller's own credential for a person
	// ([PrincipalActor]), the turn's seat for an agent. Required with
	// Canceller.
	Actor func(ctx context.Context, turn *turnctx.Turn) (Actor, error)
}

func (d FollowUpCancelDeps) serves() bool {
	return d.Canceller != nil && d.Actor != nil
}

// company is the chart a cancel resolves its seat on: the surface's, else the
// turn's.
func (d FollowUpCancelDeps) company(turn *turnctx.Turn) *org.Organization {
	if d.Org != nil {
		return d.Org()
	}
	if turn != nil {
		return turn.Org
	}
	return nil
}

// cancelFollowUp takes one of a seat's pending follow-ups off: it fires no
// more, on any node. Decided on the seat's CURRENT handle, as a pause is
// ([authz.ActionFollowUpCancel]): by the seat's lead or an admin, the person
// it works for, or the seat itself on its own. A turn it already started runs
// on.
type cancelFollowUp struct {
	deps      FollowUpCancelDeps
	authorize Authorizer
}

var (
	_ tools.SeatCallable   = (*cancelFollowUp)(nil)
	_ tools.DescribedAmong = (*cancelFollowUp)(nil)
)

func (t *cancelFollowUp) Name() string { return CancelFollowUpTool }

// Description is [cancelFollowUp.DescriptionAmong] for a reader offered
// nothing beside it.
func (t *cancelFollowUp) Description() string { return t.DescriptionAmong(nil) }

// DescriptionAmong is the tool as a reader offered the tools named in offered
// reads it: the list a follow-up's id is read off, and the harness note beside
// the tool that schedules, each named where the reader holds that tool, as a
// seat does, and a person's assistant, whose catalogue holds this one alone of
// the seat's three, does not (ADR-0214).
func (t *cancelFollowUp) DescriptionAmong(offered []string) string {
	listed, harness := "", ""
	if slices.Contains(offered, ListFollowUpsTool) {
		listed = " (" + ListFollowUpsTool + ")"
	}
	if slices.Contains(offered, ScheduleFollowUpTool) {
		harness = " " + harnessScheduling(ScheduleFollowUpTool)
	}
	return "Cancel a follow-up an agent seat scheduled for itself: it fires no more, on any " +
		"node. A turn it already started runs on. Name it by the follow-up's id, as the seat's " +
		"follow-ups list them" + listed + ", and a person names the seat too. An " +
		"agent cancels its own follow-ups alone: one whose work is done or no longer wanted." + harness
}

func (t *cancelFollowUp) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"handle": map[string]any{
				"type": "string",
				"description": "The handle of the agent seat that scheduled it. A person names it; " +
					"an agent's call is about its own seat and may leave it out.",
			},
			"followup_id": map[string]any{
				"type":        "string",
				"description": "The follow-up's id, as the seat's follow-ups list it.",
			},
		},
		"required": []any{"followup_id"},
	}
}

func (t *cancelFollowUp) Call(ctx context.Context, args map[string]any) (tools.Result, error) {
	return t.CallForTurn(ctx, nil, args)
}

func (t *cancelFollowUp) CallForTurn(ctx context.Context, turn *turnctx.Turn,
	args map[string]any) (tools.Result, error) {

	if !t.deps.serves() {
		return refusedBy(tools.RefusalUnavailable, waitless(),
			CancelFollowUpTool+" is unavailable: this surface was built without the executor log's writer."), nil
	}
	actor, err := t.deps.Actor(ctx, turn)
	if err != nil {
		return refusedBy(tools.RefusalForbidden, err, CancelFollowUpTool+
			" acts as the person whose credential calls it, and this call carries none."), nil
	}
	handle := strings.TrimPrefix(strings.TrimSpace(argString(args, "handle")), "@")
	rawID := strings.TrimSpace(argString(args, "followup_id"))
	if handle == "" && actor.Kind == worklet.AuthorAgent {
		// AN AGENT'S CALL IS ABOUT ITS OWN SEAT unless it names another,
		// which the table refuses it ([authz.ActionFollowUpCancel]).
		handle = actor.Handle
	}
	if handle == "" {
		return failedArg("handle", CancelFollowUpTool+" needs a `handle` — the agent seat's handle."), nil
	}
	id, idErr := uuid.Parse(rawID)
	if idErr != nil {
		//nolint:nilerr // A tool failure is a RESULT the caller reads, not a Go error.
		return failedArg("followup_id", fmt.Sprintf("%s needs a `followup_id` — the follow-up's id, "+
			"as the seat's follow-ups list it; %q is none.", CancelFollowUpTool, clip(rawID))), nil
	}
	// DECIDED ON THE SEAT'S RESOLVED HANDLE, a handle naming none as typed,
	// which nobody leads, so the refusal never says whether the seat exists.
	var seat *org.Role
	if company := t.deps.company(turn); company != nil {
		seat = company.AgentSeatByHandle(handle)
	}
	object := authz.Object{Kind: authz.KindPerson, Owner: handle}
	if seat != nil {
		object.Owner = seat.Handle()
	}
	refusal := askAuthority(ctx, t.authorize, authz.ActionFollowUpCancel, object)
	if refusal != nil && seat != nil && actor.Kind != worklet.AuthorAgent {
		// WHOM IT WORKS FOR, read only for a person the seat's own arms
		// refused: they may take off a follow-up that works for them.
		named, readErr := t.worksFor(ctx, seat.Handle(), id)
		if readErr != nil {
			return nodeFailure(ctx, CancelFollowUpTool, readErr, "Could not read "+seat.Handle()+
				"'s follow-ups", "Nothing was cancelled."), nil
		}
		if named != nil {
			object.Named = named
			refusal = askAuthority(ctx, t.authorize, authz.ActionFollowUpCancel, object)
		}
	}
	if refusal != nil {
		return *refusal, nil
	}
	if seat == nil {
		return refused(tools.RefusalNotFound, fmt.Sprintf("No agent seat has the handle %q, so it has "+
			"no follow-up to cancel.", clip(handle))), nil
	}
	by := iam.Actor{Name: actor.Handle, Kind: iam.ActorKind(actor.Kind), OperatorID: actor.OperatorID}
	done, err := t.deps.Canceller.CancelFollowUp(ctx, by, seat.Handle(), id)
	switch {
	case errors.Is(err, executordomain.ErrNotFound):
		return refusedBy(tools.RefusalNotFound, err, fmt.Sprintf("%s holds no pending follow-up %s: it "+
			"fired its last, was cancelled, or never was. Its follow-ups list the pending ones.",
			seat.Handle(), id)), nil
	case errors.Is(err, ErrFollowUpsNotYet):
		return refusedBy(tools.RefusalUnavailable, waits(), fmt.Sprintf("%s's follow-up was not "+
			"cancelled: %v. Try again once every node is upgraded.", seat.Handle(), err)), nil
	case err != nil:
		return nodeFailure(ctx, CancelFollowUpTool, err, "Could not cancel "+seat.Handle()+
			"'s follow-up", "Whether it was cancelled is unknown; its follow-ups say, and cancelling "+
			"it again is safe."), nil
	}
	return jsonResult(map[string]any{
		"handle": seat.Handle(), "followup_id": id.String(), "outcome": string(done.Outcome),
	})
}

// worksFor is the seat a person's call to cancel handle's follow-up id may be
// admitted as, named on the decision's object ([authz.Object.Named]): the
// seat requester the follow-up works for, none for one not pending or working
// for no seat. An agent's call is decided on its own seat alone
// ([authz.ActionFollowUpCancel]'s seatOwn), so it never reads this.
func (t *cancelFollowUp) worksFor(ctx context.Context, handle string, id uuid.UUID) ([]string, error) {
	pending, err := t.deps.Canceller.FollowUps(ctx, handle, seatRead)
	if err != nil {
		return nil, err
	}
	for _, f := range pending {
		if w := f.WorkingFor; f.ID == id && w != nil && w.Kind == types.WorkingForSeat && w.Seat != "" {
			return []string{w.Seat}, nil
		}
	}
	return nil, nil
}
