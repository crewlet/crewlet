package executor_test

import (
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
	read := func(file string) string {
		raw, err := os.ReadFile(filepath.Join("testdata", "subagents", "claude-code-2.1.330", file))
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimRight(string(raw), "\n")
	}
	return read(name + ".jsonl"), read(name + ".result.json")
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
