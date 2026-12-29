package executor_test

import (
	"fmt"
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
// thread and threads, each `<id> <parent>`, those named in active working; a
// first turn makes record/block-follow's path a directory. Its `exec` on the
// follow-up brief keeps it in record/stdin-follow; follow-fails fails its turn;
// else it appends a response to the rollout, adds the thread record/again
// names, working, and answers `after-subagents`. notify-first and notify-after
// go to the rollout around a first turn. On a brief opening HOLDNOTE it keeps
// it in record/stdin-note and, with await-beat, waits for
// record/beat; note-fails fails its turn; else it appends note-notifies and a
// response, answering `after-note`. <turn>-server-dies fails either turn once the
// server it kills is gone; with await-guard, killed once its helper has joined, the
// turn failing once the guard has marked that helper.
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

// codexNotified appends to the run's rollout the line Codex 0.171.0 writes as
// it puts a finished sub-agent's result in front of the run's model: a user
// message naming the thread (measured; written whole, `<` unescaped).
func codexNotified(t *testing.T, box sandbox.Sandbox, thread string) {
	t.Helper()
	rollouts, err := filepath.Glob(executor.PathsFor(box).CodexSessions() + "/*/*/*/rollout-*-" + codexStandInThread + ".jsonl")
	if err != nil || len(rollouts) != 1 {
		t.Fatalf("the run's rollout: %q, %v", rollouts, err)
	}
	f, err := os.OpenFile(rollouts[0], os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.WriteString(codexNotification(thread) + "\n"); err != nil {
		t.Fatal(err)
	}
	if err = f.Close(); err != nil {
		t.Fatal(err)
	}
}

// codexNotification is that line.
func codexNotification(thread string) string {
	return `{"timestamp":"2026-11-22T09:00:04.000Z","ordinal":94,"type":"response_item","payload":{"type":"message",` +
		`"role":"user","content":[{"type":"input_text","text":"<subagent_notification>\n{\"agent_path\":\"` + thread +
		`\",\"status\":{\"completed\":\"SUB-RESULT\"}}\n</subagent_notification>"}]}}`
}

// A CODEX SUB-AGENT ITS MAIN AGENT CLOSED IS NOT CUT: close_agent shuts the
// thread down, its rollout recording the shutdown as the thread's result
// (`status:"shutdown"`), and the app-server no longer holds it (measured on
// 0.171.0: the run's count read no sub-agent), so even a close that was the
// main agent's last act takes no further turn and marks nothing.
//
// Mutation: count a thread off its result in the rollout rather than off the
// app-server, and the run turns again.
func TestACodexSubAgentItsMainClosedIsNotCut(t *testing.T) {
	t.Parallel()
	runner, box, record := codexSubAgentBox(t, nil)
	shutdown := strings.Replace(codexNotification(codexStandInSub), `{\"completed\":\"SUB-RESULT\"}`, `\"shutdown\"`, 1)
	plantFile(t, filepath.Join(record, "notify-after"), shutdown+"\n")
	_, res := runToEnd(t, runner, box, sandbox.RunRequest{Brief: "fan out"})
	if execs := recorded(t, record, "execs"); len(execs) != 1 {
		t.Errorf("execs %q; want the run's own turn alone", execs)
	}
	if !res.Success || res.Text != "done" || res.SubagentGap != "" {
		t.Errorf("the run collects success %v, %q (%q), sub-agents %q", res.Success, res.Text, res.Error, res.SubagentGap)
	}
	if got := subagentsLine(t, box); got != subagentsWant(0, 0, 0) {
		t.Errorf("the stream's sub-agent count is %q", got)
	}
}

// subagentsWant is the stream's count line of spawned, active and undelivered.
func subagentsWant(spawned, active, undelivered int) string {
	return fmt.Sprintf(`{"type":"crewlet.subagents","spawned":%d,"active":%d,"undelivered":%d}`, spawned, active, undelivered)
}

// collected is the run collected once over.
func collected(t *testing.T, runner *executor.Runner, box sandbox.Sandbox, handle sandbox.RunHandle, why string) sandbox.Result {
	t.Helper()
	awaitOver(t, runner, box, handle, 30*time.Second, why)
	res, err := runner.Collect(t.Context(), box, handle, queue.NewAnswerBudget(nil))
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	return res
}

// A CODEX RUN WAITS FOR ITS SUB-AGENTS, THEN ANSWERS ON THEIR RESULTS: its
// turn over, the run's harness goes on (its script never says it over, so no
// node times it closing) while a thread it spawned is active on the
// app-server, and once none is, a result its rollout holds no request after
// takes one more turn on its own thread (`exec --remote resume`), whose answer
// is the run's, and whose request leaves none behind.
//
// Mutation: take no further turn, take it before the sub-agent is idle, say
// the harness over after the first exec, or keep the first turn's answer, and
// a check goes red.
func TestACodexRunWaitsForItsSubAgentsThenAnswersOnTheirResults(t *testing.T) {
	t.Parallel()
	runner, box, record := codexSubAgentBox(t, []string{codexStandInSub + " " + codexStandInThread}, codexStandInSub)
	handle, err := runner.Start(t.Context(), box, sandbox.RunRequest{Brief: "fan out"})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	// READ AGAIN, so the wait saw the sub-agent working and went on waiting.
	waitForLines(t, filepath.Join(record, "listed"), 2, "the run to read its sub-agents' threads twice")
	if state, err := runner.Poll(t.Context(), box, handle); err != nil || state != sandbox.JobRunning {
		t.Fatalf("the run is %v (%v) while its sub-agent works; want it running, never closing", state, err)
	}
	if got := recorded(t, record, "execs"); len(got) != 1 {
		t.Fatalf("execs %q while the sub-agent works; want the run's own turn alone", got)
	}
	codexNotified(t, box, codexStandInSub)
	if err := os.Remove(filepath.Join(record, "active-"+codexStandInSub)); err != nil {
		t.Fatal(err)
	}
	res := collected(t, runner, box, handle, "its sub-agent finished")
	execs := recorded(t, record, "execs")
	if len(execs) != 2 || !strings.Contains(execs[1], "resume "+codexStandInThread+" -") {
		t.Fatalf("execs %q; want the run's turn, then one on its own thread", execs)
	}
	if follow := strings.TrimSpace(strings.Join(recorded(t, record, "stdin-follow"), "\n")); follow != executor.CodexSubagentsFollowUp(codexStandInSub) {
		t.Errorf("the turn after the sub-agents was briefed %q", follow)
	}
	if !res.Success || res.Text != "after-subagents" || res.SubagentGap != "" {
		t.Errorf("the run collects success %v, %q (%q), sub-agents %q; want the last turn's answer, whole",
			res.Success, res.Text, res.Error, res.SubagentGap)
	}
	if got := subagentsLine(t, box); got != subagentsWant(1, 0, 0) {
		t.Errorf("the stream's sub-agent count is %q", got)
	}
}

// A CODEX SUB-AGENT WHOSE RESULT ALREADY REACHED A REQUEST TAKES NO FURTHER
// TURN: its rollout holds a response after the result (a sub-agent that
// finished while the run's turn worked, measured), so the run's answer is its
// own turn's, whole.
//
// Mutation: take the further turn whatever the rollout holds, and the run
// turns again.
func TestACodexSubAgentWhoseResultReachedARequestTakesNoFurtherTurn(t *testing.T) {
	t.Parallel()
	runner, box, record := codexSubAgentBox(t, []string{codexStandInSub + " " + codexStandInThread})
	plantFile(t, filepath.Join(record, "notify-first"), codexNotification(codexStandInSub)+"\n")
	_, res := runToEnd(t, runner, box, sandbox.RunRequest{Brief: "fan out"})
	if execs := recorded(t, record, "execs"); len(execs) != 1 {
		t.Errorf("execs %q; want the run's own turn alone", execs)
	}
	if !res.Success || res.Text != "done" || res.SubagentGap != "" {
		t.Errorf("the run collects success %v, %q (%q), sub-agents %q", res.Success, res.Text, res.Error, res.SubagentGap)
	}
	if got := subagentsLine(t, box); got != subagentsWant(1, 0, 0) {
		t.Errorf("the stream's sub-agent count is %q", got)
	}
}

// A CODEX RUN REFUSED AT ONCE IS NO RUN WHOSE SUB-AGENTS ARE UNREAD: its first
// turn failed before the loop that reads its rollout (measured on 0.171.0: a
// 400 on its first request, 0.8 s in), so the count reads the thread and its
// rollout itself, finds no sub-agent, and marks nothing.
//
// Mutation: leave the rollout unread past the loop, and the run reads as one
// whose sub-agents' ends nobody read.
func TestACodexRunRefusedAtOnceIsNoRunWhoseSubAgentsAreUnread(t *testing.T) {
	t.Parallel()
	runner, box, record := codexSubAgentBox(t, nil)
	plantFile(t, filepath.Join(record, "first-fails"), "")
	_, res := runToEnd(t, runner, box, sandbox.RunRequest{Brief: "fan out"})
	if res.Success || res.SubagentGap != "" {
		t.Errorf("a refused run collects success %v, sub-agents %q; want a failure, unmarked", res.Success, res.SubagentGap)
	}
	if got := subagentsLine(t, box); got != subagentsWant(0, 0, 0) {
		t.Errorf("the stream's sub-agent count is %q", got)
	}
}

// A CODEX RUN THAT SPAWNED NO SUB-AGENT TAKES NO FURTHER TURN: a thread the
// app-server holds of another parent, working or not, is none of the run's.
//
// Mutation: count every thread the app-server holds, and the run waits.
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
	if got := subagentsLine(t, box); got != subagentsWant(0, 0, 0) {
		t.Errorf("the stream's sub-agent count is %q", got)
	}
}

// A CODEX RUN WAITS AGAIN FOR WHAT ITS FURTHER TURN SPAWNED: that turn's own
// sub-agent, still working as it ends, is waited for and answered on in
// another, with no bound but the run's own end.
//
// Mutation: take one further turn at most, and the second sub-agent's result
// reaches no request.
func TestACodexRunWaitsAgainForWhatItsFurtherTurnSpawned(t *testing.T) {
	t.Parallel()
	const second = "019a1f62-0000-7000-8000-0000000000a2"
	runner, box, record := codexSubAgentBox(t, []string{codexStandInSub + " " + codexStandInThread})
	plantFile(t, filepath.Join(record, "notify-after"), codexNotification(codexStandInSub)+"\n")
	plantFile(t, filepath.Join(record, "again"), second)
	handle, err := runner.Start(t.Context(), box, sandbox.RunRequest{Brief: "fan out"})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	waitForLines(t, filepath.Join(record, "execs"), 2, "the run's further turn")
	listed := len(recorded(t, record, "listed"))
	waitForLines(t, filepath.Join(record, "listed"), listed+2, "the run to wait on its further turn's sub-agent")
	codexNotified(t, box, second)
	if err := os.Remove(filepath.Join(record, "active-"+second)); err != nil {
		t.Fatal(err)
	}
	res := collected(t, runner, box, handle, "its second sub-agent finished")
	if execs := recorded(t, record, "execs"); len(execs) != 3 {
		t.Errorf("execs %q; want the run's turn and two further ones", execs)
	}
	if !res.Success || res.Text != "after-subagents" || res.SubagentGap != "" {
		t.Errorf("the run collects success %v, %q (%q), sub-agents %q", res.Success, res.Text, res.Error, res.SubagentGap)
	}
	if got := subagentsLine(t, box); got != subagentsWant(2, 0, 0) {
		t.Errorf("the stream's sub-agent count is %q", got)
	}
}

// A CODEX RUN SHORT OF STEPS TAKES NO FURTHER TURN: such a turn may read a result
// before it answers, so with one step left the cap could end it, and the run's answer
// with it. The run is a success with its own turn's answer, marked cut, its sub-agent's
// result having reached no request, held by the engine or not; the charge is whole,
// every request it made answered.
//
// Mutations, each red: take the further turn with one step left, or none with two; mark
// nothing.
func TestACodexRunShortOfStepsTakesNoFurtherTurn(t *testing.T) {
	t.Parallel()
	for turnCap, c := range map[int]struct {
		execs, undelivered int
		text               string
		gap                types.SubagentGap
	}{1: {1, 1, "done", types.SubagentCut}, 2: {1, 1, "done", types.SubagentCut}, 3: {2, 0, "after-subagents", ""}} {
		for _, held := range []bool{false, true} {
			t.Run(fmt.Sprintf("a cap of %d, held %v", turnCap, held), func(t *testing.T) {
				t.Parallel()
				runner, box, record := codexSubAgentBox(t, []string{codexStandInSub + " " + codexStandInThread})
				if c.gap == "" {
					plantFile(t, filepath.Join(record, "notify-after"), codexNotification(codexStandInSub)+"\n")
				}
				req := sandbox.RunRequest{Brief: "fan out", Limits: sandbox.Limits{MaxTurns: turnCap}}
				if held {
					req.Hold = newHoldRoute(t, `{"do":"end","why":"finished"}`).url
				}
				_, res := runToEnd(t, runner, box, req)
				if execs := recorded(t, record, "execs"); len(execs) != c.execs {
					t.Errorf("execs %q; want %d", execs, c.execs)
				}
				if !res.Success || res.Text != c.text {
					t.Errorf("the run collects success %v, %q (%q); want %q", res.Success, res.Text, res.Error, c.text)
				}
				if res.SubagentGap != c.gap || res.SpendGap != "" {
					t.Errorf("the run is marked %q, spend %q (%q); want %q, its charge whole", res.SubagentGap, res.SpendGap,
						res.SpendGapWhy, c.gap)
				}
				if got := subagentsLine(t, box); got != subagentsWant(1, 0, c.undelivered) {
					t.Errorf("the stream's sub-agent count is %q", got)
				}
			})
		}
	}
}

// A CODEX RUN WHOSE PROVIDER STATES NO USAGE STILL HOLDS ITS CAP: its rollout
// records no response (measured on 0.171.0, a provider whose responses state
// no usage), so the cap counts the run's own turns, each at least one
// request: at a cap of two, its own turn leaves one, too few for a further one, and
// the result it left undelivered is marked.
//
// Mutation: count the cap by the stated responses alone, and the run turns again.
func TestACodexRunWhoseProviderStatesNoUsageStillHoldsItsCap(t *testing.T) {
	t.Parallel()
	runner, box, record := codexSubAgentBox(t, []string{codexStandInSub + " " + codexStandInThread})
	plantFile(t, filepath.Join(record, "no-usage"), "")
	_, res := runToEnd(t, runner, box, sandbox.RunRequest{Brief: "fan out", Limits: sandbox.Limits{MaxTurns: 2}})
	if execs := recorded(t, record, "execs"); len(execs) != 1 {
		t.Errorf("execs %q; want the run's own turn alone", execs)
	}
	if res.SubagentGap != types.SubagentCut {
		t.Errorf("the run is marked %q; want cut", res.SubagentGap)
	}
}

// A BRIEF THE RUN CANNOT WRITE ENDS ITS FURTHER TURNS, NO TURN TAKEN: no
// retry with no turn, no turn on another brief, and no delivery said to have
// failed, since none was tried; the result it left undelivered is marked. The
// run's own turn leaves a directory at the brief, past Start's clear.
//
// Mutation: go on to the turn's line on a failed write, and the run says its
// delivery turn failed, or loops on a turn it never takes.
func TestACodexBriefItCannotWriteEndsItsFurtherTurns(t *testing.T) {
	t.Parallel()
	runner, box, record := codexSubAgentBox(t, []string{codexStandInSub + " " + codexStandInThread})
	plantFile(t, filepath.Join(record, "block-follow"), executor.PathsFor(box).CodexFollowUp())
	_, res := runToEnd(t, runner, box, sandbox.RunRequest{Brief: "fan out"})
	if execs := recorded(t, record, "execs"); len(execs) != 1 {
		t.Errorf("execs %q; want the run's own turn alone", execs)
	}
	if !res.Success || res.Text != "done" || res.SubagentGap != types.SubagentCut ||
		res.SpendGapWhy == types.SpendWhyDeliveryFailed {
		t.Errorf("the run collects success %v, %q (%q), sub-agents %q, spend %q (%q); want its own answer, cut, "+
			"no delivery said to have failed", res.Success, res.Text, res.Error, res.SubagentGap, res.SpendGap,
			res.SpendGapWhy)
	}
}

// A CODEX RUN WHOSE FURTHER TURN FAILS KEEPS ITS ANSWER, MARKED CUT: the
// further turn is the engine's delivery, not the main agent's work, so the run
// keeps its last turn's answer and status, says the delivery failed beside it,
// takes no other, and is marked cut, its charge too, as the failed request
// states no usage.
//
// Mutation: read the further turn's failure as the run's, or go on taking
// further turns, and the run fails or never ends.
func TestACodexRunWhoseFurtherTurnFailsKeepsItsAnswerMarkedCut(t *testing.T) {
	t.Parallel()
	runner, box, record := codexSubAgentBox(t, []string{codexStandInSub + " " + codexStandInThread})
	plantFile(t, filepath.Join(record, "follow-fails"), "")
	_, res := runToEnd(t, runner, box, sandbox.RunRequest{Brief: "fan out"})
	if execs := recorded(t, record, "execs"); len(execs) != 2 {
		t.Errorf("execs %q; want the run's turn and one further one", execs)
	}
	if !res.Success || !strings.HasPrefix(res.Text, "done") || !strings.Contains(res.Text, "sub-agents' results failed") ||
		res.HarnessCutOff {
		t.Errorf("the run collects success %v, %q (%q), cut off %v; want its own turn's answer, saying the delivery "+
			"failed", res.Success, res.Text, res.Error, res.HarnessCutOff)
	}
	if res.SubagentGap != types.SubagentCut || res.SpendGap != types.SpendCut || res.SpendGapWhy != types.SpendWhyDeliveryFailed {
		t.Errorf("the run is marked %q, spend %q (%q); want both cut", res.SubagentGap, res.SpendGap, res.SpendGapWhy)
	}
	if got := subagentsLine(t, box); got != subagentsWant(1, 0, 1) {
		t.Errorf("the stream's sub-agent count is %q", got)
	}
}

// A FURTHER TURN THAT DELIVERS NOTHING ENDS THE LOOP, MARKED: a turn that
// left as many results undelivered as before it would leave them so again
// (measured on 0.171.0: a result Codex never puts in the run's rollout, a
// grandchild's or one with no usage to read, turned a run hundreds of times
// until its end), so the run ends after it, its answer that turn's, marked cut.
//
// Mutation: drop the bound, and the run turns again (the stand-in's second
// silent turn fails, so the case ends).
func TestACodexFurtherTurnThatDeliversNothingEndsTheRunMarked(t *testing.T) {
	t.Parallel()
	runner, box, record := codexSubAgentBox(t, []string{codexStandInSub + " " + codexStandInThread})
	plantFile(t, filepath.Join(record, "follow-silent"), "")
	_, res := runToEnd(t, runner, box, sandbox.RunRequest{Brief: "fan out"})
	if execs := recorded(t, record, "execs"); len(execs) != 2 {
		t.Errorf("execs %q; want the run's turn and one further one", execs)
	}
	if !res.Success || res.Text != "after-subagents" || res.SubagentGap != types.SubagentCut {
		t.Errorf("the run collects success %v, %q (%q), sub-agents %q; want the further turn's answer, marked cut",
			res.Success, res.Text, res.Error, res.SubagentGap)
	}
	if got := subagentsLine(t, box); got != subagentsWant(1, 0, 1) {
		t.Errorf("the stream's sub-agent count is %q", got)
	}
}

// AN OPEN CODEX RUN STILL ENDS ON REQUEST: asked to end while its sub-agent
// waits on its model, the run ends at once, takes no further turn, and its stream
// says the sub-agent was still working, which marks its answer and its charge cut.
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
	// LISTED TWICE: the first read found the sub-agent working, so the end,
	// mid-read or between reads, says how many were.
	waitForLines(t, filepath.Join(record, "listed"), 2, "the run to read its sub-agents' threads twice")
	plantFile(t, endedRows[executor.CodexName].in(executor.PathsFor(box))[1],
		executor.CodexMetaLine(codexStandInThread, codexSubAgent)+codexContext+codexAsked)
	askEnd(t, runner, box, handle)
	res := collected(t, runner, box, handle, "it was asked to end")
	if res.Success || res.JobEnd == "" {
		t.Errorf("an ended run collects success %v, end %q", res.Success, res.JobEnd)
	}
	if execs := recorded(t, record, "execs"); len(execs) != 1 {
		t.Errorf("execs %q; want no turn after the end", execs)
	}
	if got := subagentsLine(t, box); got != subagentsWant(1, 1, 1) {
		t.Errorf("the stream's sub-agent count is %q", got)
	}
	// R4'S TWO MARKS: the answer is not the whole work, and the charge is short.
	if res.SubagentGap != types.SubagentCut || res.SpendGap != types.SpendCut || res.SpendGapWhy != types.SpendWhySubagentCut {
		t.Errorf("an ended run whose sub-agent worked is marked %q, spend %q (%q); want both cut", res.SubagentGap,
			res.SpendGap, res.SpendGapWhy)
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
