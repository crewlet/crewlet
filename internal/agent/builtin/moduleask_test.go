package builtin_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/delegated"
	"github.com/crewlet/crewlet/internal/growth"
	"github.com/crewlet/crewlet/internal/module"
	modulecall "github.com/crewlet/crewlet/internal/module/call"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/sandboxtest"
	"github.com/crewlet/crewlet/internal/tools"
)

// deskLedger is the access log as a module's calls reach it.
type deskLedger struct {
	steps    []growth.Step
	records  []growth.Record
	answered bool  // whether the call has an answer already
	down     error // why nothing can be recorded
}

func (l *deskLedger) take(step growth.Step, r growth.Record) (bool, error) {
	if l.down != nil {
		return false, l.down
	}
	l.steps, l.records = append(l.steps, step), append(l.records, r)
	return true, nil
}

func (l *deskLedger) Asked(_ context.Context, r growth.Record) (bool, error) {
	return l.take(growth.StepAsked, r)
}

func (l *deskLedger) Verdict(_ context.Context, step growth.Step, r growth.Record) (bool, error) {
	if l.answered {
		return false, nil
	}
	return l.take(step, r)
}

func (l *deskLedger) Applied(_ context.Context, r growth.Record) (bool, error) {
	return l.take(growth.StepApplied, r)
}

func (l *deskLedger) Void(_ context.Context, r growth.Record) (bool, error) {
	return l.take(growth.StepVoid, r)
}

func (l *deskLedger) Failed(_ context.Context, r growth.Record) (bool, error) {
	return l.take(growth.StepFailed, r)
}

// refundDesk is a connection to the desk with levels, whose agent has the second, and a
// tool from there on that has an administrator allow each call.
func refundDesk(t *testing.T) (*oneConnection, *deskLedger, *builtin.ModuleTool) {
	t.Helper()
	desk, err := module.Parse([]byte(moduletest.Refunds()))
	if err != nil {
		t.Fatal(err)
	}
	o := &oneConnection{desk: desk, level: "operate", answer: &modulecall.Answer{Status: 200, Body: "refunded"},
		drawn: modulecall.Drawn{Method: "POST", Address: "https://desk.example.com/api/tickets/12/refunds",
			As: "agent", Own: true, Body: `{"note":"Sorry about that"}`}}
	log := &deskLedger{}
	for _, tool := range builtin.ModuleTools(o, log, "desk_eu", desk) {
		if tool.RawName() == "refund" {
			return o, log, tool
		}
	}
	t.Fatal("the desk has no refund")
	return nil, nil, nil
}

// money is what an agent says to the tool.
func money() map[string]any {
	return map[string]any{"ticket": "12", "note": "Sorry about that", "reason": "Charged twice."}
}

// holding holds a call of the tool for its approval, and answers what was asked.
func holding(t *testing.T, tool *builtin.ModuleTool, args map[string]any) (*askDesk, tools.Result, bool) {
	t.Helper()
	reg := tools.NewRegistry()
	if err := reg.RegisterWith(tool, tools.Origin(tool.Server()), tool.Annotations(), tool.Filing()...); err != nil {
		t.Fatal(err)
	}
	entry, _ := reg.Lookup(tool.Name())
	if !entry.ApprovalFixed || !entry.Held {
		t.Fatalf("it is filed as %+v, want every call held, and to its schema", entry)
	}
	desk := &askDesk{outcome: sandbox.AskRecorded}
	hold := builtin.NewCallHold(desk, callSeal(t), nil, nil, sandboxtest.Fleet(nil))
	res, held := hold.Hold(turnctx.WithJob(t.Context(), "launch-1"), asked(t), tools.HeldCall{Name: tool.Name(), Entry: entry, Args: args})
	return desk, res, held
}

