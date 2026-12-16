package executor_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// codexStandInSub is a sub-agent thread the stand-in app-server holds.
const codexStandInSub = "019a1f62-0000-7000-8000-0000000000a1"

// codexSubAgentBox is codexBox with the stand-in app-server holding the run's
// thread and threads, each `<id> <parent>`, those named in active working.
func codexSubAgentBox(t *testing.T, threads []string, active ...string) (*executor.Runner, sandbox.Sandbox, string) {
	t.Helper()
	runner, box, record := codexBox(t, "0.171.0")
	plantFile(t, filepath.Join(record, "threads"), strings.Join(append([]string{codexStandInThread + " "}, threads...), "\n")+"\n")
	for _, id := range active {
		plantFile(t, filepath.Join(record, "active-"+id), "")
	}
	return runner, box, record
}

// subagentsLine is the stream's count of the run's sub-agent threads.
func subagentsLine(t *testing.T, box sandbox.Sandbox) string {
	t.Helper()
	for _, line := range strings.Split(boxFile(t, box, executor.PathsFor(box).Result()), "\n") {
		if strings.HasPrefix(line, `{"type":"crewlet.subagents"`) {
			return line
		}
	}
	return ""
}

// A CODEX RUN WAITS FOR ITS SUB-AGENTS, THEN ANSWERS ON THEIR RESULTS: its
// turn over, the run stays open while a thread it spawned is active on the
// app-server, and once none is, it takes one more turn on its own thread
// (`exec --remote resume`), whose answer is the run's.
//
// Mutation: take no further turn, take it before the sub-agent is idle, or
// keep the first turn's answer, and the run reads "done".
func TestACodexRunWaitsForItsSubAgentsThenAnswersOnTheirResults(t *testing.T) {
	t.Parallel()
	runner, box, record := codexSubAgentBox(t, []string{codexStandInSub + " " + codexStandInThread}, codexStandInSub)
	handle, err := runner.Start(t.Context(), box, sandbox.RunRequest{Brief: "fan out"})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	// READ AGAIN, so the wait saw the sub-agent working and went on waiting.
	waitForLines(t, filepath.Join(record, "listed"), 2, "the run to read its sub-agents' threads twice")
	if state, err := runner.Poll(t.Context(), box, handle); err != nil || state.Over() {
		t.Fatalf("the run is %v (%v) while its sub-agent works; want it open", state, err)
	}
	if got := recorded(t, record, "execs"); len(got) != 1 {
		t.Fatalf("execs %q while the sub-agent works; want the run's own turn alone", got)
	}
	if err := os.Remove(filepath.Join(record, "active-"+codexStandInSub)); err != nil {
		t.Fatal(err)
	}
	awaitOver(t, runner, box, handle, 30*time.Second, "its sub-agent finished")
	res, err := runner.Collect(t.Context(), box, handle, queue.NewAnswerBudget(nil))
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	execs := recorded(t, record, "execs")
	if len(execs) != 2 || !strings.Contains(execs[1], "resume "+codexStandInThread+" -") {
		t.Fatalf("execs %q; want the run's turn, then one on its own thread", execs)
	}
	if follow := strings.TrimSpace(strings.Join(recorded(t, record, "stdin-follow"), "\n")); follow != executor.CodexSubagentsFollowUp {
		t.Errorf("the turn after the sub-agents was briefed %q", follow)
	}
	if !res.Success || res.Text != "after-subagents" || res.SubagentGap != "" {
		t.Errorf("the run collects success %v, %q (%q), sub-agents %q; want the last turn's answer, whole",
			res.Success, res.Text, res.Error, res.SubagentGap)
	}
	if got := subagentsLine(t, box); got != `{"type":"crewlet.subagents","spawned":1,"active":0}` {
		t.Errorf("the stream's sub-agent count is %q", got)
	}
}

