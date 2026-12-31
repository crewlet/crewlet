package executor

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/events/types"
)

// What a line of an agent's record holds of a turn, a step and a task, in 2.7.2's
// shapes (testdata/kimi/2.7.2/*.wire.jsonl), which 2.11.1 keeps.

// kimiTurnOpens is the main agent's turn n opening on prompt, of origin, at.
func kimiTurnOpens(n int, prompt, origin string, at time.Time) string {
	return fmt.Sprintf(`{"type":"turn.prompt","agentId":"main","input":[],"origin":%s,"promptId":%q,"turnId":%d,"trigger":"normal","time":%d}`+"\n",
		origin, prompt, n, at.UnixMilli())
}

// Whose a turn is: a client's prompt, a cron job's fire, and a task's end
// ([kimiTaskTurn]).
const (
	kimiFromClient = `{"kind":"user"}`
	kimiFromCron   = `{"kind":"cron_job","jobId":"job-1","cron":"* * * * *","recurring":false,"coalescedCount":1,"stale":false}`
	kimiCronFire   = "msg_01MAYZ5SFDE14R30511DA2GRJA"
)

// kimiTaskPrompt is the prompt of the turn Kimi opens on task's end, status.
func kimiTaskPrompt(task, status string) string { return "task:" + task + ":" + status }

// kimiTaskTurn is the main agent's turn n opening on task's end, status.
func kimiTaskTurn(n int, task, status string) string {
	prompt := kimiTaskPrompt(task, status)
	return kimiTurnOpens(n, prompt, fmt.Sprintf(`{"kind":"task","taskId":%q,"status":%q,"notificationId":%q}`, task, status, prompt), time.Now())
}

// kimiTurnEnds is agent's turn n ending for reason.
func kimiTurnEnds(agent string, n int, reason string) string {
	return fmt.Sprintf(`{"type":"turn.ended","agentId":%q,"turnId":%d,"reason":%q,"durationMs":5,"time":1}`+"\n", agent, n, reason)
}

// kimiTurnFails is the main agent's turn n failing on the error code.
func kimiTurnFails(n int, code string) string {
	return fmt.Sprintf(`{"type":"turn.ended","agentId":"main","turnId":%d,"reason":"failed","error":{"code":%q},"durationMs":5,"time":1}`+"\n", n, code)
}

// kimiStepBegins is a step of agent's turn n beginning, a model request sent.
func kimiStepBegins(agent string, n, step int) string {
	return fmt.Sprintf(kimiLoopPrefix+`,"agentId":%q,`+kimiStepNeedle+`,"uuid":"s%d-%d","turnId":"%d","step":%d},"time":1}`+"\n", agent, n, step, n, step)
}

// kimiCalls is that step's request answered with a call of a tool, which runs.
func kimiCalls(agent string, n, step int) string {
	return kimiAnswered(agent) + fmt.Sprintf(kimiLoopPrefix+`,"agentId":%q,"event":{"type":"tool.call","uuid":"c%d-%d","turnId":"%d","step":%d,"toolCallId":"call_%d_%d","name":"Bash","args":{"command":"make soak"}},"time":1}`+"\n",
		agent, n, step, n, step, n, step)
}

// kimiAnswered is what a request of agent's cost, on its record as it is answered.
func kimiAnswered(agent string) string {
	return fmt.Sprintf(`{"type":"usage.record","agentId":%q,"usage":{"inputOther":100,"output":10,"inputCacheCreation":0},"usageScope":"turn","time":1}`+"\n", agent)
}

// kimiStepEnds is that step ending as finish, its usage before it but where the turn
// was cut in its request.
func kimiStepEnds(agent string, n, step int, finish string) string {
	usage := kimiAnswered(agent)
	if finish == "interrupted" {
		usage = ""
	}
	return usage + fmt.Sprintf(kimiLoopPrefix+`,"agentId":%q,"event":{"type":"step.end","uuid":"s%d-%d","turnId":"%d","step":%d,"finishReason":%q},"time":1}`+"\n",
		agent, n, step, n, step, finish)
}

// kimiWholeStep is a step of agent's turn n, begun and ended as finish.
func kimiWholeStep(agent string, n, step int, finish string) string {
	return kimiStepBegins(agent, n, step) + kimiStepEnds(agent, n, step, finish)
}

// kimiCutTurn is what the main agent's turn n gains where it is cancelled in its first
// request: a step begun and cut, and its end (goal-capped.wire.jsonl).
func kimiCutTurn(n int) string {
	return kimiWholeStep(kimiMain, n, 1, "interrupted") + kimiTurnEnds(kimiMain, n, "cancelled")
}

// kimiTaskBegins is a background task of the main agent's beginning, the sub-agent
// agent's, or a shell's for "".
func kimiTaskBegins(task, agent string) string {
	if agent == "" {
		return fmt.Sprintf(`{"type":"task.started","agentId":"main","info":{"taskId":%q,"command":"make soak","pid":0,"status":"running","detached":true,"kind":"process"},"time":1}`+"\n", task)
	}
	return kimiSpawns(agent, true) + fmt.Sprintf(`{"type":"task.started","agentId":"main","info":{"taskId":%q,"description":"look","status":"running","detached":true,"kind":"agent","agentId":%q},"time":1}`+"\n", task, agent)
}

// kimiTaskEnds is that task ending with status.
func kimiTaskEnds(task, agent, status string) string {
	kind, of := "agent", fmt.Sprintf(`,"agentId":%q`, agent)
	if agent == "" {
		kind, of = "process", ""
	}
	return fmt.Sprintf(`{"type":"task.terminated","agentId":"main","info":{"taskId":%q,"status":%q,"detached":true,"kind":%q%s},"time":1}`+"\n", task, status, kind, of)
}

// kimiSpawns is the main agent's call starting the sub-agent agent, in the background or
// waited for.
func kimiSpawns(agent string, background bool) string {
	return fmt.Sprintf(`{"type":"subagent.spawned","agentId":"main","subagentId":%q,"parentToolCallId":"call_1","parentAgentId":"main","callerAgentId":"main","runInBackground":%v,"time":1}`+"\n", agent, background)
}

// kimiAct is what a run's session does next, and what of the driver's it waits for
// before its next act.
type kimiAct struct {
	// live is the session's active prompt from here on, main, sub and other what the
	// records of the main agent and of its sub-agents agent-0 and agent-1 gain, tells the
	// events its socket sends, and note one the notes route answers from here on.
	live, main, sub, other string
	tells                  []string
	note                   map[string]any
	// until is a `:cancel` (cancel), a listing of the prompts (prompts), one prompt's
	// post (post <id>) or withdrawal (abort <id>), or that the driver has read what tells
	// says ([kimiTold]), "" for none.
	until string
}

const kimiTold = "told"

// plays has the session go through acts while the driver waits on it the nth time. A
// `:cancel` naming no agent ends the turn under way, as Kimi's does.
func (p *kimiProbe) plays(n int, acts ...kimiAct) {
	did := make(chan string, 1<<10)
	p.onCancel = func(body string) {
		if !strings.Contains(body, `"agent_id"`) {
			p.mu.Lock()
			p.live = ""
			p.mu.Unlock()
		}
		did <- "cancel"
	}
	p.onList = func() { did <- "prompts" }
	p.onPrompt = func(id string) { did <- "post " + id }
	p.onAbort = func(id string) { did <- "abort " + id }
	p.busy = func(at int) {
		if at != n {
			return
		}
		for i, act := range acts {
			for len(did) > 0 {
				<-did
			}
			p.mu.Lock()
			p.live = act.live
			if act.note != nil {
				p.late = append(p.late, act.note)
			}
			tell := p.tell
			p.mu.Unlock()
			if act.sub != "" {
				p.grow(map[string]string{"agent-0": act.sub})
			}
			if act.other != "" {
				p.grow(map[string]string{"agent-1": act.other})
			}
			if act.main != "" {
				p.grow(map[string]string{kimiMain: act.main})
			}
			for _, event := range act.tells {
				tell(event)
			}
			if act.until == kimiTold {
				gate := kimiAllRead(fmt.Sprintf("gate-%d", i))
				if tell(gate[0]); !p.subscribed(p.t.Context().Done(), gate[1]) {
					return
				}
				continue
			}
			for act.until != "" {
				select {
				case call := <-did:
					if call == act.until {
						act.until = ""
					}
				case <-p.t.Context().Done():
					return
				}
			}
		}
	}
}

