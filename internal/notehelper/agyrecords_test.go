package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// agyWritten is one line of what a run's records write, its step read as agy's own is.
type agyWritten struct {
	Event  string       `json:"event"`
	Type   string       `json:"type"`
	Step   *agyStreamed `json:"step_update"`
	Agents []agyUnheard `json:"agents"`
	Result *struct {
		Usage agyStreamedUsage `json:"usage"`
	} `json:"result"`
	Stopped bool `json:"stopped"`
	agyLeft
}

// readWritten reads lines.
func readWritten(t *testing.T, lines string) (out []agyWritten) {
	t.Helper()
	for line := range strings.Lines(lines) {
		var w agyWritten
		if err := json.Unmarshal([]byte(line), &w); err != nil {
			t.Fatalf("%q is no line of a stream: %v", line, err)
		}
		out = append(out, w)
	}
	return out
}

// records is what b's run has its records write beside the stream.
func (b agyBox) records(t *testing.T, stream string) string {
	t.Helper()
	f := b.f
	if f.stream == "" {
		f.stream = b.f.dir + "-stream.jsonl"
	}
	write(t, f.stream, stream)
	var out, errs bytes.Buffer
	if code := runAgyRecords(t.Context(), f, strings.NewReader(""), &out, &errs, os.Getenv); code != exitDone || errs.Len() > 0 {
		t.Fatalf("writing the records exited %d and said %q", code, errs.String())
	}
	return out.String()
}

// stream is what r's agy streamed.
func (r agyRun) stream(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(r.f.stream)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// stepsOf is the last state of each step of the conversation id in lines under event, by
// its index, an answer's words without the line's end agy's stream puts after them.
func stepsOf(lines []agyWritten, event, id string) map[int]agyStreamed {
	steps := map[int]agyStreamed{}
	for _, w := range lines {
		if w.Event == event && w.Step != nil && w.Step.Conversation == id {
			step := *w.Step
			step.Text = strings.TrimSuffix(step.Text, "\n")
			steps[step.Index] = step
		}
	}
	return steps
}

// agyUntold is what agy's stream prints of a step its agent is told otherwise of: a job,
// whose end it is told nothing of, and a command that a signal ended, or its agent.
func agyUntold(step agyStreamed) bool {
	return step.Tool == agyScheduleTool || strings.HasPrefix(step.Info.Output, "Command was terminated by signal or canceled.")
}

// THE RECORDS SAY OF A STEP WHAT THE STREAM DOES, on each release: with its stream cut
// anywhere, as a command left running cuts it, the steps written from the conversation are
// those agy streamed itself, in the same states, with the same words, tools, arguments,
// output, failures and usage, and none the stream already showed the end of. Of a command
// or a job its agent killed, and one a signal ended, that state is done.
//
// The stream names no tool for a call agy refused the arguments of before its start, and
// only counts the lines of a file read; the conversation has both.
//
// Mutations, each red: each field of a step left out or misread; a step the stream ended
// written again; a broken step written as done, or one that a signal ended as failed; a
// job's end, or a killed command's, left out.
func TestTheRecordsSayOfAStepWhatTheStreamDoes(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"forms", "jobs"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			eachAgyRun(t, name, sayWhatTheStreamDoes)
		})
	}
}

// sayWhatTheStreamDoes holds what r's records write to what its agy streamed, its stream
// cut at each of its lines.
func sayWhatTheStreamDoes(t *testing.T, r agyRun) {
	r.replays(t)
	whole := r.stream(t)
	lines := slices.Collect(strings.Lines(whole))
	for cut := 1; cut < len(lines); cut++ {
		shown := strings.Join(lines[:cut], "")
		states := map[int]string{}
		for i, step := range stepsOf(readWritten(t, shown), "step_update", r.main) {
			states[i] = step.State
		}
		got := stepsOf(readWritten(t, r.records(t, shown)), agyStepEvent, r.main)
		for i, want := range stepsOf(readWritten(t, whole), "step_update", r.main) {
			step, written := got[i]
			delete(got, i)
			switch {
			case states[i] == want.State, want.Type == "system_message":
				if written {
					t.Errorf("cut at line %d, step %d is written again: %+v", cut, i, step)
				}
				continue
			case !written:
				t.Errorf("cut at line %d, step %d is not written, want %+v", cut, i, want)
				continue
			}
			if want.Type == "unknown" {
				want.Type, want.Tool = "tool", "ask_question"
			}
			if step.State != want.State || step.Type != want.Type || step.Tool != want.Tool || step.Text != want.Text ||
				!reflect.DeepEqual(step.Usage, want.Usage) {
				t.Errorf("cut at line %d, step %d is written as %+v, want %+v", cut, i, step, want)
			}
			if want.Info == nil {
				continue
			}
			if want.Tool == "read_file" || agyUntold(want) {
				want.Info.Output = step.Info.Output
			}
			given := map[string]json.RawMessage{}
			for name := range want.Info.Parameters {
				given[name] = step.Info.Parameters[name]
			}
			if step.Info.Name != want.Info.Name || step.Info.Output != want.Info.Output ||
				!reflect.DeepEqual(step.Info.Error, want.Info.Error) || !maps.EqualFunc(given, want.Info.Parameters, sameJSON) {
				t.Errorf("cut at line %d, step %d's call is written as %+v, want %+v", cut, i, step.Info, want.Info)
			}
		}
		if len(got) > 0 {
			t.Errorf("cut at line %d, steps are written that agy streamed none of: %+v", cut, got)
		}
	}
}