// A CODEX RUN THAT SPAWNED NO SUB-AGENT TAKES NO FURTHER TURN: a thread the
// app-server holds of another parent, working or not, is none of the run's.
//
// Mutation: count every thread the app-server holds, or take the further turn
// whatever the count, and the run waits or turns again.
func TestACodexRunThatSpawnedNoSubAgentTakesNoFurtherTurn(t *testing.T) {
	t.Parallel()
	const other = "019a1f62-0000-7000-8000-0000000000b2"
	runner, box, record := codexSubAgentBox(t, []string{other + " 019a1f62-0000-7000-8000-0000000000b0"}, other)
	_, res := runToEnd(t, runner, box, sandbox.RunRequest{Brief: "go"})
	if execs := recorded(t, record, "execs"); len(execs) != 1 {
		t.Errorf("execs %q; want the run's own turn alone", execs)
	}
	if !res.Success || res.Text != "done" || res.SubagentGap != "" {
		t.Errorf("the run collects success %v, %q (%q), sub-agents %q", res.Success, res.Text, res.Error, res.SubagentGap)
	}
	if got := subagentsLine(t, box); got != `{"type":"crewlet.subagents","spawned":0,"active":0}` {
		t.Errorf("the stream's sub-agent count is %q", got)
	}
}

// AN OPEN CODEX RUN STILL ENDS ON REQUEST: asked to end while its sub-agent
// works, the run ends at once, takes no further turn, and its stream says the
// sub-agent was still working, which marks its answer and its charge cut.
//
// Mutation: leave the wait out of the end protocol, or read the count only
// where the wait finished, and the run never ends or says nothing.
func TestAnOpenCodexRunStillEndsOnRequest(t *testing.T) {
	t.Parallel()
	runner, box, record := codexSubAgentBox(t, []string{codexStandInSub + " " + codexStandInThread}, codexStandInSub)
	handle, err := runner.Start(t.Context(), box, sandbox.RunRequest{Brief: "fan out"})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	waitForFile(t, filepath.Join(record, "listed"), "the run to read its sub-agents' threads")
	askEnd(t, runner, box, handle)
	awaitOver(t, runner, box, handle, 30*time.Second, "it was asked to end")
	res, err := runner.Collect(t.Context(), box, handle, queue.NewAnswerBudget(nil))
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if res.Success || res.JobEnd == "" {
		t.Errorf("an ended run collects success %v, end %q", res.Success, res.JobEnd)
	}
	// R4'S TWO MARKS: the answer is not the whole work, and the charge is short.
	if res.SubagentGap != types.SubagentCut || res.SpendGap != types.SpendCut || res.SpendGapWhy != types.SpendWhySubagentCut {
		t.Errorf("an ended run whose sub-agent worked is marked %q, spend %q (%q); want both cut", res.SubagentGap,
			res.SpendGap, res.SpendGapWhy)
	}
	if execs := recorded(t, record, "execs"); len(execs) != 1 {
		t.Errorf("execs %q; want no turn after the end", execs)
	}
	if got := subagentsLine(t, box); got != `{"type":"crewlet.subagents","spawned":1,"active":1}` {
		t.Errorf("the stream's sub-agent count is %q", got)
	}
	// THE WAIT ENDED BY THE END ITSELF, never left to die with its server.
	if errs := boxFile(t, box, executor.PathsFor(box).Err()); !strings.Contains(errs, "ended with 1 of them still working") {
		t.Errorf("the run's error stream says nothing of the wait the end cut short:\n%s", errs)
	}
}

// waitForLines waits for path to hold at least n lines, failing the case after
// 500 looks 20 ms apart.
func waitForLines(t *testing.T, path string, n int, what string) {
	t.Helper()
	for range 500 {
		if raw, err := os.ReadFile(path); err == nil && strings.Count(string(raw), "\n") >= n { //nolint:gosec // the case's own file
			return
		}
		time.Sleep(20 * time.Millisecond) //fixedwait:liveness
	}
	t.Fatalf("waited for %s", what)
}
