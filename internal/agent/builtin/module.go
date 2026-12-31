package builtin

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/artifacts/manifest"
	"github.com/crewlet/crewlet/internal/mcp"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/ask"
	"github.com/crewlet/crewlet/internal/module/call"
	"github.com/crewlet/crewlet/internal/module/host"
	"github.com/crewlet/crewlet/internal/module/plan"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/seataccess"
	"github.com/crewlet/crewlet/internal/tools"
	"github.com/crewlet/crewlet/internal/tools/toolschema"
)

// THE TOOLS A MODULE GIVES AN AGENT. One call is one request the module's file writes
// down, which the engine fills, signs, sends and answers for ([call.Caller]), or a
// question to the module's program, which makes as many as it takes ([ask.Asker]).
// Nothing here knows the app. An agent has those of the connections it is turned on
// at, asked again as each call is made.
//
// FILED UNDER THE CONNECTION'S NAME as an MCP server's tools are under the
// server's ([tools.Origin]), so a harness defers them together, a company's
// limits hold them, and a write counts as an answer to whoever wrote to the
// agent through the same connection.

// ModuleConnections is the company's connections as they are now.
type ModuleConnections interface {
	// Uses is what agent has of connection. It fails where the company has no such
	// connection.
	Uses(ctx context.Context, connection, agent string) (ModuleUse, error)

	// LevelName is what the company calls the level that agent has at connection, empty where
	// it has none or nobody here knows its name.
	LevelName(ctx context.Context, connection, agent string) (string, error)

	// Send sends r as connection's.
	Send(ctx context.Context, connection string, r *module.Request, to call.For) (*call.Answer, error)

	// Ask has the program of connection's module answer agent's call of t.
	Ask(ctx context.Context, connection, agent string, t *module.Tool, args map[string]any) (*ask.ToolAnswer, error)

	// Plan has p be all that the call of t it is of would change, and holds what sends
	// it. Its error is an [*ask.Refused] where the module's program refuses the call, an
	// [*ask.Above] where the call comes to more than t asks for, and a [*plan.Capped] where
	// it spends more than the company lets its account.
	Plan(ctx context.Context, p *plan.Plan, t *module.Tool, to call.For) error

	// Hold keeps every other planned call from the account of p, on all nodes, until
	// release. Its error is a [growth.ErrActHeld] where another one has it.
	Hold(ctx context.Context, p *plan.Plan) (release func(), err error)
}

// ModuleUse is what an agent has of a connection.
type ModuleUse struct {
	// Of is the definition of the module it is to.
	Of *module.Definition

	// On is whether the agent is turned on there, and Level what it may do there,
	// empty for the module's first.
	On    bool
	Level string

	// AsCompany is an agent that works there as the company, where one may have an account of
	// its own. NotReady is one that is to have that and has not, and Waits what for, as far as
	// the engine knows, in words that may be the vendor's.
	AsCompany bool
	NotReady  bool
	Waits     string
}

// ModuleTool is one tool of a connection's.
type ModuleTool struct {
	connections ModuleConnections
	ledger      ModuleLedger
	requesters  Requesters
	connection  string
	base        string // the connection that one rests on, empty for none
	of          *module.Definition
	def         *module.Tool
	parameters  map[string]any
	digest      string
}

var (
	_ tools.SeatCallable = (*ModuleTool)(nil)
	_ heldTool           = (*ModuleTool)(nil)
)

// ModuleTools is each tool the definition d gives the agents of a connection, which rests
// on the one called base where d is a product's. ledger records the calls of those that
// ask an administrator first, and requesters say whom a turn works for, who has to be let
// at a file that such a call sends.
func ModuleTools(
	connections ModuleConnections, ledger ModuleLedger, requesters Requesters, connection, base string, d *module.Definition,
) []*ModuleTool {
	out := make([]*ModuleTool, 0, len(d.Tools))
	for i := range d.Tools {
		parameters := moduleParameters(&d.Tools[i])
		out = append(out, &ModuleTool{
			connections: connections, ledger: ledger, requesters: requesters, connection: connection, base: base,
			of: d, def: &d.Tools[i],
			parameters: parameters, digest: moduleDigest(d, &d.Tools[i], parameters),
		})
	}
	return out
}