// kimiCancels are the bodies of the driver's cancels: the main agent's turn, and the
// sub-agent agent-0.
const (
	kimiCancelsMain = `{"include_background":false}`
	kimiCancelsSub  = `{"agent_id":"agent-0","include_background":true}`
)

// kimiPlayed runs probe's driver to its end and holds it to what it said and did: its
// exit 0, its cancels, the turns it refused by their prompts and what it said it cut at
// its cap, "" for nothing.
func kimiPlayed(t *testing.T, probe *kimiProbe, cancels, refused []string, cut string) *bytes.Buffer {
	t.Helper()
	if !probe.idleWhenSent {
		probe.idle <- struct{}{}
	}
	cmd, stdout := kimiDriverRun(t, probe, "")
	if code := kimiDriverEnds(t, cmd); code != 0 {
		t.Fatalf("the driver exited %d, want 0:\n%s\n%s", code, stdout, &probe.stderr)
	}
	probe.mu.Lock()
	defer probe.mu.Unlock()
	if !slices.Equal(probe.cancels, cancels) {
		t.Errorf("its cancels are %q, want %q; calls:\n%s\nstdout:\n%s", probe.cancels, cancels, strings.Join(probe.calls, "\n"), stdout)
	}
	var said []string
	capped := ""
	for line := range strings.SplitSeq(stdout.String(), "\n") {
		var f kimiFrame
		switch _ = json.Unmarshal([]byte(line), &f); f.Type {
		case kimiTurnRefused:
			said = append(said, strings.TrimSpace(f.PromptID+" "+f.JobID))
		case kimiTurnCapEvent:
			capped += line
		}
	}
	if !slices.Equal(said, refused) || capped != cut {
		t.Errorf("it said it refused %q and cut %q, want %q and %q:\n%s", said, capped, refused, cut, stdout)
	}
	return stdout
}

// kimiAsks is a run's hold, its helper answering its reports with words, in turn.
func kimiAsks(t *testing.T, words ...string) (hold map[string]any, log string) {
	t.Helper()
	helper, log := holdHelper(t, words...)
	return map[string]any{"url": "https://engine.example.com/mcp/t/hold", "helper": helper, "tries": filepath.Join(t.TempDir(), "tries")}, log
}

// A KIMI AGENT THAT ANSWERED TAKES NO TURN ON WORK THAT ENDED WITH FEWER THAN TWO
// REQUESTS LEFT UNDER ITS RUN'S CAP. Kimi opens one itself, on a sub-agent's end, a
// shell's or a cron job's fire, and nothing outside it keeps one from opening, so the
// driver names it refused and cancels it while it is the session's active one, and the
// run is as its agent left it. With two requests left, or no cap, the turn runs whole,
// as where an answer is still owed: the brief's, its turn failed or over on a call, or a
// person's note's, which the notice's turn answers where both waited.
//
// Mutations, each red: take such a turn with one request left, or refuse one with two;
// refuse one whatever is owed, or take a call for an answer; judge it by what its
// sub-agent had asked before; hold the run for a notice its agent is not told; name no
// job; judge the run by the refused turn; cancel without looking at whose turn it is.
func TestAKimiRunShortOfRequestsTakesNoTurnOnWorkThatEnded(t *testing.T) {
	t.Parallel()
	const sub, shell = "agent-l90zd02w", "bash-pjx2t8hn"
	const note = "crewlet-note-inbox1"
	subTurn, shellTurn := kimiTaskTurn(1, sub, "completed"), kimiTaskTurn(1, shell, "completed")
	cronTurn := kimiTurnOpens(1, kimiCronFire, kimiFromCron, time.Now())
	runs := kimiWholeStep(kimiMain, 1, 1, "end_turn") + kimiTurnEnds(kimiMain, 1, "completed")
	subEnds := kimiTurnEnds("agent-0", 0, "completed")
	refuses := func(prompt, main string) []kimiAct {
		return []kimiAct{{live: prompt, main: main, sub: subEnds, until: "cancel"}, {main: kimiCutTurn(1)}}
	}
	taken := func(prompt, main string) []kimiAct {
		return []kimiAct{{live: prompt, main: main, sub: subEnds}, {main: runs}}
	}
	for _, tc := range []struct {
		name    string
		turnCap int
		// shell has the run leave a shell and ask the engine of it, not a sub-agent, and
		// owed is how its brief's turn left that unanswered: its request failed, or a note
		// steered into it had it end on a call, that note then kept from the model by a hook.
		shell   bool
		owed    string
		acts    []kimiAct
		cancels []string
		refused []string
	}{
		{"a sub-agent's end, one request left", 3, false, "",
			refuses(kimiTaskPrompt(sub, "completed"), kimiTaskEnds(sub, "agent-0", "completed")+subTurn),
			[]string{kimiCancelsMain}, []string{kimiTaskPrompt(sub, "completed")}},
		{"one whose last request is read with it, one left", 4, false, "",
			[]kimiAct{{live: kimiTaskPrompt(sub, "completed"), main: kimiTaskEnds(sub, "agent-0", "completed") + subTurn,
				sub: kimiWholeStep("agent-0", 0, 1, "end_turn") + subEnds, until: "cancel"}, {main: kimiCutTurn(1)}},
			[]string{kimiCancelsMain}, []string{kimiTaskPrompt(sub, "completed")}},
		{"a shell's end, one request left", 3, true, "",
			refuses(kimiTaskPrompt(shell, "completed"), kimiTaskEnds(shell, "", "completed")+shellTurn),
			[]string{kimiCancelsMain}, []string{kimiTaskPrompt(shell, "completed")}},
		{"a shell's end, none left", 2, true, "",
			refuses(kimiTaskPrompt(shell, "completed"), kimiTaskEnds(shell, "", "completed")+shellTurn),
			[]string{kimiCancelsMain}, []string{kimiTaskPrompt(shell, "completed")}},
		{"a cron job's fire, one request left", 3, true, "",
			refuses(kimiCronFire, kimiTaskEnds(shell, "", "completed")+cronTurn),
			[]string{kimiCancelsMain}, []string{kimiCronFire + " job-1"}},
		{"a notice whose turn never opens", 3, false, "",
			[]kimiAct{{main: kimiTaskEnds(sub, "agent-0", "completed"), sub: subEnds}}, nil, nil},
		{"one over before its cancel, a note's turn after it", 3, false, "",
			[]kimiAct{{live: note, until: "prompts", sub: subEnds,
				main: kimiTaskEnds(sub, "agent-0", "completed") + subTurn + runs + kimiTurnOpens(2, note, kimiFromClient, time.Now())},
				{main: kimiWholeStep(kimiMain, 2, 1, "end_turn") + kimiTurnEnds(kimiMain, 2, "completed")}},
			nil, []string{kimiTaskPrompt(sub, "completed")}},
		{"a sub-agent's end, two requests left", 4, false, "",
			taken(kimiTaskPrompt(sub, "completed"), kimiTaskEnds(sub, "agent-0", "completed")+subTurn), nil, nil},
		{"a shell's end, two requests left", 4, true, "",
			taken(kimiTaskPrompt(shell, "completed"), kimiTaskEnds(shell, "", "completed")+shellTurn), nil, nil},
		{"a cron job's fire, two requests left", 4, true, "",
			taken(kimiCronFire, kimiTaskEnds(shell, "", "completed")+cronTurn), nil, nil},
		{"a sub-agent's end, no cap", 0, false, "",
			taken(kimiTaskPrompt(sub, "completed"), kimiTaskEnds(sub, "agent-0", "completed")+subTurn), nil, nil},
		{"the brief unanswered, one request left", 3, false, "failed",
			taken(kimiTaskPrompt(sub, "completed"), kimiTaskEnds(sub, "agent-0", "completed")+subTurn), nil, nil},
		{"the brief unanswered, its note kept by a hook, one request left", 3, false, "steered",
			taken(kimiTaskPrompt(sub, "completed"), kimiTaskEnds(sub, "agent-0", "completed")+kimiTaskTurn(2, sub, "completed")), nil, nil},
		{"a person's note waiting beside it, one request left", 3, false, "",
			[]kimiAct{{live: note, sub: subEnds, main: kimiTaskEnds(sub, "agent-0", "completed") +
				kimiTurnOpens(1, note, kimiFromClient, time.Now()) + kimiTurnEnds(kimiMain, 1, "completed")},
				{live: kimiTaskPrompt(sub, "completed"), main: kimiTaskTurn(2, sub, "completed") +
					kimiWholeStep(kimiMain, 2, 1, "end_turn") + kimiTurnEnds(kimiMain, 2, "completed")}}, nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			left := kimiTaskBegins(sub, "agent-0")
			probe := &kimiProbe{t: t, idle: make(chan struct{}, 64), turnCap: tc.turnCap}
			if tc.shell {
				left = kimiTaskBegins(shell, "")
				probe.hold, _ = kimiAsks(t)
			}
			second, ends, kept := kimiWholeStep(kimiMain, 0, 2, "end_turn"), "completed", ""
			switch tc.owed {
			case "failed":
				second, ends = kimiStepBegins(kimiMain, 0, 2), "failed"
			case "steered":
				second = kimiWholeStep(kimiMain, 0, 2, "tool_use")
				kept = kimiTurnOpens(1, note, kimiFromClient, time.Now()) + fmt.Sprintf(`{"type":"prompt.completed","agentId":"main","promptId":%q,"reason":"blocked","time":1}`+"\n", note)
			}
			probe.grows = []map[string]string{{"agent-0": `{"type":"turn.prompt","agentId":"agent-0","input":[],"turnId":0,"time":1}` + "\n",
				kimiMain: kimiTurnOpens(0, "crewlet-brief-x", kimiFromClient, time.UnixMilli(1)) + kimiWholeStep(kimiMain, 0, 1, "tool_use") +
					left + second + kimiTurnEnds(kimiMain, 0, ends) + kept}}
			if len(tc.refused) > 0 {
				// THE SESSION'S LAST OUTCOME IS THE REFUSED TURN'S, which the run is not judged by.
				prompt, _, _ := strings.Cut(tc.refused[0], " ")
				probe.lastFailed = true
				probe.turns = []map[string]any{{"turn_id": "t_1", "outcome": "completed", "items": []any{}, "steps": []any{map[string]any{"index": 1}}},
					{"turn_id": "t_2", "outcome": "interrupted", "items": []any{map[string]any{"type": "notification", "item_id": prompt}},
						"steps": []any{map[string]any{"index": 1}}}}
			}
			probe.plays(2, tc.acts...)
			kimiPlayed(t, probe, tc.cancels, tc.refused, "")
		})
	}
}