// sameJSON reports whether a and b are one value.
func sameJSON(a, b json.RawMessage) bool {
	var x, y any
	return json.Unmarshal(a, &x) == nil && json.Unmarshal(b, &y) == nil && reflect.DeepEqual(x, y)
}

// THE STREAM AND THE RECORDS TOGETHER ARE THE MAIN AGENT'S WHOLE RUN: its last answer,
// however early the stream stopped, and each reply's usage once, which agy's own result
// sums, an interrupted run's too.
//
// Mutations, each red: write nothing past the first step still running; charge a reply
// twice.
func TestStreamAndRecordsTogetherAreTheWholeRun(t *testing.T) {
	t.Parallel()
	for name, answer := range map[string]string{"forms": "W2", "rest": "W1", "restsubs": "W1", "turn": "", "daemon": "W1", "jobs": "W5"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			eachAgyRun(t, name, func(t *testing.T, r agyRun) {
				r.replays(t)
				streamed := readWritten(t, r.stream(t))
				written := readWritten(t, r.records(t, r.stream(t)))
				var sum, stated agyStreamedUsage
				last, said := -1, ""
				for _, w := range slices.Concat(streamed, written) {
					if w.Result != nil {
						stated = w.Result.Usage
					}
					if w.Step == nil || w.Step.Conversation != r.main || w.Step.Type != "agent_response" {
						continue
					}
					sum.Input, sum.Output, sum.CacheRead =
						sum.Input+w.Step.Usage.Input, sum.Output+w.Step.Usage.Output, sum.CacheRead+w.Step.Usage.CacheRead
					if w.Step.Index > last {
						last, said = w.Step.Index, strings.TrimSpace(w.Step.Text)
					}
				}
				if sum != stated {
					t.Errorf("the main agent's replies state %+v, want agy's own sum %+v", sum, stated)
				}
				if said != answer {
					t.Errorf("its last reply says %q, want %q", said, answer)
				}
			})
		})
	}
}

// A SUB-AGENT'S REPLIES ARE COUNTED AND ITS WORDS STAY ITS OWN: each reply's usage, and
// each call by its tool's name and whether it failed, which no stream of agy's has; never
// what it was told, wrote, gave a tool or had back.
//
// Mutations: leave its steps out; write them as the main agent's.
func TestASubagentsStepsAreCountedAndNeverShown(t *testing.T) {
	t.Parallel()
	eachAgyRun(t, "turn", func(t *testing.T, r agyRun) {
		r.replays(t)
		lines := r.records(t, r.stream(t))
		for _, words := range []string{"SUBPROBE", "SUBONE"} {
			if strings.Contains(lines, words) && strings.Contains(strings.Join(ofSubagents(t, r, lines), ""), words) {
				t.Errorf("a sub-agent's words %q are in what the records write", words)
			}
		}
		children, err := r.kept.children()
		if err != nil || len(children) != 2 {
			t.Fatalf("the run has %d sub-agents (%v), want 2", len(children), err)
		}
		asked := stepsOf(readWritten(t, lines), agyStepEvent, children[0].id)
		if len(asked) == 0 {
			asked = stepsOf(readWritten(t, lines), agyStepEvent, children[1].id)
		}
		want := map[int]agyStreamed{
			1: {Index: 1, State: agyDone, Type: "agent_response", Usage: asked[1].Usage},
			2: {Index: 2, State: agyDone, Type: "tool", Tool: "run_command", Info: &agyStreamedTool{Name: "run_command"}}}
		for i, step := range asked {
			step.Conversation = ""
			asked[i] = step
		}
		if !reflect.DeepEqual(asked, want) || want[1].Usage == nil || want[1].Usage.Input == 0 {
			t.Errorf("the sub-agent that replied is written as %+v, want %+v, its reply's usage stated", asked, want)
		}
	})
}