// AN ADMINISTRATOR IS ASKED WHAT THE CALL IS, by the name of the connection it goes
// through: who, what, where and why, for a day and no longer. Nothing is sent, and the
// ask is on the access log.
func TestAModulesCallIsHeldForAnAdministrator(t *testing.T) {
	t.Parallel()
	o, log, tool := refundDesk(t)
	desk, res, held := holding(t, tool, money())
	if !held || res.Failed || len(desk.recorded) != 1 {
		t.Fatalf("it was not held: %q", res.Output)
	}
	ask := desk.recorded[0]
	if err := ask.Validate(); err != nil {
		t.Fatalf("what is held does not validate: %v", err)
	}
	h := ask.Held
	if h.Server != "desk_eu" || h.Raw != "refund" || h.Tool != "desk_eu_refund" || !h.Fixed || h.Digest != tool.Digest() {
		t.Errorf("the held call is %+v", h)
	}
	if h.Approvers != sandbox.HeldApproversAdmin || h.Act != string(delegated.KindSpend) || h.LapsesAt.IsZero() ||
		len(h.Binding) != 64 || h.Subject == "" || h.Delegation != nil {
		t.Errorf("it is put to %q as %q, until %v, bound to %q", h.Approvers, h.Act, h.LapsesAt, h.Binding)
	}
	if want := "May agent-cto refund ticket 12 at Acme Desk?"; ask.Question != want {
		t.Errorf("it asks %q, want %q", ask.Question, want)
	}
	for _, part := range []string{"`desk_eu_refund`", "Acme GmbH", "as itself", "can't be undone", "Sorry about that", "Charged twice"} {
		if !strings.Contains(ask.Context, part) {
			t.Errorf("beside the question there is no %q:\n%s", part, ask.Context)
		}
	}
	if o.sent != 0 || !slices.Equal(log.steps, []growth.Step{growth.StepAsked}) {
		t.Fatalf("%d requests were sent, and the log has %v", o.sent, log.steps)
	}
	if r := log.records[0]; r.HeldCall != h.ID || r.Turn == "" || r.Handle != "agent-cto" || r.Product != "desk_eu" ||
		r.Connection != "desk_eu" || r.Tool != "desk_eu_refund" || r.Class != growth.ClassSpend || r.Signer != growth.SignerOwn {
		t.Errorf("the ask is recorded as %+v", r)
	}
}

// NOBODY IS ASKED ABOUT A CALL THAT WOULD NOT BE MADE, and nothing is recorded of it.
func TestAModulesCallIsRefusedBeforeAnybodyIsAsked(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		change func(*oneConnection, map[string]any)
		class  tools.Refusal
		says   string
	}{
		"a lower level": {func(o *oneConnection, _ map[string]any) { o.level = "read" }, tools.RefusalForbidden,
			"it takes the access Operate at Acme Desk, and yours is Read"},
		"the least level, unsaid": {func(o *oneConnection, _ map[string]any) { o.level = "" }, tools.RefusalForbidden, "yours is Read"},
		"turned off":              {func(o *oneConnection, _ map[string]any) { o.off = true }, tools.RefusalForbidden, "not turned on"},
		"no reason":               {func(_ *oneConnection, args map[string]any) { args["reason"] = " " }, tools.RefusalInvalid, "`reason` is one line saying why"},
		"no connection":           {func(o *oneConnection, _ map[string]any) { o.unusable = errors.New("gone") }, tools.RefusalForbidden, "can't be used now"},
		"a setting that is not there": {func(o *oneConnection, _ map[string]any) { o.undrawn = &module.Missing{Place: "company.team"} },
			tools.RefusalConflict, "the company's Team at Acme Desk"},
	} {
		o, log, tool := refundDesk(t)
		args := money()
		c.change(o, args)
		desk, res, held := holding(t, tool, args)
		if held || !res.Failed || tools.RefusalOf(res) != c.class || !strings.Contains(res.Output, c.says) {
			t.Errorf("%s: held %v, %s: %s", name, held, tools.RefusalOf(res), res.Output)
		}
		if len(desk.recorded) != 0 || len(log.steps) != 0 || o.sent != 0 {
			t.Errorf("%s: %d asked, %v recorded, %d sent", name, len(desk.recorded), log.steps, o.sent)
		}
	}
}

// refunded makes the call once an administrator allowed it as it was when they were
// asked. between is what changes meanwhile.
func refunded(t *testing.T, between func(*oneConnection, *deskLedger)) (*oneConnection, *deskLedger, tools.Result) {
	t.Helper()
	o, log, tool := refundDesk(t)
	desk, res, held := holding(t, tool, money())
	if !held {
		t.Fatalf("it was not held: %s", res.Output)
	}
	h := desk.recorded[0].Held
	log.steps, log.records = nil, nil
	if between != nil {
		between(o, log)
	}
	ctx := tools.WithApproval(t.Context(), tools.Approval{By: "founder", HeldID: h.ID, Binding: h.Binding})
	res, err := tool.CallForTurn(ctx, asked(t), money())
	if err != nil {
		t.Fatal(err)
	}
	return o, log, res
}