// THE CAP-TH REQUEST OF A KIMI RUN IS ITS OWN TO FINISH, whoever made the ones before
// it, a foreground sub-agent's included: the main agent's answer stands, however long
// it takes. Its turn is cancelled only where what comes next is past the cap, once its
// newest request's calls have run, those beside a sub-agent it started in the background
// too; one that made every request itself is at Kimi's own cap, which ends it. A sub-agent
// at work in the background at the cap is stopped, since what it asked next would be past
// it, and the turn Kimi opens to tell of it is refused.
//
// Mutations, each red: cancel as the cap-th request begins, never once its calls have run,
// or at Kimi's own cap too; take a background sub-agent for one it waits on; leave that one
// at work, stop it twice, or say it was the main agent's turn that was cut.
func TestAKimiRunFinishesItsLastAllowedRequest(t *testing.T) {
	t.Parallel()
	const sub = "agent-l90zd02w"
	const live = "crewlet-brief-x"
	opens := kimiTurnOpens(0, live, kimiFromClient, time.UnixMilli(1)) + kimiStepBegins(kimiMain, 0, 1)
	stepped := `{"type":"turn.prompt","agentId":"agent-0","input":[],"turnId":0,"time":1}` + "\n" + kimiWholeStep("agent-0", 0, 1, "tool_use")
	next := kimiStepEnds(kimiMain, 0, 1, "tool_use") + kimiStepBegins(kimiMain, 0, 2)
	answers := kimiStepEnds(kimiMain, 0, 2, "end_turn") + kimiTurnEnds(kimiMain, 0, "completed")
	said := `{"type":"crewlet.turn_cap","requests":3}`
	for _, tc := range []struct {
		name    string
		acts    []kimiAct
		cancels []string
		refused []string
		cut     string
	}{
		{"it answers", []kimiAct{{live: live, main: opens + kimiSpawns("agent-0", false)}, {live: live, sub: stepped},
			{live: live, main: next, until: "prompts"}, {main: answers}}, nil, nil, ""},
		{"it calls a tool", []kimiAct{{live: live, main: opens + kimiSpawns("agent-0", false)}, {live: live, sub: stepped},
			{live: live, main: next, until: "prompts"}, {live: live, main: kimiStepEnds(kimiMain, 0, 2, "tool_use"), until: "cancel"},
			{main: kimiTurnEnds(kimiMain, 0, "cancelled")}}, []string{kimiCancelsMain}, nil, said},
		{"it calls a tool at Kimi's own cap", []kimiAct{{live: live, until: "prompts", main: opens + next +
			kimiStepEnds(kimiMain, 0, 2, "tool_use") + kimiStepBegins(kimiMain, 0, 3)},
			{main: kimiStepEnds(kimiMain, 0, 3, "tool_use") + kimiTurnFails(0, kimiMaxSteps)}}, nil, nil, ""},
		{"a sub-agent at work in the background", []kimiAct{{live: live, main: opens + kimiTaskBegins(sub, "agent-0")}, {live: live, sub: stepped},
			{live: live, main: next, until: "cancel"},
			{live: kimiTaskPrompt(sub, "failed"), main: answers + kimiTaskEnds(sub, "agent-0", "failed") + kimiTaskTurn(1, sub, "failed"),
				sub: kimiTurnEnds("agent-0", 0, "cancelled"), until: "cancel"},
			{main: kimiCutTurn(1)}}, []string{kimiCancelsSub, kimiCancelsMain}, []string{kimiTaskPrompt(sub, "failed")},
			`{"type":"crewlet.turn_cap","requests":3,"stopped":1}`},
		{"a call beside one it started in the background", []kimiAct{{live: live, main: opens + next + kimiTaskBegins(sub, "agent-0")},
			{live: live, sub: stepped, until: "cancel"}, {live: live, main: kimiStepEnds(kimiMain, 0, 2, "tool_use"), until: "cancel"},
			{main: kimiTurnEnds(kimiMain, 0, "cancelled") + kimiTaskEnds(sub, "agent-0", "failed"), sub: kimiTurnEnds("agent-0", 0, "cancelled")}},
			[]string{kimiCancelsSub, kimiCancelsMain}, nil, `{"type":"crewlet.turn_cap","requests":3,"stopped":1}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			probe := &kimiProbe{t: t, idle: make(chan struct{}, 64), turnCap: 3, grows: []map[string]string{{}}}
			probe.plays(1, tc.acts...)
			kimiPlayed(t, probe, tc.cancels, tc.refused, tc.cut)
		})
	}
}

// A SUB-AGENT'S LAST ALLOWED REQUEST IS ITS OWN TO FINISH TOO, however long its answer
// takes: that is paid for, and cut it leaves the run's spend unread. Only once it is
// answered is the turn that waits on that sub-agent cancelled, or the one at work beside a
// resting agent stopped, the run waiting till then: one that calls a tool, or that ended its
// turn beside a shell of its own, whose end wakes it (measured on 2.7.2). An answer that
// ends its turn beside nothing cuts nothing, Kimi late to say the sub-agent is over. A cut
// said is said behind the frame that follows the request's.
//
// Mutations, each red: cancel the turn that waits, or stop the sub-agent, as the request
// begins; never as the turn waits; end the run over it; wait for the tool it called; stop
// one whose answer ended its turn, or leave one a shell of its own may wake.
func TestAKimiSubAgentFinishesTheLastAllowedRequest(t *testing.T) {
	t.Parallel()
	const sub = "agent-l90zd02w"
	const live = "crewlet-brief-x"
	const begun = `{"type":"item.started","turn_id":"t_sub","item":{"type":"assistant_message","item_id":"a:1","step_index":1},"session_id":"session_probe","agent_id":"agent-0"}`
	opens := kimiTurnOpens(0, live, kimiFromClient, time.UnixMilli(1)) + kimiStepBegins(kimiMain, 0, 1)
	asks := `{"type":"turn.prompt","agentId":"agent-0","input":[],"turnId":0,"time":1}` + "\n" + kimiStepBegins("agent-0", 0, 1)
	rests := map[string]string{kimiMain: opens + kimiTaskBegins(sub, "agent-0") + kimiStepEnds(kimiMain, 0, 1, "tool_use") +
		kimiWholeStep(kimiMain, 0, 2, "end_turn") + kimiTurnEnds(kimiMain, 0, "completed"), "agent-0": asks}
	notice := func(status string) kimiAct {
		return kimiAct{live: kimiTaskPrompt(sub, status), main: kimiTaskEnds(sub, "agent-0", status) + kimiTaskTurn(1, sub, status), until: "cancel"}
	}
	shell := strings.Replace(kimiTaskBegins("bash-pjx2t8hn", ""), `"agentId":"main"`, `"agentId":"agent-0"`, 1)
	stopped := notice("failed")
	stopped.sub = kimiTurnEnds("agent-0", 0, "cancelled")
	for _, tc := range []struct {
		name    string
		turnCap int
		grows   []map[string]string
		acts    []kimiAct
		cancels []string
		refused []string
		cut     string
	}{
		{"the turn waits on it", 2, []map[string]string{{}},
			[]kimiAct{{live: live, main: opens + kimiSpawns("agent-0", false)}, {live: live, sub: asks, tells: []string{begun}, until: kimiTold},
				{live: live, sub: kimiStepEnds("agent-0", 0, 1, "tool_use"), until: "cancel"},
				{main: kimiStepEnds(kimiMain, 0, 1, "interrupted") + kimiTurnEnds(kimiMain, 0, "cancelled")}},
			[]string{kimiCancelsMain}, nil, `{"type":"crewlet.turn_cap","requests":2}`},
		{"the run waits, and it goes on", 3, []map[string]string{rests, {}},
			[]kimiAct{{tells: []string{begun}, until: kimiTold}, {sub: kimiCalls("agent-0", 0, 1), until: "cancel"},
				stopped, {main: kimiCutTurn(1)}},
			[]string{kimiCancelsSub, kimiCancelsMain}, []string{kimiTaskPrompt(sub, "failed")}, `{"type":"crewlet.turn_cap","requests":3,"stopped":1}`},
		{"the run waits, and it rests beside its shell", 3, []map[string]string{rests, {}},
			[]kimiAct{{tells: []string{begun}, until: kimiTold}, {sub: shell + kimiStepEnds("agent-0", 0, 1, "end_turn") + kimiTurnEnds("agent-0", 0, "completed"), until: "cancel"},
				notice("failed"), {main: kimiCutTurn(1)}},
			[]string{kimiCancelsSub, kimiCancelsMain}, []string{kimiTaskPrompt(sub, "failed")}, `{"type":"crewlet.turn_cap","requests":3,"stopped":1}`},
		{"the run waits, and it ends", 3, []map[string]string{rests, {"agent-0": kimiStepEnds("agent-0", 0, 1, "end_turn")},
			{"agent-0": kimiTurnEnds("agent-0", 0, "completed")}},
			[]kimiAct{notice("completed"), {main: kimiCutTurn(1)}},
			[]string{kimiCancelsMain}, []string{kimiTaskPrompt(sub, "completed")}, ""},
		{"the run waits, and it ends, never said over", 3, []map[string]string{rests, {"agent-0": kimiStepEnds("agent-0", 0, 1, "end_turn")},
			{"agent-0": kimiTurnEnds("agent-0", 0, "completed")}}, nil, nil, nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			probe := &kimiProbe{t: t, idle: make(chan struct{}, 64), turnCap: tc.turnCap, grows: tc.grows, events: kimiAllRead("agent-gate")}
			probe.plays(len(tc.grows), tc.acts...)
			play := probe.busy
			probe.busy = func(n int) {
				<-probe.sent
				play(n)
			}
			stdout := kimiPlayed(t, probe, tc.cancels, tc.refused, tc.cut).String()
			told := strings.Index(stdout, `"turn_id":"gate-`)
			if said := strings.Index(stdout, kimiTurnCapEvent); tc.cut != "" && (told < 0 || said < told) {
				t.Errorf("it said the cut at %d, the frame behind the request's at %d, want that first:\n%s", said, told, stdout)
			}
		})
	}
}

