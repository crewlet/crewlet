package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"
)

// WHAT A CONVERSATION HAS RUNNING IS TOLD APART BY THE CALL THAT STARTED IT: a command its
// agent waits for, one it called a daemon, a one-time timer and a cron, off each release's
// own record, each job named by when and what. Words alone would take a command for a job
// that prints what one is described by.
//
// Mutations, each red: tell them by their words; take a daemon for a command; pair a step
// with the call before its own.
func TestWhatRunsIsToldApartByItsCall(t *testing.T) {
	t.Parallel()
	for name, want := range map[string][]agyTask{
		"rest": {{id: "/task-2", step: 2, kind: agyCommand, name: "echo BEGUN; sleep 231"},
			{id: "/task-3", step: 3, kind: agyTimer, name: "in 5m0s (once): LATER, please"},
			{id: "/task-4", step: 4, kind: agyCron, name: "0 * * * * (recurring): EVERY hour"}},
		"daemon": {{id: "/task-2", step: 2, kind: agyCommand, daemon: true, name: "echo UP; sleep 217"}},
		"forms":  nil,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			eachAgyRun(t, name, func(t *testing.T, r agyRun) {
				conv := newAgyConversation(r.kept, 0)
				if err := conv.read(); err != nil {
					t.Fatal(err)
				}
				var running []agyTask
				for _, task := range conv.running() {
					task.id, task.of = strings.TrimPrefix(task.id, r.main), nil
					running = append(running, task)
				}
				if !reflect.DeepEqual(running, want) {
					t.Errorf("the conversation has %+v running, want %+v", running, want)
				}
			})
		})
	}
}

// agyLines is steps as a transcript has them, one a line.
func agyLines(t *testing.T, steps ...map[string]any) string {
	t.Helper()
	var lines strings.Builder
	for _, step := range steps {
		raw, err := json.Marshal(step)
		if err != nil {
			t.Fatal(err)
		}
		lines.Write(append(raw, '\n'))
	}
	return lines.String()
}

// agyLeaves is the transcript of the conversation id, whose agent left what the call of tool
// with args started running in the background, its task 2.
func agyLeaves(t *testing.T, id, tool string, args map[string]any) string {
	t.Helper()
	return agyLines(t, map[string]any{"step_index": 1, "source": "MODEL", "type": agyReplied, "status": agyWhole,
		"tool_calls": []any{map[string]any{"name": tool, "args": args}}},
		map[string]any{"step_index": 2, "source": "MODEL", "type": agyStepped, "status": agyRunning,
			"content": "Tool is running as a background task with task id: " + id + "/task-2\nTask Description: make"})
}

// agyHanded is the step at index that hands an agent a message of sender's, saying content.
func agyHanded(index int, sender, content string) map[string]any {
	return map[string]any{"step_index": index, "source": "SYSTEM", "type": "SYSTEM_MESSAGE", "status": agyWhole,
		"content": "<SYSTEM_MESSAGE>\n[Message] timestamp=2026-12-28T19:26:07Z sender=" + sender +
			" priority=MESSAGE_PRIORITY_HIGH content=" + content + "\n</SYSTEM_MESSAGE>"}
}

// A JOB IS KILLED BY THE CALL THAT KILLS ONE ALONE, never by a command that prints what agy
// answers such a call.
//
// Mutation: go by the answer's words, whatever was called.
func TestAJobIsKilledByItsKillAlone(t *testing.T) {
	t.Parallel()
	job := agyCommandNo("2")
	for tool, runs := range map[string]int{agyManageTool: 0, "run_command": 1} {
		t.Run(tool, func(t *testing.T) {
			t.Parallel()
			calls := func(step int, tool string, args map[string]any) map[string]any {
				return map[string]any{"step_index": step, "source": "MODEL", "type": agyReplied, "status": agyWhole,
					"tool_calls": []any{map[string]any{"name": tool, "args": args}}}
			}
			answers := func(step int, status, content string) map[string]any {
				return map[string]any{"step_index": step, "source": "MODEL", "type": agyStepped, "status": status, "content": content}
			}
			b := newAgyBox(t)
			write(t, b.kept.transcript(), agyLines(t,
				calls(1, agyScheduleTool, map[string]any{"CronExpression": "0 * * * *", "Prompt": "LATER"}),
				answers(2, agyRunning, "Tool is running as a background task with task id: "+job+"\nTask Description: LATER"),
				calls(3, tool, nil), answers(4, agyWhole, `Task "`+job+`" cancelled.`)))
			conv := newAgyConversation(b.kept, 0)
			if err := conv.read(); err != nil {
				t.Fatal(err)
			}
			if running := conv.running(); len(running) != runs {
				t.Errorf("once %s answered so, %+v runs, want %d", tool, running, runs)
			}
		})
	}
}

