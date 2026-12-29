package try

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/growth"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/ask"
	"github.com/crewlet/crewlet/internal/module/call"
	"github.com/crewlet/crewlet/internal/module/plan"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/tools"
	"github.com/crewlet/crewlet/internal/words"
)

// someone is the handle of the one agent there is. Where the module asks for a level the
// agent has the least that will do.
const someone = "agent"

// noReason stands where an agent says why it asks, for an author who gave none.
const noReason = "(what the agent says)"

// Call is one call of a tool.
type Call struct {
	Tool string         // or PRODUCT/TOOL
	Args map[string]any // nil for none
	Set  []string       // NAME=VALUE

	// Answer is a recorded answer of the app's, nil for none.
	Answer []byte
}

// Show writes what the engine makes of c. Its error is one of the file, the arguments or
// the recording, and says what to change.
func (c Call) Show(ctx context.Context, w io.Writer, d *module.Definition) error {
	d, def, err := Pick(d, c.Tool)
	if err != nil {
		return err
	}
	if def.By == module.ByProgram {
		return fmt.Errorf("the module's program answers %s, so its file can't say what is sent: run it with %s", def.Name, Kit)
	}
	set, err := Read(d, c.Set)
	if err != nil {
		return err
	}
	a, err := newApp(d, def, set)
	if err != nil {
		return err
	}
	if c.Answer != nil {
		if _, err := answerOf(c.Answer); err != nil {
			return fmt.Errorf("the recorded answer: %w", err)
		}
		a.answer = c.Answer
	}
	args := map[string]any{}
	for name, v := range c.Args {
		args[name] = v
	}
	if _, says := args[module.AskReason]; def.Asks != nil && !says {
		args[module.AskReason] = noReason
	}
	args = tools.ArgsOf(a.tool, false, args).Map()
	if faults := tools.CheckArgs(a.tool.Name(), a.tool.Parameters(), def.Given(args)); len(faults) > 0 {
		var why []string
		for _, f := range faults {
			why = append(why, f.Message)
		}
		return fmt.Errorf("the arguments are not what %s takes: %s", a.tool.Name(), strings.Join(why, "; "))
	}
	return a.show(ctx, w, args)
}

// app is a connection that nothing leaves: it draws what would be sent, and answers from
// the recording.
type app struct {
	of     *module.Definition
	def    *module.Tool
	set    *Settings
	caller *call.Caller
	tool   *builtin.ModuleTool
	turn   *turnctx.Turn
	answer []byte
}

func newApp(d *module.Definition, def *module.Tool, set *Settings) (*app, error) {
	o := call.Options{Definition: d, Connection: d.Name, Stored: set.stored}
	if d.Base != nil {
		base, err := call.New(call.Options{Definition: d.Base, Connection: d.Base.Name, Stored: set.based})
		if err != nil {
			return nil, err
		}
		o.Base = base
	}
	caller, err := call.New(o)
	if err != nil {
		return nil, err
	}
	a := &app{of: d, def: def, set: set, caller: caller,
		turn: &turnctx.Turn{RunID: "try", Seat: &org.Role{Name: someone, DeclaredHandle: someone}, Boundary: provenance.NewBoundary()}}
	base := ""
	if d.Base != nil {
		base = d.Base.Name
	}
	for _, t := range builtin.ModuleTools(a, unlogged{}, nil, d.Name, base, d) {
		if t.RawName() == def.Name {
			a.tool = t
		}
	}
	return a, nil
}

// Uses has the agent turned on there, with the level that the tool is from.
func (a *app) Uses(context.Context, string, string) (builtin.ModuleUse, error) {
	return builtin.ModuleUse{Of: a.of, On: true, Level: a.def.From}, nil
}

// LevelName is the name in the module's file, and empty for a level that its program lists.
func (a *app) LevelName(context.Context, string, string) (string, error) {
	if a.of.ListsLevels() {
		return "", nil
	}
	return a.of.LevelLabel(a.def.From), nil
}

// Send answers from the recording.
func (a *app) Send(ctx context.Context, _ string, r *module.Request, to call.For) (*call.Answer, error) {
	said, err := answerOf(a.answer)
	if err != nil {
		return nil, err
	}
	return a.caller.Recorded(ctx, r, to, &http.Response{StatusCode: said.status, Header: said.header, Body: io.NopCloser(bytes.NewReader(said.body))})
}

// Plan is what a node plans of a tool that its file writes down.
func (a *app) Plan(ctx context.Context, p *plan.Plan, t *module.Tool, to call.For) error {
	drawn, err := a.caller.Draw(ctx, &t.Request, to)
	if err != nil {
		return err
	}
	p.OfFile(*drawn, t, func(ctx context.Context, _ map[string]string) (*call.Answer, error) {
		return a.Send(ctx, "", &t.Request, to)
	})
	return nil
}

// Ask is of a program's tool, which [Call.Show] has refused.
func (a *app) Ask(context.Context, string, string, *module.Tool, map[string]any) (*ask.ToolAnswer, error) {
	return nil, errors.New("no program runs here")
}

// Hold is of a program's tool too.
func (a *app) Hold(context.Context, *plan.Plan) (func(), error) { return func() {}, nil }

