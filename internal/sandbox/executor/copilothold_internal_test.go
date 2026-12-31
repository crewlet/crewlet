package executor

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// copilotHeld is the extension holding a run open for a shell that runs, its
// main agent at rest, and what answers it: say writes a line of the note
// helper's to it, reports reads what it has the helper report, and poll is its
// open request of the notes route.
type copilotHeld struct {
	*copilotProbe
	route   *copilotRoute
	paths   Paths
	poll    copilotRouteCall
	say     func(line string)
	reports *bufio.Reader
}

// report is the run's next report to the engine: how many pieces of work it lists,
// and the steps it says are left, -1 for none said.
func (h *copilotHeld) report() (work, left int) {
	h.t.Helper()
	for {
		line, err := h.reports.ReadBytes('\n')
		var said struct {
			Report *struct {
				Work []json.RawMessage `json:"work"`
				Left *int              `json:"steps_left"`
			} `json:"report"`
		}
		if err != nil || json.Unmarshal(line, &said) != nil {
			h.t.Fatalf("waiting for a report, read %q (%v)", line, err)
		}
		if said.Report == nil {
			continue
		}
		if said.Report.Left == nil {
			return len(said.Report.Work), -1
		}
		return len(said.Report.Work), *said.Report.Left
	}
}

// copilotHeldShell is the shell a [copilotHeld] run's agent left running, as
// Copilot lists it.
var copilotHeldShell = map[string]any{"id": "0", "type": "shell", "status": "running", "command": "make soak",
	"startedAt": "2026-12-24T12:00:00.000Z", "executionMode": "detached"}

// holdCopilot starts a run's extension and brings it to where it holds the run.
func holdCopilot(t *testing.T, turnCap int) *copilotHeld {
	t.Helper()
	dir := t.TempDir()
	h := &copilotHeld{route: newCopilotRoute(t), paths: Paths{Home: dir}}
	if err := os.MkdirAll(h.paths.WorkDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	// THE HELPER SAYS WHAT THE CASE WRITES, AND ENDS WITH ITS INPUT, as the
	// box's does. Ended by the pipe's end alone, one that opened the pipe after
	// the case had closed it waited on it for good, and the probe's cleanup for
	// the error stream it held.
	pipe := func(name string) (string, *os.File) {
		path := filepath.Join(dir, name)
		if err := syscall.Mkfifo(path, 0o600); err != nil {
			t.Fatal(err)
		}
		f, err := os.OpenFile(path, os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = f.Close() })
		return path, f
	}
	words, say := pipe("words")
	h.say = func(line string) {
		if _, err := fmt.Fprintln(say, line); err != nil {
			t.Fatal(err)
		}
	}
	reports, reported := pipe("reports")
	if err := reported.SetReadDeadline(time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	h.reports = bufio.NewReader(reported)
	helper := filepath.Join(dir, "notehelper")
	writeHostProgram(t, helper, []byte("#!/bin/sh\ncat '"+words+"' &\ncat > '"+reports+"'\nkill $! 2> /dev/null\n"), 0o700)
	hold := copilotHoldOf("http://127.0.0.1:1/hold", h.paths)
	hold.Helper = helper
	h.copilotProbe = startCopilotProbe(t, copilotExtensionSettings{URL: h.route.url, Cap: turnCap, Hold: hold})
	h.expect("joined")
	h.expectArmed()
	h.copilotProbe.send(map[string]any{"op": "tasks", "tasks": []any{copilotHeldShell}})
	h.event("assistant.turn_start", "", nil)
	h.poll = h.route.next("GET notes", "poll as the main agent works")
	h.event("assistant.turn_end", "", nil)
	h.hook("onAgentStop", map[string]any{"stopReason": "end_turn"})
	h.route.next("GET notes", "ask as the agent stops").reply(http.StatusOK, `{"notes":[]}`)
	h.expect("register")
	h.expect("hooked")
	h.event("assistant.idle", "", nil)
	return h
}

// ends expects the run to be ended in the one order it can be: what runs
// cancelled, then the client task that holds it completed.
func (h *copilotHeld) ends() {
	h.t.Helper()
	if stopped := h.expect("cancel"); stopped.Message != "0" {
		h.t.Fatalf("cancelled %q, want the shell", stopped.Message)
	}
	h.expect("complete")
}

// marked is whether the run is marked over for its script.
func (h *copilotHeld) marked() bool {
	h.t.Helper()
	mark, err := os.ReadFile(h.paths.HoldEnded())
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		h.t.Fatal(err)
	}
	return len(mark) > 0
}