// EACH SUB-AGENT AT WORK AT THE CAP IS STOPPED AS ITS OWN LAST REQUEST IS ANSWERED, and
// the stream says each time how many were: each may begin one more before its stop lands,
// which the engine lets the run make.
//
// Mutation: say the first alone.
func TestAKimiRunSaysHowManySubAgentsItsCapStopped(t *testing.T) {
	t.Parallel()
	const first, second = "agent-l90zd02w", "agent-2b7qk1xz"
	asks := func(agent string) string {
		return fmt.Sprintf(`{"type":"turn.prompt","agentId":%q,"input":[],"turnId":0,"time":1}`+"\n", agent) + kimiStepBegins(agent, 0, 1)
	}
	probe := &kimiProbe{t: t, idle: make(chan struct{}, 64), turnCap: 4, grows: []map[string]string{{"agent-0": asks("agent-0"), "agent-1": asks("agent-1"),
		kimiMain: kimiTurnOpens(0, "crewlet-brief-x", kimiFromClient, time.UnixMilli(1)) + kimiStepBegins(kimiMain, 0, 1) +
			kimiTaskBegins(first, "agent-0") + kimiTaskBegins(second, "agent-1") + kimiStepEnds(kimiMain, 0, 1, "tool_use") +
			kimiWholeStep(kimiMain, 0, 2, "end_turn") + kimiTurnEnds(kimiMain, 0, "completed")}, {}}}
	probe.plays(2, kimiAct{sub: kimiCalls("agent-0", 0, 1), until: "cancel"}, kimiAct{other: kimiCalls("agent-1", 0, 1), until: "cancel"},
		kimiAct{main: kimiTaskEnds(first, "agent-0", "failed") + kimiTaskEnds(second, "agent-1", "failed"),
			sub: kimiTurnEnds("agent-0", 0, "cancelled"), other: kimiTurnEnds("agent-1", 0, "cancelled")})
	kimiPlayed(t, probe, []string{kimiCancelsSub, strings.Replace(kimiCancelsSub, "agent-0", "agent-1", 1)}, nil,
		`{"type":"crewlet.turn_cap","requests":4,"stopped":1}{"type":"crewlet.turn_cap","requests":4,"stopped":2}`)
}