// WHAT RUNS IS WHAT AGY ITSELF LISTS: at each of the lists its agent asked for in a run
// whose tasks end in every way there is, on each release, the reader has the very tasks agy
// names. A job is over as its agent kills it, a one-time timer with its message or one of
// whom it names, and a cron as agy says it sent its last; a command is as its agent is told.
//
// Mutations, each red: a killed job runs on; a timer ends with its own message alone, or
// with one that opens no turn; a cron ends with any message, or with none.
func TestWhatRunsIsWhatAgyItselfLists(t *testing.T) {
	t.Parallel()
	eachAgyRun(t, "jobs", func(t *testing.T, r agyRun) {
		whole, err := os.ReadFile(r.kept.transcript())
		if err != nil {
			t.Fatal(err)
		}
		lists, read := 0, 0
		for line := range strings.Lines(string(whole)) {
			read += len(line)
			listed, isList := agyListed(t, line)
			if !isList {
				continue
			}
			lists++
			write(t, r.kept.transcript(), string(whole[:read]))
			conv := newAgyConversation(r.kept, 0)
			if err := conv.read(); err != nil {
				t.Fatal(err)
			}
			var running []string
			for _, task := range conv.running() {
				running = append(running, task.id)
			}
			if !reflect.DeepEqual(running, listed) {
				t.Errorf("at list %d the conversation has %v running, want agy's %v", lists, running, listed)
			}
		}
		if lists != 7 {
			t.Errorf("the run's agent asked for %d lists, want 7", lists)
		}
	})
}

// agyListed is the ids of the tasks that agy, in the step line, tells its agent run, false
// for a step that is no such list.
func agyListed(t *testing.T, line string) (ids []string, isList bool) {
	t.Helper()
	var s agyLine
	if err := json.Unmarshal([]byte(line), &s); err != nil {
		t.Fatal(err)
	}
	_, list, isList := strings.Cut(s.Content, " background task(s) currently running:\n")
	if !isList {
		return nil, false
	}
	var tasks []struct {
		ID string `json:"taskId"`
	}
	if err := json.Unmarshal([]byte(list), &tasks); err != nil {
		t.Fatalf("agy's list %q could not be read: %v", list, err)
	}
	for _, task := range tasks {
		ids = append(ids, task.ID)
	}
	return ids, true
}

