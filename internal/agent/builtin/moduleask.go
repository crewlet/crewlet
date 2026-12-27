package builtin

import (
	"context"
	"errors"
	"strings"

	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/delegated"
	"github.com/crewlet/crewlet/internal/growth"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/call"
	"github.com/crewlet/crewlet/internal/module/plan"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/tools"
)

// A MODULE'S TOOL THAT ASKS (`asks:` in its file) is held for an administrator, as a
// growth tool is, and the engine makes the call once they allowed it. What they read
// and what is sent are one thing, the call drawn ([plan.Plan]). It is drawn as it is
// held, and again when it is allowed, and sent where both are the same.

// ModuleLedger is the access log's record of such a call, a step at a time
// (internal/engine's GrowthAudit, ADR-0171). first is false where the log holds
// another answer, or another outcome, of the same call already.
type ModuleLedger interface {
	GrowthAudit
	Verdict(ctx context.Context, step growth.Step, r growth.Record) (first bool, err error)
	Applied(ctx context.Context, r growth.Record) (first bool, err error)
	Void(ctx context.Context, r growth.Record) (first bool, err error)
	Failed(ctx context.Context, r growth.Record) (first bool, err error)
}

var (
	_ fixedTool    = (*ModuleTool)(nil)
	_ preparedTool = (*ModuleTool)(nil)
)

// Asks reports whether an administrator allows each call before it is made.
func (t *ModuleTool) Asks() bool { return t.def.Asks != nil }

// Approvers is an administrator alone, who has just signed in again.
func (t *ModuleTool) Approvers() string { return sandbox.HeldApproversAdmin }

// Act is the decision a call is asked as.
func (t *ModuleTool) Act() delegated.Kind { return t.def.Asks.For.Act() }

// Binding is empty: what a call is held to comes from [ModuleTool.PrepareHold].
func (t *ModuleTool) Binding(*turnctx.Turn, map[string]any) string { return "" }

// Subject is empty, as [ModuleTool.Binding] is.
func (t *ModuleTool) Subject(*turnctx.Turn, map[string]any) string { return "" }

// HeldWords are empty, as [ModuleTool.Binding] is.
func (t *ModuleTool) HeldWords(*turnctx.Turn, map[string]any) (string, string) {
	return "", ""
}

// BeforeHold refuses a call nobody has to be asked about, since it would not be made.
func (t *ModuleTool) BeforeHold(_ context.Context, turn *turnctx.Turn, args map[string]any) *tools.Result {
	if refusal := t.refusal(turn.Handle(), args); refusal != nil {
		return refusal
	}
	if strings.TrimSpace(argString(args, module.AskReason)) == "" {
		r := refused(tools.RefusalInvalid, t.Name()+" didn't run: `"+module.AskReason+"` is one line saying why, which the "+
			"administrator reads. Nobody was asked, and nothing was sent.")
		return &r
	}
	return nil
}

// PrepareHold draws the call for the administrator to read, and has it on the access
// log once it is held.
func (t *ModuleTool) PrepareHold(ctx context.Context, turn *turnctx.Turn, args map[string]any) (HeldPrep, *tools.Result) {
	p, err := t.draw(ctx, turn.Handle(), args)
	if err != nil {
		r := t.failure(ctx, turn, err)
		return HeldPrep{}, &r
	}
	return HeldPrep{Binding: p.Binding(), Subject: p.Subject(), Question: p.Question(), Context: p.Context(),
		Held: func(ctx context.Context, heldID string) error {
			_, err := t.ledger.Asked(ctx, recordOf(p, turn, heldID))
			return err
		}}, nil
}

// draw is what agent's call would send, and with an error what it says of itself.
func (t *ModuleTool) draw(ctx context.Context, agent string, args map[string]any) (*plan.Plan, error) {
	to := call.For{Agent: agent, Args: args}
	p := plan.Of(t.of, t.connection, t.def, to)
	return p, t.connections.Draw(ctx, p, &t.def.Request, to)
}

// recordOf is a step of the held call p was drawn for.
func recordOf(p *plan.Plan, turn *turnctx.Turn, heldID string) growth.Record {
	r := p.Record()
	r.Turn, r.HeldCall = turn.RunID, heldID
	return r
}

