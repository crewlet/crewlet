package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// claudeBox is a run of Claude Code at rest: its Stop hook's flags, its stream so
// far, and the ids of a sub-agent and a shell its agent left running.
type claudeBox struct {
	t *testing.T
	f flags
	n int
	// errs is what the last hook fired wrote on stderr.
	errs string
}

const (
	claudeSub   = "a1f02c"
	claudeShell = "b671bvfag"
)

func newClaudeBox(t *testing.T) *claudeBox {
	t.Helper()
	dir := t.TempDir()
	b := &claudeBox{t: t, f: hookFlags(t, dir)}
	b.f.stream, b.f.out = filepath.Join(dir, "stream.jsonl"), filepath.Join(dir, "said")
	write(t, b.f.config, "{}")
	write(t, b.f.stream, "")
	b.say(`{"type":"system","subtype":"init","session_id":"s"}`)
	return b
}

// say adds lines to the run's stream.
func (b *claudeBox) say(lines ...string) {
	f, err := os.OpenFile(b.f.stream, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		b.t.Error(err)
		return
	}
	defer func() { _ = f.Close() }()
	_, _ = f.WriteString(strings.Join(lines, "\n") + "\n")
}

// works lists what runs on the stream, each piece `sub` or `shell`.
func (b *claudeBox) works(pieces ...string) {
	tasks := []string{}
	for _, p := range pieces {
		tasks = append(tasks, map[string]string{
			"sub":   `{"task_id":"` + claudeSub + `","task_type":"local_agent","description":"read the logs"}`,
			"shell": `{"task_id":"` + claudeShell + `","task_type":"local_bash","description":"the build"}`}[p])
	}
	b.say(`{"type":"system","subtype":"background_tasks_changed","tasks":[` + strings.Join(tasks, ",") + `]}`)
}

// rests is the agent's last step and the Stop's hooks starting: this one, and
// those of others.
func (b *claudeBox) rests(others ...string) {
	b.n++
	b.say(fmt.Sprintf(`{"type":"assistant","message":{"id":"m%d","content":[]},"parent_tool_use_id":null}`, b.n))
	for _, id := range append([]string{"ours"}, others...) {
		b.say(fmt.Sprintf(`{"type":"system","subtype":"hook_started","hook_id":"%s%d","hook_name":"Stop","hook_event":"Stop"}`,
			id, b.n))
	}
}

// blocks is the agent told of one hook's block, as Claude Code writes it for a
// hook of any kind.
func (b *claudeBox) blocks() {
	b.say(`{"type":"user","message":{"role":"user","content":[{"type":"text","text":"Stop hook feedback:\nlint"}]},` +
		`"parent_tool_use_id":null}`)
}

// answers is another hook of the last Stop leaving with exit, having printed out.
func (b *claudeBox) answers(id, out, errs string, exit int) {
	stdout, _ := json.Marshal(out)
	stderr, _ := json.Marshal(errs)
	b.say(fmt.Sprintf(`{"type":"system","subtype":"hook_response","hook_id":"%s%d","hook_name":"Stop","hook_event":"Stop",`+
		`"output":%s,"stdout":%[3]s,"stderr":%s,"exit_code":%d,"outcome":"success"}`, id, b.n, stdout, stderr, exit))
	if exit == 2 || strings.Contains(out, `"decision":"block"`) {
		b.blocks()
	}
}

// claudeStopInputOf is the Stop's input listing pieces.
func claudeStopInputOf(pieces ...string) string {
	tasks := []string{}
	for _, p := range pieces {
		tasks = append(tasks, map[string]string{
			"sub":   `{"id":"` + claudeSub + `","type":"subagent","status":"running","description":"read the logs"}`,
			"shell": `{"id":"` + claudeShell + `","type":"shell","status":"running","description":"the build","command":"make all"}`}[p])
	}
	return `{"hook_event_name":"Stop","stop_hook_active":false,"last_assistant_message":"Done \"so far\".","background_tasks":[` +
		strings.Join(tasks, ",") + `]}`
}