// A ONE-TIME TIMER ENDS WITH A MESSAGE OF WHOM IT NAMES, that opens a turn: anyone's, or
// one sender's, a sub-agent's own and never what agy says of it. One that names nobody
// ends with its own alone.
//
// Mutations, each red: each condition of [agyTask.endedBy] dropped; go by whose word it is.
func TestATimerEndsWithAMessageOfWhomItNames(t *testing.T) {
	t.Parallel()
	const low = "MESSAGE_PRIORITY_LOW"
	idled := agyMessage{Sender: "system", Priority: agyOpensTurn, Content: "Subagent " + agySub + " has gone idle."}
	for name, tc := range map[string]struct {
		until string
		m     agyMessage
		over  bool
	}{
		"its own":                              {until: "never", m: agyMessage{Sender: agyCommandNo("2"), Priority: agyOpensTurn}, over: true},
		"anyone's":                             {until: agyAnyone, m: idled, over: true},
		"anyone's, of no turn":                 {until: agyAnyone, m: agyMessage{Sender: agySub, Priority: low}},
		"a sub-agent's":                        {until: agySub, m: agyMessage{Sender: agySub, Priority: agyOpensTurn}, over: true},
		"a sub-agent's, of no turn":            {until: agySub, m: agyMessage{Sender: agySub, Priority: low}},
		"a sub-agent's, agy speaking of it":    {until: agySub, m: idled},
		"a sub-agent's, another speaking":      {until: agySub, m: agyMessage{Sender: agyCommandNo("3"), Priority: agyOpensTurn}},
		"nobody's, another speaking":           {until: "never", m: idled},
		"nobody named, a message of no sender": {m: agyMessage{Priority: agyOpensTurn}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			timer := agyTask{id: agyCommandNo("2"), kind: agyTimer, until: tc.until}
			if result, over := timer.endedBy(tc.m); over != tc.over || result != "" {
				t.Errorf("the timer is over: %v, saying %q, want %v with nothing said", over, result, tc.over)
			}
		})
	}
}

// A BACKGROUND TASK ENDS AS ITS AGENT IS TOLD, one that was killed too, its agent's own kill
// among them, with what it came to by the message's own words and never the log it names
// after them.
//
// Mutations, each red: leave a killed one running, or end it as its kill is answered; keep
// the log's line.
func TestATasksEndIsWhatItsAgentIsTold(t *testing.T) {
	t.Parallel()
	b := newAgyBox(t)
	b.steps(t, 11)
	conv := newAgyConversation(b.kept, 0)
	ended := map[string]string{}
	conv.ended = func(task agyTask, result string) { ended[task.id] = result }
	if err := conv.read(); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		agyCommandNo("3"): "Duration: 2s\nCommand exited with code 0.\n\nCommand output:\nSHORT\r\n",
		agyCommandNo("2"): "Tool execution was canceled",
		agyCommandNo("4"): ended[agyCommandNo("4")],
	}
	if !maps.Equal(ended, want) || !strings.HasPrefix(want[agyCommandNo("4")], "Duration: 7s\nCommand exited with code 137.") {
		t.Errorf("the tasks ended with %q, want %q", ended, want)
	}
	eachAgyRun(t, "jobs", func(t *testing.T, r agyRun) {
		conv, ends := newAgyConversation(r.kept, 0), map[string]string{}
		conv.ended = func(task agyTask, result string) { ends[task.id] = result }
		if err := conv.read(); err != nil {
			t.Fatal(err)
		}
		if got, want := ends[r.main+"/task-3"], "Tool execution was canceled"; got != want {
			t.Errorf("the command its agent killed ended with %q, want agy's %q", got, want)
		}
	})
}

