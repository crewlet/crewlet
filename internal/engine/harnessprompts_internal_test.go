package engine

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/httpx/httpxtest"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// promptFor asks the harness's prompt of session as Claude Code does, about the step
// tool would take, and is what it answers: "allow", or the words its agent is told.
func promptFor(t *testing.T, session *mcp.ClientSession, tool, call string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: mcpbridge.PromptTool, Arguments: map[string]any{
		"tool_name": tool, "input": map[string]any{"command": "npm publish"}, "tool_use_id": call}})
	if err != nil {
		t.Fatalf("asking about %s: %v", tool, err)
	}
	var answer struct {
		Behavior, Message string
	}
	text, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("the answer about %s is %+v, want one text", tool, res.Content)
	}
	if err = json.Unmarshal([]byte(text.Text), &answer); err != nil {
		t.Fatalf("the answer about %s does not read: %v: %s", tool, err, text.Text)
	}
	if answer.Behavior == "allow" {
		return answer.Behavior
	}
	return answer.Message
}

// A JOB'S HARNESS IS WIRED TO HAND ITS PROMPTS OVER ONLY WHERE IT CAN: named the bridge's
// tool, which lists it, and asked nothing of a harness that hands none, whose bridge lists
// no such tool. What it hands over goes on ITS OWN run's record, and what the engine
// decides itself does not. Through the real launcher and bridge, because each is a line of
// wiring in openBridge and Launch.
//
// Mutation: leave the prompts off the opening, the job's terms or the request, or answer
// for another job than the one launched, and this is red.
func TestOnlyAHarnessThatHandsItsPromptsOverIsWiredTo(t *testing.T) {
	t.Parallel()
	for name, hands := range map[string]sandbox.Prompts{
		"hands them over": executor.ClaudeCode{}.Prompts(), "hands none": nil,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			run := bridgedRig(t, "t-prompts", newHeldTool("read_page"))
			run.jobs.HandsPrompts, run.jobs.Names = hands, executor.ClaudeCode{}.NamesTool
			run = run.launch(t, nil)

			started := run.jobs.Started()
			var want sandbox.PromptWiring
			if hands != nil {
				want = sandbox.PromptWiring{Server: config.ToolServerName, Tool: mcpbridge.PromptTool}
			}
			if got := started[len(started)-1].Prompts; got != want {
				t.Errorf("the job hands its prompts to %+v, want %+v", got, want)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			listed, err := run.session.ListTools(ctx, nil)
			if err != nil {
				t.Fatalf("ListTools: %v", err)
			}
			lists := false
			for _, tool := range listed.Tools {
				lists = lists || tool.Name == mcpbridge.PromptTool
			}
			if lists != (hands != nil) {
				t.Errorf("the bridge lists the prompts' tool: %v, want %v", lists, hands != nil)
			}
			if hands == nil {
				return
			}
			if said := promptFor(t, run.session, "mcp__"+config.ToolServerName+"__read_page", "toolu_1"); said != "allow" {
				t.Errorf("a call of the engine's own tool, which it decides itself, was put to a person: %q", said)
			}
			if row := run.row(t, "t-prompts"); row.Question != "" {
				t.Fatalf("the run's record holds the question %q, and nothing was asked", row.Question)
			}
			if said := promptFor(t, run.session, "Bash", "toolu_2"); !strings.Contains(said, "a person has to allow it first") {
				t.Errorf("a step nobody allowed was answered %q", said)
			}
			row := run.row(t, "t-prompts")
			if row.Question != "May swe run `npm publish`?" || row.HarnessPrompt == nil ||
				row.HarnessPrompt.Job != row.LaunchID {
				t.Errorf("the run's record holds the question %q with the prompt %+v", row.Question, row.HarnessPrompt)
			}
		})
	}
}

// A RUN A NODE SERVES AGAIN HAS ITS PROMPTS ANSWERED THERE TOO: its box was started naming
// the tool, and its harness ends the run at the next step of any tool where the server that
// connects lists none.
//
// Mutation: leave the prompts off the terms a recovered job is served on, and the tool is
// gone.
func TestARecoveredRunsPromptsAreAnswered(t *testing.T) {
	t.Parallel()
	e, _ := indicating(t, notify.StatusAlways)
	e.Company().Config.TurnEngine.DelegationDepthLimit = 3
	rig := rigRuns(t, e, nil)
	for _, r := range rig.runners {
		r.HandsPrompts = executor.ClaudeCode{}.Prompts()
	}
	endpoint := parkOnARun(t, e, rig, "run-prompts")
	dialed := restartBridge(t, e, endpoint)
	e.reopenAgentRun(t.Context(), rig.row(t, "run-prompts"))

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	session, err := mcp.NewClient(&mcp.Implementation{Name: "coding-agent", Version: "1"}, nil).
		Connect(ctx, &mcp.StreamableClientTransport{Endpoint: dialed, HTTPClient: httpxtest.Pool(t)}, nil)
	if err != nil {
		t.Fatalf("the box could not reach its tools after the recovery: %v", err)
	}
	t.Cleanup(func() { _ = session.Close() })
	if said := promptFor(t, session, "Bash", "toolu_1"); !strings.Contains(said, "a person has to allow it first") {
		t.Errorf("a step of the recovered run was answered %q", said)
	}
	if row := rig.row(t, "run-prompts"); row.HarnessPrompt == nil || row.HarnessPrompt.Job != row.LaunchID {
		t.Errorf("the recovered run's record holds the prompt %+v", row.HarnessPrompt)
	}
}