// AN ALLOWED CALL IS MADE ONCE, AS IT WAS READ, and its answer is on the access log before
// anything is sent.
func TestAnAllowedCallIsMadeAsItWasRead(t *testing.T) {
	t.Parallel()
	o, log, res := refunded(t, nil)
	if res.Failed || o.sent != 1 || !strings.Contains(res.Output, "refunded") {
		t.Errorf("%d sent, and it answers %s", o.sent, res.Output)
	}
	if !slices.Equal(log.steps, []growth.Step{growth.StepAllowed, growth.StepApplied}) {
		t.Fatalf("the log has %v", log.steps)
	}
	allowed, applied := log.records[0], log.records[1]
	if allowed.Answerer != "founder" || applied.Answerer != "" || allowed.HeldCall == "" || allowed.HeldCall != applied.HeldCall ||
		allowed.Operation != applied.Operation || applied.Failure != "" {
		t.Errorf("the answer is recorded as %+v\nand the outcome as %+v", allowed, applied)
	}
}

// WHAT WAS ALLOWED IS NOT DONE WHERE IT IS NOT WHAT WOULD HAPPEN NOW, nor by an agent who
// may not any more. The log says which, and nothing is sent.
func TestAnAllowedCallThatChangedIsNotMade(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		between func(*oneConnection, *deskLedger)
		step    growth.Step
		failure growth.Failure
		says    string
	}{
		"another request": {func(o *oneConnection, _ *deskLedger) { o.drawn.Address += "?all=1" }, growth.StepVoid, "",
			"it would send something else now than the administrator allowed"},
		"another credential": {func(o *oneConnection, _ *deskLedger) { o.drawn.As, o.drawn.Own = "company", false }, growth.StepVoid, "",
			"something else now"},
		"an updated module": {func(o *oneConnection, _ *deskLedger) {
			d := *o.desk
			d.Tools = slices.Clone(d.Tools)
			d.Tools[len(d.Tools)-1].About = "Refund it twice."
			o.desk = &d
		}, growth.StepVoid, "", "was updated since you began"},
		"a lower level": {func(o *oneConnection, _ *deskLedger) { o.level = "read" }, growth.StepFailed, growth.FailureAccessLowered,
			"yours is Read"},
		"turned off": {func(o *oneConnection, _ *deskLedger) { o.off = true }, growth.StepFailed, growth.FailureAccessLowered, "not turned on"},
		"a setting that is gone": {func(o *oneConnection, _ *deskLedger) { o.undrawn = &module.Missing{Place: "company.team"} },
			growth.StepFailed, growth.FailureEngineError, "the company's Team"},
	} {
		o, log, res := refunded(t, c.between)
		if o.sent != 0 || !res.Failed || !strings.Contains(res.Output, c.says) {
			t.Errorf("%s: %d sent, and it answers %s", name, o.sent, res.Output)
		}
		if !slices.Equal(log.steps, []growth.Step{growth.StepAllowed, c.step}) || log.records[1].Failure != c.failure {
			t.Errorf("%s: the log has %v, the last with %q", name, log.steps, log.records[len(log.records)-1].Failure)
		}
	}
}

// AN ANSWER THAT IS NOT ON THE ACCESS LOG SENDS NOTHING, nor one where another stands.
func TestAnAnswerNobodyRecordedSendsNothing(t *testing.T) {
	t.Parallel()
	o, log, res := refunded(t, func(_ *oneConnection, log *deskLedger) { log.down = errors.New("no node keeps the log") })
	if o.sent != 0 || !res.Failed || !strings.Contains(res.Output, "could not be recorded") || len(log.steps) != 0 {
		t.Errorf("with no log %d were sent, %v recorded: %s", o.sent, log.steps, res.Output)
	}
	o, log, res = refunded(t, func(_ *oneConnection, log *deskLedger) { log.answered = true })
	if o.sent != 0 || !res.Failed || !strings.Contains(res.Output, "another answer already") || len(log.steps) != 0 {
		t.Errorf("with another answer %d were sent, %v recorded: %s", o.sent, log.steps, res.Output)
	}
	o, log, tool := refundDesk(t)
	for name, approval := range map[string]*tools.Approval{
		"nobody's": nil, "one of no held call": {By: "founder", Binding: "b"}, "one bound to nothing": {By: "founder", HeldID: "h"},
	} {
		ctx := t.Context()
		if approval != nil {
			ctx = tools.WithApproval(ctx, *approval)
		}
		if res, err := tool.CallForTurn(ctx, asked(t), money()); err != nil || tools.RefusalOf(res) != tools.RefusalForbidden {
			t.Errorf("%s: %v %s", name, err, res.Output)
		}
	}
	if o.sent != 0 || len(log.steps) != 0 {
		t.Errorf("without an approval %d were sent, and %v recorded", o.sent, log.steps)
	}
}

