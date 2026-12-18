package executor_test

import (
	"os"
	"path/filepath"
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
// extension stops the main session at a cap of 3 and the agents go on to 16
// requests, so the run is past its cap though stopped at it. One the engine's
// watch ended at that cap is charged what was recorded, 21,031 input of the
// 22,038 the stand-in answered (two agent requests answered as the kill came
// are in no record), its spend marked cut, never exact.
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
		{"wftwo", 0, 39300, 726, false, false, ""},
		{"wfcapped", 3, 26164, 484, true, true, types.SpendCut},
		{"wfcut", 3, 21031, 414, true, false, types.SpendCut},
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

// A COPILOT WORKFLOW RUN'S AGENTS GO PAST ITS CAP TO THE WATCH: the run's own
// record, as the engine's watch ended the recorded run at a cap of 3, holds six
// requests, its agents' among them, read by the live count the watch reads and
// judged past the cap by the one predicate its tick ends a run on
// ([sandbox.RequestCount.PastCap]).
//
// Mutation: count the main session's requests alone, and the run is within its
// cap to the watch.
func TestACopilotWorkflowRunPastItsCapIsPastItToTheWatch(t *testing.T) {
	t.Parallel()
	runner := executor.NewCopilot()
	b := box(t, runner)
	p := executor.PathsFor(b)
	record := p.CopilotHome() + "/session-state/23784331-51a8-4a56-b120-790306849d29/events.jsonl"
	b.Put(record, copilotWorkflowFixture(t, "copilot", "1.0.114", "wfcut.events.jsonl")+"\n")
	b.Put(p.CountRecord(), record+"\n0\n")
	live, err := runner.Count(sandbox.RunHandle{TurnCap: 3}).Read(t.Context(), b, sandbox.RequestCount{})
	if err != nil {
		t.Fatalf("the live count: %v", err)
	}
	if live.Requests != 6 || !live.PastCap(3) || live.PastCap(6) {
		t.Errorf("live %+v; want 6, past a cap of 3 and within 6", live)
	}
}