// A SUB-AGENT IS AT WORK UNTIL ITS PARENT HAS WORD OF ITS END: while a request of its own
// is out, or the run's cap has refused it one; at rest with a command, a job or a sub-agent
// of its own at work, never a daemon; while a message that opens its next turn waits; and,
// done, for the moment agy takes to write that word. One its parent killed is at work no
// more, one that never asks is not for ever, one no hook speaks for goes by its transcript
// and that word, and one an earlier run left is only once this run gives it something.
//
// Mutations, each red: each case's own condition dropped.
func TestASubagentIsAtWorkUntilItsParentHasWordOfIt(t *testing.T) {
	t.Parallel()
	command := func(t *testing.T, args map[string]any) string { return agyLeaves(t, agySub, "run_command", args) }
	rests := agyTurn{}
	done := agyTurn{Idle: true}
	idled := `{"sender":"system","priority":"MESSAGE_PRIORITY_HIGH","content":"Subagent ` + agySub + ` has gone idle."}`
	for name, tc := range map[string]struct {
		box   func(t *testing.T, b agyBox, sub agyKeptDir)
		works bool
	}{
		"its request out": {works: true, box: func(t *testing.T, b agyBox, _ agyKeptDir) {
			b.said(t, agySub, agyTurn{Asking: true}, time.Hour)
		}},
		"refused a request by the cap": {works: true, box: func(t *testing.T, b agyBox, _ agyKeptDir) {
			b.said(t, agySub, agyTurn{Refused: true}, time.Hour)
		}},
		"started a moment ago": {works: true, box: func(*testing.T, agyBox, agyKeptDir) {}},
		"started long ago, and it never asked": {box: func(t *testing.T, b agyBox, _ agyKeptDir) {
			b.starts(t, b.kept, agySub, "Probe", 1, 2*agyBegins)
		}},
		"started long ago, no hook firing": {works: true, box: func(t *testing.T, b agyBox, sub agyKeptDir) {
			b.starts(t, b.kept, agySub, "Probe", 1, 2*agyBegins)
			write(t, sub.transcript(), command(t, map[string]any{"CommandLine": "make"}))
		}},
		"started long ago, no hook firing, its parent told": {box: func(t *testing.T, b agyBox, sub agyKeptDir) {
			b.starts(t, b.kept, agySub, "Probe", 1, 2*agyBegins)
			write(t, sub.transcript(), command(t, map[string]any{"CommandLine": "make"}))
			b.kept.waits(t, "m1", idled)
		}},
		"at rest, its command running": {works: true, box: func(t *testing.T, b agyBox, sub agyKeptDir) {
			b.said(t, agySub, rests, time.Hour)
			write(t, sub.transcript(), command(t, map[string]any{"CommandLine": "make"}))
		}},
		"at rest, its command over, its end on the way": {works: true, box: func(t *testing.T, b agyBox, sub agyKeptDir) {
			b.said(t, agySub, rests, time.Hour)
			write(t, sub.transcript(), command(t, map[string]any{"CommandLine": "make"}))
			sub.waits(t, "m1", b.message(t, "finished", agySub+"/task-2"))
		}},
		"at rest, its command killed": {box: func(t *testing.T, b agyBox, sub agyKeptDir) {
			b.said(t, agySub, rests, time.Hour)
			write(t, sub.transcript(), command(t, map[string]any{"CommandLine": "make"}))
			sub.waits(t, "m1", b.message(t, "canceled", agySub+"/task-2"))
		}},
		"at rest, a daemon running": {box: func(t *testing.T, b agyBox, sub agyKeptDir) {
			b.said(t, agySub, rests, time.Hour)
			write(t, sub.transcript(), command(t, map[string]any{"CommandLine": "make", "IsDaemon": true}))
		}},
		"at rest, a timer to come": {works: true, box: func(t *testing.T, b agyBox, sub agyKeptDir) {
			b.said(t, agySub, rests, time.Hour)
			write(t, sub.transcript(), agyLeaves(t, agySub, agyScheduleTool, map[string]any{"DurationSeconds": "600"}))
		}},
		"at rest, a cron to come": {works: true, box: func(t *testing.T, b agyBox, sub agyKeptDir) {
			b.said(t, agySub, rests, time.Hour)
			write(t, sub.transcript(), agyLeaves(t, agySub, agyScheduleTool, map[string]any{"CronExpression": "0 * * * *"}))
		}},
		"at rest, its own sub-agent asking": {works: true, box: func(t *testing.T, b agyBox, sub agyKeptDir) {
			b.said(t, agySub, rests, time.Hour)
			b.starts(t, sub, agyNestedSub, "Nested", 1, time.Hour)
			b.said(t, agyNestedSub, agyTurn{Asking: true}, time.Hour)
		}},
		"at rest, its own sub-agent done": {box: func(t *testing.T, b agyBox, sub agyKeptDir) {
			b.said(t, agySub, rests, time.Hour)
			b.starts(t, sub, agyNestedSub, "Nested", 1, time.Hour)
			b.said(t, agyNestedSub, done, time.Hour)
		}},
		"done, its parent not told yet": {works: true, box: func(t *testing.T, b agyBox, _ agyKeptDir) { b.said(t, agySub, done, 0) }},
		"done, its parent told": {box: func(t *testing.T, b agyBox, _ agyKeptDir) {
			b.said(t, agySub, done, time.Second)
			b.kept.waits(t, "m1", idled)
		}},
		"done, its parent told by itself": {box: func(t *testing.T, b agyBox, _ agyKeptDir) {
			b.said(t, agySub, done, time.Second)
			b.kept.waits(t, "m1", `{"sender":"`+agySub+`","priority":"MESSAGE_PRIORITY_HIGH","content":"Here it is."}`)
		}},
		"done, another's end told": {works: true, box: func(t *testing.T, b agyBox, _ agyKeptDir) {
			b.said(t, agySub, done, time.Second)
			b.kept.waits(t, "m1", strings.ReplaceAll(idled, agySub, agyNestedSub))
		}},
		"done long ago, its parent never told": {box: func(t *testing.T, b agyBox, _ agyKeptDir) {
			b.said(t, agySub, done, 2*agyTells)
		}},
		"done, and given more to do": {works: true, box: func(t *testing.T, b agyBox, sub agyKeptDir) {
			b.said(t, agySub, done, time.Hour)
			sub.waits(t, "m1", `{"sender":"`+agyMain+`","priority":"MESSAGE_PRIORITY_HIGH","content":"And this."}`)
		}},
		"killed, its request out": {box: func(t *testing.T, b agyBox, _ agyKeptDir) {
			b.said(t, agySub, agyTurn{Asking: true}, 0)
			b.kills(t, b.kept, agySub)
		}},
		"an earlier run's": {box: func(t *testing.T, b agyBox, sub agyKeptDir) {
			write(t, sub.transcript(), "")
			b.launches(t)
			b.starts(t, b.kept, agySub, "Probe", 1, 0)
		}},
		"an earlier run's, asking again": {works: true, box: func(t *testing.T, b agyBox, sub agyKeptDir) {
			write(t, sub.transcript(), "")
			b.launches(t)
			b.said(t, agySub, agyTurn{Asking: true}, time.Hour)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newAgyBox(t)
			b.starts(t, b.kept, agySub, "Probe", 1, 0)
			tc.box(t, b, agyKept(b.f.dir, agySub))
			brain, err := openAgyBrain(b.f.dir, b.state)
			if err != nil {
				t.Fatal(err)
			}
			children, err := b.kept.children()
			if err != nil || len(children) != 1 {
				t.Fatalf("the main agent has %+v (%v), want its one sub-agent", children, err)
			}
			if works, err := brain.works(children[0]); err != nil || works != tc.works {
				t.Errorf("it is at work: %v (%v), want %v", works, err, tc.works)
			}
		})
	}
}

