package tools

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/caveat"
	"github.com/crewlet/crewlet/internal/mcp"
	"github.com/crewlet/crewlet/internal/tools/toolargs"
)

// ---- the one way a tool is called (ADR-0059) ------------------------------ //
//
// EVERY CALLER CALLS A TOOL THROUGH [Invoke]: a phase's surface, and the
// operator surface (an operator's assistant over /operator/mcp and the work
// API's dispatch). So a first-party call is held to its tool's schema whoever
// makes it, and a caller added later inherits the check by calling a tool at
// all: a test walks the tree and refuses a tool's Call or CallForTurn invoked
// anywhere else (a tool delegating to its own variant, and a wrapper forwarding
// to the tool it wraps, excepted). A seat's executor run is a phase's surface
// too: every call its harness makes over the tool bridge (internal/api/mcpbridge)
// is admitted to the run's surface and comes here, with no check of the bridge's
// own.

// Invocation is one call of a tool, as its caller makes it.
type Invocation struct {
	// Name is the tool's wire name, and Tool the tool.
	Name string
	Tool Callable

	// Args are the call's arguments in the canonical form the caller's
	// entry made of them ([ArgsOf]), the form every step of the call reads.
	Args toolargs.Args

	// AsSeat calls the tool as a phase's surface does: a [SeatCallable]
	// one for Turn, any other through its Call. False calls every tool
	// through its Call, the MCP contract, as a caller with no turn does.
	AsSeat bool
	Turn   *turnctx.Turn

	// ThirdParty marks a tool a third-party MCP server serves, which holds
	// its own schema and is not checked here.
	ThirdParty bool

	// Where names the caller in a log line ("execute", "operator").
	Where string

	// Counter counts a call answered outside its schema
	// ([metrics.ToolArgsOutsideSchema]); nil counts nothing.
	Counter Counter
}

// ArgsOf is a call's arguments as its caller's entry hands them on, made
// ONCE, before anything else reads them ([toolargs]): a first-party tool's
// closed-set members spelt as its schema spells them and its arguments sent
// as null left out where its schema does not declare null, the rules the
// check reads by, so a tool keeps no normalisation of its own and reads a
// null as an argument nobody sent; a third-party tool's as sent, since it
// holds its own schema.
func ArgsOf(tool Callable, thirdParty bool, raw map[string]any) toolargs.Args {
	if thirdParty || tool == nil {
		return toolargs.Of(nil, raw)
	}
	return toolargs.Of(tool.Parameters(), raw)
}

// Invoke calls a tool, holding a first-party call to the schema the tool
// advertises ([CheckArgs]): a value the tool would misread is refused before
// it runs (refused is true, and the tool was never called), one it drops
// ([Dropping]) is not, and every finding but a misread rides on the tool's own
// answer ([withFaults]). The answer's images are held to [mcp.CheckImages] as it
// returns ([withImages]). An error is the caller's context ending, as a tool's
// own call reports it.
func Invoke(ctx context.Context, in Invocation) (res Result, refused bool, err error) {
	var faults []ArgFault
	if !in.ThirdParty {
		faults = droppable(in.Tool, CheckArgs(in.Name, in.Tool.Parameters(), in.Args.Map()))
	}
	if misread(faults) {
		// THE PERSON'S WORDS beside the model's (ADR-0060): a surface
		// answering a person answers this, never the sentence above,
		// which names arguments.
		return Result{Output: misreadAnswer(in.Name, faults), Failed: true,
			Cause: RefusalInvalid, PersonRefusal: caveat.ValueInWrongForm()}, true, nil
	}
	res, err = call(ctx, in)
	if err != nil {
		return res, false, err
	}
	return withFaults(in, withImages(in, res), faults), false, nil
}

// Dropping is a tool that reads some of its arguments as their schema declares
// them or not at all: what it can't read there it leaves out, and the call
// stands. So a wrong type in one is [Outside], the tool's to decide, never the
// [Misread] that refuses the call.
//
// For what rides BESIDE the point of a call and may not cost it, such as the
// marks on a review (ADR-2982). Never for a value the call acts on: dropping one
// does something other than was asked.
type Dropping interface {
	// Drops names those arguments, by their key at the top of the call.
	Drops() []string
}

// droppable is faults with each misread of an argument that tool drops, through
// every [Wrapper] around it, as one the tool decides.
func droppable(tool Callable, faults []ArgFault) []ArgFault {
	d, ok := declaring[Dropping](tool)
	if !ok {
		return faults
	}
	for i, f := range faults {
		if f.Finding == Misread && slices.ContainsFunc(d.Drops(), f.in) {
			faults[i].Finding = Outside
		}
	}
	return faults
}