// fileGiven is how an agent names a file, whatever the definition says of what it is for.
const fileGiven = " as " + manifest.FileRef + ": an asset of the artifact's, or a file of its live version."

// moduleParameters is the schema of a tool's arguments.
func moduleParameters(t *module.Tool) map[string]any {
	props := map[string]any{}
	var required []string
	for _, a := range t.Args {
		p := map[string]any{"type": "string", "description": a.About}
		switch a.Kind {
		case module.ArgNumber:
			p["type"] = "number"
		case module.ArgToggle:
			p["type"] = "boolean"
		case module.ArgList:
			p["type"], p["items"] = "array", map[string]any{"type": "string"}
		case module.ArgFile:
			p["description"] = strings.TrimSuffix(a.About, ".") + ". Give it" + fileGiven
		case module.ArgFiles:
			p["type"], p["items"], p["minItems"], p["maxItems"] = "array", map[string]any{"type": "string"}, 1, module.MaxFiles
			p["description"] = strings.TrimSuffix(a.About, ".") + ". Give each" + fileGiven
		}
		if len(a.Options) > 0 {
			p["enum"] = a.Options
		}
		props[a.Name] = p
		if !a.Optional {
			required = append(required, a.Name)
		}
	}
	if t.Asks != nil {
		props[module.AskReason] = map[string]any{"type": "string",
			"description": "Why, in one line, for the administrator who allows or denies the call."}
		required = append(required, module.AskReason)
	}
	return toolschema.Object(props, required...)
}

// moduleDigest names what a person who allows a call reads of t, and the
// version of the module that says it.
func moduleDigest(d *module.Definition, t *module.Tool, parameters map[string]any) string {
	shape, _ := json.Marshal(parameters) // plain maps and texts: it can't fail
	sum := sha256.Sum256([]byte(strings.Join([]string{d.Name, d.Version, t.Name, t.About, string(shape)}, "\x00")))
	return hex.EncodeToString(sum[:])
}

// Name is what an agent calls the tool: the connection's name and its own.
func (t *ModuleTool) Name() string { return module.ToolName(t.connection, t.def.Name) }

// Description is what the module's file says of the tool, and that it asks first where
// it does.
func (t *ModuleTool) Description() string {
	switch {
	case !t.Asks():
		return t.def.About
	case t.def.By == module.ByProgram:
		return t.def.About + " Where a call needs an administrator to allow it, they are asked, and your run is parked until " +
			"they answer. Another one is made at once."
	}
	return t.def.About + " An administrator is asked to allow each call, and your run is parked until they answer."
}

// Parameters is the schema a call is held to.
func (t *ModuleTool) Parameters() map[string]any { return t.parameters }

// Server is the connection, which stands where an MCP server's name does.
func (t *ModuleTool) Server() string { return t.connection }

// RawName is the module's own name for the tool, which a company's limits name
// it by.
func (t *ModuleTool) RawName() string { return t.def.Name }

// Digest is the definition a person who allows a call has read.
func (t *ModuleTool) Digest() string { return t.digest }

// Filing is how the registry files it beside its name and its hints.
func (t *ModuleTool) Filing() []tools.Option {
	if t.Asks() {
		return []tools.Option{tools.HeldToSchema, tools.AsksBeforeEveryCall}
	}
	return []tools.Option{tools.HeldToSchema}
}

// Annotations says whether a call changes something at the app. What a write
// may undo there no module says, so each is taken for one that can.
func (t *ModuleTool) Annotations() tools.Annotations {
	if !t.def.Request.Writes {
		return tools.Annotations{ReadOnly: mcp.Yes, OpenWorld: mcp.Yes}
	}
	return tools.Annotations{ReadOnly: mcp.No, Destructive: mcp.Yes, OpenWorld: mcp.Yes}
}

