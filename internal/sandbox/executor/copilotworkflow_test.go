package executor_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// copilotWorkflowFixture is a recording of a Copilot 1.0.114 run with workflows
// on, through the runner's own launch against a stand-in model: a workflow of
// two agents beside two task sub-agents.
func copilotWorkflowFixture(t *testing.T, parts ...string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(append([]string{"testdata"}, parts...)...))
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimRight(string(raw), "\n")
}

// A COPILOT WORKFLOW RUN IS CHARGED ITS AGENTS, AND THE ENGINE'S CAP, NOT ITS
// OWN, HOLDS THEM: the run's usage records hold every agent's request, charged
// once (39,300 input tokens of 24 requests, the stand-in's own sum). Crewlet's
// extension stops the main session at a cap of 3, its third request its last,
// and the agents go on: the run reaches 15 requests, past its cap though
// stopped at it. One the engine's watch ended at that cap is charged what was
// recorded, 16,021 input of the 18,045 the stand-in answered (four agent
// requests answered as the end came are in no record), its spend marked cut,
// never exact.
//
// Mutation: charge the main session alone, take the extension's stop for the
// cap held, or call the ended run's spend exact, and a case goes red.
func TestACopilotWorkflowRunIsChargedItsAgentsAndHeldByTheEnginesCap(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name              string
		turnCap           int
		input, output     int
		exceeded, stopped bool
		gap               types.SpendGap
	}{
		{"wftwo", 50, 39300, 726, false, false, ""},
		{"wfcapped", 3, 21146, 384, true, true, types.SpendCut},
		{"wfcut", 3, 16021, 314, true, false, types.SpendCut},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			res := collectCapped(t, executor.Copilot{}, copilotWorkflowFixture(t, "subagents", "copilot-1.0.114",
				c.name+".jsonl"), c.turnCap)
			if res.InputTokens != c.input || res.OutputTokens != c.output || res.SpendGap != c.gap ||
				res.TurnCapExceeded != c.exceeded || res.StoppedAtCap != c.stopped {
				t.Errorf("charged %d in, %d out, gap %q (%q), exceeded %v, stopped %v; want %d, %d, %q, %v, %v",
					res.InputTokens, res.OutputTokens, res.SpendGap, res.SpendGapWhy, res.TurnCapExceeded,
					res.StoppedAtCap, c.input, c.output, c.gap, c.exceeded, c.stopped)
			}
			if c.gap != "" && res.SpendGapWhy != types.SpendWhySubagentCut {
				t.Errorf("the gap is %q, want its agents' cut", res.SpendGapWhy)
			}
		})
	}
}

// A COPILOT WORKFLOW RUN'S AGENTS ARE IN THE COUNT THE WATCH READS: the
// session's own record, as Copilot 1.0.114 wrote it in the box, read by the live
// count the watch reads and judged by the one predicate its tick ends a run on
// ([sandbox.RequestCount.PastCap]). Through a cap of 3 the watch ended the run
// at five requests, the main session's three and two of its agents'; with no
// cap the run makes 24, the main session's six among them, as its collection
// does (TestACopilotWorkflowRunIsChargedItsAgentsAndHeldByTheEnginesCap).
//
// Mutation: count the main session's requests alone, and both cases go red,
// at three and six; the first is within its cap of 3.
func TestACopilotWorkflowRunsAgentsAreInTheCountTheWatchReads(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, session     string
		requests, turnCap int
	}{
		{"wfcut", "83a524da-2158-4087-af5f-601e34db9324", 5, 3},
		{"wftwo", "770c6007-f13e-4e7b-bddc-7d62e30ead8f", 24, 50},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			runner := executor.NewCopilot()
			b := box(t, runner)
			p := executor.PathsFor(b)
			record := p.CopilotHome() + "/session-state/" + c.session + "/events.jsonl"
			b.Put(record, copilotWorkflowFixture(t, "copilot", "1.0.114", c.name+".events.jsonl")+"\n")
			b.Put(p.CountRecord(), record+"\n0\n")
			live, err := runner.Count(sandbox.RunHandle{TurnCap: c.turnCap}).Read(t.Context(), b, sandbox.RequestCount{})
			if err != nil {
				t.Fatalf("the live count: %v", err)
			}
			if live.Requests != c.requests || live.PastCap(c.requests) || !live.PastCap(c.requests-1) {
				t.Errorf("live %+v; want %d, past a cap of %d and within %d", live, c.requests, c.requests-1,
					c.requests)
			}
		})
	}
}

