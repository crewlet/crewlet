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
	"github.com/crewlet/crewlet/internal/mcp"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/ask"
	"github.com/crewlet/crewlet/internal/module/call"
	"github.com/crewlet/crewlet/internal/module/host"
	"github.com/crewlet/crewlet/internal/module/plan"
	"github.com/crewlet/crewlet/internal/provenance"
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
	Uses(connection, agent string) (ModuleUse, error)

	// Send sends r as connection's.
	Send(ctx context.Context, connection string, r *module.Request, to call.For) (*call.Answer, error)

	// Draw adds to p what Send would send of r, and the account it goes to.
	Draw(ctx context.Context, p *plan.Plan, r *module.Request, to call.For) error

	// Ask has the program of connection's module answer agent's call of t.
	Ask(ctx context.Context, connection, agent string, t *module.Tool, args map[string]any) (*ask.ToolAnswer, error)
}

// ModuleUse is what an agent has of a connection.
type ModuleUse struct {
	// Of is the definition of the module it is to.
	Of *module.Definition

	// On is whether the agent is turned on there, and Level what it may do there,
	// empty for the module's first.
	On    bool
	Level string
}

// ModuleTool is one tool of a connection's.
type ModuleTool struct {
	connections ModuleConnections
	ledger      ModuleLedger
	connection  string
	of          *module.Definition
	def         *module.Tool
	parameters  map[string]any
	digest      string
}

var (
	_ tools.SeatCallable = (*ModuleTool)(nil)
	_ heldTool           = (*ModuleTool)(nil)
)

// ModuleTools is each tool the definition d gives the agents of a connection. ledger
// records the calls of those that ask an administrator first.
func ModuleTools(connections ModuleConnections, ledger ModuleLedger, connection string, d *module.Definition) []*ModuleTool {
	out := make([]*ModuleTool, 0, len(d.Tools))
	for i := range d.Tools {
		parameters := moduleParameters(&d.Tools[i])
		out = append(out, &ModuleTool{
			connections: connections, ledger: ledger, connection: connection, of: d, def: &d.Tools[i],
			parameters: parameters, digest: moduleDigest(d, &d.Tools[i], parameters),
		})
	}
	return out
}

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
	if !t.Asks() {
		return t.def.About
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
	if t.Asks() {
		return t.allowed(ctx, turn, args)
	}
	agent := turn.Handle()
	if refusal := t.refusal(agent, args); refusal != nil {
		return *refusal, nil
	}
	if t.def.By == module.ByProgram {
		return t.ask(ctx, turn, agent, args)
	}
	answer, err := t.connections.Send(ctx, t.connection, &t.def.Request, call.For{Agent: agent, Args: args})
	if err != nil {
		return t.failure(ctx, turn, err), nil
	}
	return t.said(ctx, turn, answer)
}

// said is the call done, with what the app said of it.
func (t *ModuleTool) said(ctx context.Context, turn *turnctx.Turn, answer *call.Answer) (tools.Result, error) {
	said, err := t.parts(answer)
	if err != nil {
		return tools.Result{}, err
	}
	return t.answer(ctx, turn, turn.Handle(), said)
}

