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

	// Program is what a tool that the module's program answers is run with, nil for nothing.
	Program *Program
}

// Show writes what the engine makes of c. Its error is one of the file, the arguments or
// the recording, and says what to change.
func (c Call) Show(ctx context.Context, w io.Writer, d *module.Definition) error {
	d, def, err := Pick(d, c.Tool)
	if err != nil {
		return err
	}
	byProgram := def.By == module.ByProgram
	switch {
	case byProgram && c.Program == nil:
		return fmt.Errorf("the module's program answers %s, so its file can't say what is sent: build the program, record what "+
			"the app answers it, and name the folder with -answers DIR. Or run it with %s", def.Name, Kit)
	case byProgram && c.Answer != nil:
		return fmt.Errorf("the module's program answers %s, and may ask the app for several things: give their answers with -answers DIR, not -answer", def.Name)
	case byProgram && def.TakesFile():
		return fmt.Errorf("%s takes a file of the company's, and there is none here: run it with %s", def.Name, Kit)
	case !byProgram && c.Program != nil:
		return fmt.Errorf("%s is one request that the file writes down: give the app's answer with -answer FILE, not -answers", def.Name)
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
		if _, err = answerOf(c.Answer); err != nil {
			return fmt.Errorf("the recorded answer: %w", err)
		}
		a.answer = c.Answer
	}
	if byProgram {
		if a.asker, a.player, err = set.asker(c.Program, a.caller, def.From); err != nil {
			return err
		}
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
	if byProgram {
		return a.showProgram(ctx, w, args)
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

	// Of a program's tool: what asks it, what answers it, the last plan it made, and why it
	// gave no answer.
	asker  *ask.Asker
	player *player
	plan   *plan.Plan
	broke  error
}

// caller is a connection's with these settings, which holds no secret to sign with.
func (s *Settings) caller() (*call.Caller, error) {
	o := call.Options{Definition: s.of, Connection: s.of.Name, Stored: s.stored}
	if s.of.Base != nil {
		base, err := call.New(call.Options{Definition: s.of.Base, Connection: s.of.Base.Name, Stored: s.based})
		if err != nil {
			return nil, err
		}
		o.Base = base
	}
	return call.New(o)
}

func newApp(d *module.Definition, def *module.Tool, set *Settings) (*app, error) {
	caller, err := set.caller()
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
	return a.caller.SendRecorded(ctx, r, to, &http.Response{StatusCode: said.status, Header: said.header, Body: io.NopCloser(bytes.NewReader(said.body))})
}

// Plan is what a node plans of the tool, but for the company's caps of money.
func (a *app) Plan(ctx context.Context, p *plan.Plan, t *module.Tool, to call.For) error {
	if t.By == module.ByProgram {
		said, err := a.asker.Plan(ctx, to.Agent, t, to.Args)
		if a.broke = a.player.wrong(err); err != nil {
			return err
		}
		p.Take(said)
		a.plan = p
		return p.Through(ctx, a.player)
	}
	drawn, err := a.caller.Draw(ctx, &t.Request, to)
	if err != nil {
		return err
	}
	p.OfFile(*drawn, t, func(ctx context.Context, _ map[string]string) (*call.Answer, error) {
		return a.Send(ctx, "", &t.Request, to)
	})
	return nil
}

// Ask has the module's program answer the call.
func (a *app) Ask(ctx context.Context, _, agent string, t *module.Tool, args map[string]any) (*ask.ToolAnswer, error) {
	answer, err := a.asker.Tool(ctx, agent, t, args)
	a.broke = a.player.wrong(err)
	return answer, err
}

// Hold is of an account that no other call here is about.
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
	fmt.Fprintf(w, "\n%s:\n%s\n\nNot shown: %s\n", reads(&read), read.Output, last)
	return nil
}

// call makes the call as a run of the agent's does.
func (a *app) call(ctx context.Context, args map[string]any) (tools.Result, error) {
	read, _, err := tools.Invoke(ctx, tools.Invocation{Name: a.tool.Name(), Tool: a.tool, Args: tools.ArgsOf(a.tool, false, args), AsSeat: true, Turn: a.turn, Where: "try"})
	return read, err
}

// showProgram is show for a tool of the program's.
func (a *app) showProgram(ctx context.Context, w io.Writer, args map[string]any) error {
	var held builtin.HeldPrep
	var read *tools.Result
	if a.def.Asks != nil {
		if read = a.tool.BeforeHold(ctx, a.turn, args); read == nil {
			held, read = a.tool.PrepareHold(ctx, a.turn, args)
		}
	} else if said, err := a.call(ctx, args); err != nil {
		return err
	} else {
		read = &said
	}
	if a.broke != nil {
		return a.broke
	}
	fmt.Fprintf(w, "%s\n\nWho has it: %s\n", a.tool.Name(), a.whoHasIt())
	switch {
	case a.def.Asks == nil:
		fmt.Fprintln(w, "Asks first: nobody")
	case read == nil:
		fmt.Fprintf(w, "Asks first: an administrator, each time: %q\n", held.Question)
		if a.plan.Final {
			fmt.Fprintln(w, "  Nobody can undo it.")
		}
	case a.plan == nil:
		fmt.Fprintln(w, "Asks first: nobody, since the program refuses this call")
	default:
		fmt.Fprintln(w, "Asks first: nobody, since a call that only stops something is made at once")
	}
	money := "no"
	if a.plan != nil && a.plan.Money != nil {
		money = fmt.Sprintf("yes, %s %s a day, which the company's own limit may refuse", a.plan.Money.Adds, a.plan.Money.Currency)
	}
	fmt.Fprintf(w, "Counts against the company's limit of money: %s\n\n", money)
	a.player.writeAsked(w)
	if a.plan != nil {
		a.writePlan(w)
	}
	for _, place := range a.set.lacking() {
		fmt.Fprintf(w, "%s has no value here: add -set %s=VALUE\n", place, place)
	}
	a.set.writeUntold(w)
	if read == nil {
		ctx = tools.WithApproval(ctx, tools.Approval{By: "administrator", HeldID: "try", Binding: held.Binding})
		said, err := a.call(ctx, args)
		if err != nil {
			return err
		}
		read = &said
	}
	last := "whether " + at(a.of) + " answers like this today, and whether the key may do it"
	var none *unanswered
	switch missing := a.player.wrong(nil); {
	case errors.As(missing, &none):
		fmt.Fprintf(w, "\nNot shown: what the agent reads, since %v\n", none)
	default:
		fmt.Fprintf(w, "\n%s:\n%s\n", reads(read), read.Output)
	}
	fmt.Fprintf(w, "\nNot shown: %s\n", last)
	a.player.writeFiles(w)
	return nil
}

// writePlan writes what the program's plan sends, as an administrator reads it on the call's page.
func (a *app) writePlan(w io.Writer) {
	fmt.Fprintf(w, "\nThen it sends:\n")
	for _, s := range a.plan.Sends {
		if s.Does != "" {
			fmt.Fprintf(w, "  To %s:\n", s.Does)
		}
		fmt.Fprintf(w, "  %s %s\n    as %s\n", s.Method, s.Address, s.As)
		for _, name := range slices.Sorted(headersOf(s.Header)) {
			fmt.Fprintf(w, "    %s: %s\n", name, s.Header[name])
		}
		if s.Body != "" {
			fmt.Fprintf(w, "    %s\n", strings.ReplaceAll(s.Body, "\n", "\n    "))
		}
	}
}

// reads is how an answer is told to whoever isn't the agent.
func reads(r *tools.Result) string {
	if r.Failed {
		return "The agent reads, as a call that wasn't done"
	}
	return "The agent reads"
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
