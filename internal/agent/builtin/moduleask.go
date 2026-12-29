package builtin

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/delegated"
	"github.com/crewlet/crewlet/internal/growth"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/ask"
	"github.com/crewlet/crewlet/internal/module/call"
	"github.com/crewlet/crewlet/internal/module/plan"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/tools"
	"github.com/crewlet/crewlet/internal/words"
)

// A MODULE'S TOOL THAT ASKS (`asks:` in its file) is held for an administrator (ADR-0171),
// and the engine makes the call once they allowed it. What they read and what is sent are
// one thing, the plan of the call ([plan.Plan]): the file's request filled in, or what the
// module's program answers that it comes to. It is made as the call is held, and again when
// it is allowed, and sent where both are the same.

// ModuleLedger is the access log's record of such a call, a step at a time
// (internal/engine's GrowthAudit, ADR-0171). first is false where the log holds
// another answer, or another outcome, of the same call already.
type ModuleLedger interface {
	Asked(ctx context.Context, r growth.Record) (first bool, err error)
	Made(ctx context.Context, r growth.Record) (first bool, err error)
	Verdict(ctx context.Context, step growth.Step, r growth.Record) (first bool, err error)
	Applied(ctx context.Context, r growth.Record) (first bool, err error)
	Void(ctx context.Context, r growth.Record) (first bool, err error)
	Failed(ctx context.Context, r growth.Record) (first bool, err error)
}

var (
	_ fixedTool    = (*ModuleTool)(nil)
	_ preparedTool = (*ModuleTool)(nil)
)

// Asks reports whether an administrator allows a call before it is made.
func (t *ModuleTool) Asks() bool { return t.def.Asks != nil }

// Approvers is an administrator alone, who has just signed in again.
func (t *ModuleTool) Approvers() string { return sandbox.HeldApproversAdmin }

// Act is the most that a call is asked as. What each comes to is its plan's to say.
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
func (t *ModuleTool) BeforeHold(ctx context.Context, turn *turnctx.Turn, args map[string]any) *tools.Result {
	if refusal := t.refusal(ctx, turn, args); refusal != nil {
		return refusal
	}
	if strings.TrimSpace(argString(args, module.AskReason)) == "" {
		r := refused(tools.RefusalInvalid, t.Name()+" didn't run: `"+module.AskReason+"` is one line saying why, which the "+
			"administrator reads. Nobody was asked, and nothing was sent.")
		return &r
	}
	return nil
}

// planned is one call of a tool that asks: one an administrator is asked about, by its
// held call's id, or one made at once, by its own.
type planned struct {
	turn       *turnctx.Turn
	args       map[string]any
	held, call string

	// binding is the plan that was allowed ([plan.Plan.Binding]).
	binding string
}

// record is a step of the call as p has it.
func (c planned) record(p *plan.Plan, done ...plan.Done) growth.Record {
	r := p.Record(done...)
	r.Turn, r.HeldCall, r.Call = c.turn.RunID, c.held, c.call
	return r
}

// PrepareHold plans the call for the administrator to read, and has it on the access
// log once it is held. A CALL THAT NOBODY HAS TO ALLOW, a pause for one, is made now: a
// brake never waits for somebody to sign in.
func (t *ModuleTool) PrepareHold(ctx context.Context, turn *turnctx.Turn, args map[string]any) (HeldPrep, *tools.Result) {
	args = t.def.Given(args)
	p, err := t.plan(ctx, turn, args)
	if err != nil {
		r := t.unplanned(ctx, turn, err)
		return HeldPrep{}, &r
	}
	if !p.Class.Held() {
		r := t.apply(ctx, planned{turn: turn, args: args, call: uuid.Must(uuid.NewV7()).String(), binding: p.Binding()}, p)
		return HeldPrep{}, &r
	}
	return HeldPrep{Binding: p.Binding(), Subject: p.Subject(), Question: p.Question(), Context: p.Context(), Act: p.Class.Act(),
		Held: func(ctx context.Context, heldID string) error {
			_, err := t.ledger.Asked(ctx, planned{turn: turn, held: heldID}.record(p))
			return err
		}}, nil
}

// plan is what a call in turn would change and send, and with an error what it says of
// itself. It is bound to whom the turn works for: a file it names is sent only where they
// may open it too, and no gate stands before a module's tool.
func (t *ModuleTool) plan(ctx context.Context, turn *turnctx.Turn, args map[string]any) (*plan.Plan, error) {
	to := call.For{Agent: turn.Handle(), Args: args}
	p := plan.Of(t.of, t.connection, t.def, to)
	return p, t.connections.Plan(bindCeiling(turnctx.WithPrincipal(ctx, turn), turn, t.requesters), p, t.def, to)
}