// allowed makes a call that an administrator allowed: never one nobody was asked
// about, and never one that would send something else than they read.
func (t *ModuleTool) allowed(ctx context.Context, turn *turnctx.Turn, args map[string]any) (tools.Result, error) {
	approval, ok := tools.ApprovalOf(ctx)
	if !ok || approval.HeldID == "" || approval.Binding == "" {
		return refused(tools.RefusalForbidden, t.Name()+" didn't run: an administrator allows each call of it first, and "+
			"nobody was asked about this one. Nothing was sent."), nil
	}
	p, unsent := t.draw(ctx, turn.Handle(), args)
	r := recordOf(p, turn, approval.HeldID)
	// THE ANSWER FIRST, then one outcome, whichever way the call ends.
	if refusal := t.answered(ctx, r, approval.By); refusal != nil {
		return *refusal, nil
	}
	if refusal := t.refusal(turn.Handle(), args); refusal != nil {
		step := t.ledger.Void // The module was updated since, so the tool may do something else.
		if errors.Is(refusal.Cause, tools.RefusalForbidden) {
			r.Failure, step = growth.FailureAccessLowered, t.ledger.Failed
		}
		t.outcome(ctx, step, r)
		return *refusal, nil
	}
	switch {
	case unsent != nil:
		r.Failure = growth.FailureEngineError
		t.outcome(ctx, t.ledger.Failed, r)
		return t.failure(ctx, turn, unsent), nil
	case !growth.BindingHolds(approval.Binding, p.Binding()):
		t.outcome(ctx, t.ledger.Void, r)
		return refused(tools.RefusalConflict, t.Name()+" didn't run: it would send something else now than the administrator "+
			"allowed, since a setting of "+t.of.Title+"'s changed. Nothing was sent. Call it again to ask about it as it is now."), nil
	}
	answer, err := t.connections.Send(ctx, t.connection, &t.def.Request, call.For{Agent: turn.Handle(), Args: args})
	if err != nil {
		r.Failure = failureOf(err)
		t.outcome(ctx, t.ledger.Failed, r)
		return t.failure(ctx, turn, err), nil
	}
	t.outcome(ctx, t.ledger.Applied, r)
	return t.said(ctx, turn, answer)
}

// answered records that by allowed the call. NOTHING IS SENT WITHOUT IT, nor where the
// log holds another answer already.
func (t *ModuleTool) answered(ctx context.Context, r growth.Record, by string) *tools.Result {
	r.Answerer = by
	first, err := t.ledger.Verdict(ctx, growth.StepAllowed, r)
	switch {
	case err != nil:
		res := nodeFailure(ctx, t.Name(), err, t.Name()+" didn't run: the administrator's answer could not be recorded",
			"Nothing was sent.")
		return &res
	case !first:
		res := refused(tools.RefusalForbidden, t.Name()+" didn't run: the call has another answer already, which stands. "+
			"Nothing was sent.")
		return &res
	}
	return nil
}

// outcome records what came of the call. It is made by then, or it never will be, and
// the agent is told so whatever the log says.
func (t *ModuleTool) outcome(ctx context.Context, step func(context.Context, growth.Record) (bool, error), r growth.Record) {
	if _, err := step(ctx, r); err != nil {
		log.ErrorContext(ctx, "module_call_unrecorded", "tool", r.Tool, "held_call", r.HeldCall, "error", err.Error())
	}
}

// failureOf is why a request got no yes, in the access log's words.
func failureOf(err error) growth.Failure {
	no, ok := errors.AsType[*call.Error](err)
	switch {
	case ok && no.Unsure:
		return growth.FailureUnknownOutcome
	case errors.Is(err, context.DeadlineExceeded):
		return growth.FailureTimedOut
	case !ok:
		return growth.FailureEngineError
	}
	switch no.Outcome {
	case module.Refused, module.Forbidden:
		return growth.FailureUnauthorized
	case module.Busy:
		return growth.FailureRateLimited
	case module.Down:
		return growth.FailureVendorUnavailable
	}
	return growth.FailureVendorRefused
}

// RecordDenied records that an administrator denied the call, or that nobody answered
// it in time.
func (t *ModuleTool) RecordDenied(ctx context.Context, turn *turnctx.Turn, args map[string]any) error {
	approval, ok := tools.ApprovalOf(ctx)
	if !ok || approval.HeldID == "" {
		return errors.New("builtin: a denied call of a module's tool names no held call")
	}
	p, _ := t.draw(ctx, turn.Handle(), args) // What can't be drawn now is recorded by what it says.
	step, answerer := growth.Call{Approver: approval.By}.Denial()
	r := recordOf(p, turn, approval.HeldID)
	r.Answerer = answerer
	_, err := t.ledger.Verdict(ctx, step, r)
	return err
}