// A STEP'S END SAID LATE CANCELS NO KIMI STEP AFTER IT: the session's events and its
// record each run ahead of the other, so where one has shown the main agent's cap-th
// request begin, the other's word that the step before it ended, its calls run, is old.
//
// Mutation: judge the cap off either's newest step without the other's, and the last
// allowed request is cut.
func TestAKimiStepsEndSaidLateCutsNoStepAfterIt(t *testing.T) {
	t.Parallel()
	const live = "crewlet-brief-x"
	frame := func(kind string, rest string) string {
		return `{"type":"` + kind + `",` + rest + `,"session_id":"session_probe","agent_id":"main"}`
	}
	begins := func(step int) string {
		return frame("item.started", fmt.Sprintf(`"turn_id":"t_1","item":{"type":"assistant_message","item_id":"a:%d","step_index":%d}`, step, step))
	}
	ends := func(step int, finish string) string {
		return frame("turn.updated", fmt.Sprintf(`"turn_id":"t_1","step":{"index":%d,"outcome":"completed","finish_reason":%q}`, step, finish))
	}
	opened := []string{frame("turn.started", `"turn":{"turn_id":"t_1","kind":"agent","status":"running","started_at":"2026-12-17T10:12:20.080Z","steps":[]}`),
		frame("item.ended", `"turn_id":"t_1","item":`+kimiOpenedByBrief), begins(1)}
	opens := kimiTurnOpens(0, live, kimiFromClient, time.UnixMilli(1)) + kimiStepBegins(kimiMain, 0, 1)
	stepped := kimiWholeStep("agent-0", 0, 1, "end_turn")
	answers := kimiStepEnds(kimiMain, 0, 2, "end_turn") + kimiTurnEnds(kimiMain, 0, "completed")
	for name, acts := range map[string][]kimiAct{
		"its record behind": {{live: live, main: opens, sub: stepped, tells: []string{ends(1, "tool_use"), begins(2)}, until: "prompts"},
			{live: live, main: kimiStepEnds(kimiMain, 0, 1, "tool_use")}, {live: live, main: kimiStepBegins(kimiMain, 0, 2)}, {main: answers}},
		"its events behind": {{live: live, main: opens + kimiStepEnds(kimiMain, 0, 1, "tool_use") + kimiStepBegins(kimiMain, 0, 2), sub: stepped, until: "prompts"},
			{live: live, tells: []string{ends(1, "tool_use")}, until: kimiTold}, {live: live, tells: []string{begins(2)}, until: kimiTold}, {main: answers}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			probe := &kimiProbe{t: t, idle: make(chan struct{}, 64), turnCap: 3, grows: []map[string]string{{}}, events: opened}
			probe.plays(1, acts...)
			play := probe.busy
			probe.busy = func(n int) {
				<-probe.sent
				play(n)
			}
			kimiPlayed(t, probe, nil, nil, "")
		})
	}
}

// A NOTE STILL QUEUED AS A KIMI RUN MAKES ITS LAST ALLOWED REQUEST IS WITHDRAWN, unread,
// for the run's review: it waits behind a turn Kimi opened itself, and its own would be
// past the cap, opened only to be cut, its note counted as read.
//
// Mutation: leave it queued, and it is never withdrawn.
func TestAKimiRunWithdrawsANoteStillQueuedAtItsCap(t *testing.T) {
	t.Parallel()
	const sub = "agent-l90zd02w"
	const note = "crewlet-note-inbox1"
	prompt := kimiTaskPrompt(sub, "completed")
	probe := &kimiProbe{t: t, idle: make(chan struct{}, 64), turnCap: 4, queueNotes: true,
		grows: []map[string]string{{kimiMain: kimiTurnOpens(0, "crewlet-brief-x", kimiFromClient, time.UnixMilli(1)) + kimiWholeStep(kimiMain, 0, 1, "tool_use") +
			kimiTaskBegins(sub, "agent-0") + kimiWholeStep(kimiMain, 0, 2, "end_turn") + kimiTurnEnds(kimiMain, 0, "completed")}}}
	probe.plays(2,
		kimiAct{live: prompt, main: kimiTaskEnds(sub, "agent-0", "completed") + kimiTaskTurn(1, sub, "completed") + kimiStepBegins(kimiMain, 1, 1),
			note: kimiNote(1, "inbox1", "ship it"), until: "post " + note},
		kimiAct{live: prompt, main: kimiStepEnds(kimiMain, 1, 1, "tool_use") + kimiStepBegins(kimiMain, 1, 2), until: "abort " + note},
		kimiAct{main: kimiStepEnds(kimiMain, 1, 2, "end_turn") + kimiTurnEnds(kimiMain, 1, "completed")})
	kimiPlayed(t, probe, nil, nil, "")
	probe.mu.Lock()
	defer probe.mu.Unlock()
	if len(probe.steers) != 0 || probe.queued != "" {
		t.Errorf("steers %q, queued %q; want the note queued behind Kimi's own turn and withdrawn", probe.steers, probe.queued)
	}
}

// THE ENGINE'S NOTE IS NO TURN OF A KIMI RUN SHORT OF REQUESTS EITHER: where a
// sub-agent spent them after the engine was asked, the note is not posted, or, posted
// already, the turn it opens is refused, and the engine is asked anew with what is left.
//
// Mutations, each red: post it all the same; take the note's turn; say it delivered;
// leave it in flight, the engine asked no more.
func TestAKimiRunRefusesTheEnginesNoteOnceItsRequestsAreSpent(t *testing.T) {
	t.Parallel()
	const sub = "agent-l90zd02w"
	for name, early := range map[string]bool{"as its turn opens": false, "before it is posted": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			probe := &kimiProbe{t: t, idle: make(chan struct{}, 64), turnCap: 4,
				grows: []map[string]string{{"agent-0": `{"type":"turn.prompt","agentId":"agent-0","input":[],"turnId":0,"time":1}` + "\n",
					kimiMain: kimiTurnOpens(0, "crewlet-brief-x", kimiFromClient, time.UnixMilli(1)) + kimiWholeStep(kimiMain, 0, 1, "tool_use") +
						kimiTaskBegins(sub, "agent-0") + kimiWholeStep(kimiMain, 0, 2, "end_turn") + kimiTurnEnds(kimiMain, 0, "completed")}}}
			spends := map[string]string{"agent-0": kimiWholeStep("agent-0", 0, 1, "tool_use")}
			words, cancels, given := []string{`{"do":"say","say":"HOLDNOTE 1","said":1}`, `{"do":"end","why":"chosen"}`}, []string{kimiCancelsMain, kimiCancelsSub}, true
			if early {
				words[0], words[1], cancels, given = "=1 "+words[0], "given "+words[1], cancels[1:], false
			}
			var log string
			probe.hold, log = kimiAsks(t, words...)
			if early {
				spend := sync.OnceFunc(func() { probe.grow(spends) })
				probe.busy = func(int) {
					if heard, _ := os.ReadFile(log); bytes.Contains(heard, []byte(`"steps_left":2`)) {
						spend()
					}
				}
			}
			var asked string
			probe.onPrompt = func(id string) {
				if strings.HasPrefix(id, "crewlet-hold-") {
					asked = id
					probe.grow(spends)
					probe.grow(map[string]string{kimiMain: kimiTurnOpens(1, id, kimiFromClient, time.Now())})
				}
			}
			probe.onCancel = func(body string) {
				if body == kimiCancelsSub {
					probe.grow(map[string]string{"agent-0": kimiTurnEnds("agent-0", 0, "cancelled")})
					probe.grow(map[string]string{kimiMain: kimiTaskEnds(sub, "agent-0", "failed")})
					return
				}
				probe.mu.Lock()
				probe.live = ""
				probe.mu.Unlock()
				probe.grow(map[string]string{kimiMain: kimiCutTurn(1)})
			}
			probe.idle <- struct{}{}
			cmd, stdout := kimiDriverRun(t, probe, "")
			if code := kimiDriverEnds(t, cmd); code != 0 {
				t.Fatalf("the driver exited %d, want 0:\n%s\n%s", code, stdout, &probe.stderr)
			}
			probe.mu.Lock()
			defer probe.mu.Unlock()
			refused := strings.Contains(stdout.String(), `{"type":"`+kimiTurnRefused+`","prompt_id":"`+asked+`"}`)
			if !slices.Equal(probe.cancels, cancels) || refused == early || (asked == "") != early {
				t.Errorf("it posted the note as %q, refused its turn: %v, and cancelled %q; want it posted and refused: %v, and %q:\n%s", asked, refused, probe.cancels, !early, cancels, stdout)
			}
			_, heard := holdHeard(t, log)
			var left []any
			for _, line := range heard {
				if line["delivered"] != nil {
					t.Errorf("the helper heard %v of a note whose turn was refused", line)
				}
				if line["given"] != nil && line["given"] != given {
					t.Errorf("the helper heard %v, want its note given: %v", line, given)
				}
				if r, ok := line["report"].(map[string]any); ok && r["working"] == nil {
					left = append(left, r["steps_left"])
				}
			}
			if len(left) < 2 || left[0] != 2.0 || left[len(left)-1] != 1.0 {
				t.Errorf("at rest it reported %v steps left, want 2, then 1", left)
			}
		})
	}
}