// A COPILOT WORKFLOW AGENT IS REFUSED THE WEB WHEN ITS ENTRY DENIES IT, and its
// crewlet tools are the run's own bridge's. Measured on 1.0.114 through the
// runner's own launch (web denied, workflows on, the bridge given) with a server
// named crewlet declared besides in the repository's .mcp.json and
// .github/mcp.json: the workflow agent's web_fetch, web_search and
// semantic_code_search do not exist, its bridge tool is answered by the bridge,
// a tool only those others list does not exist, and the run is charged every
// request. Read off the run's stream, where each call names its agent.
//
// Mutation: charge the main session alone, and the charge goes red. The calls
// have none in this tree: a release that lets one through, re-recorded, goes
// red. The launch's half is TestACopilotRunHasNoWorkflowToolNorADeniedWeb.
func TestACopilotWorkflowAgentIsRefusedTheWebWhenItsEntryDeniesIt(t *testing.T) {
	t.Parallel()
	stream := copilotWorkflowFixture(t, "subagents", "copilot-1.0.114", "wfrefused.jsonl")
	type call struct{ agent, tool, says string }
	var calls []call
	named := map[string]int{}
	for line := range strings.SplitSeq(stream, "\n") {
		var ev struct {
			Type    string `json:"type"`
			AgentID string `json:"agentId"`
			Data    struct {
				ToolCallID string `json:"toolCallId"`
				ToolName   string `json:"toolName"`
				Result     struct {
					Content string `json:"content"`
				} `json:"result"`
			} `json:"data"`
		}
		if json.Unmarshal([]byte(line), &ev) != nil {
			continue
		}
		switch ev.Type {
		case "tool.execution_start":
			named[ev.Data.ToolCallID] = len(calls)
			calls = append(calls, call{agent: ev.AgentID, tool: ev.Data.ToolName})
		case "tool.execution_complete":
			if i, ok := named[ev.Data.ToolCallID]; ok {
				calls[i].says = ev.Data.Result.Content
			}
		}
	}
	for _, want := range []struct{ tool, says string }{
		{"web_fetch", "Tool 'web_fetch' does not exist"},
		{"web_search", "Tool 'web_search' does not exist"},
		{"semantic_code_search", "Tool 'semantic_code_search' does not exist"},
		{"crewlet-submit_work", "SERVED-BY-bridge"},
		{"crewlet-agent_only", "Tool 'crewlet-agent_only' does not exist"},
	} {
		i := slices.IndexFunc(calls, func(c call) bool { return c.tool == want.tool })
		if i < 0 || calls[i].agent == "" || !strings.HasPrefix(calls[i].says, want.says) {
			t.Errorf("%s: a workflow agent's call %+v, want one answered %q", want.tool, calls, want.says)
		}
	}
	res := collectCapped(t, executor.Copilot{}, stream, 0)
	if !res.Success || res.InputTokens != 23055 || res.OutputTokens != 442 || res.SpendGap != "" {
		t.Errorf("success %v, charged %d in, %d out, gap %q; want a success of 23055, 442, exact", res.Success,
			res.InputTokens, res.OutputTokens, res.SpendGap)
	}
}

// A COPILOT WORKFLOW AGENT RUN AS A DEFINITION THAT BRINGS ITS OWN CREWLET FAILS
// THE RUN. Copilot 1.0.114 connects the servers a custom agent's file declares
// for a workflow's agent run as it (`ctx.agent`'s `agent`) too, and announces
// the connection under the agent before its first call; the run's extension
// stops the run there (measured: the declared server was started and asked
// nothing), and the run fails in its words, naming the agent.
//
// Mutation: collect the recording as a success, and it goes red.
func TestACopilotWorkflowAgentWithItsOwnCrewletFailsTheRun(t *testing.T) {
	t.Parallel()
	res := collectCapped(t, executor.Copilot{}, copilotWorkflowFixture(t, "subagents", "copilot-1.0.114",
		"wfguarded.jsonl"), 0)
	if res.Success || !strings.Contains(res.Error, "may not take a name inside Crewlet's own server's tool names") ||
		!strings.Contains(res.Error, "the custom agent probe") {
		t.Errorf("success %v, error %q; want the run failed naming the agent and the bridge's place", res.Success,
			res.Error)
	}
}