func (a *app) show(ctx context.Context, w io.Writer, args map[string]any) error {
	to := call.For{Agent: someone, Args: a.def.Given(args)}
	drawn, err := a.caller.Draw(ctx, &a.def.Request, to)
	if err != nil {
		return a.set.without(err)
	}
	fmt.Fprintf(w, "%s\n\nWho has it: %s\n", a.tool.Name(), a.whoHasIt())
	binding := ""
	if a.def.Asks == nil {
		fmt.Fprintln(w, "Asks first: nobody")
	} else {
		if no := a.tool.BeforeHold(ctx, a.turn, args); no != nil {
			return errors.New(no.Output)
		}
		held, no := a.tool.PrepareHold(ctx, a.turn, args)
		if no != nil {
			return errors.New(no.Output)
		}
		binding = held.Binding
		fmt.Fprintf(w, "Asks first: an administrator, each time: %q\n", held.Question)
		if a.def.Asks.Final {
			fmt.Fprintln(w, "  Nobody can undo it.")
		}
	}
	// WHAT A FILE'S TOOL COSTS NOBODY CAN COUNT, so the reader refuses one that asks as a spend.
	fmt.Fprintf(w, "Counts against the company's limit of money: no\n\nSends: %s %s\n", drawn.Method, drawn.Address)
	for _, name := range slices.Sorted(headersOf(drawn.Header)) {
		fmt.Fprintf(w, "  %s: %s\n", name, drawn.Header[name])
	}
	for _, line := range a.signed() {
		fmt.Fprintf(w, "  %s\n", line)
	}
	if drawn.Body != "" {
		fmt.Fprintf(w, "  %s\n", strings.ReplaceAll(drawn.Body, "\n", "\n  "))
	}
	for _, place := range a.set.lacking() {
		fmt.Fprintf(w, "  %s has no value here, so what it stands in is left out: add -set %s=VALUE\n", place, place)
	}
	last := "whether " + at(a.of) + " takes the request, and whether the key may do it"
	if a.answer == nil {
		fmt.Fprintf(w, "\nNot shown: %s. No answer was given, so what the agent reads isn't either: add -answer FILE\n", last)
		return nil
	}
	if a.def.Asks != nil {
		ctx = tools.WithApproval(ctx, tools.Approval{By: "administrator", HeldID: "try", Binding: binding})
	}
	read, err := a.call(ctx, args)
	if err != nil {
		return err
	}
	how := "The agent reads"
	if read.Failed {
		how = "The agent reads, as a call that wasn't done"
	}
	fmt.Fprintf(w, "\n%s:\n%s\n\nNot shown: %s\n", how, read.Output, last)
	return nil
}

// call makes the call as a run of the agent's does.
func (a *app) call(ctx context.Context, args map[string]any) (tools.Result, error) {
	read, _, err := tools.Invoke(ctx, tools.Invocation{Name: a.tool.Name(), Tool: a.tool, Args: tools.ArgsOf(a.tool, false, args), AsSeat: true, Turn: a.turn, Where: "try"})
	return read, err
}

func headersOf(h map[string]string) func(func(string) bool) {
	return func(yield func(string) bool) {
		for name := range h {
			if !yield(name) {
				return
			}
		}
	}
}

// whoHasIt is which agents are given the tool.
func (a *app) whoHasIt() string {
	who, levels := "every agent that is turned on there", a.of.Levels()
	if a.of.NeedsOwn(a.def) {
		who = "every agent that has an account there"
	}
	if a.def.From != "" {
		from := slices.IndexFunc(levels, func(l module.Level) bool { return l.Value == a.def.From })
		var named []words.Said
		for _, l := range levels[max(from, 0):] {
			named = append(named, words.Said(fmt.Sprintf("%s (%s)", l.Label, l.Value)))
		}
		who = "agents with the access " + words.Or(named)
	} else if len(levels) > 0 {
		who = "agents of every level"
	}
	return who
}

// signed is what is added to the request on its way out, each secret by its name.
func (a *app) signed() []string {
	i := slices.IndexFunc(a.of.Auths, func(as module.Auth) bool { return as.Name == a.def.Request.As })
	if i < 0 {
		return []string{"nothing signs it"}
	}
	as := &a.of.Auths[i]
	var out []string
	add := func(format string, args ...any) { out = append(out, fmt.Sprintf(format, args...)) }
	for _, part := range []struct {
		where  string
		fields []module.Field
	}{{"%s: %s", as.Headers}, {"in the query: %s=%s", as.Query}, {"in the form: %s=%s", as.Form}, {"in the body: %s=%s", as.JSON}} {
		for _, f := range part.fields {
			add(part.where, f.Name, f.Value)
		}
	}
	if b := as.Basic; b != nil {
		add("Authorization: Basic, of %s and %s", b.User, b.Password)
	}
	if j := as.JWT; j != nil {
		add("{jwt} is a token signed with %s by %s, good for %s", j.Key, j.Algorithm, j.Lasts)
	}
	if h := as.HMAC; h != nil {
		add("{hmac} is the %s of %s under %s", h.Hash, h.Signs, h.Secret)
	}
	if s := as.SigV4; s != nil {
		with := s.Secret.String()
		if s.Certificate != nil {
			with = "a certificate made for " + s.Certificate.Name.String()
		}
		add("signed whole by Signature Version 4 for %s in %s, with %s", s.Service, s.Region, with)
	}
	return out
}

// unlogged is the access log of a call that nobody makes: it takes every step.
type unlogged struct{}

func (unlogged) Asked(context.Context, growth.Record) (bool, error)  { return true, nil }
func (unlogged) Made(context.Context, growth.Record) (bool, error)   { return true, nil }
func (unlogged) Void(context.Context, growth.Record) (bool, error)   { return true, nil }
func (unlogged) Failed(context.Context, growth.Record) (bool, error) { return true, nil }
func (unlogged) Applied(context.Context, growth.Record) (bool, error) {
	return true, nil
}
func (unlogged) Verdict(context.Context, growth.Step, growth.Record) (bool, error) {
	return true, nil
}