// A HELD KIMI RUN ENDS WITH ITS ANSWER AS A SUB-AGENT IT RESTS BESIDE SPENDS THE LAST
// REQUEST UNDER ITS CAP: its driver stops that one itself, with no word of the engine's,
// and says how many it stopped. One whose end Kimi is slow to record is reported with
// none left, and the engine's word ends the run. WHILE THAT REQUEST IS STILL BEING
// ANSWERED one is left, or the engine would end the run over it.
//
// Mutations, each red: leave it at work; hold the run for the engine's word once it is
// over; report nothing of what is left, or none of it while the last is unanswered.
func TestAHeldKimiRunEndsAsASubAgentSpendsItsCap(t *testing.T) {
	t.Parallel()
	const sub = "agent-l90zd02w"
	asks := `{"type":"turn.prompt","agentId":"agent-0","input":[],"turnId":0,"time":1}` + "\n" + kimiWholeStep("agent-0", 0, 1, "tool_use") +
		kimiWholeStep("agent-0", 0, 2, "tool_use") + kimiStepBegins("agent-0", 0, 3)
	answered := kimiStepEnds("agent-0", 0, 3, "tool_use")
	for name, c := range map[string]struct {
		over, late bool
		word       string
	}{
		"its end recorded":      {over: true, word: `{"do":"hold"}`},
		"its end late":          {word: `=0 {"do":"end","why":"spent"}`},
		"its last request slow": {over: true, late: true, word: `{"do":"hold"}`},
		"both":                  {late: true, word: `=0 {"do":"end","why":"spent"}`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			works := asks
			if !c.late {
				works += answered
			}
			probe := &kimiProbe{t: t, idle: make(chan struct{}, 64), turnCap: 5, grows: []map[string]string{{"agent-0": works,
				kimiMain: kimiTurnOpens(0, "crewlet-brief-x", kimiFromClient, time.UnixMilli(1)) + kimiWholeStep(kimiMain, 0, 1, "tool_use") +
					kimiTaskBegins(sub, "agent-0") + kimiWholeStep(kimiMain, 0, 2, "end_turn") + kimiTurnEnds(kimiMain, 0, "completed")}}}
			var log string
			probe.hold, log = kimiAsks(t, c.word)
			if c.late { // answered once the engine was asked beside it
				probe.busy = func(int) {
					if heard, _ := os.ReadFile(log); c.late && bytes.Contains(heard, []byte(`"steps_left"`)) {
						c.late = false
						probe.grow(map[string]string{"agent-0": answered})
					}
				}
			}
			ends := sync.OnceFunc(func() {
				probe.grow(map[string]string{"agent-0": kimiTurnEnds("agent-0", 0, "cancelled")})
				probe.grow(map[string]string{kimiMain: kimiTaskEnds(sub, "agent-0", "failed")})
			})
			probe.onCancel = func(string) {
				if c.over {
					ends()
				}
			}
			probe.onList = func() { // the driver lists the prompts as it takes the engine's end
				if heard, _ := os.ReadFile(log); !c.over && bytes.Contains(heard, []byte(`"steps_left":0`)) {
					ends()
				}
			}
			kimiPlayed(t, probe, []string{kimiCancelsSub}, nil, `{"type":"crewlet.turn_cap","requests":5,"stopped":1}`)
			_, lines := holdHeard(t, log)
			for _, line := range lines {
				if r, ok := line["report"].(map[string]any); ok && r["working"] == nil {
					if works == asks && r["steps_left"] != 1.0 {
						t.Errorf("beside its last request it first reported %v steps left, want one until that is answered", r["steps_left"])
					}
					break
				}
			}
		})
	}
}

// AN END ITS AGENT IS NOT TOLD KEEPS NO HELD KIMI RUN FROM ITS REST: short of the requests
// a turn on it takes, the run asks the engine about what still runs, and ends on its word.
//
// Mutation: wait for the turn that would tell it.
func TestAHeldKimiRunAsksBesideAnEndItsAgentIsNotTold(t *testing.T) {
	t.Parallel()
	const sub, shell = "agent-l90zd02w", "bash-pjx2t8hn"
	probe := &kimiProbe{t: t, idle: make(chan struct{}, 64), turnCap: 3, grows: []map[string]string{{
		"agent-0": `{"type":"turn.prompt","agentId":"agent-0","input":[],"turnId":0,"time":1}` + "\n" + kimiTurnEnds("agent-0", 0, "completed"),
		kimiMain: kimiTurnOpens(0, "crewlet-brief-x", kimiFromClient, time.UnixMilli(1)) + kimiWholeStep(kimiMain, 0, 1, "tool_use") +
			kimiTaskBegins(sub, "agent-0") + kimiTaskBegins(shell, "") + kimiWholeStep(kimiMain, 0, 2, "end_turn") +
			kimiTurnEnds(kimiMain, 0, "completed") + kimiTaskEnds(sub, "agent-0", "completed")}}}
	var log string
	probe.hold, log = kimiAsks(t, `{"do":"end","why":"chosen"}`)
	kimiPlayed(t, probe, nil, nil, "")
	_, heard := holdHeard(t, log)
	if len(heard) == 0 {
		t.Fatal("it reported nothing")
	}
	want := map[string]any{"work": []any{map[string]any{"id": shell, "kind": "shell", "name": "make soak"}}, "said": 0.0, "steps_left": 1.0}
	if !reflect.DeepEqual(heard[0]["report"], want) {
		t.Errorf("it first reported %v, want %v", heard[0]["report"], want)
	}
}