// Citing is a tool some of whose arguments name tools its caller called, one or a
// list: `submit_work`'s deliveries, `atlas_record`'s seen_in. A harness shows its
// model a tool under a name of its own making (`mcp__<server>__<tool>`), so what
// serves its calls reads each as the tool's own name BEFORE the call is made and
// recorded ([Surface.Cites]; internal/api/mcpbridge), and no tool keeps a rule of its
// own for a name.
type Citing interface {
	// Cites names those arguments, by their key at the top of the call.
	Cites() []string
}

// withImages is a tool's answer as it may be sent: the answer itself, or, where
// its images break [mcp.CheckImages], a failure saying why in their place, so
// the record and the model both read the same refusal and no image is sent.
func withImages(in Invocation, res Result) Result {
	err := mcp.CheckImages(res.Output, res.Images)
	if err == nil {
		return res
	}
	contractLog.Error("tool_image_refused", "tool", in.Name, "where", in.Where, "error", err)
	return Result{Output: fmt.Sprintf("%s could not answer: %v. This is a fault in the tool, "+
		"not in your call; carry on without it.", in.Name, err), Failed: true, Cause: RefusalInternalError}
}

// call is THE ONE PLACE a tool's own call is made, telling the tool who is
// calling when it asks.
//
// THE SEAT COMES FROM THE CALLER, never from the arguments: a tool that acts
// for a seat (asking a colleague, commenting on a work item) must not be pointable at
// another by a model that spelled a different handle. A phase's surface is
// built per turn by the runner, the frame that knows.
//
// An OPTIONAL interface rather than a parameter on Callable, the MCP tool
// contract too: an MCP server has no notion of a turn, and widening the
// signature would put a turn-shaped argument on every bridged tool. Both kinds
// coexist under one registry; the tool that needs the fact asks for it.
func call(ctx context.Context, in Invocation) (Result, error) {
	if t, ok := in.Tool.(SeatCallable); ok && in.AsSeat {
		return t.CallForTurn(ctx, in.Turn, in.Args.Map())
	}
	// A SEAT'S CALL OF A TOOL THAT IS TOLD ITS TURN — the builtin gate, for
	// every builtin that is not seat-scoped — so whoever woke the turn bounds
	// it as they bound the seat-scoped ones ([TurnBound]).
	if t, ok := in.Tool.(TurnBound); ok && in.AsSeat {
		return t.CallInTurn(ctx, in.Turn, in.Args.Map())
	}
	return in.Tool.Call(ctx, in.Args.Map())
}

// withFaults is a tool's answer carrying the findings its call's arguments
// had: on a refusal of the arguments (a sentence), every one appended, so the
// next call answers them all; on a success, a [Result.Note] naming what was
// not read as sent, logged
// and counted ([metrics.ToolArgsOutsideSchema]) as the drift between the
// schema and the tool's reading. Any other answer is left as it was.
func withFaults(in Invocation, res Result, faults []ArgFault) Result {
	if len(faults) == 0 {
		return res
	}
	switch {
	case res.Failed && RefusalOf(res) == RefusalInvalid:
		res.Output += fmt.Sprintf("\n\nEvery argument outside %s's schema:\n%s", in.Name, faultLines(faults))
	case !res.Failed:
		// A NOTE, NEVER OUTPUT: a write's answer is the JSON receipt a
		// caller decodes ([Result.Note]).
		res.Note = fmt.Sprintf("%s ran, but these arguments are outside its schema and were not "+
			"read as sent; send them as described next time:\n%s", in.Name, faultLines(faults))
		paths := make([]string, len(faults))
		for i, f := range faults {
			paths[i] = f.Path
		}
		attrs := []any{"tool", in.Name, "paths", strings.Join(paths, ","), "where", in.Where}
		if in.Turn != nil {
			attrs = append(attrs, "turn", in.Turn.RunID)
		}
		contractLog.Info("tool_args_outside_schema", attrs...)
		argsOutsideSchema().add(in.Counter, in.Name)
	}
	return res
}

// Rendered is a result as a reader of text reads it: its output, and its note
// after it ([Result.Note]). The model's surface and an MCP transport render a
// result this way; a caller that decodes Output carries the note apart.
func Rendered(res Result) string {
	if res.Note == "" {
		return res.Output
	}
	return res.Output + "\n\nNote: " + res.Note
}
