package mcpbridge

import (
	"context"
	"encoding/json"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// WHAT A RUN'S HARNESS WOULD ASK THE PERSON AT ITS TERMINAL: a harness that can hand
// its prompts to a tool of a server it is given is handed [PromptTool] on the engine's
// own, and [Session.Prompt] answers it (internal/harnessprompt). LISTED, as steer_take
// and skill_loaded are not, since Claude Code ends its run at the first step where the
// server lists no such tool; the harness keeps it from its model itself. NEVER A TOOL
// OF THE SEAT'S: it is off the surface, so no count, name list ([Listed]) or record of
// the run's calls holds it.

// PromptTool is the tool a harness hands its prompts to, and StepTool the one a harness that
// reviews each step itself asks of a step first, by a hook, so it is never listed.
const (
	PromptTool = "permission_prompt"
	StepTool   = "step_allowed"
)

// promptTool is [PromptTool] as the bridge lists it. Its arguments are the harness's own
// shape, read by the runner that starts it (sandbox.Prompts), so its schema names none.
var promptTool = &mcp.Tool{
	Name: PromptTool,
	Description: "Answers what this run's harness asks before it takes a step. The harness calls it, never " +
		"the agent.",
	InputSchema: map[string]any{"type": "object"},
}

// Prompted is one prompt of a run's harness, as its opening hands it to the session.
type Prompted struct {
	// Args is what the harness called [PromptTool] with, or [StepTool] where Before, as it
	// wrote it.
	Args   json.RawMessage
	Before bool

	// Closed is why the opening runs nothing more of the run's, as a refused call is
	// told it, "" while it serves.
	Closed string

	// Decides reports whether the engine decides every call of the tool the harness
	// shows its model as name ([binding.decides]).
	Decides func(name string) bool
}

// answerPrompt answers one prompt. NEVER AN ERROR of the protocol's: it would cost the
// harness its bridge, and the session's answer is a refusal its agent reads.
func (o *binding) answerPrompt(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	return o.prompted(ctx, Prompted{Args: req.Params.Arguments}), nil
}

// stepMiddleware answers [StepTool] on the engine's own server, before the SDK looks for a
// tool it never lists, for a run whose harness hands its prompts over.
func (o *binding) stepMiddleware(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		call, ok := req.(*mcp.CallToolRequest)
		if method != "tools/call" || !ok || call.Params == nil || call.Params.Name != StepTool {
			return next(ctx, method, req)
		}
		return o.prompted(ctx, Prompted{Args: call.Params.Arguments, Before: true}), nil
	}
}

// prompted has the session answer asked, HELD FOR THE OPENING'S END until its answer is out
// ([binding.holdHook]).
func (o *binding) prompted(ctx context.Context, asked Prompted) *mcp.CallToolResult {
	o.holdHook(ctx.Done())
	asked.Closed, asked.Decides = o.closed(), o.decides
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: o.session.Prompt(ctx, asked)}}}
}

// closed is why the opening runs nothing more of the run's, in the words a call it
// refuses is answered with, "" while it serves.
func (o *binding) closed() string {
	fenced := fence(o.session)
	o.mu.Lock()
	defer o.mu.Unlock()
	switch {
	case o.ended:
		return o.endedAs.notRun()
	case o.stopped != nil || fenced != nil:
		return stoppedNote
	}
	return ""
}

// decides reports whether the engine decides every call of the tool the run's harness
// shows its model as name, and so puts to a person itself what needs one: a tool of the
// engine's own, or a server's whose calls wait for approval now. BY THE HARNESS'S OWN
// SPELLING of a tool the opening lists ([Session.NamesTool]), never by the tool's own
// name, which a server of the box's that is not the bridge's could list too.
func (o *binding) decides(name string) bool {
	seat, shows := o.session.seat(), o.session.NamesTool
	if seat == nil || shows == nil {
		return false
	}
	decided := false
	for _, tool := range o.listedTools() {
		if !shows(name, tool.server, tool.name) {
			continue
		}
		entry, ok := seat.Universe().Lookup(tool.own)
		if !ok {
			return false
		}
		if _, fromMCP := entry.FromMCP(); fromMCP && !seat.HoldsNow(tool.own) {
			return false
		}
		decided = true
	}
	return decided
}