// Call refuses: only an agent's turn says whose call it is.
func (t *ModuleTool) Call(ctx context.Context, args map[string]any) (tools.Result, error) {
	return t.CallForTurn(ctx, nil, args)
}

// CallForTurn sends the tool's request for the agent whose turn it is, or asks the
// module's program, and hands the answer back in a fence.
func (t *ModuleTool) CallForTurn(ctx context.Context, turn *turnctx.Turn, args map[string]any) (tools.Result, error) {
	args = t.def.Given(args)
	if t.Asks() {
		return t.allowed(ctx, turn, args), nil
	}
	agent := turn.Handle()
	if refusal := t.refusal(ctx, turn, args); refusal != nil {
		return *refusal, nil
	}
	if t.def.By == module.ByProgram {
		return t.ask(ctx, turn, agent, args)
	}
	answer, err := t.connections.Send(ctx, t.connection, &t.def.Request, call.For{Agent: agent, Args: args})
	if err != nil {
		return t.failure(ctx, turn, err), nil
	}
	return t.said(ctx, turn, t.def.Answer, len(t.def.Answer) == 0, answer), nil
}

// ask has the module's program answer the call.
func (t *ModuleTool) ask(ctx context.Context, turn *turnctx.Turn, agent string, args map[string]any) (tools.Result, error) {
	answer, err := t.connections.Ask(ctx, t.connection, agent, t.def, args)
	if err != nil {
		return t.unanswered(ctx, turn, err), nil
	}
	if answer.Refused != nil {
		//nolint:nilerr // A program that refuses has answered, and the agent reads what it says.
		return t.declined(turn, answer.Refused), nil
	}
	return t.answer(ctx, turn, answer.Text()), nil
}

// declined is what the agent is told of a call that the module's program refuses.
func (t *ModuleTool) declined(turn *turnctx.Turn, no *ask.Refused) tools.Result {
	then := " Trying again changes nothing."
	if quoted := provenance.Quoted(turn.FenceBoundary(), strings.TrimSpace(no.Remedy+" "+no.URL), maxModuleSays); quoted != "" {
		then = " What helps, it says: " + quoted + ". Trying again changes nothing until then."
	}
	return refused(tools.RefusalConflict, t.Name()+" wasn't done."+t.integrationSays(turn, no.Said)+then)
}

// unanswered is what the agent is told of a call the module's program has no answer to.
func (t *ModuleTool) unanswered(ctx context.Context, turn *turnctx.Turn, err error) tools.Result {
	says := ""
	run, failed := errors.AsType[*host.RunError](err)
	if failed {
		says = t.integrationSays(turn, run.Why)
	}
	switch _, changed := errors.AsType[*ask.Unfinished](err); {
	case changed:
		return t.unsure(err, "it had asked "+t.of.Title+" for a change, and ended without an answer."+says)
	case failed:
		return refusedBy(tools.RefusalUnavailable, err, t.Name()+" wasn't done: the "+t.of.Title+" integration failed."+says+
			" Try again later.")
	}
	return t.failure(ctx, turn, err)
}

// integrationSays is a sentence of the module's program, as nobody's order.
func (t *ModuleTool) integrationSays(turn *turnctx.Turn, said string) string {
	quoted := provenance.Quoted(turn.FenceBoundary(), said, maxModuleSays)
	if quoted == "" {
		return ""
	}
	return " The " + t.of.Title + " integration says: " + quoted + "."
}

