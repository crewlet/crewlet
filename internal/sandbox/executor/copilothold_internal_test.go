package executor

import (
	"bytes"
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
// helper's to it, and poll is its open request of the notes route.
type copilotHeld struct {
	*copilotProbe
	route *copilotRoute
	paths Paths
	poll  copilotRouteCall
	say   func(line string)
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
	words, helper := filepath.Join(dir, "words"), filepath.Join(dir, "notehelper")
	if err := syscall.Mkfifo(words, 0o600); err != nil {
		t.Fatal(err)
	}
	pipe, err := os.OpenFile(words, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	h.say = func(line string) {
		if _, err := fmt.Fprintln(pipe, line); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { _ = pipe.Close() })
	writeHostProgram(t, helper, []byte("#!/bin/sh\ncat '"+words+"' &\ncat > /dev/null\nkill $! 2> /dev/null\n"), 0o700)
	hold := copilotHoldOf("http://127.0.0.1:1/hold", h.paths)
	hold.Helper = helper
	h.copilotProbe = startCopilotProbe(t, copilotExtensionSettings{URL: h.route.url, Cap: turnCap, Hold: hold})
	h.expect("joined")
	h.expectArmed()
	h.copilotProbe.send(map[string]any{"op": "tasks", "tasks": []any{copilotHeldShell}})
	h.event("assistant.turn_start", "", nil)
	h.poll = h.route.next("GET notes", "poll as the main agent works")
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

// A NOTE ON ITS WAY AS THE ENGINE ENDS THE RUN IS ANSWERED FIRST: given to the
// session and not yet in front of the agent, then being answered, it keeps the
// run open; its agent at rest again, the run ends, naming the shell it stopped.
//
// Mutation: end the run at the engine's word whatever is on its way, or once
// the note is in front of the agent.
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
	h.event("assistant.idle", "", nil)
	h.ends()
	raw, err := os.ReadFile(h.paths.CopilotStopped())
	if want := `{"type":"` + copilotShellsEvent + `","shells":[{"id":"0","command":"make soak"}]}` + "\n"; err != nil || string(raw) != want {
		t.Errorf("the run says %q ended with it (%v), want %q", raw, err, want)
	}
	if _, err := os.Stat(h.paths.CopilotAsking()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the ended run still names a process that holds it (%v)", err)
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