// fire runs one Stop on in, and is what the hook answered.
func (b *claudeBox) fire(ctx context.Context, ask stopAsk, in string) string {
	var out, errs bytes.Buffer
	claudeHook(ctx, b.f, strings.NewReader(in), &out, &errs, ask, claudeOthersWait, claudeEndWait)
	b.errs = errs.String()
	return out.String()
}

var claudeBoth = []heldWork{{ID: claudeSub, Kind: "subagent", Name: "read the logs"},
	{ID: claudeShell, Kind: "shell", Name: "make all"}}

const (
	claudeHoldOn = `{"do":"hold","wait_seconds":300}`
	claudeOver   = `{"do":"end","why":"chosen"}`
)

// A CLAUDE CODE RUN IS ASKED IN ITS STOP HOOK: the hook reports both pieces under
// the harness's ids, a shell by its command, and that the harness tells its agent
// of each end; the engine's note is the hook's block, its number kept, known to a
// later Stop as the run's own, and the turn beaten.
//
// Mutations: tells left false; a shell named by its description; no block; a block
// with nothing to know it by.
func TestAClaudeRunIsAskedInItsStopHook(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b := newClaudeBox(t)
		b.works("sub", "shell")
		b.rests()
		e := &bubbleEngine{answers: []engineAnswer{told(claudeHoldOn), told(`{"do":"say","say":"Still at it?","said":1}`)}}
		rig := &stopRig{}
		out := b.fire(t.Context(), rig.ask(e), claudeStopInputOf("sub", "shell"))
		if want := `{"decision":"block","reason":"Still at it?"}`; out != want || !claudeOwnHook(out, b.errs) {
			t.Errorf("the hook answered %q (stderr %q), want %q, known as the run's own", out, b.errs, want)
		}
		for _, try := range e.all() {
			if !reflect.DeepEqual(try.report, holdReport{Work: claudeBoth, Tells: true}) {
				t.Errorf("reported %+v, want both pieces at rest, tells true, and nothing else", try.report)
			}
		}
		if readSaid(b.f.say) != 1 || !reflect.DeepEqual(rig.beats, []int{0}) {
			t.Errorf("said %d, beats %v: want the number kept and one beat", readSaid(b.f.say), rig.beats)
		}
		if raw, _ := os.ReadFile(b.f.out); string(raw) != `"Done \"so far\"."` {
			t.Errorf("the turn's last words are kept as %q, want them as a JSON string", raw)
		}
	})
}

// A PIECE OF WORK THAT ENDS WHILE THE HOOK HOLDS LETS THE HARNESS GO ON, which
// tells its agent of it: the hook answers nothing within a second of the end, no
// note of the engine's is asked for, and the turn is beaten.
//
// Mutations: the end reported to the engine, which would have the agent told
// twice; no beat.
func TestAJobsEndLetsClaudeTellItsAgent(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b := newClaudeBox(t)
		b.works("sub", "shell")
		b.rests()
		e := &bubbleEngine{answers: []engineAnswer{told(claudeHoldOn)}}
		rig := &stopRig{}
		start := time.Now()
		time.AfterFunc(20*time.Second, func() { b.works("shell") })
		out := b.fire(t.Context(), rig.ask(e), claudeStopInputOf("sub", "shell"))
		if took := time.Since(start); out != "" || took < 20*time.Second || took > 22*time.Second {
			t.Errorf("the hook answered %q after %v, want nothing within a second or so of the end at 20 s", out, took)
		}
		if len(e.all()) != 1 || !reflect.DeepEqual(rig.beats, []int{0}) {
			t.Errorf("%d reports and beats %v, want the one at rest and the turn's beat", len(e.all()), rig.beats)
		}
	})
}