// A NOTE ON ITS WAY AS THE ENGINE ENDS THE RUN IS ANSWERED FIRST: given to the
// session and not yet in front of the agent, then being answered, it keeps the
// run open; its agent at rest again, the run ends, naming the shell it stopped.
//
// Mutation: end the run at the engine's word whatever is on its way, or once
// the note is in front of the agent; or mark no end.
func TestAHeldCopilotRunAnswersANoteOnItsWayBeforeItEnds(t *testing.T) {
	h := holdCopilot(t, 0)
	h.holdSends()
	h.poll.reply(http.StatusOK, copilotNote(1, "msg_a", "one more thing"))
	id := h.expect("send").Input["clientTurnId"]
	h.say(`{"do":"end","why":"chosen"}`)
	h.quiet(1500*time.Millisecond, "a note was being sent as the engine ended the run")
	h.copilotProbe.send(map[string]any{"op": "release-sends"})
	h.event("user.message", "", map[string]any{"clientTurnId": id, "delivery": "idle"})
	h.event("assistant.turn_start", "", nil)
	h.quiet(1500*time.Millisecond, "the agent was answering a note as the engine ended the run")
	if h.marked() {
		t.Error("a run whose agent answers a note is marked over")
	}
	h.event("assistant.idle", "", nil)
	h.ends()
	if !h.marked() {
		t.Error("the ended run is not marked over, so its script ends no Copilot that stays")
	}
	raw, err := os.ReadFile(h.paths.CopilotStopped())
	if want := `{"type":"` + copilotShellsEvent + `","shells":[{"id":"0","command":"make soak"}]}` + "\n"; err != nil || string(raw) != want {
		t.Errorf("the run says %q ended with it (%v), want %q", raw, err, want)
	}
	if _, err := os.Stat(h.paths.CopilotAsking()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the ended run still names a process that holds it (%v)", err)
	}
}

// A HELD RUN A SIGNAL ENDS IS NOT MARKED OVER: whoever signalled Copilot waits for it to
// leave, and the script's own watch, which the mark is for, would signal it once more.
//
// Mutation: mark every end.
func TestAHeldCopilotRunASignalEndsIsNotMarkedOver(t *testing.T) {
	h := holdCopilot(t, 0)
	h.event("abort", "", map[string]any{"reason": "user_initiated"})
	h.ends()
	if h.marked() {
		t.Error("a run its signal ends is marked over")
	}
}

// AN END THAT CANNOT BE MARKED IS SAID, AND ENDS THE RUN ALL THE SAME.
//
// Mutation: fail with the mark, or say nothing.
func TestAHeldCopilotRunWhoseEndCannotBeMarkedSaysSo(t *testing.T) {
	h := holdCopilot(t, 0)
	if err := os.Mkdir(h.paths.HoldEnded(), 0o700); err != nil {
		t.Fatal(err)
	}
	h.say(`{"do":"end","why":"chosen"}`)
	h.expect("cancel")
	if logged := h.expect("log"); logged.Level != "warning" || !strings.Contains(logged.Message, "this run's end could not be marked") {
		t.Errorf("logged %+v, want that the end could not be marked", logged)
	}
	h.expect("complete")
}