// A REQUEST IS ANSWERED BY A WHOLE REPLY ALONE, at the step its hook named or past it: a
// reply that broke off is asked for again with no hook fired, and a conversation whose
// every call is answered may be asking for a summary, which fires none either (both
// measured on 1.5.30).
//
// Mutations, each red: take a reply before the request's for its answer; a broken one for
// a whole; a reply that calls, every call answered, for the end of what is asked.
func TestOnlyAWholeReplyAnswersARequest(t *testing.T) {
	t.Parallel()
	reply := func(index int, status string, calls ...string) map[string]any {
		made := []any{}
		for _, name := range calls {
			made = append(made, map[string]any{"name": name, "args": map[string]any{}})
		}
		return map[string]any{"step_index": index, "source": "MODEL", "type": agyReplied, "status": status, "tool_calls": made}
	}
	step := func(index int) map[string]any {
		return map[string]any{"step_index": index, "source": "MODEL", "type": agyStepped, "status": agyWhole}
	}
	asks := agyTurn{Asking: true, From: 5}
	for name, tc := range map[string]struct {
		turn  agyTurn
		steps []map[string]any
		waits bool
	}{
		"nothing since it asked":          {turn: asks, steps: []map[string]any{reply(3, agyWhole)}, waits: true},
		"its reply, that calls nothing":   {turn: asks, steps: []map[string]any{reply(5, agyWhole)}},
		"its reply past the step named":   {turn: asks, steps: []map[string]any{agyHanded(5, "system", "x"), reply(6, agyWhole)}},
		"its reply broken off":            {turn: asks, steps: []map[string]any{reply(5, agyFailed)}, waits: true},
		"its reply, a call under way":     {turn: asks, steps: []map[string]any{reply(5, agyWhole, "run_command", "read_file"), step(6)}},
		"its reply, each call answered":   {turn: asks, steps: []map[string]any{reply(5, agyWhole, "run_command"), step(6)}, waits: true},
		"at rest":                         {steps: []map[string]any{reply(3, agyWhole)}},
		"before the conversation began":   {turn: agyTurn{Asking: true}, waits: true},
		"its first reply, at step nought": {turn: agyTurn{Asking: true}, steps: []map[string]any{reply(0, agyWhole)}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newAgyBox(t)
			write(t, b.kept.transcript(), agyLines(t, tc.steps...))
			conv := newAgyConversation(b.kept, 0)
			if err := conv.read(); err != nil {
				t.Fatal(err)
			}
			if got := conv.unanswered(tc.turn); got != tc.waits {
				t.Errorf("the request waits for its answer: %v, want %v", got, tc.waits)
			}
		})
	}
}

