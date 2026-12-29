package executor

import (
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/events/types"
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
// half a line; read nothing past a line that does not parse.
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
		"a line none reads":      {nil, []map[string]string{main(turn("0") + `{"type":"task.started","info":{` + "\n" + sub + shell + ended), main(told), main(turn("1")), main(ended)}},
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

// A SHELL THAT ALONE KEEPS A SUB-AGENT'S ANSWER BACK IS ENDED, AND NAMED: Kimi
// ends no sub-agent while a shell of its own runs (measured on 2.7.2), so one
// that never ends would hold the run for good. A shell of a sub-agent still in
// its turn runs on, as does one of a sub-agent with another of its own at work, and
// one beside another sub-agent in its turn, or whose end the main agent has yet to
// be told of, while its cap leaves it the turn.
//
// Mutations, each red: end no shell; end one whose sub-agent is in its turn; end
// one whose sub-agent waits on another, or with another in its turn; end none
// beside an end no turn will tell of, or one beside an end one will; leave the
// stream without its name.
func TestAKimiShellThatKeepsASubAgentsAnswerBackIsEnded(t *testing.T) {
	t.Parallel()
	const (
		prompt = `{"type":"turn.prompt","agentId":"%[1]s"}` + "\n"
		ended  = `{"type":"turn.ended","agentId":"%[1]s","reason":"completed"}` + "\n"
		agent  = `{"type":"task.%[3]s","agentId":"%[1]s","info":{"taskId":"task-%[2]s","agentId":"%[2]s","detached":true,"kind":"agent"}}` + "\n"
		shell  = `{"type":"task.started","agentId":"%[1]s","info":{"taskId":"bash-1","command":"serve","pid":%[2]d,"detached":true,"kind":"process"}}` + "\n"
		// down is the shell's own end, which lets each run here end as Kimi ends one.
		down = `{"type":"task.terminated","agentId":"agent-0","info":{"taskId":"bash-1","detached":true,"kind":"process"}}` + "\n"
	)
	for name, tc := range map[string]struct {
		sub    string
		other  string
		beside bool
		// over has another sub-agent end unheard, the run's turn cap leaving over more
		// requests, 0 for none that ended.
		over int
		ends bool
	}{
		"its turn over":                      {sub: fmt.Sprintf(ended, "agent-0"), ends: true},
		"its turn under way":                 {},
		"its turn over, its own at work":     {sub: fmt.Sprintf(ended, "agent-0"), other: fmt.Sprintf(agent, "agent-0", "agent-1", "started")},
		"its turn over, another's under way": {sub: fmt.Sprintf(ended, "agent-0"), beside: true},
		"beside an end no turn will tell of": {sub: fmt.Sprintf(ended, "agent-0"), over: 1, ends: true},
		"beside an end a turn will tell of":  {sub: fmt.Sprintf(ended, "agent-0"), over: 2},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			serve, over := kimiShell(t)
			began := map[string]string{"agent-0": fmt.Sprintf(prompt, "agent-0") + fmt.Sprintf(shell, "agent-0", serve.Process.Pid) + tc.other + tc.sub}
			agents, done := fmt.Sprintf(agent, "main", "agent-0", "started"), map[string]string{"main": fmt.Sprintf(agent, "main", "agent-0", "terminated")}
			if tc.sub == "" {
				done["agent-0"] = fmt.Sprintf(ended, "agent-0")
			}
			if tc.other != "" {
				began["agent-1"] = fmt.Sprintf(prompt, "agent-1") + fmt.Sprintf(ended, "agent-1")
				done["agent-0"] = fmt.Sprintf(agent, "agent-0", "agent-1", "terminated")
			}
			if tc.beside {
				agents += fmt.Sprintf(agent, "main", "agent-2", "started")
				began["agent-2"] = fmt.Sprintf(prompt, "agent-2")
				done["agent-2"] = fmt.Sprintf(ended, "agent-2")
				done["main"] += fmt.Sprintf(agent, "main", "agent-2", "terminated")
			}
			answers, unheard, turnCap := "", "", 0
			if tc.over > 0 {
				agents += fmt.Sprintf(agent, "main", "agent-2", "started")
				unheard = fmt.Sprintf(agent, "main", "agent-2", "terminated")
				began["agent-2"] = fmt.Sprintf(prompt, "agent-2") + fmt.Sprintf(ended, "agent-2")
				answers, turnCap = kimiWholeStep(kimiMain, 0, 1, "end_turn"), 1+tc.over
			}
			began["main"] = fmt.Sprintf(prompt, "main") + agents + answers + fmt.Sprintf(ended, "main") + unheard
			done["main"] += fmt.Sprintf(prompt, "main") + kimiWholeStep(kimiMain, 1, 1, "end_turn") + fmt.Sprintf(ended, "main")
			probe := &kimiProbe{t: t, idle: make(chan struct{}, 64), turnCap: turnCap, grows: []map[string]string{began, nil, {"agent-0": down}, done}}
			probe.idle <- struct{}{}
			cmd, stdout := kimiDriverRun(t, probe, "")
			if code := kimiDriverEnds(t, cmd); code != 0 {
				t.Fatalf("the driver exited %d, want 0:\n%s", code, stdout)
			}
			if said := strings.Contains(stdout.String(), `{"type":"`+kimiShellStopped+`","task":"bash-1","command":"serve"}`); said != tc.ends {
				t.Fatalf("the stream names the shell as ended: %v, want %v:\n%s", said, tc.ends, stdout)
			}
			if tc.ends {
				<-over
				return
			}
			select {
			case <-over:
				t.Error("the shell was ended")
			default:
			}
		})
	}
}