// ofSubagents is the lines of what a run's records write that are its sub-agents' steps.
func ofSubagents(t *testing.T, r agyRun, lines string) (out []string) {
	t.Helper()
	for line := range strings.Lines(lines) {
		if w := readWritten(t, line)[0]; w.Step != nil && w.Step.Conversation != r.main {
			out = append(out, line)
		}
	}
	return out
}

// A BACKGROUND TASK'S END IS WRITTEN AS ITS STEP'S, with what it came to; its start too,
// where the stream had stopped before it.
//
// Mutations: write no end; write the start of one the stream showed; leave out what it came
// to.
func TestABackgroundTasksEndIsItsStepsEnd(t *testing.T) {
	t.Parallel()
	b := newAgyBox(t)
	b.steps(t, 11)
	step := func(index int, state string) string {
		return agyLines(t, map[string]any{"event": "step_update", "step_update": map[string]any{
			"conversation_id": agyMain, "step_index": index, "state": state, "step_type": "tool", "tool_name": "run_command"}})
	}
	lines := readWritten(t, b.records(t, agyLines(t, map[string]any{"event": "init", "conversation_id": agyMain})+
		step(1, agyDone)+step(2, agyActive)))
	states := map[int][]string{}
	for _, w := range lines {
		if w.Step != nil && w.Step.Type == "tool" {
			states[w.Step.Index] = append(states[w.Step.Index], w.Step.State)
		}
	}
	if want := (map[int][]string{2: {agyDone}, 3: {agyActive, agyDone}, 4: {agyActive, agyDone}, 5: {agyDone}}); !reflect.DeepEqual(states, want) {
		t.Errorf("the background steps are written in the states %v, want %v", states, want)
	}
	ended := stepsOf(lines, agyStepEvent, agyMain)
	if got, want := ended[3].Info.Output, "Duration: 2s\nCommand exited with code 0.\n\nCommand output:\nSHORT\r\n"; got != want {
		t.Errorf("the command that ended printed %q, want %q", got, want)
	}
	if got, want := ended[2].Info.Output, "Tool execution was canceled"; got != want {
		t.Errorf("the command that was killed came to %q, want %q", got, want)
	}
}

// AN ANSWER IS WRITTEN WHOLE AND AN ARGUMENT AS THE STREAM SHOWS ONE, each text in it cut:
// what a file was written with would otherwise be in the run's stream twice over.
//
// Mutations: cut the answer; write the arguments whole; cut none inside another.
func TestAnAnswerIsWrittenWholeAndArgumentsCut(t *testing.T) {
	t.Parallel()
	b := newAgyBox(t)
	long := strings.Repeat("é", 100_000)
	write(t, b.kept.transcript(), agyLines(t,
		map[string]any{"step_index": 1, "source": "MODEL", "type": agyReplied, "status": agyWhole, "tool_calls": []any{
			map[string]any{"name": "call_mcp_tool", "args": map[string]any{"ToolName": "note",
				"Arguments": map[string]any{"text": long, "lines": []any{long, 7}}}}}},
		map[string]any{"step_index": 2, "source": "MODEL", "type": agyStepped, "status": agyWhole, "content": "ok"},
		map[string]any{"step_index": 3, "source": "MODEL", "type": agyReplied, "status": agyWhole, "content": long}))
	steps := stepsOf(readWritten(t, b.records(t, agyLines(t, map[string]any{"event": "init", "conversation_id": agyMain}))),
		agyStepEvent, agyMain)
	if got := steps[3].Text; got != long {
		t.Errorf("the answer is written in %d bytes, want its %d", len(got), len(long))
	}
	cut := strings.Repeat("é", 512) + "…"
	want := map[string]json.RawMessage{"ToolName": json.RawMessage(`"note"`),
		"Arguments": json.RawMessage(`{"text":"` + cut + `","lines":["` + cut + `",7]}`)}
	if got := steps[2].Info.Parameters; !maps.EqualFunc(got, want, sameJSON) {
		t.Errorf("the call is written with %s, want %s", got, want)
	}
}