// A TURN KIMI OPENS AFTER THE ENGINE ENDED THE RUN HAS NO LAST REQUEST TO FINISH: it
// tells of what the end stopped, and its words are none of the run's, so its cap-th is
// cut as it begins, and the run is the success its agent left.
//
// Mutation: let it finish as the run's own, and nothing cancels it.
func TestAKimiTurnAfterTheEnginesEndIsCutAtTheCap(t *testing.T) {
	t.Parallel()
	const sub = "agent-l90zd02w"
	probe := &kimiProbe{t: t, idle: make(chan struct{}, 64), turnCap: 5, lastFailed: true,
		grows: []map[string]string{{"agent-0": `{"type":"turn.prompt","agentId":"agent-0","input":[],"turnId":0,"time":1}` + "\n" + kimiWholeStep("agent-0", 0, 1, "tool_use"),
			kimiMain: kimiTurnOpens(0, "crewlet-brief-x", kimiFromClient, time.UnixMilli(1)) + kimiWholeStep(kimiMain, 0, 1, "tool_use") +
				kimiTaskBegins(sub, "agent-0") + kimiWholeStep(kimiMain, 0, 2, "end_turn") + kimiTurnEnds(kimiMain, 0, "completed")}}}
	probe.hold, _ = kimiAsks(t, `{"do":"end","why":"chosen"}`)
	brief := map[string]any{"turn_id": "t_1", "started_at": kimiStarted(time.UnixMilli(1)), "outcome": "completed",
		"items": []any{}, "steps": []any{map[string]any{"index": 1}}}
	probe.turns = []map[string]any{brief}
	probe.onCancel = func(body string) {
		if body == kimiCancelsMain {
			probe.grow(map[string]string{kimiMain: kimiStepEnds(kimiMain, 1, 2, "interrupted") + kimiTurnEnds(kimiMain, 1, "cancelled")})
			return
		}
		probe.mu.Lock()
		probe.turns = append(probe.turns, map[string]any{"turn_id": "t_2", "started_at": kimiStarted(time.Now()), "outcome": "interrupted",
			"items": []any{map[string]any{"type": "notification", "item_id": kimiTaskPrompt(sub, "failed")}}, "steps": []any{map[string]any{"index": 1}}})
		probe.mu.Unlock()
		probe.grow(map[string]string{"agent-0": kimiTurnEnds("agent-0", 0, "cancelled")})
		probe.grow(map[string]string{kimiMain: kimiTaskEnds(sub, "agent-0", "failed") + kimiTaskTurn(1, sub, "failed") +
			kimiWholeStep(kimiMain, 1, 1, "tool_use") + kimiStepBegins(kimiMain, 1, 2)})
	}
	kimiPlayed(t, probe, []string{kimiCancelsSub, kimiCancelsMain}, nil, `{"type":"crewlet.turn_cap","requests":5}`)
}

// A TURN KIMI OPENS ONCE THE RUN IS OVER IS REFUSED, WHATEVER ITS CAP LEAVES: a cron
// job's fire as the driver ends the run, off the session's events ahead of its first
// item, or off its record as the server stops, read once more then. One that began
// before the run was found over, its line late, is not. Its request counts for none of
// the run's, whose cap it is not past.
//
// Mutations, each red: judge none by when it began; read nothing once the server
// stopped; refuse every turn read then; count its step.
func TestATurnKimiOpensOnceTheRunIsOverIsRefused(t *testing.T) {
	t.Parallel()
	const brief = "LEAVE IT"
	for _, tc := range []struct {
		name string
		// events has it on the session's events before the server stops, not in its record
		// as it does, and before begun before the run was over.
		events, before bool
		turnCap        int
	}{{"on its events", true, false, 0}, {"on its events, none left", true, false, 1}, {"in its record as it stops", false, false, 0},
		{"in its record, begun before", false, true, 0}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			at := time.Now
			if tc.before {
				at = func() time.Time { return time.UnixMilli(1) }
			}
			probe := &kimiProbe{t: t, idle: make(chan struct{}, 64), turnCap: tc.turnCap,
				events: kimiTurnEvents("t_1", time.UnixMilli(1), kimiOpenedByBrief, brief, "completed")}
			refused := []string{kimiCronFire + " job-1"}
			var cancels []string
			switch {
			case tc.events:
				cancels = []string{kimiCancelsMain}
				cut := make(chan struct{})
				probe.onCancel = func(string) {
					probe.mu.Lock()
					probe.live = ""
					probe.mu.Unlock()
					close(cut)
				}
				probe.onTurns = func() {
					probe.mu.Lock()
					probe.live = kimiCronFire
					tell := probe.tell
					probe.mu.Unlock()
					fired := strings.Replace(kimiOpenedByCron, `{"kind":"cron"}`, `{"kind":"cron","job_id":"job-1"}`, 1)
					for _, event := range kimiTurnEvents("t_2", at(), fired, "OTHER WORDS", "interrupted") {
						tell(event)
					}
					select {
					case <-cut:
					case <-t.Context().Done():
					}
				}
			default:
				probe.onStop = func() {
					probe.grow(map[string]string{kimiMain: kimiTurnOpens(1, kimiCronFire, kimiFromCron, at()) + kimiStepBegins(kimiMain, 1, 1)})
				}
			}
			if tc.before {
				refused = nil
			}
			probe.idleWhenSent = true
			stdout := kimiPlayed(t, probe, cancels, refused, "")
			dec := &kimiEvents{}
			if err := eachLine(strings.NewReader(stdout.String()), dec, maxLineBytes); err != nil {
				t.Fatal(err)
			}
			if res := dec.Result(); !res.Success || res.Text != brief {
				t.Errorf("the run answers %q, success %v (%s); want %q", res.Text, res.Success, res.Error, brief)
			}
		})
	}
}

// WHAT A REFUSED KIMI TURN CAME TO BEFORE ITS CANCEL TOOK IT IS NONE OF THE RUN'S: here its
// own turn failed in the request that held its sub-agent's answer, and the refused one after
// it was answered or failed in its turn. That sub-agent answered nobody, and the run failed on
// what its own turn did, the line a spent plan or a refused sign-in is read off.
//
// Mutations, each red: take the refused turn's answer, or its end, for the main agent's
// having heard the sub-agent; take its failure for the run's.
func TestWhatARefusedKimiTurnCameToIsNoneOfTheRuns(t *testing.T) {
	t.Parallel()
	const own, later = kimiRateLimit, "provider.api_error"
	for name, came := range map[string]string{
		"answered": kimiWholeStep(kimiMain, 1, 1, "end_turn") + kimiTurnEnds(kimiMain, 1, "completed"),
		"failed":   kimiStepBegins(kimiMain, 1, 1) + kimiTurnFails(1, later),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			records := map[string][]byte{kimiMain: []byte(kimiTurnOpens(0, "crewlet-brief-x", kimiFromClient, time.UnixMilli(1)) +
				kimiStepBegins(kimiMain, 0, 1) + kimiSpawns("agent-0", false) +
				`{"type":"subagent.started","agentId":"main","subagentId":"agent-0","time":1}` + "\n" +
				`{"type":"subagent.completed","agentId":"main","subagentId":"agent-0","time":1}` + "\n" +
				`{"type":"context.append_loop_event","agentId":"main","event":{"type":"tool.result","toolCallId":"call_1","result":{"output":"IT WORKS"}},"time":1}` + "\n" +
				kimiStepEnds(kimiMain, 0, 1, "tool_use") + kimiStepBegins(kimiMain, 0, 2) + kimiTurnFails(0, own) +
				kimiTurnOpens(1, kimiCronFire, kimiFromCron, time.UnixMilli(2)) + came)}
			stream := kimiLines(kimiTurnEvents("t_1", time.UnixMilli(1), kimiOpenedByBrief, "WAIT FOR IT", "failed"),
				[]string{`{"type":"` + kimiTurnRefused + `","prompt_id":"` + kimiCronFire + `","job_id":"job-1"}`},
				kimiTurnEvents("t_2", time.UnixMilli(2), kimiOpenedByCron, "OTHER WORDS", "interrupted"), []string{kimiEnds})
			dec, _ := kimiCounted(t, records, stream, nil)
			res := dec.Result()
			if gap := dec.subagentGap(); gap != types.SubagentCut {
				t.Errorf("its sub-agent is marked %q, want cut", gap)
			}
			if res.Success || !strings.Contains(res.Event, own) || strings.Contains(res.Event, later) {
				t.Errorf("the run's success is %v, its failure read off %s; want what its own turn failed on, %s", res.Success, res.Event, own)
			}
		})
	}
}