// A SHELL KIMI'S SERVER WENT WITHOUT A WORD OF IS ENDED, AND NAMED: Kimi records the end
// of each it stops as it goes, but a server that dies of a fault there (measured on
// 2.7.2) records no more, and leaves what it had not come to running. A run asked to end
// is no other. One whose end the record does hold is the record's to name, and an earlier
// run's is none of this one's.
//
// Mutations, each red: end none, or none of a run asked to end; end them before the record
// is read once more; name none that no process is left of; take an earlier run's for this
// one's.
func TestAKimiShellItsServerLeftIsEndedAndNamed(t *testing.T) {
	t.Parallel()
	const (
		prompt = `{"type":"turn.prompt","agentId":"main"}` + "\n"
		began  = `{"type":"task.started","agentId":"main","info":{"taskId":"bash-1","command":"serve","pid":%d,"detached":true,"kind":"process"}}` + "\n"
		ended  = `{"type":"turn.ended","agentId":"main","reason":"completed"}` + "\n"
	)
	for name, tc := range map[string]struct {
		asked, earlier, recorded, unled bool
		names, ends                     bool
	}{
		"no word of it":                   {names: true, ends: true},
		"no word of it, asked to end":     {asked: true, names: true, ends: true},
		"no process of it":                {unled: true, names: true},
		"its end on record":               {recorded: true},
		"its end on record, asked to end": {asked: true, recorded: true},
		"one of an earlier run":           {earlier: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			serve, over := kimiShell(t)
			shell := fmt.Sprintf(began, serve.Process.Pid)
			if tc.unled {
				shell = fmt.Sprintf(began, 0)
			}
			probe := &kimiProbe{t: t, idle: make(chan struct{}, 64), grows: []map[string]string{{"main": prompt + shell + ended}}}
			if tc.earlier {
				probe.records = map[string]string{"main": prompt + shell + ended}
				probe.grows = []map[string]string{{"main": prompt + ended}}
			}
			if tc.recorded {
				probe.onStop = func() { probe.grow(map[string]string{"main": kimiTaskEnds("bash-1", "", "killed")}) }
			}
			code, waits := 0, make(chan struct{}, 1)
			if tc.asked {
				code = 143
				probe.grows = []map[string]string{{"main": prompt + shell}}
				probe.busy = func(n int) {
					if n == 1 {
						waits <- struct{}{}
					}
				}
			}
			probe.idle <- struct{}{}
			cmd, stdout := kimiDriverRun(t, probe, "")
			if tc.asked {
				<-waits
				if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
					t.Fatal(err)
				}
			}
			if got := kimiDriverEnds(t, cmd); got != code {
				t.Fatalf("the driver exited %d, want %d:\n%s", got, code, stdout)
			}
			want := 0
			if tc.names {
				want = 1
			}
			if n := strings.Count(stdout.String(), `{"type":"`+kimiShellStopped+`","task":"bash-1","command":"serve"}`); n != want {
				t.Fatalf("the stream names the shell %d times, want %d:\n%s", n, want, stdout)
			}
			if tc.ends {
				<-over
				return
			}
			select {
			case <-over:
				t.Error("the shell was ended")
			default:
			}
		})
	}
}