// EACH REQUEST A HOOK SAW SENT IS A REPLY OF ITS CONVERSATION'S, or one it still waited for
// as agy was interrupted: replayed on what each release recorded of a run, its hooks count
// as many as its conversations hold, its sub-agents' among them.
//
// Mutations: count the main agent's alone; take a held request for one sent.
func TestARunsHooksCountEachRequestOnce(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"forms", "rest", "restsubs", "turn", "daemon"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			eachAgyRun(t, name, func(t *testing.T, r agyRun) {
				r.replays(t)
				brain, err := openAgyBrain(r.f.dir, r.state)
				if err != nil {
					t.Fatal(err)
				}
				replied, waiting := 0, 0
				ids := []string{r.main}
				children, err := r.kept.children()
				if err != nil {
					t.Fatal(err)
				}
				for _, c := range children {
					ids = append(ids, c.id)
				}
				for _, id := range ids {
					conv := brain.conversation(id)
					conv.each = func(s agyLine, _ *agyCall) {
						if s.Type == agyReplied {
							replied++
						}
					}
					said, _, err := r.state.said(id)
					if err = cmp.Or(err, conv.read()); err != nil {
						t.Fatal(err)
					}
					if conv.unanswered(said) {
						waiting++
					}
				}
				if made, err := r.state.made(); err != nil || made != replied+waiting {
					t.Errorf("the hooks count %d requests (%v), want the %d replies and the %d still out", made, err, replied, waiting)
				}
			})
		})
	}
}

// linked puts what stands at path away, and a link to it there.
func linked(t *testing.T, path string) (away string) {
	t.Helper()
	away = filepath.Join(t.TempDir(), "away")
	if err := errors.Join(os.Rename(path, away), os.Symlink(away, path)); err != nil {
		t.Fatal(err)
	}
	return away
}

// piped puts a pipe nobody writes to at path.
func piped(t *testing.T, path string) {
	t.Helper()
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
}

