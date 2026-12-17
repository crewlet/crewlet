package executor

import (
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A KIMI RUN IS OVER ONCE ITS MAIN AGENT AND ITS SUB-AGENTS ARE DONE, WHATEVER
// SHELL STILL RUNS: the server says only that something runs in the background,
// and the driver reads what off the agents' records, whose lines are 2.7.2's.
// A sub-agent holds the run while it works and until its main agent has gone on
// from its end; one of a sub-agent's own, until it ends; and so do records that
// are not there yet, or end inside a line. What an earlier run of a continued
// session left unfinished holds nothing.
//
// Mutations, each red: hold for a shell; take an ended sub-agent as told; read
// only the main agent's record; read a continued session's earlier lines; take
// a missing record for a finished one; wait on records that went; pass over
// half a line.
func TestAKimiRunIsOverThoughAShellStillRuns(t *testing.T) {
	t.Parallel()
	turn := func(n string) string {
		return `{"type":"turn.prompt","agentId":"main","input":[],"origin":{"kind":"user"},"turnId":` + n + `,"trigger":"normal","time":1}` + "\n" +
			`{"type":"context.append_loop_event","agentId":"main","event":{"type":"step.begin","uuid":"s","turnId":"` + n + `","step":1},"time":1}` + "\n"
	}
	const ended = `{"type":"turn.ended","agentId":"main","turnId":0,"reason":"completed","durationMs":5,"time":1}` + "\n"
	task := func(kind, agent, id, what string) string {
		return `{"type":"task.` + what + `","agentId":"` + agent + `","info":{"taskId":"` + id + `","description":"d","status":"running","detached":true,"kind":"` + kind + `"},"time":1}` + "\n"
	}
	shell := task("process", "main", "bash-1", "started")
	sub := task("agent", "main", "agent-1", "started")
	told := task("agent", "main", "agent-1", "terminated")
	main := func(text string) map[string]string { return map[string]string{"main": text} }
	for name, tc := range map[string]struct {
		records map[string]string
		grows   []map[string]string
	}{
		"a shell alone":          {nil, []map[string]string{main(turn("0") + shell + ended)}},
		"a sub-agent at work":    {nil, []map[string]string{main(turn("0") + sub + shell + ended), main(told), main(turn("1")), main(ended)}},
		"a sub-agent's own":      {nil, []map[string]string{{"main": turn("0") + shell + ended, "agent-0": task("agent", "agent-0", "agent-2", "started")}, {"agent-0": task("agent", "agent-0", "agent-2", "terminated")}}},
		"a continued session":    {main(turn("0") + sub), []map[string]string{main(turn("1") + shell + ended)}},
		"no record yet":          {nil, []map[string]string{nil, main(turn("0") + shell + ended)}},
		"records that went":      {nil, []map[string]string{main(turn("0") + sub + shell + ended), {kimiGone: ""}}},
		"a record that went":     {nil, []map[string]string{main(turn("0") + sub + shell + ended), {kimiGone: "main"}}},
		"a record read mid-line": {nil, []map[string]string{main(turn("0") + shell + ended[:30]), main(ended[30:])}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			probe := &kimiProbe{t: t, idle: make(chan struct{}, 64), records: tc.records, grows: tc.grows}
			probe.idle <- struct{}{}
			cmd, stdout := kimiDriverRun(t, probe, "")
			if code := kimiDriverEnds(t, cmd); code != 0 {
				t.Fatalf("the driver exited %d, want 0:\n%s", code, stdout)
			}
			probe.mu.Lock()
			defer probe.mu.Unlock()
			waits := 0
			for _, call := range probe.calls {
				if call == "wait" {
					waits++
				}
			}
			if waits != len(tc.grows) || !slices.Contains(probe.calls, "shutdown") {
				t.Errorf("the run ended after %d waits, want %d:\n%s", waits, len(tc.grows), strings.Join(probe.calls, "\n"))
			}
		})
	}
}

// A KIMI RUN HELD BY A SUB-AGENT THAT NEVER ENDS ASKS THE MODEL FOR NOTHING AND
// LEAVES ON THE ENGINE'S END: the driver only waits, for as long as it is held,
// and a stop then cancels and shuts Kimi down as one in a turn does.
//
// Mutation: hold on through the signal, or prompt the main agent as it waits.
func TestAKimiRunHeldByASubAgentEndsOnRequest(t *testing.T) {
	t.Parallel()
	probe := &kimiProbe{t: t, idle: make(chan struct{}, 64), grows: []map[string]string{{"main": `{"type":"turn.prompt","agentId":"main"}` + "\n" +
		`{"type":"task.started","agentId":"main","info":{"taskId":"agent-1","status":"running","detached":true,"kind":"agent"}}` + "\n" +
		`{"type":"turn.ended","agentId":"main","turnId":0,"reason":"completed"}` + "\n"}}}
	probe.idle <- struct{}{}
	cmd, stdout := kimiDriverRun(t, probe, "")
	called := func(what string) (n int) {
		probe.mu.Lock()
		defer probe.mu.Unlock()
		for _, call := range probe.calls {
			if word, _, _ := strings.Cut(call, " "); word == what {
				n++
			}
		}
		return n
	}
	for called("wait") < 4 {
		<-time.After(20 * time.Millisecond) //fixedwait:liveness
	}
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if code := kimiDriverEnds(t, cmd); code != 143 {
		t.Fatalf("the driver exited %d, want 143:\n%s", code, stdout)
	}
	if called("prompt") != 1 || called("steer") != 0 || called("cancel") != 1 || called("shutdown") != 1 {
		t.Errorf("calls = %q, want one brief, no steer, a cancel and a shutdown", probe.calls)
	}
}