// AN EARLIER RUN'S STEPS ARE NOT THIS ONE'S, of a conversation it goes on with: their
// spend was charged, and their answer given.
//
// Mutation: write each conversation from its start.
func TestAnEarlierRunsStepsAreNotWritten(t *testing.T) {
	t.Parallel()
	b := newAgyBox(t)
	b.launches(t)
	raw, err := os.ReadFile(b.kept.transcript())
	if err != nil {
		t.Fatal(err)
	}
	write(t, b.kept.transcript(), string(raw)+agyLines(t,
		map[string]any{"step_index": 9, "source": "MODEL", "type": agyReplied, "status": agyWhole, "content": "ANEW"}))
	steps := stepsOf(readWritten(t, b.records(t, agyLines(t, map[string]any{"event": "init", "conversation_id": agyMain}))),
		agyStepEvent, agyMain)
	if len(steps) != 1 || steps[9].Text != "ANEW" {
		t.Errorf("the run's records write %+v, want its own step 9 alone", steps)
	}
}

// WHICH SUB-AGENTS WERE CUT is told: one at work as the run ended, and one whose end its
// main agent never read of; not one it read the end of, killed, or, of an earlier run's,
// gave nothing to do. One it gave more to do after that is unread again.
//
// Mutations, each red: each case's own condition dropped.
func TestTheRecordsNameTheSubagentsNeverHeard(t *testing.T) {
	t.Parallel()
	replied := func(index int, calls ...any) map[string]any {
		return map[string]any{"step_index": index, "source": "MODEL", "type": agyReplied, "status": agyWhole, "tool_calls": calls}
	}
	idled := agyHanded(8, "system", "Subagent "+agySub+" has gone idle. This was the subagent's most recent response: DONE")
	sends := map[string]any{"name": agySendTool, "args": map[string]any{"Recipient": agySub, "Message": "And this."}}
	done := func(t *testing.T, b agyBox) { b.said(t, agySub, agyTurn{Idle: true}, time.Hour) }
	for name, tc := range map[string]struct {
		box   func(t *testing.T, b agyBox)
		steps []map[string]any
		want  []agyUnheard
	}{
		"at work": {want: []agyUnheard{{ID: agySub, Working: true}}, box: func(t *testing.T, b agyBox) {
			b.said(t, agySub, agyTurn{Asking: true}, time.Hour)
		}},
		"refused by the cap": {want: []agyUnheard{{ID: agySub, Working: true}}, box: func(t *testing.T, b agyBox) {
			b.said(t, agySub, agyTurn{Refused: true}, time.Hour)
		}},
		"done, no word of it":               {want: []agyUnheard{{ID: agySub}}, box: done},
		"done a moment ago, no word of it":  {want: []agyUnheard{{ID: agySub}}, box: func(t *testing.T, b agyBox) { b.said(t, agySub, agyTurn{Idle: true}, 0) }},
		"done, its word handed, no reply":   {want: []agyUnheard{{ID: agySub}}, box: done, steps: []map[string]any{idled}},
		"done, its word read":               {box: done, steps: []map[string]any{idled, replied(9)}},
		"done, its own word read":           {box: done, steps: []map[string]any{agyHanded(8, agySub, "Here it is."), replied(9)}},
		"done, given more, no word of that": {want: []agyUnheard{{ID: agySub}}, box: done, steps: []map[string]any{idled, replied(9, sends)}},
		"killed": {box: func(t *testing.T, b agyBox) {
			write(t, string(b.kept)+"/subagents/"+agySub+".json", `{"state":"SUBAGENT_STATE_KILLED"}`)
		}},
		"an earlier run's": {box: func(t *testing.T, b agyBox) { b.launches(t) }},
		"an earlier run's, given more": {want: []agyUnheard{{ID: agySub}}, box: func(t *testing.T, b agyBox) {
			b.launches(t)
			done(t, b)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newAgyBox(t)
			b.starts(t, b.kept, agySub, "Probe", 1, time.Hour)
			tc.box(t, b)
			raw, err := os.ReadFile(b.kept.transcript())
			if err != nil {
				t.Fatal(err)
			}
			write(t, b.kept.transcript(), string(raw)+agyLines(t, tc.steps...))
			var got []agyUnheard
			for _, w := range readWritten(t, b.records(t, agyLines(t, map[string]any{"event": "init", "conversation_id": agyMain}))) {
				got = append(got, w.Agents...)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("the sub-agents never heard are %+v, want %+v", got, tc.want)
			}
		})
	}
}

