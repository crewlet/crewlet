package executor_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// claudeWorkflowRun is a measured Claude Code 2.1.330 run with workflows on,
// through the runner's own launch against a stand-in model: its stream and the
// result file its script copied.
func claudeWorkflowRun(t *testing.T, name string) (stream, result string) {
	t.Helper()
	return claudeWorkflowFile(t, "2.1.330", name+".jsonl"), claudeWorkflowFile(t, "2.1.330", name+".result.json")
}

// claudeWorkflowFile is file of the runs measured on Claude Code release.
func claudeWorkflowFile(t *testing.T, release, file string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "subagents", "claude-code-"+release, file))
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimRight(string(raw), "\n")
}

// A CLAUDE CODE RUN'S WORKFLOW AGENTS ARE CHARGED TO IT, once: the first result's
// spend since the last sums every request, the agents' too, and the result the
// main agent's turn on the workflow's notice closes with states none. The
// stand-in answered 15 requests of 25,620 input and 477 output tokens. A run the
// engine ended at its cap with the agents at work is charged what was recorded,
// 15,510 input of the 16,521 the stand-in answered (two of the agents' requests
// answered as the kill came are in no record), and its spend is marked cut,
// never exact (collected under its cap:
// TestAClaudeWorkflowRunEndedAtItsCapIsCollectedPastIt).
//
// Mutation: charge the result line alone, add the notice's result to the
// first's, or call the cut run's spend exact, and a case goes red.
func TestAClaudeWorkflowRunIsChargedItsAgents(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name          string
		input, output int
		gap           types.SpendGap
		why           types.SpendGapWhy
	}{{"wftwo", 25620, 477, "", ""}, {"wfcut", 15510, 307, types.SpendCut, types.SpendWhySubagentCut}} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			stream, result := claudeWorkflowRun(t, c.name)
			runner, b := reportedRun(t, executor.ClaudeCode{}, stream)
			b.Put(executor.ClaudeCode{}.Output(paths(b)).Result, result)
			res, err := runner.Collect(t.Context(), b, sandbox.RunHandle{}, queue.NewAnswerBudget(nil))
			if err != nil {
				t.Fatalf("Collect: %v", err)
			}
			if res.InputTokens != c.input || res.OutputTokens != c.output || res.SpendGap != c.gap ||
				res.SpendGapWhy != c.why {
				t.Errorf("charged %d in, %d out, gap %q (%q); want %d, %d, %q (%q)", res.InputTokens, res.OutputTokens,
					res.SpendGap, res.SpendGapWhy, c.input, c.output, c.gap, c.why)
			}
		})
	}
}

// A WORKFLOW AGENT IS REFUSED THE WEB WHEN ITS ENTRY DENIES IT, and its crewlet
// tools are the run's own bridge's. Measured on each release through the
// runner's own launch (web denied, workflows on, the bridge given) with a server
// named crewlet declared besides in the home's and the repository's .mcp.json
// and in the definition the agent ran as: its web calls are refused as disabled,
// its bridge tool answered by the bridge, a tool only those others list is no
// tool, and the run is charged every request. Only the agent's requests, calls
// and results are kept of its transcript.
//
// Mutation: none in this tree; a release that lets one through, re-recorded, goes
// red. The launch's half is TestAClaudeRunIsRefusedItsWorkflowsAndADeniedWeb.
func TestAWorkflowAgentIsRefusedTheWebWhenItsEntryDeniesIt(t *testing.T) {
	t.Parallel()
	for _, release := range []string{"2.1.310", "2.1.322", "2.1.330"} {
		t.Run(release, func(t *testing.T) {
			t.Parallel()
			results := workflowAgentResults(t, claudeWorkflowFile(t, release, "wfrefused.agent.jsonl"))
			for _, want := range []struct {
				tool, says string
				refused    bool
			}{
				{"WebFetch", "WebFetch is disabled for this session", true},
				{"WebSearch", "WebSearch is disabled for this session", true},
				{"mcp__crewlet__submit_work", "SERVED-BY-bridge", false},
				{"mcp__crewlet__agent_only", "No such tool available", true},
			} {
				got, ok := results[want.tool]
				if !ok || got.refused != want.refused || !strings.Contains(got.says, want.says) {
					t.Errorf("%s: called %v, refused %v, %q; want refused %v, saying %q", want.tool, ok,
						got.refused, got.says, want.refused, want.says)
				}
			}
			runner, b := reportedRun(t, executor.ClaudeCode{}, claudeWorkflowFile(t, release, "wfrefused.jsonl"))
			b.Put(executor.ClaudeCode{}.Output(paths(b)).Result, claudeWorkflowFile(t, release, "wfrefused.result.json"))
			res, err := runner.Collect(t.Context(), b, sandbox.RunHandle{}, queue.NewAnswerBudget(nil))
			if err != nil {
				t.Fatalf("Collect: %v", err)
			}
			if !res.Success || res.InputTokens != 17536 || res.OutputTokens != 335 || res.SpendGap != "" {
				t.Errorf("success %v, charged %d in, %d out, gap %q; want a success of 17536, 335, exact",
					res.Success, res.InputTokens, res.OutputTokens, res.SpendGap)
			}
		})
	}
}

// toolResult is what a transcript's agent was answered to a call.
type toolResult struct {
	says    string
	refused bool
}

// workflowAgentResults is each tool an agent's transcript calls, by name, with
// the result it was answered.
func workflowAgentResults(t *testing.T, transcript string) map[string]toolResult {
	t.Helper()
	type block struct {
		Type      string          `json:"type"`
		ID        string          `json:"id"`
		Name      string          `json:"name"`
		ToolUseID string          `json:"tool_use_id"`
		IsError   bool            `json:"is_error"`
		Content   json.RawMessage `json:"content"`
	}
	named, results := map[string]string{}, map[string]toolResult{}
	for line := range strings.SplitSeq(transcript, "\n") {
		var rec struct {
			Message struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		var blocks []block
		if json.Unmarshal([]byte(line), &rec) != nil || json.Unmarshal(rec.Message.Content, &blocks) != nil {
			continue
		}
		for _, b := range blocks {
			switch b.Type {
			case "tool_use":
				named[b.ID] = b.Name
			case "tool_result":
				results[named[b.ToolUseID]] = toolResult{says: string(b.Content), refused: b.IsError}
			}
		}
	}
	return results
}
