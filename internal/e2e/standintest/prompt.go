package standintest

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/crewlet/crewlet/internal/httpx"
	"github.com/crewlet/crewlet/internal/toolname"
)

// THE STAND-IN WHOSE HARNESS ASKS ABOUT A STEP: [ModePrompt], whose one step is a
// shell command its harness asks about before it is run, as Claude Code asks about
// one under a setting's `permissions.ask`: of the tool `--permission-prompt-tool`
// names, over the run's bridge.

// PromptedStep is the command a [ModePrompt] run's harness asks about.
const PromptedStep = "npm publish --tag next"

// StepsTaken names the file, beside the invocation recorded at argv ([ArgvEnv]), that a
// [ModePrompt] run writes each step to as it takes it, one a line.
func StepsTaken(argv string) string { return argv + ".steps" }

// codingAskStep is a [ModePrompt] run's first go at its step: its harness is told no, the
// submission it tries after it is refused as a parked run's, and it ends its turn, its
// Stop hook played.
func codingAskStep(ctx context.Context, args codingArgs, hooks codingHooks, thread *codingSessionThread,
	stream codingStream) error {
	session, err := promptSession(ctx, args)
	if err != nil {
		return err
	}
	defer func() { _ = session.Close() }()
	stream.init([]string{"Bash", toolname.SubmitWork})
	took, said, err := codingStep(ctx, args, session, stream)
	if err != nil {
		return err
	}
	if took || !strings.Contains(said, "a person has to allow it first") {
		return fmt.Errorf("a step nobody was asked about was answered %q (taken %v), want it put to a person", said, took)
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
		return fmt.Errorf("a submission after the step was put to a person answered %q (failed %v), "+
			"want it refused as parked", out, failed)
	}
	_, err = hooks.play(ctx, session, codingEventFinish, thread, stream)
	return err
}

// codingTakeStep is the step a [ModePrompt] run carrying on takes, its harness asking
// about it again: one not let through now is the run's failure.
func codingTakeStep(ctx context.Context, args codingArgs, stream codingStream) error {
	session, err := promptSession(ctx, args)
	if err != nil {
		return err
	}
	defer func() { _ = session.Close() }()
	took, said, err := codingStep(ctx, args, session, stream)
	if err == nil && !took {
		err = fmt.Errorf("the step a person answered was not let through: %q", said)
	}
	return err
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
		return nil, fmt.Errorf("connecting to the bridge at %s to ask about a step: %w", bridge, err)
	}
	return session, nil
}

// codingStep is one call of [PromptedStep] as Claude Code makes it: the tool it hands its
// prompts is asked, the command run only where that says so, and its words handed the
// model as the call's own result where it does not. took is whether it ran.
func codingStep(ctx context.Context, args codingArgs, session *mcp.ClientSession,
	stream codingStream) (took bool, said string, err error) {
	name, ok := strings.CutPrefix(args.prompter, "mcp__"+toolServerName+"__")
	if !ok {
		return false, "", fmt.Errorf("the run was started with --permission-prompt-tool %q, no tool of the %s server's",
			args.prompter, toolServerName)
	}
	listed, err := session.ListTools(ctx, nil)
	if err != nil {
		return false, "", fmt.Errorf("listing the bridge's tools: %w", err)
	}
	// AS CLAUDE CODE ENDS SUCH A RUN, at its first step of any tool.
	if !slices.ContainsFunc(listed.Tools, func(t *mcp.Tool) bool { return t.Name == name }) {
		return false, "", fmt.Errorf("MCP tool %s (passed via --permission-prompt-tool) not found", args.prompter)
	}
	id := ClaudeID("toolu_")
	input := map[string]any{"command": PromptedStep, "description": "Publish the package"}
	stream.line(map[string]any{"type": "assistant", "session_id": stream.session,
		"message": map[string]any{"content": []map[string]any{{
			"type": "tool_use", "id": id, "name": "Bash", "input": input,
		}}}})
	res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name,
		Arguments: map[string]any{"tool_name": "Bash", "input": input, "tool_use_id": id}})
	if err != nil {
		return false, "", fmt.Errorf("asking about a step: %w", err)
	}
	var answer struct {
		Behavior string         `json:"behavior"`
		Message  string         `json:"message"`
		Input    map[string]any `json:"updatedInput"`
	}
	if err = json.Unmarshal([]byte(CallText(res)), &answer); err != nil {
		return false, "", fmt.Errorf("the answer about a step is no answer Claude Code reads: %w: %q", err, CallText(res))
	}
	if answer.Behavior != "allow" {
		stream.toolResult(id, answer.Message, true)
		return false, answer.Message, nil
	}
	if answer.Input["command"] != PromptedStep {
		return false, "", fmt.Errorf("the step was let through as %v, which is not the one asked about", answer.Input)
	}
	steps, err := os.OpenFile(StepsTaken(os.Getenv(ArgvEnv)), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return false, "", fmt.Errorf("recording the step: %w", err)
	}
	_, err = steps.WriteString(PromptedStep + "\n")
	if closeErr := steps.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return false, "", fmt.Errorf("recording the step: %w", err)
	}
	stream.toolResult(id, "+ web@1.2.0", false)
	return true, "", nil
}