// unplanned is what the agent is told of a call that has no plan, so that nothing of it
// was sent.
func (t *ModuleTool) unplanned(ctx context.Context, turn *turnctx.Turn, err error) tools.Result {
	if more, ok := errors.AsType[*ask.Above](err); ok {
		return t.above(ctx, more)
	}
	if no, ok := errors.AsType[*plan.Capped](err); ok {
		return refusedBy(tools.RefusalForbidden, err, t.Name()+" didn't run: "+no.Said+"."+t.integrationSays(turn, no.State)+" Nothing was sent.")
	}
	if no, ok := errors.AsType[*ask.Refused](err); ok {
		return t.declined(turn, no)
	}
	if no, ok := errors.AsType[*growth.Refusal](err); ok { // Of a file that it names.
		return refusedBy(fileRefusals[no.Kind], err, t.Name()+" didn't run: "+no.Said+" Nothing was sent.")
	}
	return t.unanswered(ctx, turn, err)
}

// above is what the agent is told of a call that comes to more than the tool asks for: to
// call one that asks for no more than it has to, where it is offered one (ADR-0214). Only
// what the program plans can be the same call.
func (t *ModuleTool) above(ctx context.Context, more *ask.Above) tools.Result {
	var instead []words.Said
	for _, class := range module.Asks { // The least first.
		if class.Rank() < more.Class.Rank() {
			continue
		}
		for _, other := range t.of.Tools {
			called := module.ToolName(t.connection, other.Name)
			if other.By == module.ByProgram && other.Asks != nil && other.Asks.For == class && tools.Offers(ctx, called) {
				instead = append(instead, words.Said(called))
			}
		}
		if len(instead) > 0 {
			break
		}
	}
	then := "None of your tools at " + t.of.Title + " asks for that. Nothing was sent, and trying again changes nothing."
	if len(instead) > 0 {
		then = "Call " + words.Or(instead) + " instead. Nothing was sent."
	}
	return refused(tools.RefusalForbidden, fmt.Sprintf("%s didn't run: this call is %s, and %s asks an administrator for %s at most. %s",
		t.Name(), more.Class, t.Name(), more.Most, then))
}

// allowed makes a call that an administrator allowed: never one nobody was asked
// about, and never one that would do something else than they read.
func (t *ModuleTool) allowed(ctx context.Context, turn *turnctx.Turn, args map[string]any) tools.Result {
	approval, ok := tools.ApprovalOf(ctx)
	if !ok || approval.HeldID == "" || approval.Binding == "" {
		return refused(tools.RefusalForbidden, t.Name()+" didn't run: an administrator allows a call of it first, and "+
			"nobody was asked about this one. Nothing was sent.")
	}
	c := planned{turn: turn, args: args, held: approval.HeldID, binding: approval.Binding}
	agent := turn.Handle()
	refusal := t.refusal(ctx, turn, args)
	p, err := plan.Of(t.of, t.connection, t.def, call.For{Agent: agent, Args: args}), error(nil)
	if refusal == nil {
		p, err = t.plan(ctx, turn, args)
	}
	// THE ANSWER FIRST, then one outcome, whichever way the call ends.
	r := c.record(p)
	if no := t.answered(ctx, r, approval.By); no != nil {
		return *no
	}
	switch {
	case refusal != nil:
		step := t.ledger.Void // The module was updated since, so the tool may do something else.
		if errors.Is(refusal.Cause, tools.RefusalForbidden) {
			r.Failure, step = growth.FailureAccessLowered, t.ledger.Failed
		}
		t.outcome(ctx, step, r)
		return *refusal
	case err != nil:
		return t.stopped(ctx, c, p, err)
	}
	return t.apply(ctx, c, p)
}

// apply sends what p plans, where that is still what was allowed, and has what came of it
// on the access log.
//
// WHAT A PROGRAM PLANNED IS PLANNED AGAIN UNDER ITS ACCOUNT'S LEASE, which every other
// such call waits for, on every node: so none is made on what another one changed a
// moment ago. What the file writes down reads nothing, and needs no lease.
func (t *ModuleTool) apply(ctx context.Context, c planned, p *plan.Plan) tools.Result {
	if !p.Holds(c.binding) {
		return t.moved(ctx, c, p)
	}
	within := ctx
	if t.def.By == module.ByProgram {
		release, err := t.connections.Hold(ctx, p)
		if err != nil {
			return t.unheld(ctx, c, p, err)
		}
		defer release()
		// NOTHING ACTS ONCE THE LEASE COULD LAPSE. What is recorded takes the caller's time.
		bounded, cancel := context.WithTimeout(ctx, growth.ApplyBound)
		defer cancel()
		within = bounded
		if p, err = t.plan(within, c.turn, c.args); err != nil {
			return t.stopped(ctx, c, p, err)
		}
		if !p.Holds(c.binding) {
			return t.moved(ctx, c, p)
		}
	}
	done, left := p.Make(within)
	if left != nil {
		log.WarnContext(ctx, "module_call_left_begun", "tool", t.Name(), "account", p.Account.ID, "error", left.Error())
	}
	r := c.record(p, done...)
	switch {
	case r.Failure != "":
		t.failed(ctx, c, r, done)
	case c.held != "":
		t.outcome(ctx, t.ledger.Applied, r)
	default:
		t.outcome(ctx, t.ledger.Made, r)
	}
	if p.Staged && r.Failure != "" {
		return t.undone(ctx, c.turn, done, left)
	}
	return t.became(ctx, c.turn, p, done)
}

