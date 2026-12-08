package standintest

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/crewlet/crewlet/internal/httpx"
	"github.com/crewlet/crewlet/internal/toolname"
)

// The stand-in MCP server of a held call's case, as the company names it, and
// its one tool, which starts at Needs approval (ADR-0077).
const (
	// HeldToolName is the server's one tool.
	HeldToolName = "close_issue"
	// HeldServer is the server's name in the company.
	HeldServer = "tracker"
)

// What the run carrying a held call on is told, as internal/agent/runner
// writes it: in its own session, or as a fresh run.
const (
	HeldAnswered = "## Your call was answered"
	HeldReseeded = "called a tool that asks a person first"
)

// codingCallHeld is a [ModeApproval] run's calls: the tool at Needs
// approval over the server's own bridge endpoint, which answers it held; the
// submission the bridge refuses it after; and the Stop hook its harness runs as
// it ends its turn.
func codingCallHeld(ctx context.Context, args codingArgs, hooks codingHooks, thread *codingSessionThread,
	stream codingStream) error {
	server, err := bridgedServerURL(args.mcpConfig, HeldServer)
	if err != nil {
		return err
	}
	tracker, err := mcp.NewClient(&mcp.Implementation{Name: "claude", Version: "e2e"}, nil).
		Connect(ctx, &mcp.StreamableClientTransport{Endpoint: server, HTTPClient: httpx.Client(0)}, nil)
	if err != nil {
		return fmt.Errorf("connecting to the bridge's %s endpoint at %s: %w", HeldServer, server, err)
	}
	defer func() { _ = tracker.Close() }()
	stream.init([]string{HeldToolName, toolname.SubmitWork})
	id := ClaudeID("toolu_")
	input := map[string]any{"id": "7"}
	stream.toolUse(id, HeldToolName, input)
	out, failed, err := callOverBridge(ctx, hooks, thread, tracker, HeldServer, id, HeldToolName, input)
	if err != nil {
		return err
	}
	stream.toolResult(id, out, failed)
	if !failed || !strings.Contains(out, "was NOT called") {
		return fmt.Errorf("a call to a tool at Needs approval answered %q (failed %v), want it held", out, failed)
	}
	bridge, err := bridgeURL(args.mcpConfig)
	if err != nil {
		return err
	}
	session, err := mcp.NewClient(&mcp.Implementation{Name: "claude", Version: "e2e"}, nil).
		Connect(ctx, &mcp.StreamableClientTransport{Endpoint: bridge, HTTPClient: httpx.Client(0)}, nil)
	if err != nil {
		return fmt.Errorf("connecting to the bridge at %s: %w", bridge, err)
	}
	defer func() { _ = session.Close() }()
	if err = listBridge(ctx, session); err != nil {
		return err
	}
	id = ClaudeID("toolu_")
	submission := map[string]any{"outcome": "delivered", "summary": "Closed before the answer."}
	stream.toolUse(id, toolname.SubmitWork, submission)
	if out, failed, err = callOverBridge(ctx, hooks, thread, session, toolServerName, id,
		toolname.SubmitWork, submission); err != nil {
		return err
	}
	stream.toolResult(id, out, failed)
	if !failed || !strings.Contains(out, "parked on their answer") {
		return fmt.Errorf("a submission after the held call answered %q (failed %v), want it refused as parked",
			out, failed)
	}
	_, err = hooks.play(ctx, session, codingEventFinish, thread, stream)
	return err
}

// bridgedServerURL is where the run's MCP config serves server over the bridge.
func bridgedServerURL(path, server string) (string, error) {
	raw, err := os.ReadFile(path) //nolint:gosec // the run's own config, in its box
	if err != nil {
		return "", fmt.Errorf("reading the MCP config: %w", err)
	}
	var doc struct {
		Servers map[string]struct {
			URL string `json:"url"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return "", fmt.Errorf("reading the MCP config: %w", err)
	}
	s, ok := doc.Servers[server]
	if !ok || s.URL == "" {
		return "", fmt.Errorf("the MCP config serves no %q over the bridge: %s", server, raw)
	}
	return s.URL, nil
}
