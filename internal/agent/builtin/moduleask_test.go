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
	"github.com/crewlet/crewlet/internal/module/ask"
	modulecall "github.com/crewlet/crewlet/internal/module/call"
	"github.com/crewlet/crewlet/internal/module/host"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/module/plan"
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

func (l *deskLedger) Made(_ context.Context, r growth.Record) (bool, error) {
	return l.take(growth.StepMade, r)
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
	for _, tool := range builtin.ModuleTools(o, log, nil, "desk_eu", "", desk) {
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
	if h.Approvers != sandbox.HeldApproversAdmin || h.Act != string(delegated.KindAccountAdmin) || h.LapsesAt.IsZero() ||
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
		r.Connection != "desk_eu" || r.Tool != "desk_eu_refund" || r.Class != growth.ClassAdmin || r.Signer != growth.SignerOwn {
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
			"it would do something else now than the administrator allowed, since a setting of Acme Desk's changed"},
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

// moving is a connection to the desk whose program plans what a move of tickets changes,
// and the tool for it. An administrator is asked where the plan says so. The plan is
// said's to change, and is made anew each time.
func moving(t *testing.T, said func(*ask.Plan)) (*oneConnection, *deskLedger, *builtin.ModuleTool) {
	t.Helper()
	desk, err := module.Parse([]byte(moduletest.Moves()))
	if err != nil {
		t.Fatal(err)
	}
	o := &oneConnection{desk: desk, level: "operate", answer: &modulecall.Answer{Status: 200, Doc: module.Doc{Body: map[string]any{"id": "m-7"}}}}
	id, err := module.ParsePath("id")
	if err != nil {
		t.Fatal(err)
	}
	o.plans = func(p *plan.Plan) error {
		o.leases = append(o.leases, "plan")
		planned := ask.Plan{Class: growth.ClassPublic, To: "move two tickets to the desk in Bonn", Account: ask.PlanAccount{ID: "team_3", Name: "Support"},
			Changes: []ask.PlanChange{{About: "Ticket 12", Fields: []ask.PlanField{{Name: "desk", Label: "Desk", Before: "Berlin", After: "Bonn"}}}}}
		both := []string{"12", "13"}
		for _, ticket := range both {
			planned.Writes = append(planned.Writes, ask.PlanWrite{To: "move ticket " + ticket, Answer: map[string]string{"move": id.String()},
				Reads: []module.Kept{{Name: "move", From: id}}})
		}
		if said != nil {
			said(&planned)
		}
		p.Take(&planned)
		p.Sends = nil
		for i, ticket := range both {
			p.Sends = append(p.Sends, plan.Send{Does: planned.Writes[i].To, Reads: planned.Writes[i].Reads,
				Drawn: modulecall.Drawn{Method: "PUT", Address: "https://desk.example.com/api/tickets/" + ticket, As: "company"},
				Now: func(ctx context.Context, ids map[string]string) (*modulecall.Answer, error) {
					sent := "send " + ticket
					if _, ends := ctx.Deadline(); !ends {
						sent += " with no end to it"
					}
					o.leases = append(o.leases, sent)
					return o.make(ctx, ids)
				}})
		}
		if undo := p.Sends[0]; planned.Staged {
			p.Undoes = &undo
		}
		return nil
	}
	log := &deskLedger{}
	for _, tool := range builtin.ModuleTools(o, log, nil, "desk_eu", "", desk) {
		if tool.RawName() == "move" {
			return o, log, tool
		}
	}
	t.Fatal("the desk has no move")
	return nil, nil, nil
}

// tickets is what an agent says to move.
func tickets() map[string]any {
	return map[string]any{"tickets": []any{"12", "13"}, "reason": "Bonn has them."}
}

// moved makes a planned call once an administrator allowed it as it was then.
func moved(t *testing.T, between func(*oneConnection, *deskLedger), said func(*ask.Plan)) (*oneConnection, *deskLedger, tools.Result) {
	t.Helper()
	o, log, tool := moving(t, said)
	desk, res, held := holding(t, tool, tickets())
	if !held {
		t.Fatalf("it was not held: %s", res.Output)
	}
	h := desk.recorded[0].Held
	log.steps, log.records, o.leases = nil, nil, nil
	if between != nil {
		between(o, log)
	}
	res, err := tool.CallForTurn(tools.WithApproval(t.Context(), tools.Approval{By: "founder", HeldID: h.ID, Binding: h.Binding}), asked(t), tickets())
	if err != nil {
		t.Fatal(err)
	}
	return o, log, res
}

// WHAT A PROGRAM PLANS IS WHAT AN ADMINISTRATOR IS ASKED: by the class the plan has, and
// not by the most its tool may ask for. Nothing is sent, and no lease is taken.
func TestAPlannedCallIsHeldForWhatItIs(t *testing.T) {
	t.Parallel()
	o, log, tool := moving(t, nil)
	desk, res, held := holding(t, tool, tickets())
	if !held || len(desk.recorded) != 1 {
		t.Fatalf("it was not held: %s", res.Output)
	}
	a := desk.recorded[0]
	if err := a.Validate(); err != nil {
		t.Fatalf("what is held does not validate: %v", err)
	}
	if a.Held.Act != string(delegated.KindPublicPost) || a.Question != "May agent-cto move two tickets to the desk in Bonn at Acme Desk?" ||
		!strings.Contains(a.Context, "Desk: Berlin → Bonn") || !strings.Contains(a.Context, "Bonn has them") {
		t.Errorf("it is asked for %q as %q, and beside it:\n%s", a.Held.Act, a.Question, a.Context)
	}
	if o.sent != 0 || !slices.Equal(o.leases, []string{"plan"}) || !slices.Equal(log.steps, []growth.Step{growth.StepAsked}) ||
		log.records[0].Class != growth.ClassPublic || log.records[0].Account != "team_3" {
		t.Errorf("it came to %v, and the log has %v: %+v", o.leases, log.steps, log.records)
	}
	if !strings.Contains(tool.Description(), "Another one is made at once.") {
		t.Errorf("it says of itself: %s", tool.Description())
	}

	o, log, tool = moving(t, nil)
	o.undrawn = &ask.Refused{Said: "Bonn takes no tickets."}
	if desk, res, held = holding(t, tool, tickets()); held || len(desk.recorded) != 0 || len(log.steps) != 0 || !res.Failed ||
		!strings.Contains(res.Output, `"Bonn takes no tickets."`) {
		t.Errorf("a call its program refuses: held %v, %v recorded: %s", held, log.steps, res.Output)
	}
	o.undrawn = &host.RunError{Module: "desk", Reason: host.Broke, Why: "it stopped"}
	if desk, res, held = holding(t, tool, tickets()); held || len(desk.recorded) != 0 || !strings.Contains(res.Output, "the Acme Desk integration failed") {
		t.Errorf("a program that fails: held %v: %s", held, res.Output)
	}
}

// A CALL THAT COMES TO MORE THAN ITS TOOL ASKS FOR IS ANOTHER TOOL'S. The agent is told
// which, of those it is offered: the ones that ask for the least of it, and none that sends
// one request of its own. Nobody is asked, and nothing is recorded.
func TestACallAboveItsToolIsSentToTheOneForIt(t *testing.T) {
	t.Parallel()
	desk, err := module.Parse([]byte(strings.Replace(moduletest.Moves(), "\nhosts:", "\nspend: {account: {label: Ad account}}\nhosts:", 1) + `  announce:
    about: Tell every customer.
    by: program
    asks: {for: public}
  buy:
    about: Buy seats.
    by: program
    asks: {for: spend}
  rent:
    about: Rent seats.
    by: program
    asks: {for: spend}
`))
	if err != nil {
		t.Fatal(err)
	}
	o, log := &oneConnection{desk: desk, level: "operate"}, &deskLedger{}
	all := builtin.ModuleTools(o, log, nil, "desk_eu", "", desk)
	announce := all[slices.IndexFunc(all, func(t *builtin.ModuleTool) bool { return t.RawName() == "announce" })]
	const none = "None of your tools at Acme Desk asks for that. Nothing was sent, and trying again changes nothing."
	for name, c := range map[string]struct {
		comesTo growth.Class
		without []string // of the connection's tools
		says    string
	}{
		"two that ask for it":            {growth.ClassSpend, nil, "Call desk_eu_buy or desk_eu_rent instead. Nothing was sent."},
		"one that asks for it":           {growth.ClassSpend, []string{"buy"}, "Call desk_eu_rent instead. Nothing was sent."},
		"only one that asks for more":    {growth.ClassSpend, []string{"buy", "rent"}, "Call desk_eu_move instead. Nothing was sent."},
		"only one with a request of its": {growth.ClassSpend, []string{"buy", "rent", "move"}, none},
		"none that asks for as much":     {growth.ClassAdmin, []string{"move"}, none},
	} {
		var offered []string
		for _, tool := range all {
			if !slices.Contains(c.without, tool.RawName()) {
				offered = append(offered, tool.Name())
			}
		}
		o.undrawn = &ask.Above{Class: c.comesTo, Most: growth.ClassPublic}
		hold, res := announce.PrepareHold(tools.WithOffered(t.Context(), offered), asked(t), map[string]any{"reason": "They ask."})
		want := "desk_eu_announce didn't run: this call is " + string(c.comesTo) + ", and desk_eu_announce asks an administrator for public at most. " + c.says
		if res == nil || !res.Failed || tools.RefusalOf(*res) != tools.RefusalForbidden || res.Output != want || hold.Binding != "" {
			t.Errorf("%s: it answers %+v, want %q", name, res, want)
		}
	}
	if len(log.steps) != 0 || o.sent != 0 {
		t.Errorf("%d were sent, and the log has %v", o.sent, log.steps)
	}
}

// AN ALLOWED PLAN IS MADE UNDER ITS ACCOUNT'S LEASE, planned once more in it, request after
// request, and the lease goes whatever came of it.
func TestAnAllowedPlanIsMadeUnderItsAccountsLease(t *testing.T) {
	t.Parallel()
	o, log, res := moved(t, nil, nil)
	if res.Failed || !strings.Contains(res.Output, "Acme Desk did 2 of 2.") || !strings.Contains(res.Output, "m-7") || strings.Contains(res.Output, "Look at") {
		t.Errorf("the agent reads: %s", res.Output)
	}
	if want := []string{"plan", "hold team_3", "plan", "send 12", "send 13", "release"}; !slices.Equal(o.leases, want) {
		t.Errorf("it came to %v, want %v", o.leases, want)
	}
	if !slices.Equal(log.steps, []growth.Step{growth.StepAllowed, growth.StepApplied}) || log.records[0].Answerer != "founder" ||
		log.records[1].HeldCall == "" || log.records[1].Call != "" {
		t.Errorf("the log has %v: %+v", log.steps, log.records)
	}
}

// WHAT MOVED SINCE THE YES IS NOT DONE, whether it moved before the lease or while it was
// waited for, and neither is what the program refuses by then.
func TestAPlanThatMovedIsNotMade(t *testing.T) {
	t.Parallel()
	busy := fmt.Errorf("%w: engine: another act", growth.ErrActHeld)
	for name, c := range map[string]struct {
		between func(*oneConnection, *deskLedger)
		leases  []string
		step    growth.Step
		failure growth.Failure
		says    string
	}{
		"before the lease": {func(o *oneConnection, _ *deskLedger) { elsewhere(o, 1, munich) }, []string{"plan"}, growth.StepVoid, "",
			"since what it changes, or a setting of Acme Desk's, changed"},
		"while it was waited for": {func(o *oneConnection, _ *deskLedger) { elsewhere(o, 2, munich) }, []string{"plan", "hold team_3", "plan", "release"},
			growth.StepVoid, "", "it would do something else now than the administrator allowed"},
		"a request said to do more": {func(o *oneConnection, _ *deskLedger) {
			elsewhere(o, 1, func(p *plan.Plan) { p.Writes[0].To = "move ticket 12 and all like it" })
		}, []string{"plan"}, growth.StepVoid, "", "it would do something else now"},
		"another part of its answer read": {func(o *oneConnection, _ *deskLedger) {
			elsewhere(o, 1, func(p *plan.Plan) { p.Writes[0].Answer["move"] = "customer.name" })
		}, []string{"plan"}, growth.StepVoid, "", "it would do something else now"},
		"refused by now": {func(o *oneConnection, _ *deskLedger) { o.undrawn = &ask.Refused{Said: "Bonn is closed."} }, nil, growth.StepVoid, "",
			`"Bonn is closed."`},
		"more than its tool asks for by now": {func(o *oneConnection, _ *deskLedger) {
			o.undrawn = &ask.Above{Class: growth.ClassAdmin, Most: growth.ClassSpend}
		}, nil, growth.StepVoid, "", "this call is admin, and desk_eu_move asks an administrator for spend at most"},
		"a program that fails": {func(o *oneConnection, _ *deskLedger) {
			o.undrawn = &host.RunError{Reason: host.Broke, Why: "it stopped"}
		}, nil,
			growth.StepFailed, growth.FailureEngineError, "the Acme Desk integration failed"},
		"another change under way": {func(o *oneConnection, _ *deskLedger) { o.busy = busy }, []string{"plan"}, growth.StepFailed, growth.FailureEngineError,
			"another change in the same account at Acme Desk is being made"},
		"no lease to be had": {func(o *oneConnection, _ *deskLedger) { o.busy = errors.New("the store is away") }, []string{"plan"}, growth.StepFailed,
			growth.FailureEngineError, "didn't run"},
	} {
		o, log, res := moved(t, c.between, nil)
		if o.sent != 0 || !res.Failed || !strings.Contains(res.Output, c.says) {
			t.Errorf("%s: %d sent, and it answers %s", name, o.sent, res.Output)
		}
		if !slices.Equal(o.leases, c.leases) {
			t.Errorf("%s: it came to %v, want %v", name, o.leases, c.leases)
		}
		if !slices.Equal(log.steps, []growth.Step{growth.StepAllowed, c.step}) || log.records[1].Failure != c.failure {
			t.Errorf("%s: the log has %v, the last with %q", name, log.steps, log.records[len(log.records)-1].Failure)
		}
	}
}

// elsewhere has o plan something else from its nth plan on.
func elsewhere(o *oneConnection, nth int, change func(*plan.Plan)) {
	plans, n := o.plans, 0
	o.plans = func(p *plan.Plan) error {
		err := plans(p)
		if n++; n >= nth {
			change(p)
		}
		return err
	}
}

// munich has a plan move the tickets to another desk.
func munich(p *plan.Plan) { p.Target = "desk_munich" }

// NOBODY IS ASKED ABOUT WHAT NOBODY HAS TO ALLOW: it is made at once, as carefully, and is
// on the log as made. Where nothing went out there is nothing to record.
func TestWhatNobodyHasToAllowIsMadeAtOnce(t *testing.T) {
	t.Parallel()
	pause := func(p *ask.Plan) { p.Class, p.Changes = growth.ClassOperate, nil }
	o, log, tool := moving(t, pause)
	desk, res, held := holding(t, tool, tickets())
	if held || len(desk.recorded) != 0 || res.Failed || !strings.Contains(res.Output, "did 2 of 2") {
		t.Fatalf("it was held %v, and answers %s", held, res.Output)
	}
	if want := []string{"plan", "hold team_3", "plan", "send 12", "send 13", "release"}; !slices.Equal(o.leases, want) {
		t.Errorf("it came to %v, want %v", o.leases, want)
	}
	if !slices.Equal(log.steps, []growth.Step{growth.StepMade}) || log.records[0].Call == "" || log.records[0].HeldCall != "" ||
		log.records[0].Class != growth.ClassOperate {
		t.Errorf("the log has %v: %+v", log.steps, log.records)
	}

	o, log, tool = moving(t, pause)
	elsewhere(o, 2, munich)
	if _, res, _ = holding(t, tool, tickets()); o.sent != 0 || len(log.steps) != 0 || !strings.Contains(res.Output, "moved while the call was made") {
		t.Errorf("one that moved meanwhile: %d sent, %v recorded: %s", o.sent, log.steps, res.Output)
	}
	o, log, tool = moving(t, pause)
	o.err = &modulecall.Error{Method: "PUT", Status: 400, Outcome: module.Wrong}
	if _, res, _ = holding(t, tool, tickets()); !res.Failed || !slices.Equal(log.steps, []growth.Step{growth.StepFailed}) ||
		log.records[0].Failure != growth.FailureVendorRefused {
		t.Errorf("one that the app refuses is recorded as %v: %s", log.steps, res.Output)
	}
	o, log, tool = moving(t, pause)
	o.err = fmt.Errorf("desk_eu: %w", context.DeadlineExceeded)
	if _, res, _ = holding(t, tool, tickets()); !res.Failed || len(log.steps) != 0 {
		t.Errorf("one that never went out is recorded as %v: %s", log.steps, res.Output)
	}
}

// AN AGENT READS WHAT BECAME OF EACH REQUEST, and is never told that all failed where some
// was done, nor to call again without looking.
func TestAnAgentReadsWhatBecameOfEachRequest(t *testing.T) {
	t.Parallel()
	no := &modulecall.Error{Method: "PUT", Status: 403, Outcome: module.Forbidden, Says: "not yours"}
	unsure := &modulecall.Error{Method: "PUT", Outcome: module.Down, Unsure: true, Err: errors.New("cut off")}
	after := func(errs ...error) func(*oneConnection, *deskLedger) {
		return func(o *oneConnection, _ *deskLedger) {
			plans, n := o.plans, 0
			o.plans = func(p *plan.Plan) error {
				err := plans(p)
				for i := range p.Sends {
					p.Sends[i].Now = func(context.Context, map[string]string) (*modulecall.Answer, error) {
						if n++; errs[n-1] != nil {
							return nil, errs[n-1]
						}
						return o.answer, nil
					}
				}
				return err
			}
		}
	}
	for name, c := range map[string]struct {
		errs    []error
		each    bool
		step    growth.Step
		unknown bool
		has     []string
		hasNot  string
	}{
		"the second refused": {[]error{nil, no}, false, growth.StepFailed, false, []string{"did 1 of 2.", "stopped the rest", "Look at what is there",
			"doesn't let this account do it", "not yours", "Who runs Acme Desk can change that", `"made"`, `"refused"`, "move ticket 12", "m-7"}, "Trying again"},
		"the first refused":       {[]error{no, nil}, false, growth.StepFailed, false, []string{"did 0 of 2.", `"refused"`, `"not_sent"`}, "Look at"},
		"no word of one":          {[]error{unsure, nil}, false, growth.StepFailed, true, []string{"did 0 of 2.", "no answer said whether it was done", `"unknown"`, "Look at what is there"}, "m-7"},
		"each by itself":          {[]error{no, nil}, true, growth.StepApplied, false, []string{"did 1 of 2.", `"refused"`, `"made"`}, "stopped the rest"},
		"one of them, unheard of": {[]error{no, unsure}, true, growth.StepFailed, true, []string{"did 0 of 2.", `"refused"`, `"unknown"`}, "stopped the rest"},
	} {
		_, log, res := moved(t, after(c.errs...), func(p *ask.Plan) { p.Each = c.each })
		if !res.Failed || errors.Is(res.Cause, tools.ErrOutcomeUnknown) != c.unknown {
			t.Errorf("%s: failed %v, for %v", name, res.Failed, res.Cause)
		}
		for _, part := range c.has {
			if !strings.Contains(res.Output, part) {
				t.Errorf("%s: the agent reads nothing of %q:\n%s", name, part, res.Output)
			}
		}
		if strings.Contains(res.Output, c.hasNot) {
			t.Errorf("%s: the agent reads %q:\n%s", name, c.hasNot, res.Output)
		}
		if last := log.steps[len(log.steps)-1]; last != c.step {
			t.Errorf("%s: it is recorded as %s", name, last)
		}
	}

	_, _, res := moved(t, func(o *oneConnection, _ *deskLedger) {
		o.answer.Doc.Body = map[string]any{"id": strings.Repeat("m", 200<<10)}
	}, nil)
	if res.Failed || strings.Contains(res.Output, "mmmm") || !strings.Contains(res.Output, "too long to show") || !strings.Contains(res.Output, "did 2 of 2") {
		t.Errorf("what is too long to show reads: %.400s", res.Output)
	}
}

// AN AGENT READS OF A STAGED CALL AS OF ONE THING: it was done, or nothing was changed, or
// nobody knows. What the requests before had made is not told, since none of it is in effect.
//
// Mutation: tell it as several requests, and an agent goes to look for what was thrown away.
func TestAnAgentReadsAStagedCallAsOneThing(t *testing.T) {
	t.Parallel()
	no := &modulecall.Error{Method: "PUT", Status: 403, Outcome: module.Forbidden, Says: "not yours"}
	unsure := &modulecall.Error{Method: "PUT", Outcome: module.Down, Unsure: true, Err: errors.New("cut off")}
	const looks, left = "Look before you call it again", "What was begun may still be there"
	for name, c := range map[string]struct {
		errs    []error // of each request, and of the one that undoes them
		undone  int     // how many requests go out in all
		step    growth.Step
		failure growth.Failure
		has     []string
		hasNot  []string
	}{
		"done": {[]error{nil, nil, nil}, 2, growth.StepApplied, "", []string{"did 2 of 2.", "m-7"}, []string{looks, left, "Nothing was changed"}},
		"the last refused": {[]error{nil, no, nil}, 3, growth.StepFailed, growth.FailureUnauthorized,
			[]string{"Nothing was changed", "move ticket 13", "not yours", "Who runs Acme Desk can change that"}, []string{"did 1 of 2", "move ticket 12", "m-7", looks, left, `"state"`}},
		"no word of the first": {[]error{unsure, nil, nil}, 2, growth.StepFailed, growth.FailureVendorUnavailable,
			[]string{"Nothing was changed", "move ticket 12", "doesn't answer, or failed"}, []string{looks, left, "move ticket 13"}},
		"not thrown away": {[]error{nil, no, unsure}, 3, growth.StepFailed, growth.FailureUnauthorized,
			[]string{"Nothing was changed", left, "takes no effect"}, []string{looks, "m-7"}},
		"no word of the last": {[]error{nil, unsure, nil}, 2, growth.StepFailed, growth.FailureUnknownOutcome,
			[]string{"It may have been done", looks, "move ticket 13"}, []string{"Nothing was changed", left, "m-7"}},
	} {
		sent := 0
		_, log, res := moved(t, func(o *oneConnection, _ *deskLedger) {
			plans := o.plans
			o.plans = func(p *plan.Plan) error {
				err := plans(p)
				sent = 0
				for i, s := range []*plan.Send{&p.Sends[0], &p.Sends[1], p.Undoes} {
					s.Now = func(context.Context, map[string]string) (*modulecall.Answer, error) {
						if sent++; c.errs[i] != nil {
							return nil, c.errs[i]
						}
						return o.answer, nil
					}
				}
				return err
			}
		}, func(p *ask.Plan) { p.Staged = true })
		if res.Failed != (c.failure != "") || errors.Is(res.Cause, tools.ErrOutcomeUnknown) != (c.failure == growth.FailureUnknownOutcome) || sent != c.undone {
			t.Errorf("%s: failed %v, for %v, after %d requests", name, res.Failed, res.Cause, sent)
		}
		for _, part := range c.has {
			if !strings.Contains(res.Output, part) {
				t.Errorf("%s: the agent reads nothing of %q:\n%s", name, part, res.Output)
			}
		}
		for _, part := range c.hasNot {
			if strings.Contains(res.Output, part) {
				t.Errorf("%s: the agent reads %q:\n%s", name, part, res.Output)
			}
		}
		last := len(log.steps) - 1
		if log.steps[last] != c.step || log.records[last].Failure != c.failure {
			t.Errorf("%s: it is recorded as %s with %q", name, log.steps[last], log.records[last].Failure)
		}
	}
}

// AN AGENT READS THAT AN ANSWER SAYS NO ID: what was made stands, and what needed its id was
// not sent.
func TestAnAgentReadsThatAnAnswerSaysNoID(t *testing.T) {
	t.Parallel()
	_, log, res := moved(t, func(o *oneConnection, _ *deskLedger) {
		o.answer.Doc.Body = map[string]any{"id": "two words"}
		plans := o.plans
		o.plans = func(p *plan.Plan) error {
			err := plans(p)
			p.Sends[0].Name, p.Sends[1].Wants = "first", []string{"first.move"}
			return err
		}
	}, nil)
	for _, part := range []string{"did 1 of 2.", `"made"`, `"not_sent"`, "Acme Desk made the one before it, and its answer doesn't say its id", "Look at what is there"} {
		if !strings.Contains(res.Output, part) {
			t.Errorf("the agent reads nothing of %q:\n%s", part, res.Output)
		}
	}
	if last := len(log.steps) - 1; !res.Failed || log.steps[last] != growth.StepFailed || log.records[last].Failure != growth.FailureVendorUnavailable {
		t.Errorf("it is recorded as %v: %+v", log.steps, log.records)
	}
}