// ONLY A PLAIN FILE IS READ AS A TRANSCRIPT, AND BY NO LINK BELOW agy's OWN DIRECTORY: a
// pipe a command put in its place would hold the hook, and so the agent, until it was written
// to, and what a link leads to may be another run's. One not there yet has no steps, and
// agy's directory itself may be a person's link. WHAT NONE COULD MEASURE AS THE RUN BEGAN IS
// NO MORE READ ONCE IT CAN BE: an earlier run's requests would be counted as this one's.
//
// Mutations, each red: open whatever stands there (blocks); follow a link in the
// transcript's place, or above it; refuse agy's directory by one; take a length nobody could
// tell for none.
func TestOnlyAPlainTranscriptIsRead(t *testing.T) {
	t.Parallel()
	gone := func(t *testing.T, path string) {
		if err := os.RemoveAll(path); err != nil {
			t.Fatal(err)
		}
	}
	dir := func(t *testing.T, path string) {
		gone(t, path)
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for name, tc := range map[string]struct {
		box   func(t *testing.T, b agyBox)
		steps int
		want  error
	}{
		"as agy leaves it":           {box: func(*testing.T, agyBox) {}, steps: 7},
		"not begun":                  {box: func(t *testing.T, b agyBox) { gone(t, b.kept.transcript()) }},
		"a directory":                {box: func(t *testing.T, b agyBox) { dir(t, b.kept.transcript()) }, want: errNotRegular},
		"a pipe":                     {box: func(t *testing.T, b agyBox) { piped(t, b.kept.transcript()) }, want: errNotRegular},
		"a link":                     {box: func(t *testing.T, b agyBox) { linked(t, b.kept.transcript()) }, want: errAgyLinked},
		"its directory a link":       {box: func(t *testing.T, b agyBox) { linked(t, filepath.Dir(b.kept.transcript())) }, want: errAgyLinked},
		"its conversation's a link":  {box: func(t *testing.T, b agyBox) { linked(t, filepath.Dir(string(b.kept))) }, want: errAgyLinked},
		"agy's own directory a link": {box: func(t *testing.T, b agyBox) { linked(t, b.f.dir) }, steps: 7},
		"a link that leads nowhere":  {box: func(t *testing.T, b agyBox) { gone(t, linked(t, string(b.kept))) }, want: errAgyLinked},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newAgyBox(t)
			tc.box(t, b)
			steps := 0
			conv := newAgyConversation(b.kept, 0)
			conv.each = func(agyLine, *agyCall) { steps++ }
			if err := conv.read(); !errors.Is(err, tc.want) || tc.want == nil && err != nil || steps != tc.steps {
				t.Errorf("%d steps are read (%v), want %d (%v)", steps, err, tc.steps, tc.want)
			}
			// A run begun on it reads what is written from then on, or nothing.
			b.launches(t)
			if tc.want != nil {
				gone(t, filepath.Dir(string(b.kept)))
				b.steps(t, 7)
			}
			brain, err := openAgyBrain(b.f.dir, b.state)
			if err != nil {
				t.Fatal(err)
			}
			later := brain.conversation(agyMain)
			later.each = func(agyLine, *agyCall) { t.Error("a step an earlier run wrote is read as this one's") }
			if err := later.read(); (tc.want != nil) != errors.Is(err, errAgyUnmeasured) || tc.want == nil && err != nil {
				t.Errorf("the run begun on it reads it as %v, want it unread: %v", err, tc.want != nil)
			}
		})
	}
}

// A PIPE AMONG THE FILES agy KEEPS HOLDS NOBODY: a hook that waited on one would hold its
// agent, and the run's script its end.
//
// Mutation, red as it blocks: open whatever stands there.
func TestAPipeAmongAgysFilesIsPassedOver(t *testing.T) {
	t.Parallel()
	b := newAgyBox(t)
	b.starts(t, b.kept, agySub, "Probe", 1, 0)
	piped(t, filepath.Join(string(b.kept), "subagents", agySub+".json"))
	if children, err := b.kept.children(); err != nil || len(children) != 1 || children[0].id != agySub {
		t.Errorf("the sub-agents are %+v (%v), want %s by its id", children, err, agySub)
	}
	b.kept.waits(t, "m1", "{}")
	piped(t, filepath.Join(b.kept.messages(), "m1.json"))
	if waiting, err := b.kept.waiting(); err != nil || len(waiting) != 0 {
		t.Errorf("the messages that wait are %+v (%v), want none", waiting, err)
	}
	piped(t, b.kept.transcript())
	if failed := (agyRest{Ended: agyHookEnded, Transcript: b.kept.transcript()}).failed(); failed != "" {
		t.Errorf("the turn failed on %q, want nothing told of it", failed)
	}
}