// failed records a call that came to nothing. One that nobody was asked about, and of
// which nothing went out, never was.
func (t *ModuleTool) failed(ctx context.Context, c planned, r growth.Record, done []plan.Done) {
	if c.held != "" || slices.ContainsFunc(done, func(d plan.Done) bool { return d.Outcome != plan.NotSent }) {
		t.outcome(ctx, t.ledger.Failed, r)
	}
}

// stopped is a call that can't be planned any more. One that is refused by now, by the
// program, because it comes to more than the tool asks for or because its file can't be
// sent, is something that changed since. One past the company's caps failed at those.
func (t *ModuleTool) stopped(ctx context.Context, c planned, p *plan.Plan, err error) tools.Result {
	r := c.record(p)
	_, no := errors.AsType[*ask.Refused](err)
	file, unfound := errors.AsType[*growth.Refusal](err)
	if no || unfound && file.Kind != growth.RefusedUnavailable {
		t.void(ctx, c, r)
	} else {
		r.Failure = plan.FailureOf(err)
		t.failed(ctx, c, r, nil)
	}
	return t.unplanned(ctx, c.turn, err)
}

// moved is a call that comes to something else by now.
func (t *ModuleTool) moved(ctx context.Context, c planned, p *plan.Plan) tools.Result {
	t.void(ctx, c, c.record(p))
	if c.held == "" {
		return refused(tools.RefusalConflict, t.Name()+" didn't run: what it changes moved while the call was made. Nothing was "+
			"sent. Call it again.")
	}
	since := "a setting of " + t.of.Title + "'s"
	if t.def.By == module.ByProgram {
		since = "what it changes, or " + since + ","
	}
	return refused(tools.RefusalConflict, t.Name()+" didn't run: it would do something else now than the administrator allowed, "+
		"since "+since+" changed. Nothing was sent. Call it again to ask about it as it is now.")
}

// void records an allowed call that would do something else by now.
func (t *ModuleTool) void(ctx context.Context, c planned, r growth.Record) {
	if c.held != "" {
		t.outcome(ctx, t.ledger.Void, r)
	}
}