// ask has the module's program answer the call.
func (t *ModuleTool) ask(ctx context.Context, turn *turnctx.Turn, agent string, args map[string]any) (tools.Result, error) {
	answer, err := t.connections.Ask(ctx, t.connection, agent, t.def, args)
	if err != nil {
		return t.unanswered(ctx, turn, err), nil
	}
	if no := answer.Refused; no != nil {
		then := " Trying again changes nothing."
		if quoted := provenance.Quoted(turn.FenceBoundary(), strings.TrimSpace(no.Remedy+" "+no.URL), maxModuleSays); quoted != "" {
			then = " What helps, it says: " + quoted + ". Trying again changes nothing until then."
		}
		return refused(tools.RefusalConflict, t.Name()+" wasn't done."+t.integrationSays(turn, no.Said)+then), nil
	}
	return t.answer(ctx, turn, agent, answer.Text())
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
func (t *ModuleTool) refusal(agent string, args map[string]any) *tools.Result {
	refuse := func(class tools.Refusal, why string) *tools.Result {
		r := refused(class, t.Name()+" didn't run: "+why+" Nothing was sent.")
		return &r
	}
	if agent == "" {
		return refuse(tools.RefusalForbidden, "it is made for an agent's turn, and this call has none.")
	}
	use, err := t.connections.Uses(t.connection, agent)
	switch {
	case err != nil:
		r := refusedBy(tools.RefusalForbidden, err, t.Name()+" didn't run: the company's connection to "+t.of.Title+
			" can't be used now. Nothing was sent.")
		return &r
	case !use.On:
		return refuse(tools.RefusalForbidden, "you are not turned on at "+t.of.Title+" any more.")
	}
	if now, has := use.Of.Tool(t.def.Name); !has || !reflect.DeepEqual(now, t.def) {
		return refuse(tools.RefusalConflict, "the "+t.of.Title+" integration was updated since you began, so this tool "+
			"may do something else now. You have the new one the next time you are woken.")
	}
	if !use.Of.AtLeast(use.Level, t.def.From) {
		return refuse(tools.RefusalForbidden, "it takes the access "+use.Of.LevelLabel(t.def.From)+" at "+t.of.Title+
			", and yours is "+use.Of.LevelLabel(use.Level)+". An administrator can change that.")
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

// parts is what the app said, or the parts of it the definition names.
func (t *ModuleTool) parts(answer *call.Answer) (string, error) {
	if len(t.def.Answer) == 0 {
		return answer.Body, nil
	}
	parts := map[string]any{}
	for _, part := range t.def.Answer {
		switch all := part.From.Values(answer.Doc); len(all) {
		case 0:
		case 1:
			parts[part.Name] = all[0]
		default:
			parts[part.Name] = all
		}
	}
	if len(parts) == 0 {
		return "", nil
	}
	text, err := encodeAnswer(parts)
	return string(text), err
}

// answer is the call done, with what came back of it.
func (t *ModuleTool) answer(ctx context.Context, turn *turnctx.Turn, agent, text string) (tools.Result, error) {
	said := moduleAnswer{Answer: text}
	if strings.TrimSpace(said.Answer) == "" {
		said = moduleAnswer{Note: t.of.Title + " did it, and said nothing more."}
	}
	narrow := "Nothing makes it shorter, so carry on without it."
	if len(t.def.Args) > 0 {
		narrow = "Ask for less with its arguments."
	}
	res, err := vendorAnswer(ctx, turn, agent, t.Name(), said, narrow)
	if err == nil && res.Failed && t.def.Request.Writes {
		// It was done, whatever can be shown of it.
		return jsonAnswer(moduleAnswer{Note: t.of.Title + " did it. What it said is too long to show."}, "")
	}
	return res, err
}

// failure is what the agent is told of a request that got no yes.
func (t *ModuleTool) failure(ctx context.Context, turn *turnctx.Turn, err error) tools.Result {
	app := t.of.Title
	if no, ok := errors.AsType[*module.Missing](err); ok {
		return t.missing(no.Place, err)
	}
	no, ok := errors.AsType[*call.Error](err)
	if !ok {
		if _, passing := Condition(err); passing {
			return nodeFailure(ctx, t.Name(), err, t.Name()+" didn't run", "Nothing was sent.")
		}
		return refusedBy(tools.RefusalInvalid, err, fmt.Sprintf("%s didn't run: %v. Nothing was sent.", t.Name(), err))
	}
	says := ""
	if quoted := provenance.Quoted(turn.FenceBoundary(), no.Says, maxModuleSays); quoted != "" {
		says = " " + app + " says: " + quoted + "."
	}
	if no.Unsure {
		return t.unsure(err, "it was sent, and no answer said whether it was."+says)
	}
	again := "Trying again changes nothing until then."
	switch no.Outcome {
	case module.Refused:
		return refusedBy(tools.RefusalConflict, err, fmt.Sprintf("%s wasn't done: %s doesn't take the key it was sent.%s "+
			"A person has to replace it under Settings, Integrations, %s. Tell them. %s", t.Name(), app, says, t.connection, again))
	case module.Forbidden:
		return refusedBy(tools.RefusalForbidden, err, fmt.Sprintf("%s wasn't done: %s doesn't let this account do it.%s "+
			"Who runs %s can change that. %s", t.Name(), app, says, app, again))
	case module.Gone:
		return refusedBy(tools.RefusalNotFound, err, fmt.Sprintf("%s wasn't done: %s has nothing there.%s", t.Name(), app, says))
	case module.Busy:
		wait := ""
		if no.Wait > 0 {
			wait = " for " + no.Wait.Round(time.Second).String()
		}
		return refusedBy(tools.RefusalUnavailable, err, fmt.Sprintf("%s wasn't done: %s asks to wait%s.%s Call it again then.",
			t.Name(), app, wait, says))
	case module.Wrong:
		return refusedBy(tools.RefusalInvalid, err, fmt.Sprintf("%s wasn't done: %s doesn't take this request.%s", t.Name(), app, says))
	}
	return refusedBy(tools.RefusalUnavailable, err, fmt.Sprintf("%s wasn't done: %s doesn't answer, or failed.%s "+
		"Try again later.", t.Name(), app, says))
}

// unsure is a call that may have been done, for the reason why gives.
func (t *ModuleTool) unsure(err error, why string) tools.Result {
	return tools.Result{Failed: true, Cause: &UnknownOutcome{Err: err}, Output: t.Name() + " may have been done: " + why +
		" Look in " + t.of.Title + " before you call it again, since it could then be done twice. Where you can't look, " +
		"say so to whoever asked for it."}
}

// maxModuleSays bounds an app's own sentence in what an agent is told.
const maxModuleSays = 300

// missing says what a request has nothing to put in place of, and whose it is
// to give.
func (t *ModuleTool) missing(place string, err error) tools.Result {
	of, name, _ := strings.Cut(place, ".")
	if of == "args" {
		return refusedBy(tools.RefusalInvalid, err, t.Name()+" didn't run: it needs "+name+" for this. Nothing was sent.")
	}
	label := name
	switch setting, kept := t.of.Find(place); {
	case setting != nil:
		label = setting.Label
	case kept != nil && kept.Label != "":
		label = kept.Label
	}
	whose := "the company's "
	if of == "agent" {
		whose = "your own "
	}
	return refusedBy(tools.RefusalConflict, err, fmt.Sprintf("%s didn't run: %s at %s is not there yet. A person fills it in "+
		"under Settings, Integrations, %s. Tell them. Nothing was sent, and trying again changes nothing until then.",
		t.Name(), whose+label, t.of.Title, t.connection))
}