// A KIMI TURN NAMED REFUSED LATE IS NONE OF THE RUN'S EITHER, as one is whose driver lost
// the session's events for a while: the turn's record names it, once its first item and a
// step of it are on the stream. What was read of it is taken back.
//
// Mutations, each red: know a refused turn by a name ahead of its item alone; leave the
// steps it was read to have made.
func TestAKimiTurnNamedRefusedLateIsNoneOfTheRuns(t *testing.T) {
	t.Parallel()
	turn := kimiTurnEvents("t_2", time.UnixMilli(2), kimiOpenedByCron, "OTHER WORDS", "interrupted")
	refused := `{"type":"` + kimiTurnRefused + `","prompt_id":"` + kimiCronFire + `","job_id":"job-1"}`
	for name, order := range map[string][]string{
		"before its words": slices.Concat(turn[:2], []string{refused}, turn[2:]),
		"after its step":   slices.Concat(turn[:2], turn[3:4], []string{refused}, turn[2:3], turn[4:]),
	} {
		dec := &kimiEvents{}
		res := decodeAll(dec, kimiLines(kimiTurnEvents("t_1", time.UnixMilli(1), kimiOpenedByBrief, "LEAVE IT", "completed"), order, []string{kimiEnds}))
		if !res.Success || res.Text != "LEAVE IT" || dec.Requests() != 1 || dec.InFlight() != 1 {
			t.Errorf("named %s: the run answers %q, success %v (%s), with %d requests and %d in flight; want %q, 1 and the refused turn's 1",
				name, res.Text, res.Success, res.Error, dec.Requests(), dec.InFlight(), "LEAVE IT")
		}
	}
}

// kimiEnds is the driver's last line, of a run nobody ended.
const kimiEnds = `{"type":"crewlet.end","asked":false,"code":0}`

// kimiLines is a run's stream of parts, a line each.
func kimiLines(parts ...[]string) []byte {
	return []byte(strings.Join(slices.Concat(parts...), "\n") + "\n")
}

// A REFUSED KIMI TURN IS NONE OF THE RUN'S, however the driver first saw it: named
// ahead of its first item, its request is no step of the run's, live or collected, its
// words no answer, its end not how the run ended, and what it spent the run's. The
// sub-agent it would have told of is one its main agent never heard, and a one-time
// job whose fire it was is still scheduled.
//
// Mutations, each red: name it after its item; count its request at either end, or let
// none of it be in flight; take its words, or its end; hold the sub-agent heard, or the
// job run.
func TestARefusedKimiTurnIsNoneOfTheRuns(t *testing.T) {
	t.Parallel()
	const sub = "agent-l90zd02w"
	const job = `{"type":"cron.add","agentId":"main","task":{"id":"job-1","cron":"0 9 * * *","prompt":"tick","recurring":false},"time":1}` + "\n"
	notice := `{"type":"notification","item_id":"` + kimiTaskPrompt(sub, "completed") + `","title":"Background agent completed"}`
	fired := strings.Replace(kimiOpenedByCron, `{"kind":"cron"}`, `{"kind":"cron","job_id":"job-1"}`, 1)
	for _, tc := range []struct {
		name, prompt, opener, record string
		// ahead has the record show the turn before the session's events do.
		ahead bool
		job   string
	}{
		{"a sub-agent's end, its events first", kimiTaskPrompt(sub, "completed"), notice, kimiTaskTurn(1, sub, "completed"), false, ""},
		{"a sub-agent's end, its record first", kimiTaskPrompt(sub, "completed"), notice, kimiTaskTurn(1, sub, "completed"), true, ""},
		{"a one-time job's fire", kimiCronFire, fired, `{"type":"cron.delete","agentId":"main","ids":["job-1"],"time":1}` + "\n" +
			kimiTurnOpens(1, kimiCronFire, kimiFromCron, time.Now()), false, "job-1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			began := kimiTurnEvents("t_1", time.UnixMilli(1), kimiOpenedByBrief, "LEAVE IT", "completed")
			turn := kimiTurnEvents("t_2", time.Now(), tc.opener, "OTHER WORDS", "interrupted")
			probe := &kimiProbe{t: t, idle: make(chan struct{}, 64), turnCap: 2, events: began, lastFailed: true,
				turns: []map[string]any{{"turn_id": "t_1", "outcome": "completed", "items": []any{}, "steps": []any{map[string]any{"index": 1}}},
					{"turn_id": "t_2", "outcome": "interrupted", "items": []any{}, "steps": []any{map[string]any{"index": 1}}}},
				grows: []map[string]string{{"agent-0": `{"type":"turn.prompt","agentId":"agent-0","input":[],"turnId":0,"time":1}` + "\n",
					kimiMain: kimiTurnOpens(0, "crewlet-brief-x", kimiFromClient, time.UnixMilli(1)) + job + kimiStepBegins(kimiMain, 0, 1) +
						kimiTaskBegins(sub, "agent-0") + `{"type":"subagent.started","agentId":"main","subagentId":"agent-0","time":1}` + "\n" +
						kimiStepEnds(kimiMain, 0, 1, "end_turn") + kimiTurnEnds(kimiMain, 0, "completed")}}}
			ended := `{"type":"subagent.completed","agentId":"main","subagentId":"agent-0","time":1}` + "\n" + kimiTaskEnds(sub, "agent-0", "completed")
			subEnds := kimiTurnEnds("agent-0", 0, "completed")
			first := kimiAct{live: tc.prompt, tells: turn[:2], until: "cancel"}
			last := kimiAct{main: ended + tc.record + kimiCutTurn(1), sub: subEnds, tells: turn[2:], until: kimiTold}
			if tc.ahead {
				first = kimiAct{live: tc.prompt, main: ended + tc.record, sub: subEnds, until: "cancel"}
				last = kimiAct{main: kimiCutTurn(1), tells: turn, until: kimiTold}
			}
			probe.plays(2, first, last)
			play := probe.busy
			probe.busy = func(n int) {
				<-probe.sent
				play(n)
			}
			stdout := kimiPlayed(t, probe, []string{kimiCancelsMain}, []string{strings.TrimSpace(tc.prompt + " " + tc.job)}, "")
			if said, item := strings.Index(stdout.String(), kimiTurnRefused), strings.Index(stdout.String(), tc.opener); said < 0 || item < 0 || said > item {
				t.Errorf("the refusal stands at %d of the stream and the turn's first item at %d, want it ahead", said, item)
			}
			records := map[string][]byte{}
			wires, _ := filepath.Glob(filepath.Join(probe.home, "sessions", "*", "session_probe", "agents", "*", "wire.jsonl"))
			for _, wire := range wires {
				body, err := os.ReadFile(wire)
				if err != nil {
					t.Fatal(err)
				}
				records[filepath.Base(filepath.Dir(wire))] = body
			}
			dec, live := kimiCounted(t, records, stdout.Bytes(), nil)
			res := dec.Result()
			if !res.Success || res.Text != "LEAVE IT" || dec.Requests() != 1 || live.Requests != 1 {
				t.Errorf("the run answers %q, success %v (%s), with %d requests collected and %d live; want %q and 1", res.Text, res.Success, res.Error,
					dec.Requests(), live.Requests, "LEAVE IT")
			}
			if dec.InFlight() != 1 {
				t.Errorf("%d of its requests may be in flight as it is judged, want the refused turn's", dec.InFlight())
			}
			if gap := dec.subagentGap(); gap != types.SubagentCut || !slices.Equal(res.Scheduled, []string{"0 9 * * * (once): tick"}) {
				t.Errorf("its sub-agents are marked %q and it leaves %q scheduled, want cut and its one job", gap, res.Scheduled)
			}
		})
	}
}