// WHAT BECAME OF AN ALLOWED CALL is on the log in words of its own, and one that may have
// been done all the same is never said to have failed.
func TestWhatBecameOfAnAllowedCallIsRecorded(t *testing.T) {
	t.Parallel()
	answered := func(o module.Outcome) error { return &modulecall.Error{Method: "POST", Outcome: o} }
	for name, c := range map[string]struct {
		err  error
		want growth.Failure
	}{
		"a refused credential": {answered(module.Refused), growth.FailureUnauthorized},
		"not allowed there":    {answered(module.Forbidden), growth.FailureUnauthorized},
		"asked to wait":        {answered(module.Busy), growth.FailureRateLimited},
		"no answer":            {answered(module.Down), growth.FailureVendorUnavailable},
		"nothing there":        {answered(module.Gone), growth.FailureVendorRefused},
		"a wrong request":      {answered(module.Wrong), growth.FailureVendorRefused},
		"out, with no answer":  {&modulecall.Error{Outcome: module.Down, Unsure: true, Err: context.DeadlineExceeded}, growth.FailureUnknownOutcome},
		"too late to go out":   {fmt.Errorf("desk_eu: %w", context.DeadlineExceeded), growth.FailureTimedOut},
		"anything else":        {errors.New("the address is not one of its hosts"), growth.FailureEngineError},
	} {
		_, log, res := refunded(t, func(o *oneConnection, _ *deskLedger) { o.err = c.err })
		if !res.Failed || !slices.Equal(log.steps, []growth.Step{growth.StepAllowed, growth.StepFailed}) || log.records[1].Failure != c.want {
			t.Errorf("%s: the log has %v and %q, want %q", name, log.steps, log.records[len(log.records)-1].Failure, c.want)
		}
	}
}

// A NO IS ON THE LOG TOO: by the administrator who said it, or by nobody where the time
// ran out, and also where what was asked about can't be drawn any more.
func TestACallThatWasDeniedIsRecorded(t *testing.T) {
	t.Parallel()
	for by, want := range map[string]growth.Step{"founder": growth.StepDenied, growth.EngineActor: growth.StepLapsed} {
		for _, undrawn := range []error{nil, errors.New("the connection is gone")} {
			o, log, tool := refundDesk(t)
			o.undrawn = undrawn
			ctx := tools.WithApproval(t.Context(), tools.Approval{By: by, HeldID: "h1", Binding: "b"})
			if err := tool.RecordDenied(ctx, asked(t), money()); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(log.steps, []growth.Step{want}) || o.sent != 0 {
				t.Fatalf("a no by %s is recorded as %v, and %d were sent", by, log.steps, o.sent)
			}
			r := log.records[0]
			if named := r.Answerer != ""; named != (want == growth.StepDenied) || r.HeldCall != "h1" || len(r.Operation) != 64 || r.Account == "" {
				t.Errorf("a no by %s is recorded as %+v", by, r)
			}
		}
	}
	_, log, tool := refundDesk(t)
	if err := tool.RecordDenied(t.Context(), asked(t), money()); err == nil || len(log.steps) != 0 {
		t.Errorf("a no to no held call said %v, and %v was recorded", err, log.steps)
	}
}

// AN AGENT IS TOLD THAT IT ASKS, and gives a reason. A tool that asks nobody is filed and
// offered as before.
func TestAToolThatAsksSaysSo(t *testing.T) {
	t.Parallel()
	_, _, refund := refundDesk(t)
	if !strings.Contains(refund.Description(), "An administrator is asked to allow each call") {
		t.Errorf("it says of itself: %s", refund.Description())
	}
	if faults := tools.CheckArgs(refund.Name(), refund.Parameters(), money()); len(faults) != 0 {
		t.Errorf("a whole call is refused: %v", faults)
	}
	args := money()
	delete(args, "reason")
	if faults := tools.CheckArgs(refund.Name(), refund.Parameters(), args); len(faults) == 0 {
		t.Error("a call that gives no reason is taken")
	}
	_, all := deskTools(t)
	report := all["desk_eu_report"]
	reg := tools.NewRegistry()
	if err := reg.RegisterWith(report, "desk_eu", report.Annotations(), report.Filing()...); err != nil {
		t.Fatal(err)
	}
	if entry, _ := reg.Lookup(report.Name()); entry.ApprovalFixed || !entry.Held || strings.Contains(report.Description(), "administrator") {
		t.Errorf("a tool that asks nobody is filed as %+v and says %s", entry, report.Description())
	}
}
