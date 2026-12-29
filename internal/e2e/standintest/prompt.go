package standintest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/crewlet/crewlet/internal/httpx"
	"github.com/crewlet/crewlet/internal/toolname"
)

// THE STAND-IN WHOSE HARNESS ASKS A PERSON, as Claude Code does at its terminal: of the
// tool `--permission-prompt-tool` names, over the run's bridge. A [ModePrompt] run is
// asked about its one step, a shell command, as under a setting's `permissions.ask`; a
// [ModeQuestions] run asks two questions of its own with Claude Code's question tool.

// PromptedStep is the command a [ModePrompt] run's harness asks about.
const PromptedStep = "npm publish --tag next"

// StepsTaken names the file, beside the invocation recorded at argv ([ArgvEnv]), that a
// [ModePrompt] run writes each step to as it takes it, one a line.
func StepsTaken(argv string) string { return argv + ".steps" }

// promptedCall is a call of a tool of the harness's own that it asks a person about, and
// what its agent is told once it is put to one.
type promptedCall struct {
	id, tool string
	input    map[string]any
	put      string
}

// promptedBy is the call a run of mode has its harness ask about.
func promptedBy(mode string) promptedCall {
	call := promptedCall{id: ClaudeID("toolu_"), tool: "Bash", put: "a person has to allow it first",
		input: map[string]any{"command": PromptedStep, "description": "Publish the package"}}
	if mode == ModeQuestions {
		option := func(label, description string) map[string]any {
			return map[string]any{"label": label, "description": description}
		}
		call.tool, call.put = "AskUserQuestion", "is put to a person as this run ends"
		call.input = map[string]any{"questions": []map[string]any{
			{"question": "Which database should the service use?", "header": "Database", "multiSelect": false,
				"options": []map[string]any{option("Postgres (Recommended)", "What the other services use"),
					option("SQLite", "No server to run")}},
			{"question": "Which checks should run on each push?", "header": "Checks", "multiSelect": true,
				"options": []map[string]any{option("Lint", "Seconds"), option("Tests", "Two minutes"),
					option("Scan", "Four minutes")}},
		}}
	}
	return call
}

// codingAskPerson is the first go of a run whose harness asks a person about call: it is told
// no, the submission it tries after is refused as a parked run's, and it ends its turn,
// its Stop hook played.
func codingAskPerson(ctx context.Context, args codingArgs, call promptedCall, hooks codingHooks,
	thread *codingSessionThread, stream codingStream) error {
	session, err := promptSession(ctx, args)
	if err != nil {
		return err
	}
	defer func() { _ = session.Close() }()
	stream.init([]string{call.tool, toolname.SubmitWork})
	let, said, err := codingPrompted(ctx, args, call, session, stream)
	if err != nil {
		return err
	}
	if let != nil || !strings.Contains(said, call.put) {
		return fmt.Errorf("a call of %s nobody was asked about was answered %q (let through: %v), want it put to "+
			"a person", call.tool, said, let != nil)
	}
	id := ClaudeID("toolu_")
	submission := map[string]any{"outcome": "delivered", "summary": "Published before the answer."}
	stream.toolUse(id, toolname.SubmitWork, submission)
	out, failed, err := callOverBridge(ctx, hooks, thread, session, toolServerName, id, toolname.SubmitWork, submission)
	if err != nil {
		return err
	}
	stream.toolResult(id, out, failed)
	if !failed || !strings.Contains(out, "parked on their answer") {
		return fmt.Errorf("a submission after a person was asked answered %q (failed %v), want it refused as "+
			"parked", out, failed)
	}
	_, err = hooks.play(ctx, session, codingEventFinish, thread, stream)
	return err
}