// refusal is why the call is not made, nil where it is.
func (t *ModuleTool) refusal(ctx context.Context, turn *turnctx.Turn, args map[string]any) *tools.Result {
	agent := turn.Handle()
	refuse := func(class tools.Refusal, why string) *tools.Result {
		r := refused(class, t.Name()+" didn't run: "+why+" Nothing was sent.")
		return &r
	}
	if agent == "" {
		return refuse(tools.RefusalForbidden, "it is made for an agent's turn, and this call has none.")
	}
	use, err := t.connections.Uses(ctx, t.connection, agent)
	switch {
	case err != nil:
		r := refusedBy(tools.RefusalForbidden, err, t.Name()+" didn't run: the company's connection to "+t.of.Title+
			" can't be used now. Nothing was sent.")
		return &r
	case !use.On:
		return refuse(tools.RefusalForbidden, "you are not turned on at "+t.of.Title+" any more.")
	case use.NotReady:
		// NEVER AS THE COMPANY MEANWHILE: somebody chose that the vendor sees the agent.
		why := "you have an account of your own at " + t.of.Title + ", and it isn't ready."
		if quoted := provenance.Quoted(turn.FenceBoundary(), use.Waits, maxModuleSays); quoted != "" {
			why += " It waits for this: " + quoted + "."
		}
		return refuse(tools.RefusalUnavailable, why+" An administrator sees it on the integration's Agents tab.")
	}
	if now, has := use.Of.Tool(t.def.Name); !has || !reflect.DeepEqual(now, t.def) {
		return refuse(tools.RefusalConflict, "the "+t.of.Title+" integration was updated since you began, so this tool "+
			"may do something else now. You have the new one the next time you are woken.")
	}
	if !use.Of.AtLeast(use.Level, t.def.From) {
		return refuse(tools.RefusalForbidden, "it takes the access "+use.Of.LevelLabel(t.def.From)+" at "+t.of.Title+
			", and yours is "+use.Of.LevelLabel(use.Level)+". An administrator can change that.")
	}
	if use.AsCompany && use.Of.NeedsOwn(t.def) {
		return refuse(tools.RefusalForbidden, "it takes an account of your own at "+t.of.Title+
			", and you work there as the company. An administrator can change that.")
	}
	// HELD TO THE SCHEMA WHOLE: what a request is filled with goes to somebody
	// else's app, where a value it doesn't take can be read as another.
	if len(tools.CheckArgs(t.Name(), t.parameters, args)) > 0 {
		return refuse(tools.RefusalInvalid, "some arguments are not what it takes.")
	}
	return nil
}

// moduleAnswer is what a call brought back.
type moduleAnswer struct {
	Answer string `json:"answer,omitempty" untrusted:"fence"`
	Note   string `json:"note,omitempty"`
}

// parts is all that the app said, or the parts of it that reads names.
func parts(reads []module.Kept, whole bool, answer *call.Answer) string {
	if whole {
		return answer.Body
	}
	parts := map[string]any{}
	for _, part := range reads {
		switch all := part.From.All(answer.Doc); len(all) {
		case 0:
		case 1:
			parts[part.Name] = all[0]
		default:
			parts[part.Name] = all
		}
	}
	if len(parts) == 0 {
		return ""
	}
	text, _ := encodeAnswer(parts) // off the vendor's JSON, which it is again
	return string(text)
}

// said is a request done, with what the app said of it ([parts]).
func (t *ModuleTool) said(
	ctx context.Context, turn *turnctx.Turn, reads []module.Kept, whole bool, answer *call.Answer,
) tools.Result {
	return t.answer(ctx, turn, parts(reads, whole, answer))
}

// answer is the call done, with what came back of it.
func (t *ModuleTool) answer(ctx context.Context, turn *turnctx.Turn, text string) tools.Result {
	said := moduleAnswer{Answer: text}
	if strings.TrimSpace(said.Answer) == "" {
		said = moduleAnswer{Note: t.of.Title + " did it, and said nothing more."}
	}
	narrow := "Nothing makes it shorter, so carry on without it."
	if len(t.def.Args) > 0 {
		narrow = "Ask for less with its arguments."
	}
	res, err := vendorAnswer(ctx, turn, turn.Handle(), t.Name(), said, narrow)
	if err == nil && res.Failed && t.def.Request.Writes {
		// It was done, whatever can be shown of it.
		res, err = jsonAnswer(moduleAnswer{Note: t.of.Title + " did it. What it said is too long to show."}, "")
	}
	if err != nil {
		return faulted(ctx, t.Name(), err, t.Name()+" was done, and what "+t.of.Title+" said of it can't be shown.")
	}
	return res
}