// HOW THE RUN ENDED AND WHAT IT LEFT ARE ITS LAST LINE: as its script's stop found them, or,
// of a run agy ended by itself, a daemon its agent left; nothing of one that left nothing.
// Before it, a request no agent of the run had the answer of is said, and a conversation
// that could not be read.
//
// Mutations, each red: say no end; say agy's own end was the script's; leave out a daemon;
// say no request out, or one of a run whose every request was answered; take an unread
// conversation for one with no steps; follow a link to one, or to who the sub-agents are.
func TestTheRecordsSayHowTheRunEnded(t *testing.T) {
	t.Parallel()
	child := func(t *testing.T, r agyRun) string {
		children, err := r.kept.children()
		if err != nil || len(children) != 1 {
			t.Fatalf("the run has %d sub-agents (%v), want 1", len(children), err)
		}
		return agyKept(r.f.dir, children[0].id).transcript()
	}
	for name, tc := range map[string]struct {
		run   string
		box   func(t *testing.T, r agyRun)
		stop  bool
		marks []string // the marks, in turn
		over  bool
		left  func(id string) agyLeft
	}{
		"stopped at rest": {run: "rest", stop: true, over: true, left: func(id string) agyLeft {
			return agyLeft{Shells: []agyShell{{ID: id + "/task-2", Command: "echo BEGUN; sleep 231"}},
				Scheduled: []string{"in 5m0s (once): LATER, please", "0 * * * * (recurring): EVERY hour"}}
		}},
		"stopped with requests out": {run: "turn", stop: true, over: true, marks: []string{"crewlet.request_unanswered"},
			box: func(t *testing.T, r agyRun) {
				if err := r.state.ends(agyStop{Why: agyStopCap, Main: r.main}); err != nil {
					t.Fatal(err)
				}
			}, left: func(id string) agyLeft {
				return agyLeft{Error: agyCapWords, Shells: []agyShell{{ID: id + "/task-4", Command: "echo BEGUN; sleep 231"}}}
			}},
		"by itself, a daemon left": {run: "daemon", over: true, left: func(id string) agyLeft {
			return agyLeft{Shells: []agyShell{{ID: id + "/task-2", Command: "echo UP; sleep 217"}}}
		}},
		"by itself, nothing left": {run: "forms"},
		"a sub-agent's conversation unread": {run: "forms", marks: []string{"crewlet.record_unread"}, box: func(t *testing.T, r agyRun) {
			file := child(t, r)
			if err := errors.Join(os.Remove(file), os.Mkdir(file, 0o700)); err != nil {
				t.Fatal(err)
			}
		}},
		"a sub-agent's conversation by a link": {run: "forms", marks: []string{"crewlet.record_unread"}, box: func(t *testing.T, r agyRun) {
			linked(t, child(t, r))
		}},
		"its sub-agents by a link": {run: "forms", marks: []string{"crewlet.record_unread"}, box: func(t *testing.T, r agyRun) {
			linked(t, filepath.Join(string(r.kept), "subagents"))
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			eachAgyRun(t, tc.run, func(t *testing.T, r agyRun) {
				r.before(t)
				r.replays(t)
				if tc.box != nil {
					tc.box(t, r)
				}
				if tc.stop {
					if code, errs := r.overs(t, 1, true); code != exitDone {
						t.Fatalf("taking the run's end exited %d and said %q", code, errs)
					}
				}
				lines := readWritten(t, r.records(t, r.stream(t)))
				var marks []string
				for _, w := range lines {
					if w.Type != "" {
						marks = append(marks, w.Type)
					}
				}
				if !slices.Equal(marks, tc.marks) {
					t.Errorf("the records are marked %q, want %q", marks, tc.marks)
				}
				last := agyWritten{}
				if len(lines) > 0 {
					last = lines[len(lines)-1]
				}
				if over := last.Event == agyOverEvent; over != tc.over {
					t.Fatalf("the last line is %+v, want it to say how the run ended: %v", last, tc.over)
				}
				if !tc.over {
					return
				}
				if want := tc.left(r.main); last.Stopped != tc.stop || !reflect.DeepEqual(last.agyLeft, want) {
					t.Errorf("the run is said to have been stopped %v and left %+v, want %v and %+v", last.Stopped, last.agyLeft, tc.stop, want)
				}
			})
		})
	}
}

// A RUN THAT SHOWED NO CONVERSATION HAS NO STEPS TO WRITE, one agy failed before it began.
//
// Mutation: read a conversation of no name.
func TestARunWithNoConversationWritesNoStep(t *testing.T) {
	t.Parallel()
	b := newAgyBox(t)
	if got := b.records(t, "agy: no such model\n"); got != "" {
		t.Errorf("the records write %q, want nothing", got)
	}
}