// WORK THE STREAM NEVER NAMED STANDS AS THE STOP'S INPUT HAS IT: a monitor handed to
// the hook and on no list holds the run beside a sub-agent, as the shell it is, and
// the log says so once. The stream's word on it, a list it joined and left or the
// notice of its end, lets the harness go on.
//
// Mutations: one never named taken as ended; not reported; a monitor taken for a
// sub-agent; said at every look; the notice of its end not read.
func TestWorkTheStreamNeverNamedHoldsTheRun(t *testing.T) {
	t.Parallel()
	const watch = `{"task_id":"m1","task_type":"local_bash","description":"watch it"}`
	list := func(tasks string) string {
		return `{"type":"system","subtype":"background_tasks_changed","tasks":[` + tasks + `]}`
	}
	sub := `{"task_id":"` + claudeSub + `","task_type":"local_agent","description":"read the logs"}`
	for name, says := range map[string]struct{ first, last string }{ // at 5 s and at 20 s
		"its line comes late": {list(sub + "," + watch), list(sub)},
		"on no list":          {list(sub), `{"type":"system","subtype":"task_notification","task_id":"m1","status":"completed"}`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				b := newClaudeBox(t)
				b.works("sub")
				b.rests()
				time.AfterFunc(5*time.Second, func() { b.say(says.first) })
				time.AfterFunc(20*time.Second, func() { b.say(says.last) })
				e := &bubbleEngine{answers: []engineAnswer{told(`{"do":"hold","wait_seconds":2}`)}}
				start := time.Now()
				out := b.fire(t.Context(), (&stopRig{}).ask(e), strings.Replace(claudeStopInputOf("sub"), `"background_tasks":[`,
					`"background_tasks":[{"id":"m1","type":"monitor","status":"running","description":"watch it","command":"tail -f log"},`, 1))
				if took := time.Since(start); out != "" || took < 20*time.Second || took > 22*time.Second {
					t.Errorf("the hook answered %q after %v, want nothing within a second or so of the end at 20 s", out, took)
				}
				want := []heldWork{claudeBoth[0], {ID: "m1", Kind: "shell", Name: "tail -f log"}}
				for _, try := range e.all() {
					if !reflect.DeepEqual(try.report.Work, want) {
						t.Errorf("reported %+v, want %+v", try.report.Work, want)
					}
				}
				if n := strings.Count(b.errs, "1 of the 2 pieces of background work"); len(e.all()) < 5 || n != 1 {
					t.Errorf("%d reports, and the log says it %d times, want several and once: %s", len(e.all()), n, b.errs)
				}
			})
		})
	}
}

// THE HARNESS'S OWN HOUSEKEEPING HOLDS NO RUN: alone, nobody is asked; beside a
// shell it is not reported, and its end, which the agent is told nothing of, does
// not let the run go.
//
// Mutations: housekeeping reported as work; its end taken for a job's.
func TestClaudesOwnHousekeepingHoldsNoRun(t *testing.T) {
	t.Parallel()
	const dream = `{"task_id":"d1","task_type":"dream","description":"dreaming","ambient":true}`
	input := func(pieces ...string) string {
		return strings.Replace(strings.Replace(claudeStopInputOf(pieces...), `"background_tasks":[`,
			`"background_tasks":[{"id":"d1","type":"dream","status":"running","description":"dreaming"},`, 1), `},]`, `}]`, 1)
	}
	list := func(tasks string) string {
		return `{"type":"system","subtype":"background_tasks_changed","tasks":[` + tasks + `]}`
	}
	synctest.Test(t, func(t *testing.T) {
		b := newClaudeBox(t)
		b.say(list(dream))
		b.rests()
		e := &bubbleEngine{answers: []engineAnswer{told(claudeHoldOn)}}
		start := time.Now()
		if out := b.fire(t.Context(), (&stopRig{}).ask(e), input()); out != "" || time.Since(start) != 0 || len(e.all()) != 0 {
			t.Errorf("alone: answered %q after %v with %d reports, want nothing at once, nobody asked", out,
				time.Since(start), len(e.all()))
		}
	})
	synctest.Test(t, func(t *testing.T) {
		b := newClaudeBox(t)
		shell := `{"task_id":"` + claudeShell + `","task_type":"local_bash","description":"the build"}`
		b.say(list(dream + "," + shell))
		b.rests()
		time.AfterFunc(10*time.Second, func() { b.say(list(shell)) })
		time.AfterFunc(30*time.Second, func() { b.say(list("")) })
		e := &bubbleEngine{answers: []engineAnswer{told(`{"do":"hold","wait_seconds":2}`)}}
		start := time.Now()
		b.fire(t.Context(), (&stopRig{}).ask(e), input("shell"))
		if took := time.Since(start); took < 30*time.Second || took > 32*time.Second {
			t.Errorf("beside a shell: the hook left after %v, want at the shell's end at 30 s", took)
		}
		for _, try := range e.all() {
			if !reflect.DeepEqual(try.report.Work, claudeBoth[1:]) {
				t.Errorf("reported %+v, want the shell alone", try.report.Work)
			}
		}
	})
}