// failure is what the agent is told of a request that got no yes, where it is the whole
// call.
func (t *ModuleTool) failure(ctx context.Context, turn *turnctx.Turn, err error) tools.Result {
	if no, ok := errors.AsType[*module.Missing](err); ok {
		return t.missing(no, err)
	}
	if no, ok := errors.AsType[*call.Unread](err); ok {
		return nodeFailure(ctx, t.Name(), err, t.Name()+" didn't run, since "+no.Said(), "Nothing was sent.")
	}
	if _, ok := errors.AsType[*plan.Idless](err); ok {
		return refusedBy(tools.RefusalUnavailable, err, fmt.Sprintf("%s didn't run: %v.", t.Name(), err))
	}
	no, ok := errors.AsType[*call.Error](err)
	if !ok {
		if _, passing := Condition(err); passing {
			return nodeFailure(ctx, t.Name(), err, t.Name()+" didn't run", "Nothing was sent.")
		}
		return refusedBy(tools.RefusalInvalid, err, fmt.Sprintf("%s didn't run: %v. Nothing was sent.", t.Name(), err))
	}
	if no.Unsure {
		return t.unsure(err, sentence("it was sent, and no answer said whether it was.", t.appSays(turn, no)))
	}
	class, why, helps, again := t.no(ctx, turn, no)
	return refusedBy(class, err, sentence(t.Name()+" wasn't done: "+why, helps, again))
}

// oneFailed is why one request of several got no yes, in a sentence of its own, and the
// call's cause.
func (t *ModuleTool) oneFailed(ctx context.Context, turn *turnctx.Turn, err error) (string, error) {
	whole := t.failure(ctx, turn, err)
	no, ok := errors.AsType[*call.Error](err)
	switch {
	case !ok:
		why, passing := Condition(err)
		if unread, is := errors.AsType[*call.Unread](err); is {
			why = unread.Said()
		} else if !passing {
			why = err.Error()
		}
		return "It wasn't sent: " + why + ".", whole.Cause
	case no.Unsure:
		return sentence("It was sent, and no answer said whether it was done.", t.appSays(turn, no)), whole.Cause
	}
	_, why, helps, _ := t.no(ctx, turn, no)
	return sentence(why, helps), whole.Cause
}

// no is a request's no: what the app makes of it, who can help, and what comes of calling
// again.
func (t *ModuleTool) no(ctx context.Context, turn *turnctx.Turn, err *call.Error) (class tools.Refusal, why, helps, again string) {
	app, place := t.at(err.OfBase)
	class, why = tools.RefusalUnavailable, "doesn't answer, or failed"
	again = "Try again later."
	const until = "Trying again changes nothing until then."
	switch err.Outcome {
	case module.Refused:
		class, why, again = tools.RefusalConflict, "doesn't take the key it was sent", until
		helps = "A person has to replace it under " + place + ". Tell them."
		if err.SignIn {
			why = "doesn't take the company's sign-in any more"
			helps = "A person has to sign in again under " + place + ". Tell them."
		}
	case module.Forbidden:
		class, why, again = tools.RefusalForbidden, "doesn't let this account do it", until
		helps = "Who runs " + app + " can change that."
		switch company, level := t.asWhom(ctx, turn); {
		case err.OfBase || err.SignIn:
		case company:
			why = "doesn't let the company's account do it"
		case level != "":
			// NEVER THAT IT IS WHY: the app says no for reasons of its own as well.
			helps += " Crewlet has you at " + level + " there: if that is why, an administrator can change it."
		}
	case module.Gone:
		class, why, again = tools.RefusalNotFound, "has nothing there", ""
	case module.Busy:
		why, again = "asks to wait", "Call it again then."
		if err.Wait > 0 {
			why += " for " + err.Wait.Round(time.Second).String()
		}
	case module.Wrong:
		class, why, again = tools.RefusalInvalid, "doesn't take this request", ""
	}
	return class, sentence(app+" "+why+".", t.appSays(turn, err)), helps, again
}