// codingTakeStep is the step a [ModePrompt] run carrying on takes: its hooks played first,
// one of which lets it through in auto mode, as it was allowed, or its harness asking about it
// again. One not let through now is the run's failure.
func codingTakeStep(ctx context.Context, args codingArgs, hooks codingHooks, thread *codingSessionThread,
	stream codingStream) error {
	session, err := promptSession(ctx, args)
	if err != nil {
		return err
	}
	defer func() { _ = session.Close() }()
	call := promptedBy(ModePrompt)
	through, err := hooks.before(ctx, thread, codingToolCallInput{ToolName: call.tool, ToolInput: call.input, ToolUseID: call.id})
	if err != nil {
		return err
	}
	if args.mode == "auto" && !through {
		return errors.New("in auto mode the step a person allowed was let through by no hook, so it is reviewed again")
	}
	if !through {
		let, said, askErr := codingPrompted(ctx, args, call, session, stream)
		switch {
		case askErr != nil:
			return askErr
		case let == nil:
			return fmt.Errorf("the step a person answered was not let through: %q", said)
		case let["command"] != PromptedStep:
			return fmt.Errorf("the step was let through as %v, which is not the one asked about", let)
		}
	}
	steps, err := os.OpenFile(StepsTaken(os.Getenv(ArgvEnv)), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("recording the step: %w", err)
	}
	_, err = steps.WriteString(PromptedStep + "\n")
	if closeErr := steps.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return fmt.Errorf("recording the step: %w", err)
	}
	stream.toolResult(call.id, "+ web@1.2.0", false)
	return nil
}

// promptSession is a session on the bridge, its tools listed.
func promptSession(ctx context.Context, args codingArgs) (*mcp.ClientSession, error) {
	bridge, err := bridgeURL(args.mcpConfig)
	if err != nil {
		return nil, err
	}
	session, err := mcp.NewClient(&mcp.Implementation{Name: "claude", Version: "e2e"}, nil).
		Connect(ctx, &mcp.StreamableClientTransport{Endpoint: bridge, HTTPClient: httpx.Client(0)}, nil)
	if err != nil {
		return nil, fmt.Errorf("connecting to the bridge at %s to ask a person: %w", bridge, err)
	}
	return session, nil
}

// codingPrompted is call as Claude Code makes it: the tool it hands its prompts is asked,
// and its words are handed the model as the call's own result where it says no. let is
// the input the call goes through with, nil where it does not.
func codingPrompted(ctx context.Context, args codingArgs, call promptedCall, session *mcp.ClientSession,
	stream codingStream) (let map[string]any, said string, err error) {
	name, ok := strings.CutPrefix(args.prompter, "mcp__"+toolServerName+"__")
	if !ok {
		return nil, "", fmt.Errorf("the run was started with --permission-prompt-tool %q, no tool of the %s server's",
			args.prompter, toolServerName)
	}
	listed, err := session.ListTools(ctx, nil)
	if err != nil {
		return nil, "", fmt.Errorf("listing the bridge's tools: %w", err)
	}
	// AS CLAUDE CODE ENDS SUCH A RUN, at its first call of any tool.
	if !slices.ContainsFunc(listed.Tools, func(t *mcp.Tool) bool { return t.Name == name }) {
		return nil, "", fmt.Errorf("MCP tool %s (passed via --permission-prompt-tool) not found", args.prompter)
	}
	stream.line(map[string]any{"type": "assistant", "session_id": stream.session,
		"message": map[string]any{"content": []map[string]any{{
			"type": "tool_use", "id": call.id, "name": call.tool, "input": call.input,
		}}}})
	res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name,
		Arguments: map[string]any{"tool_name": call.tool, "input": call.input, "tool_use_id": call.id}})
	if err != nil {
		return nil, "", fmt.Errorf("asking a person about a call of %s: %w", call.tool, err)
	}
	var answer struct {
		Behavior string         `json:"behavior"`
		Message  string         `json:"message"`
		Input    map[string]any `json:"updatedInput"`
	}
	if err = json.Unmarshal([]byte(CallText(res)), &answer); err != nil {
		return nil, "", fmt.Errorf("the answer about a call of %s is no answer Claude Code reads: %w: %q",
			call.tool, err, CallText(res))
	}
	if answer.Behavior != "allow" {
		stream.toolResult(call.id, answer.Message, true)
		return nil, answer.Message, nil
	}
	if answer.Input == nil {
		return nil, "", fmt.Errorf("a call of %s was let through with no input, which Claude Code refuses", call.tool)
	}
	return answer.Input, "", nil
}