// A NOTE BESIDE A JOB'S END IS HANDED OVER, never left behind: the hook leaves
// for the end, and takes what waits as its last step.
//
// Mutation: a hook let go that takes nothing.
func TestANoteBesideAJobsEndIsHandedToClaude(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b := newClaudeBox(t)
		write(t, b.f.config, heldTake)
		b.works("shell")
		b.rests()
		notes := newBubbleNotes()
		notes.refused = true // the watch finds nothing: the last step alone does
		time.AfterFunc(20*time.Second, func() {
			notes.mu.Lock()
			notes.waiting = "Use the release branch."
			notes.mu.Unlock()
			b.works()
		})
		rig := &stopRig{}
		out := b.fire(t.Context(), notes.on(rig.ask(&bubbleEngine{answers: []engineAnswer{told(claudeHoldOn)}})),
			claudeStopInputOf("shell"))
		if !strings.Contains(out, "Use the release branch.") || len(rig.beats) != 1 {
			t.Errorf("the hook answered %q with beats %v, want the note and its turn's beat", out, rig.beats)
		}
	})
}

// THE RUN'S END IS MARKED ONLY WHERE A SUB-AGENT STILL RUNS, and the hook then
// waits to be ended with its harness; with shells alone it leaves at once, no
// mark, and the run's script ends the harness by its own rule.
//
// Mutations: shells alone marked; a sub-agent's end unmarked; a marked hook that
// leaves at once.
func TestTheEndOfAClaudeRunIsMarkedForItsSubAgentsAlone(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		work []string
		mark string
	}{"a sub-agent": {[]string{"sub", "shell"}, "-\nchosen\n"}, "shells alone": {[]string{"shell"}, ""}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				b := newClaudeBox(t)
				b.works(c.work...)
				b.rests()
				start := time.Now()
				out := b.fire(t.Context(), (&stopRig{}).ask(&bubbleEngine{answers: []engineAnswer{told(claudeOver)}}),
					claudeStopInputOf(c.work...))
				raw, _ := os.ReadFile(b.f.ended)
				waited := time.Since(start) >= claudeEndWait
				if out != "" || string(raw) != c.mark || waited != (c.mark != "") {
					t.Errorf("answered %q, marked %q, waited for its end %v; want nothing, %q and %v", out, raw, waited,
						c.mark, c.mark != "")
				}
			})
		})
	}
}

// AN ORDINARY RUN'S FINISH WAITS FOR NOBODY: with nothing running and nothing
// ever held the hook leaves at once, though another hook of the Stop runs on, and
// asks nothing. A run held before asks again, its other hooks first.
//
// Mutations: the wait for the others before the look at what runs; an ask with
// nothing held; a run held before not asked again.
func TestAnOrdinaryClaudeRunsFinishWaitsForNobody(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b := newClaudeBox(t)
		b.rests("async")
		e := &bubbleEngine{answers: []engineAnswer{told(claudeOver)}}
		rig := &stopRig{}
		start := time.Now()
		if out := b.fire(t.Context(), rig.ask(e), claudeStopInputOf()); out != "" || time.Since(start) != 0 ||
			len(e.all()) != 0 || len(rig.beats) != 0 {
			t.Errorf("answered %q after %v, %d reports and beats %v; want nothing at once, nobody asked", out,
				time.Since(start), len(e.all()), rig.beats)
		}
		write(t, b.f.tries, "100 - 200 100 0\n")
		b.rests()
		b.fire(t.Context(), rig.ask(e), claudeStopInputOf())
		if len(e.all()) != 1 {
			t.Errorf("a run held before reported %d times with nothing running, want once", len(e.all()))
		}
	})
}