// A KIMI MAIN AGENT HEARS A BACKGROUND SUB-AGENT BY READING ITS ANSWER OR BY ENDING
// ITS TURN ON THE NOTICE ITSELF: the notice names a file and holds no word of the
// answer (2.7.2), so a run ended in that turn is marked until the main agent
// replied to what it read.
//
// Mutations, each red: take the notice for the answer; pass over what was read.
func TestAKimiNoticeUnreadIsNotHeard(t *testing.T) {
	t.Parallel()
	lines := subagentLines(t, Kimi{}, "2.7.2", "read")
	last := len(lines) - 1
	read := slices.IndexFunc(lines, func(l string) bool { return strings.Contains(l, `"tool":"Read"`) })
	if read < 0 || !strings.Contains(lines[last], `"turn.ended"`) || !strings.Contains(lines[last-1], `"usage.record"`) {
		t.Fatal("the record holds no read of the answer, or does not end with a reply and its turn's end")
	}
	for name, tc := range map[string]struct {
		lines []string
		want  types.SubagentGap
	}{
		"ended as it replied to the notice": {lines[:read], types.SubagentCut},
		"ended once it had the answer":      {lines[:read+2], types.SubagentCut},
		"ended after a reply to it":         {lines[:last], ""},
		"its turn over":                     {lines, ""},
		"its turn over, nothing read":       {slices.Delete(slices.Clone(lines), read, read+2), ""},
		"a reply, nothing read":             {slices.Delete(slices.Clone(lines[:last]), read, read+2), types.SubagentCut},
	} {
		if gap, _ := subagentsOf(Kimi{}, tc.lines); gap != tc.want {
			t.Errorf("%s: sub-agents %q, want %q", name, gap, tc.want)
		}
	}
}

// NO SUB-AGENT HOLDS A KIMI RUN PAST ITS TURN CAP: Kimi's own cap, or the answer,
// ended the main agent's turn at its cap-th request with one still at work, which
// its record shows only once that request was made, and whatever either asked next
// would be past the cap. The driver stops it, says so, and ends the run once Kimi has
// taken the stop, however slow. Short of the cap the same sub-agent holds it until it
// ended. The session goes idle only once the driver has read every step ([kimiAllRead]).
//
// Mutations, each red: hold the run for it; look for one only as the cap is reached;
// stop one short of the cap; end the run with the stop still on its way.
func TestAKimiSubAgentHoldsNoRunPastItsTurnCap(t *testing.T) {
	t.Parallel()
	var events []string
	for _, line := range strings.Split(string(kimiFixture(t, "2.7.2", "plain-capped-three.stream.jsonl")), "\n") {
		if strings.Contains(line, `"agent_id":"main"`) {
			events = append(events, line)
		}
	}
	events = append(events, kimiAllRead("agent-gate")...)
	const atWork = `{"type":"turn.prompt","agentId":"main"}
{"type":"task.started","agentId":"main","info":{"taskId":"task-0","agentId":"agent-0","detached":true,"kind":"agent"}}
{"type":"turn.ended","agentId":"main","reason":"completed"}
`
	for turnCap, capped := range map[int]bool{3: true, 4: false} {
		t.Run(fmt.Sprintf("cap %d", turnCap), func(t *testing.T) {
			t.Parallel()
			probe := &kimiProbe{t: t, idle: make(chan struct{}, 64), turnCap: turnCap, idleWhenSent: true, events: events,
				grows: []map[string]string{{"main": atWork}, nil, {kimiGone: ""}}}
			var taken atomic.Bool
			probe.onCancel = func(string) {
				<-time.After(200 * time.Millisecond) //fixedwait:simulated the time Kimi takes over a stop
				taken.Store(true)
			}
			probe.onTurns = func() {
				if taken.Load() != capped {
					t.Errorf("as the run ended Kimi had taken a stop: %v, want %v", !capped, capped)
				}
			}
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
			want, stops := 3, []string(nil)
			if capped {
				want, stops = 1, []string{kimiCancelsSub}
			}
			if waits != want || !slices.Equal(probe.cancels, stops) {
				t.Errorf("the run ended after %d waits with the cancels %q, want %d and %q", waits, probe.cancels, want, stops)
			}
			if said := strings.Contains(stdout.String(), `{"type":"crewlet.turn_cap","requests":3,"stopped":1}`); said != capped {
				t.Errorf("the stream says its cap ended it: %v, want %v:\n%s", said, capped, stdout)
			}
		})
	}
}

// A KIMI SUB-AGENT'S OWN SUB-AGENT IS ITS CALLER'S TO HEAR, never the main agent's:
// the recorded run whose main agent was refused the turn that carried its answer,
// its sub-agent given another caller. Derived, since 2.7.2 offers a sub-agent no
// Agent tool and refuses its call, though a record names each one's caller.
//
// Mutation: take every sub-agent for the main agent's.
func TestAKimiSubAgentsOwnIsNotTheMainAgentsToHear(t *testing.T) {
	t.Parallel()
	lines := subagentLines(t, Kimi{}, "2.7.2", "refused")
	for caller, want := range map[string]types.SubagentGap{"main": types.SubagentCut, "agent-9": ""} {
		given := strings.ReplaceAll(strings.Join(lines, "\n"), `"callerAgentId":"main"`, `"callerAgentId":"`+caller+`"`)
		if !strings.Contains(given, `"callerAgentId":"`+caller+`"`) {
			t.Fatal("the record names no caller")
		}
		if got, _ := subagentsOf(Kimi{}, strings.Split(given, "\n")); got != want {
			t.Errorf("a sub-agent %s started is marked %q, want %q", caller, got, want)
		}
	}
}