// A COPILOT RUN NOTHING HOLDS SAYS WHAT RUNS ON AS IT TURNS A PROMPT AWAY: its script may
// end it from there, and only Copilot knows that the shell the prompt told of has ended.
// It says so no longer once its agent goes on, which may start another; and one that is
// being ended is not kept to say it.
//
// Mutations, each red: say nothing; say it only of shells that run; leave out what runs;
// keep it through a turn; ask Copilot as the run is being ended.
func TestACopilotRunNothingHoldsSaysWhatRunsOnAsItTurnsAPromptAway(t *testing.T) {
	const ended = "<system_notification>\nShell command \"make soak\" (shellId: 0) has completed successfully.\n</system_notification>"
	over := map[string]any{"id": "0", "type": "shell", "status": "completed", "command": "make soak", "startedAt": "2026-12-24T12:00:00.000Z"}
	on := map[string]any{"id": "1", "type": "shell", "status": "running", "command": "make serve", "startedAt": "2026-12-24T12:00:01.000Z"}
	line := func(shells string) string { return `{"type":"` + copilotShellsEvent + `","shells":[` + shells + "]}\n" }
	for name, c := range map[string]struct {
		tasks []any
		want  string
	}{
		"nothing runs on": {[]any{over}, line("")},
		"another does":    {[]any{over, on}, line(`{"id":"1","command":"make serve"}`)},
	} {
		t.Run(name, func(t *testing.T) {
			paths := Paths{Home: t.TempDir()}
			if err := os.MkdirAll(paths.WorkDir(), 0o700); err != nil {
				t.Fatal(err)
			}
			ending := paths.CopilotEnding()
			p := startCopilotProbe(t, copilotExtensionSettings{Cap: 3, Ending: ending, Hold: copilotHoldOf("http://127.0.0.1:1/hold", paths)})
			p.expect("joined")
			p.expectArmed()
			p.send(map[string]any{"op": "tasks", "tasks": c.tasks})
			refused := func(reason string) {
				t.Helper()
				p.hook("onUserPromptSubmitted", map[string]any{"prompt": ended})
				if out := p.expect("hooked").Output; out["reason"] != reason {
					t.Fatalf("the prompt was answered %v, want it refused: %s", out, reason)
				}
			}
			said := func() string {
				t.Helper()
				raw, err := os.ReadFile(paths.CopilotStopped())
				if err != nil && !errors.Is(err, os.ErrNotExist) {
					t.Fatal(err)
				}
				return string(raw)
			}
			p.event("assistant.turn_start", "", nil)
			p.event("assistant.turn_start", "", nil)
			refused(copilotShortMessage)
			if got := said(); got != c.want {
				t.Errorf("the run says %q ran on, want %q", got, c.want)
			}
			p.event("assistant.turn_start", "", nil)
			p.hook("onPreToolUse", map[string]any{"toolName": "bash"})
			p.expect("hooked")
			if got := said(); got != "" {
				t.Errorf("with its agent at work again the run still says %q ran on", got)
			}
			if err := os.WriteFile(ending, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			refused(copilotEndingMessage)
			if got := said(); got != "" {
				t.Errorf("a run being ended stopped to say %q ran on", got)
			}
		})
	}
}

// A HELD RUN'S STOP IS IN ONE ORDER: at its cap what runs is cancelled, the
// client task completed, and only then the session aborted, since Copilot's
// abort never returns while a client task runs.
//
// Mutation: abort first, or before the task is completed.
func TestAHeldCopilotRunIsAbortedOnlyOnceNothingHoldsIt(t *testing.T) {
	h := holdCopilot(t, 2)
	h.event("assistant.turn_start", "", nil)
	h.event("assistant.turn_start", "", nil)
	if logged := h.expect("log"); !strings.HasPrefix(logged.Message, copilotCapMessage) {
		t.Fatalf("logged %+v, want the cap", logged)
	}
	h.ends()
	h.expect("abort")
}

// A SPENT RUN HELD OPEN TAKES NO NOTE: its agent is woken by nothing more, so a
// note sent would only be refused; it waits at the engine for the next run.
//
// Mutation: ask the route for as long as the run is held.
func TestAHeldCopilotRunWithNoRequestLeftAsksForNoNote(t *testing.T) {
	h := holdCopilot(t, 2)
	h.event("assistant.turn_start", "", nil)
	h.event("assistant.idle", "", nil)
	select {
	case <-h.poll.gone:
	case <-time.After(10 * time.Second): //fixedwait:liveness
		t.Fatal("the spent run's poll was still open after 10s")
	}
	h.route.none(1500*time.Millisecond, "the run had no request left")
	h.quiet(0, "nothing ended the held run")
}

// A HELD RUN HAS A STEP LEFT UNTIL THE LAST ITS CAP ALLOWS IS ANSWERED: with none
// left the engine ends the run over the sub-agent that made it, the request cut with
// it. ANSWERED WITH A CALL it has none, or that sub-agent goes on past the cap; and
// none once another agent asks past it. THAT IS SAID AT ONCE, ahead of whatever Copilot
// says next, here that the main agent works again, over which no step is reported.
//
// Mutations, each red: count a request from its start alone; take one for answered
// only once its turn ends; keep the main agent's, over as it rests, for unanswered;
// keep the step past the cap; leave the news to the next look at what runs.
func TestAHeldCopilotRunHasAStepLeftUntilItsLastRequestIsAnswered(t *testing.T) {
	const agent, other = "0d3ab00d-7e50-4c7e-9a52-0d1a4c1f6b7e", "5b1c8f2e-3a4d-4e6f-8a9b-7c6d5e4f3a2b"
	calls := map[string]any{"toolRequests": []any{map[string]any{"name": "bash"}}}
	for what, spends := range map[string]func(h *copilotHeld){
		"answered with a call": func(h *copilotHeld) {
			h.event("assistant.message", agent, calls)
			h.event("assistant.turn_start", "", nil)
		},
		"beside one past the cap": func(h *copilotHeld) { h.event("assistant.turn_start", other, nil) },
	} {
		h := holdCopilot(t, 3)
		h.event("assistant.turn_start", agent, nil)
		h.event("assistant.message", agent, calls)
		h.event("assistant.turn_end", agent, nil)
		h.event("assistant.turn_start", agent, nil)
		// More work listed has the run report while the last request is answered.
		h.copilotProbe.send(map[string]any{"op": "tasks", "tasks": []any{copilotHeldShell,
			map[string]any{"id": agent, "type": "agent", "status": "running", "description": "look around"}}})
		work, left := h.report()
		for work < 2 {
			work, left = h.report()
		}
		if left != 1 {
			t.Errorf("with its last allowed request being answered the run reports %d steps left, want 1", left)
		}
		spends(h)
		if _, left = h.report(); left != 0 {
			t.Errorf("with its last allowed request %s the run reports %d steps left, want none", what, left)
		}
	}
}

// THE SCRIPT ENDS NO RUN ITS EXTENSION HOLDS, AND A PID ALONE HOLDS NONE: the
// process the extension names has its start beside it, which another process
// given that pid has not. Judged by the script's own condition on a recorded
// run that is over but for a shell.
//
// Mutation: leave the hold out of the condition, or compare the pid alone.
func TestOnlyACopilotExtensionThatLivesHoldsItsRunFromTheScript(t *testing.T) {
	h := holdCopilot(t, 0)
	recorded, err := os.ReadFile(filepath.Join("testdata", "subagents", "copilot-1.0.129", "shell.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	recorded = bytes.TrimSuffix(recorded, []byte(`{"type":"`+copilotOverEvent+`"}`+"\n"))
	if err := os.WriteFile(Copilot{}.Output(h.paths).Stdout, recorded, 0o600); err != nil {
		t.Fatal(err)
	}
	over := func() bool {
		t.Helper()
		err := exec.CommandContext(t.Context(), "sh", "-c", copilotOver(h.paths)).Run()
		if exit := (*exec.ExitError)(nil); err != nil && !errors.As(err, &exit) {
			t.Fatal(err)
		}
		return err == nil
	}
	named, err := os.ReadFile(h.paths.CopilotAsking())
	if err != nil || !strings.HasPrefix(string(named), fmt.Sprint(h.cmd.Process.Pid, " ")) {
		t.Fatalf("the extension names %q (%v), want itself", named, err)
	}
	if over() {
		t.Error("a run whose extension holds it is over")
	}
	pid := strings.Fields(string(named))[0]
	for what, line := range map[string]string{"another process under its pid": pid + " 1\n", "a pid and no start": pid + "\n",
		"a process that is gone": "2147483000 1\n"} {
		if err := os.WriteFile(h.paths.CopilotAsking(), []byte(line), 0o600); err != nil {
			t.Fatal(err)
		}
		if !over() {
			t.Errorf("%s holds the run", what)
		}
	}
}

// A NOTE A HELD RUN WAS HANDED AT REST IS HELD: Copilot records its delivery as
// `idle`, which a run that is not held never sees.
//
// Mutation: take a note of a turn alone, and it is served again after the run.
func TestACopilotNoteHandedAtRestIsHeld(t *testing.T) {
	events := bytes.Replace(copilotFixture(t, "steered.events.jsonl"), []byte(`"delivery":"steering"`), []byte(`"delivery":"idle"`), 1)
	if !bytes.Contains(events, []byte(`"delivery":"idle"`)) {
		t.Fatal("the fixture steers no note")
	}
	held, err := copilotNotesHeld(t.Context(), bytes.NewReader(events), served("msg_inbox1"), nil)
	if err != nil || !slices.Equal(inboxesOf(held), []string{"msg_inbox1"}) {
		t.Fatalf("held %v, %v; want the note", held, err)
	}
}

// A RUN THAT CANNOT ASK IS REFUSED, NOT LEFT TO WAIT: a box with no note helper
// build starts no Copilot run that asks how it ends, under either of its job's
// tokens, and any other.
//
// Mutation: launch it all the same, or judge its own hold route alone.
func TestACopilotRunThatAsksNeedsTheNoteHelper(t *testing.T) {
	const route = "http://127.0.0.1:1/hold"
	for name, req := range map[string]sandbox.RunRequest{"asks nothing": {Brief: "x"}, "asks": {Brief: "x", Hold: route},
		"asks once started fresh": {Brief: "x", FreshWiring: &sandbox.Wiring{Hold: route}}} {
		box := noHelperBox{asHomeBox(sandbox.NewFakeSandbox("b"))}
		_, err := (Copilot{}).WriteConfig(t.Context(), box, req, Session{}, PathsFor(box))
		if refused := errors.Is(err, errNoHelperBuild) && strings.Contains(err.Error(), "asks how it ends"); refused != (name != "asks nothing") {
			t.Errorf("a run that %s, in a box with no helper build: WriteConfig answered %v", name, err)
		}
	}
}