// THE STOP'S OTHER HOOKS ANSWER FIRST. One that hands its agent anything makes it
// a turn: the hook asks nothing, leaves within a second and beats the turn. One
// that hands nothing lets the hook ask, the run said to be working meanwhile. One
// that never answers is waited for ten minutes, and its late answer lets the
// harness go on.
//
// Mutations: no wait for the others; a block, a status of 2 or a context not
// read; `continue: false` followed by a beat; no bound on the wait; a late answer
// not read.
func TestTheStopsOtherHooksAnswerFirst(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		out     string
		exit    int
		reports int
		beats   int
	}{
		"a block":          {`{"decision":"block","reason":"lint"}`, 0, 0, 2},
		"a status of 2":    {"", 2, 0, 2},
		"a context":        {`{"hookSpecificOutput":{"hookEventName":"Stop","additionalContext":"x"}}`, 0, 0, 2},
		"an end":           {`{"continue":false}`, 0, 0, 1},
		"nothing":          {"", 0, 1, 1},
		"words, no answer": {"lint passed", 0, 1, 1},
		"another failure":  {"", 1, 1, 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				b := newClaudeBox(t)
				b.works("shell")
				b.rests("lint")
				time.AfterFunc(30*time.Second, func() { b.answers("lint", c.out, "", c.exit) })
				e, rig := &bubbleEngine{answers: []engineAnswer{told(claudeOver)}}, &stopRig{}
				start := time.Now()
				out := b.fire(t.Context(), rig.ask(e), claudeStopInputOf("shell"))
				if took := time.Since(start); out != "" || took < 30*time.Second || took > 32*time.Second {
					t.Errorf("answered %q after %v, want nothing once the other hook answered at 30 s", out, took)
				}
				if len(e.all()) != c.reports || len(rig.beats) != c.beats {
					t.Errorf("%d reports and %d beats, want %d and %d", len(e.all()), len(rig.beats), c.reports, c.beats)
				}
			})
		})
	}
	t.Run("one that runs on", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			b := newClaudeBox(t)
			b.works("shell")
			b.rests("async")
			time.AfterFunc(19*time.Minute, func() { b.answers("async", `{"decision":"block","reason":"late"}`, "", 0) })
			e, rig := &bubbleEngine{answers: []engineAnswer{told(claudeHoldOn)}}, &stopRig{}
			start := time.Now()
			out := b.fire(t.Context(), rig.ask(e), claudeStopInputOf("shell"))
			if out != "" || time.Since(start) > 19*time.Minute+2*time.Second {
				t.Errorf("answered %q after %v, want nothing at the late answer", out, time.Since(start))
			}
			if tries := e.since(start); len(tries) != 2 || tries[0] < claudeOthersWait ||
				tries[0] > claudeOthersWait+time.Second {
				t.Errorf("reported at %v, want first after ten minutes", tries)
			}
		})
	})
}