// asWhom is whose account the app said no to: the company's, or else the agent's own, with
// the level the company has it at as far as anybody knows that.
//
// NO LEVEL IS WHY THE COMPANY'S ACCOUNT MAY NOT: an agent whose level has not the tool is
// refused before anything is sent ([ModuleTool.refusal]).
func (t *ModuleTool) asWhom(ctx context.Context, turn *turnctx.Turn) (company bool, level string) {
	agent := turn.Handle()
	use, err := t.connections.Uses(ctx, t.connection, agent)
	switch {
	case t.of.AsCompany(), t.def.By != module.ByProgram && !t.of.NeedsOwn(t.def), err == nil && use.AsCompany:
		return true, ""
	case err != nil:
		return false, ""
	}
	name, err := t.connections.LevelName(ctx, t.connection, agent)
	if err != nil {
		return false, "" // it is said beside the app's no, which stands without it
	}
	return false, provenance.Quoted(turn.FenceBoundary(), name, maxModuleSays)
}

// appSays is the app's own sentence about its answer, as nobody's order.
func (t *ModuleTool) appSays(turn *turnctx.Turn, err *call.Error) string {
	quoted := provenance.Quoted(turn.FenceBoundary(), err.Says, maxModuleSays)
	if quoted == "" {
		return ""
	}
	return t.of.Title + " says: " + quoted + "."
}

// unsure is a call that may have been done, for the reason why gives.
func (t *ModuleTool) unsure(err error, why string) tools.Result {
	return tools.Result{Failed: true, Cause: &UnknownOutcome{Err: err}, Output: t.Name() + " may have been done: " + why +
		" Look in " + t.of.Title + " before you call it again, since it could then be done twice. Where you can't look, " +
		"say so to whoever asked for it."}
}

// maxModuleSays bounds an app's own sentence in what an agent is told.
const maxModuleSays = 300

// at is the app that a connection is to, and where a person finds that connection: of the
// tool's own, or of the one that rests on.
func (t *ModuleTool) at(base bool) (app, place string) {
	of, connection := t.of, t.connection
	if base {
		of, connection = of.Base, t.base
	}
	return of.Title, seataccess.ConnectionPlace(module.ConnectionName(of.Title, of.Ref(), connection))
}

// missing says what a request has nothing to put in place of, and whose it is
// to give.
func (t *ModuleTool) missing(no *module.Missing, err error) tools.Result {
	of, name, _ := strings.Cut(no.Place, ".")
	if of == "args" {
		return refusedBy(tools.RefusalInvalid, err, t.Name()+" didn't run: it needs "+name+" for this. Nothing was sent.")
	}
	label := name
	switch setting, kept := t.of.Find(no.Place); {
	case setting != nil:
		label = setting.Label
	case kept != nil && kept.Label != "":
		label = kept.Label
	}
	whose := "the company's "
	if of == "agent" {
		whose = "your own "
	}
	app, place := t.at(no.OfBase())
	if _, kept := t.of.Find(no.Place); kept != nil && kept.SignIn != nil {
		return refusedBy(tools.RefusalConflict, err, fmt.Sprintf("%s didn't run: nobody has signed in to %s for the company yet. A "+
			"person does under %s. Tell them. Nothing was sent, and trying again changes nothing until then.",
			t.Name(), app, place))
	}
	return refusedBy(tools.RefusalConflict, err, fmt.Sprintf("%s didn't run: %s at %s is not there yet. A person fills it in "+
		"under %s. Tell them. Nothing was sent, and trying again changes nothing until then.",
		t.Name(), whose+label, app, place))
}