// unheld is a call whose account another one is changing, or whose lease nobody could
// give.
func (t *ModuleTool) unheld(ctx context.Context, c planned, p *plan.Plan, err error) tools.Result {
	r := c.record(p)
	r.Failure = growth.FailureEngineError
	t.failed(ctx, c, r, nil)
	if errors.Is(err, growth.ErrActHeld) {
		return refusedBy(tools.RefusalUnavailable, err, t.Name()+" didn't run: another change in the same account at "+t.of.Title+
			" is being made. Nothing was sent. Call it again.")
	}
	return nodeFailure(ctx, t.Name(), err, t.Name()+" didn't run", "Nothing was sent.")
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

// moduleDone is what became of a call that is several requests.
type moduleDone struct {
	Note     string          `json:"note"`
	Requests []moduleRequest `json:"requests"`
}

type moduleRequest struct {
	Does   string       `json:"does" untrusted:"name"`
	State  plan.Outcome `json:"state,omitempty"` // `outcome` is a write to the engine's own estate
	Answer string       `json:"answer,omitempty" untrusted:"fence"`

	// Why is the engine's sentence, with the app's own quoted in it.
	Why string `json:"why,omitempty"`
}

// became is what the agent is told of a call once its requests are done.
func (t *ModuleTool) became(ctx context.Context, turn *turnctx.Turn, p *plan.Plan, done []plan.Done) tools.Result {
	if len(done) == 1 {
		if done[0].Err != nil {
			return t.failure(ctx, turn, done[0].Err)
		}
		return t.said(ctx, turn, done[0].Reads, done[0].Whole, done[0].Answer)
	}
	all, made, sent := moduleDone{}, 0, false
	var cause error
	for _, d := range done {
		one := moduleRequest{Does: d.Does, State: d.Outcome}
		if d.Outcome == plan.Made {
			made++
			one.Answer = parts(d.Reads, d.Whole, d.Answer)
		} else if d.Err != nil {
			why, of := t.oneFailed(ctx, turn, d.Err)
			if one.Why = why; cause == nil || d.Outcome == plan.Unknown {
				cause = of
			}
		}
		sent = sent || d.Outcome == plan.Made || d.Outcome == plan.Unknown
		all.Requests = append(all.Requests, one)
	}
	all.Note = fmt.Sprintf("%s did %d of %d.", t.of.Title, made, len(done))
	if made < len(done) {
		if !p.Each {
			all.Note += " The first that wasn't done stopped the rest."
		}
		if sent {
			all.Note += " Look at what is there before you call it again, since it could then be done twice."
		}
	}
	res, err := vendorAnswer(ctx, turn, turn.Handle(), t.Name(), all, "")
	if err == nil && res.Failed {
		for i := range all.Requests {
			all.Requests[i].Answer = "" // It was done, whatever can be shown of it.
		}
		all.Note += " What it said is too long to show."
		res, err = vendorAnswer(ctx, turn, turn.Handle(), t.Name(), all, "")
	}
	if err != nil {
		return faulted(ctx, t.Name(), err, t.Name()+": what came of it can't be shown. "+all.Note)
	}
	if cause != nil {
		res.Failed, res.Cause = true, cause
	}
	return res
}

// undone is what the agent is told of a staged call that was not done: the request that
// stopped it, and why. IT IS ONE THING, and so are the words of it: nothing was changed, or
// nobody knows whether all of it was.
func (t *ModuleTool) undone(ctx context.Context, turn *turnctx.Turn, done []plan.Done, left error) tools.Result {
	d := done[slices.IndexFunc(done, func(d plan.Done) bool { return d.Outcome != plan.Made })]
	why, cause := t.oneFailed(ctx, turn, d.Err)
	all := moduleDone{Note: "Nothing was changed: one request on the way was not done.", Requests: []moduleRequest{{Does: d.Does, Why: why}}}
	switch {
	case errors.Is(cause, tools.ErrOutcomeUnknown):
		all.Note = "It may have been done. Look before you call it again, since it could then be done twice."
	case left != nil:
		all.Note += " What was begun may still be there, and takes no effect."
	}
	res, err := vendorAnswer(ctx, turn, turn.Handle(), t.Name(), all, "")
	if err != nil {
		return faulted(ctx, t.Name(), err, t.Name()+": what came of it can't be shown. "+all.Note)
	}
	res.Failed, res.Cause = true, cause
	return res
}

// RecordDenied records that an administrator denied the call, or that nobody answered
// it in time.
func (t *ModuleTool) RecordDenied(ctx context.Context, turn *turnctx.Turn, args map[string]any) error {
	approval, ok := tools.ApprovalOf(ctx)
	if !ok || approval.HeldID == "" {
		return errors.New("builtin: a denied call of a module's tool names no held call")
	}
	p, _ := t.plan(ctx, turn, args) // What can't be planned now is recorded by what it says.
	step, answerer := growth.Denial(approval.By)
	r := planned{turn: turn, held: approval.HeldID}.record(p)
	r.Answerer = answerer
	_, err := t.ledger.Verdict(ctx, step, r)
	return err
}

// fileRefusals maps why a file a call names can't be sent onto the surface's refusals.
var fileRefusals = map[growth.RefusalKind]tools.Refusal{
	growth.RefusedForbidden: tools.RefusalForbidden, growth.RefusedInvalid: tools.RefusalInvalid,
	growth.RefusedNotFound: tools.RefusalNotFound, growth.RefusedConflict: tools.RefusalConflict,
	growth.RefusedUnavailable: tools.RefusalUnavailable,
}

// vendorAnswer renders what an app the engine asked said, every field answer
// declares fenced or named as its record.
func vendorAnswer(ctx context.Context, turn *turnctx.Turn, handle, tool string, answer any, narrowWith string) (tools.Result, error) {
	read := newForeignRead(turn, handle)
	declared, err := declaredIn(answer)
	if err != nil {
		return labelFault(ctx, tool, err), nil
	}
	label := provenance.VendorAnswer()
	if len(declared) > 0 {
		read.adopt(label)
	}
	for _, f := range declared {
		if f.kind == provenance.FieldFence && f.value.Kind() == reflect.String {
			read.fenceLabelled(f.path, label, f.value.String())
		}
	}
	return read.answer(ctx, tool, answer, narrowWith)
}