// A HOOK OF SOMEBODY ELSE'S THAT ALWAYS BLOCKS ENDS THE TURN AS IT DOES TODAY:
// eight Stops in a row are left to it, and at the ninth the hook ends the turn,
// with nothing running too. The run's own hooks, the bridge's notes and this
// program's, never count, and a Stop none of the others held starts the count
// again, as a turn's result does. A `prompt` or an `agent` hook sends no events, so
// only its blocks are counted, and none of its answers is waited for.
//
// Mutations: no count; one that ends at the eighth; the run's own hooks counted; a
// count that never starts again; the block of a hook that sends no events uncounted,
// or waited for at the ninth.
func TestAHookThatAlwaysBlocksEndsTheTurn(t *testing.T) {
	t.Parallel()
	const block, theirs = `{"decision":"block","reason":"lint"}`, 8 // Claude Code's own bound
	for name, c := range map[string]struct {
		out, errs string
		between   func(b *claudeBox)
		work      []string
		silent    bool
		ends      bool
	}{
		"one with no events":      {silent: true, ends: true},
		"nothing running":         {out: block, ends: true},
		"with a job":              {out: block, work: []string{"sub"}, ends: true},
		"the run's notes":         {out: `{"hookSpecificOutput":{"additionalContext":"n"},"systemMessage":"crewlet: a note [crewlet take x]"}`},
		"the engine's own note":   {out: block, errs: "notehelper: the agent was asked about the work it left running\n"},
		"this program's":          {out: `{"hookSpecificOutput":{"additionalContext":"n"}}`, errs: "notehelper: the agent was told of its notes\n"},
		"a Stop it let go":        {out: block, between: func(b *claudeBox) { b.rests("lint"); b.answers("lint", "", "", 0) }},
		"another turn since then": {out: block, between: func(b *claudeBox) { b.say(`{"type":"result","subtype":"success"}`) }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				b := newClaudeBox(t)
				b.works(c.work...)
				ask := (&stopRig{}).ask(&bubbleEngine{answers: []engineAnswer{told(claudeOver)}})
				for stop := 1; stop <= theirs+1; stop++ {
					if stop == theirs && c.between != nil {
						c.between(b)
					}
					if c.silent {
						b.rests()
					} else {
						b.rests("lint")
						b.answers("lint", c.out, c.errs, 0)
					}
					out := b.fire(t.Context(), ask, claudeStopInputOf(c.work...))
					if c.silent {
						b.blocks() // it answers after ours
					}
					if want := c.ends && stop == theirs+1; (out == claudeEndsTurn) != want || !want && out != "" {
						t.Fatalf("Stop %d answered %q, want the turn ended %v", stop, out, want)
					}
				}
			})
		})
	}
	var answer struct {
		Continue *bool  `json:"continue"`
		Why      string `json:"stopReason"`
	}
	if json.Unmarshal([]byte(claudeEndsTurn), &answer) != nil || answer.Continue == nil || *answer.Continue ||
		answer.Why == "" {
		t.Errorf("the answer that ends a turn is %q, want continue false and why", claudeEndsTurn)
	}
}

// THE BLOCK OF A HOOK THAT SENDS NO EVENTS IS THE AGENT'S NEXT TURN: given while
// this hook holds, it lets the harness go on with nothing said, the turn beaten.
// What only looks like one, a tool's result or a sub-agent's, does not.
//
// Mutations: such a block passed over; any line that names one taken for it.
func TestABlockWithNoEventsLetsClaudeGoOn(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b := newClaudeBox(t)
		b.works("sub")
		b.rests()
		rig := &stopRig{}
		start := time.Now()
		time.AfterFunc(10*time.Second, func() {
			b.say(`{"type":"user","message":{"content":[{"type":"tool_result","content":"Stop hook feedback:\nx"}]},"parent_tool_use_id":null}`,
				`{"type":"user","message":{"content":[{"type":"text","text":"Stop hook feedback:\nx"}]},"parent_tool_use_id":"toolu_1"}`)
		})
		time.AfterFunc(20*time.Second, b.blocks)
		out := b.fire(t.Context(), rig.ask(&bubbleEngine{answers: []engineAnswer{told(claudeHoldOn)}}), claudeStopInputOf("sub"))
		if took := time.Since(start); out != "" || took < 20*time.Second || took > 22*time.Second {
			t.Errorf("the hook answered %q after %v, want nothing within a second or so of the block at 20 s", out, took)
		}
		if !reflect.DeepEqual(rig.beats, []int{0}) {
			t.Errorf("beats %v, want the turn's one", rig.beats)
		}
	})
}

