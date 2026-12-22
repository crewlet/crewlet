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

// copilotWorkflowFixture is a recording of a Copilot 1.0.129 run with workflows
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
// OWN, HOLDS THEM: every agent's request is charged once (44,325 input tokens
// of 25, the stand-in's own sum). The extension stops the main session at a
// cap of 3 and the agents take the run to 15. One the watch ended at that cap
// is charged what was recorded, 16,021 of the 18,045 answered (two task
// agents' requests out at the extension's stop, two workflow agents' at the
// engine's end), cut, never exact; one its agents took past a cap of 6 with
// the main session at four requests, 23,055 of 25,105 (four out at the end).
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
		{"wftwo", 50, 44325, 826, false, false, ""},
		{"wfcapped", 3, 21146, 384, true, true, types.SpendCut},
		{"wfcut", 3, 16021, 314, true, false, types.SpendCut},
		{"wfended", 6, 23055, 442, true, false, types.SpendCut},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			res := collectCapped(t, executor.Copilot{}, copilotWorkflowFixture(t, "subagents", "copilot-1.0.129",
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
// session's own record, as Copilot 1.0.129 wrote it in the box, read by the live
// count the watch reads and judged by the one predicate its tick ends a run on
// ([sandbox.RequestCount.PastCap]). Through a cap of 3 the watch ended the run
// at five requests, the main session's three and two of its agents'; through
// a cap of 6, at ten, the main session's four; at a cap of 50 the run makes
// 25, the main session's seven among them, as its collection does
// (TestACopilotWorkflowRunIsChargedItsAgentsAndHeldByTheEnginesCap).
//
// Mutation: count the main session's requests alone, and every case goes red,
// at three, four and seven; the first two within their caps.
func TestACopilotWorkflowRunsAgentsAreInTheCountTheWatchReads(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, session     string
		requests, turnCap int
	}{
		{"wfcut", "b855781b-8c85-47f7-8831-48245aa391f1", 5, 3},
		{"wfended", "7e465a0b-b8fe-49d5-b6df-7b35fdf0ea45", 10, 6},
		{"wftwo", "5bfa2cce-59cc-4f22-8502-4b704b5c2cdb", 25, 50},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			runner := executor.NewCopilot()
			b := box(t, runner)
			p := executor.PathsFor(b)
			record := p.CopilotHome() + "/session-state/" + c.session + "/events.jsonl"
			b.Put(record, copilotWorkflowFixture(t, "copilot", "1.0.129", c.name+".events.jsonl")+"\n")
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

// A COPILOT RUN THE ENGINE ENDED MAKES NO MAIN REQUEST AFTER ITS END, though
// its main session never reached the cap: its workflow's agents took the run
// past a cap of 6 while the main session had made four requests, the engine's
// watch ended it, and the workflow, cancelled, woke the main session as it
// settled in Copilot's teardown. The run's extension, told of the end by the
// script's mark, refused that prompt, and no request of the main session's
// follows the end in its record (measured on 1.0.129 through the runner's own
// launch).
//
// Mutation: none in this tree; a release or an extension that lets the
// woken prompt through, re-recorded, goes red. The extension's half is
// TestAnEndingCopilotExtensionOutlivesCopilotsTeardown.
func TestACopilotRunTheEngineEndedMakesNoMainRequestAfterItsEnd(t *testing.T) {
	t.Parallel()
	ended, refused, after := false, false, 0
	for line := range strings.SplitSeq(copilotWorkflowFixture(t, "copilot", "1.0.129", "wfended.events.jsonl"), "\n") {
		var ev struct {
			Type    string `json:"type"`
			AgentID string `json:"agentId"`
			Data    struct {
				Reason   string `json:"reason"`
				HookType string `json:"hookType"`
				Output   struct {
					Decision string `json:"decision"`
				} `json:"output"`
			} `json:"data"`
		}
		if json.Unmarshal([]byte(line), &ev) != nil || ev.AgentID != "" {
			continue
		}
		switch {
		case ev.Type == "abort" && ev.Data.Reason == "user_initiated":
			ended = true
		case ended && ev.Type == "hook.end" && ev.Data.HookType == "userPromptSubmitted":
			refused = refused || ev.Data.Output.Decision == "block"
		case ended && ev.Type == "session.usage_record":
			after++
		}
	}
	if !ended || !refused || after != 0 {
		t.Errorf("ended %v, the woken prompt refused %v, main requests after the end %d; want true, true, 0",
			ended, refused, after)
	}
}

// A COPILOT WORKFLOW AGENT IS REFUSED THE WEB WHEN ITS ENTRY DENIES IT, and its
// crewlet tools are the run's own bridge's. Measured on 1.0.129 through the
// runner's own launch (web denied, workflows on, the bridge given) with a server
// named crewlet declared besides in the repository's .mcp.json and
// .github/mcp.json: the workflow agent's web_fetch, web_search and both code
// searches do not exist, its bridge tool is answered by the bridge, a tool only
// those others list does not exist, and the run is charged every request. Read
// off the run's stream, where each call names its agent.
//
// Mutation: charge the main session alone, and the charge goes red. The calls
// have none in this tree: a release that lets one through, re-recorded, goes
// red. The launch's half is TestACopilotRunHasNoWorkflowToolNorADeniedWeb.
func TestACopilotWorkflowAgentIsRefusedTheWebWhenItsEntryDeniesIt(t *testing.T) {
	t.Parallel()
	stream := copilotWorkflowFixture(t, "subagents", "copilot-1.0.129", "wfrefused.jsonl")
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
		{"lexical_code_search", "Tool 'lexical_code_search' does not exist"},
		{"crewlet-submit_work", "SERVED-BY-bridge"},
		{"crewlet-agent_only", "Tool 'crewlet-agent_only' does not exist"},
	} {
		i := slices.IndexFunc(calls, func(c call) bool { return c.tool == want.tool })
		if i < 0 || calls[i].agent == "" || !strings.HasPrefix(calls[i].says, want.says) {
			t.Errorf("%s: a workflow agent's call %+v, want one answered %q", want.tool, calls, want.says)
		}
	}
	res := collectCapped(t, executor.Copilot{}, stream, 0)
	if !res.Success || res.InputTokens != 23566 || res.OutputTokens != 449 || res.SpendGap != "" {
		t.Errorf("success %v, charged %d in, %d out, gap %q; want a success of 23566, 449, exact", res.Success,
			res.InputTokens, res.OutputTokens, res.SpendGap)
	}
}

// A COPILOT WORKFLOW AGENT RUN AS A DEFINITION THAT BRINGS ITS OWN CREWLET FAILS
// THE RUN. Copilot 1.0.129 connects the servers a custom agent's file declares
// for a workflow's agent run as it (`ctx.agent`'s `agent`) too, and announces
// the connection under the agent before its first call; the run's extension
// stops the run there (measured: the declared server was started and asked
// nothing), and the run fails in its words, naming the agent.
//
// Mutation: collect the recording as a success, and it goes red.
func TestACopilotWorkflowAgentWithItsOwnCrewletFailsTheRun(t *testing.T) {
	t.Parallel()
	res := collectCapped(t, executor.Copilot{}, copilotWorkflowFixture(t, "subagents", "copilot-1.0.129",
		"wfguarded.jsonl"), 0)
	if res.Success || !strings.Contains(res.Error, "may not take a name inside Crewlet's own server's tool names") ||
		!strings.Contains(res.Error, "the custom agent probe") {
		t.Errorf("success %v, error %q; want the run failed naming the agent and the bridge's place", res.Success,
			res.Error)
	}
}