// A HOOK'S OUTPUT OF ANY SIZE STANDS IN NOBODY'S WAY: a line past what a reader
// takes whole is still that hook's answer, its status read off its end, and a
// message of the agent's that long is still a request.
//
// Mutation: a line past the bound passed over.
func TestALineOfAnyLengthIsStillAnAnswer(t *testing.T) {
	t.Parallel()
	for _, exit := range []int{0, 2} {
		b := newClaudeBox(t)
		s := newClaudeStream(b.f.stream)
		s.tail.bound = 8 << 10
		b.rests("lint")
		b.answers("lint", strings.Repeat("B", 64<<10), "", exit)
		b.say(`{"type":"assistant","message":{"id":"long","content":"` + strings.Repeat("C", 64<<10) + `"},"parent_tool_use_id":null}`)
		if err := s.read(); err != nil {
			t.Fatal(err)
		}
		did, running := s.others()
		if running != 0 || did.handed != (exit == 2) || did.foreign != (exit == 2) {
			t.Errorf("status %d: %d hooks still run and they did %+v, want none, handed over only on 2", exit, running, did)
		}
		if n, err := s.made(); err != nil || n != 2 {
			t.Errorf("counted %d requests (%v), want 2", n, err)
		}
	}
}

// THE STEPS LEFT ARE THE MAIN AGENT'S REQUESTS UNDER THE CAP, a message of several
// blocks one, a sub-agent's none, over all the run's turns.
//
// Mutations: a line a request; a sub-agent's counted.
func TestAClaudeRunsStepsAreItsMainAgentsRequests(t *testing.T) {
	t.Parallel()
	b := newClaudeBox(t)
	b.say(`{"type":"assistant","message":{"id":"m1"},"parent_tool_use_id":null}`,
		`{"type":"assistant","message":{"id":"m1"},"parent_tool_use_id":null}`,
		`{"type":"assistant","message":{"id":"s1"},"parent_tool_use_id":"toolu_1"}`,
		`{"type":"result","subtype":"success"}`,
		`{"type":"assistant","message":{"id":"m2"},"parent_tool_use_id":null}`)
	if n, err := newClaudeStream(b.f.stream).made(); err != nil || n != 2 {
		t.Errorf("counted %d (%v), want 2", n, err)
	}
}

// A HELD RUN'S NOTE IS HANDED TO CLAUDE AS THE BRIDGE WROTE IT, its take named in
// the system message, which is where the run's session keeps it: nothing of it is
// cut out, and an answer with nothing in it is no note.
//
// Mutation: the take read as the other harnesses' is, whose token is a field of
// its own.
func TestAClaudeTakeStaysWhole(t *testing.T) {
	t.Parallel()
	const wrote = `{"hookSpecificOutput":{"hookEventName":"Stop","additionalContext":"n"},"systemMessage":"crewlet: a note [crewlet take x]"}`
	for _, text := range []string{wrote, ""} {
		var mu sync.Mutex
		var asked []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var call struct {
				ID     int    `json:"id"`
				Method string `json:"method"`
				Params struct {
					Arguments map[string]string `json:"arguments"`
				} `json:"params"`
			}
			_ = json.NewDecoder(r.Body).Decode(&call)
			w.Header().Set("Content-Type", "application/json")
			result := map[string]any{}
			if call.Method == "tools/call" {
				mu.Lock()
				asked = append(asked, call.Params.Arguments["event"])
				mu.Unlock()
				result["content"] = []any{map[string]string{"type": "text", "text": text}}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": call.ID, "result": result})
		}))
		answer, token, err := claudeTake(t.Context(), takeConfig{Endpoint: srv.URL, Tool: "steer_take"}, boundaryFinish)
		srv.Close()
		if err != nil || answer != text || (token != "") != (text != "") || !reflect.DeepEqual(asked, []string{"Stop"}) {
			t.Errorf("took %q with %q (%v) at %v, want %q whole at the finish", answer, token, err, asked, text)
		}
	}
}
