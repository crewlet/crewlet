package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// A RUN'S WORK IS ITS SUB-AGENTS AT WORK AND WHAT THE OTHERS LEFT RUNNING: a
// sub-agent still working owns its commands, which are its own, and another
// run's threads are none of it, every page read.
//
// Mutation: list a working sub-agent's commands, an idle sub-agent, or the first
// page alone; or join without the experimental API that lists commands.
func TestARunsWorkIsItsSubAgentsAtWorkAndWhatTheOthersLeftRunning(t *testing.T) {
	t.Parallel()
	app := newFakeAppServer(t, "", 0)
	app.held = map[string]heldThread{
		"run": {}, "busy": {parent: "run", active: true, preview: "survey the code"},
		"done": {parent: "run"}, "other": {}, "stranger": {parent: "other", active: true},
	}
	app.terminals = map[string][][]string{"run": {{"call_1 make watch"}, {"call_2 tail -f log"}},
		"busy": {{"call_3 go test ./..."}}, "done": {{"call_4 sleep 600"}}, "other": {{"call_5 top"}}}
	conn, err := dialSocket(t.Context(), app.path, quickPacing)
	if err != nil {
		t.Fatal(err)
	}
	a, err := openHoldSession(t.Context(), conn, quickPacing)
	if err != nil {
		t.Fatal(err)
	}
	defer a.close()
	work, err := codexWork(t.Context(), a, "run")
	if err != nil {
		t.Fatal(err)
	}
	want := []heldWork{{ID: "busy", Kind: "subagent", Name: "survey the code"}, {ID: "call_1", Kind: "shell", Name: "make watch"},
		{ID: "call_2", Kind: "shell", Name: "tail -f log"}, {ID: "call_4", Kind: "shell", Name: "sleep 600"}}
	if !reflect.DeepEqual(work, want) {
		t.Errorf("the run's work is %+v, want %+v", work, want)
	}
	if hello := app.hello.all(); len(hello) != 1 || !bytes.Contains(hello[0], []byte(`"experimentalApi":true`)) {
		t.Errorf("it joined with %s", hello)
	}
}

// A LOOK THE SERVER REFUSES IS MADE AGAIN, AND A SERVER GONE ENDS THE HOLD AS
// LOST: a refusal is a thread between its list and its read, or a busy server,
// and says nothing of the run; a connection ended took the run's work with it,
// which codex-hold says by its status (exitLost).
//
// Mutations: end on a refused look; take a server gone for a look to make again.
func TestALookRefusedIsMadeAgainAndAServerGoneIsLost(t *testing.T) {
	t.Parallel()
	app := newFakeAppServer(t, "", 0)
	app.held = map[string]heldThread{"run": {}}
	app.terminals = map[string][][]string{"run": {{"call_1 make watch"}}}
	app.terminalRefusals = 2
	conn, err := dialSocket(t.Context(), app.path, quickPacing)
	if err != nil {
		t.Fatal(err)
	}
	a, err := openHoldSession(t.Context(), conn, quickPacing)
	if err != nil {
		t.Fatal(err)
	}
	defer a.close()
	src := newHoldSource()
	_, _, changed, _ := src.now()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go watchCodex(ctx, a, "run", 3, nil, src, quickPacing)
	changedWithin(t, changed)
	r, _, changed, err := src.now()
	if want := (&holdReport{Work: []heldWork{{ID: "call_1", Kind: "shell", Name: "make watch"}}, Said: 3}); err != nil ||
		!reflect.DeepEqual(r, want) {
		t.Fatalf("after two refused looks it says %+v (%v), want %+v", r, err, want)
	}
	for _, c := range app.conns.all() {
		_ = c.Close()
	}
	for err == nil {
		changedWithin(t, changed)
		_, _, changed, err = src.now()
	}
	if !errors.Is(err, errHoldSourceGone) {
		t.Errorf("with the server gone its source ends with %v, want errHoldSourceGone", err)
	}
}

// changedWithin waits for a source's change to close changed, failing the case
// where a minute passes without: the watch runs over a real socket, outside any
// bubble, and one that never says the server went would hang to the suite's
// timeout.
func changedWithin(t *testing.T, changed <-chan struct{}) {
	t.Helper()
	select {
	case <-changed:
	case <-time.After(time.Minute): //fixedwait:liveness
		t.Fatal("the watch said nothing within a minute")
	}
}

// A CAPPED CODEX RUN HAS LEFT ITS CAP LESS THE MORE OF ITS RESPONSES AND ITS
// TURNS, never below none: the count the script stops its turns by, each turn
// at least one request however many responses its rollout states.
//
// Mutations: drop the turns; drop the responses; go below none.
func TestACappedCodexRunHasLeftItsCapLessTheMoreOfItsResponsesAndTurns(t *testing.T) {
	t.Parallel()
	app := newFakeAppServer(t, "", 0)
	app.held = map[string]heldThread{"run": {}}
	conn, err := dialSocket(t.Context(), app.path, quickPacing)
	if err != nil {
		t.Fatal(err)
	}
	a, err := openHoldSession(t.Context(), conn, quickPacing)
	if err != nil {
		t.Fatal(err)
	}
	defer a.close()
	response := `{"timestamp":"t","ordinal":1,"type":"token_usage_record","payload":{"usage":{"input_tokens":1}}}`
	rollout := filepath.Join(t.TempDir(), "rollout.jsonl")
	if err := os.WriteFile(rollout, []byte(strings.Repeat(response+"\n", 3)), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ limit, turns, want int }{{5, 1, 2}, {5, 4, 1}, {2, 1, 0}} {
		left, err := codexStepsLeft(t.Context(), a, "run", flags{limit: c.limit, turns: c.turns, rollout: rollout})
		if err != nil || left == nil || *left != c.want {
			t.Errorf("a cap of %d after %d turns and three responses left %v (%v), want %d",
				c.limit, c.turns, left, err, c.want)
		}
	}
}

// A CODEX RUN HELD FOR A SUB-AGENT IS REPORTED AS THAT ONE SPENDS THE LAST STEP, off the
// sub-agent's own rollout, and ended by the engine then: its watch counts as its reports
// do, since nothing else of the run changes.
//
// Mutation: watch the run's work and count none of its steps.
func TestACodexRunIsReportedAsItsSubAgentSpendsTheLastStep(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	run, busy, thread := filepath.Join(dir, "run.jsonl"), filepath.Join(dir, "busy.jsonl"), filepath.Join(dir, "thread")
	write(t, run, settleResponse()+"\n")
	write(t, busy, settleSubResponse()+"\n")
	writeThread(t, thread, "run")
	app := newFakeAppServer(t, "", 0)
	app.held = map[string]heldThread{"run": {path: run}, "busy": {parent: "run", path: busy, active: true, preview: "survey"}}
	left := make(chan *int, 8)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var report holdReport
		_ = json.NewDecoder(r.Body).Decode(&report)
		left <- report.StepsLeft
		word := `{"do":"end","why":"spent"}`
		if report.StepsLeft == nil || *report.StepsLeft > 0 {
			word = `{"do":"hold","wait_seconds":3600}`
			write(t, busy, settleSubResponse()+"\n"+settleSubResponse()+"\n")
		}
		w.Header().Set("X-Crewlet-Engine", "1")
		_, _ = io.WriteString(w, word)
	}))
	defer srv.Close()
	f := flags{holdEnv: "CREWLET_HOLD_URL", tries: filepath.Join(dir, "tries"), say: filepath.Join(dir, "say"),
		limit: 3, turns: 1, rollout: run, handed: filepath.Join(dir, "handed")}
	f.socket, f.threadFile = app.path, thread
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	var stdout, stderr bytes.Buffer
	status := runCodexHold(ctx, f, nil, &stdout, &stderr, func(string) string { return srv.URL })
	if status != exitDone || !strings.HasPrefix(stdout.String(), "end ") {
		t.Fatalf("it exited %d saying %q (%s), want the engine's end once its last step was spent", status, &stdout, &stderr)
	}
	close(left)
	var told []int
	for n := range left {
		told = append(told, *n)
	}
	if want := []int{1, 0}; !reflect.DeepEqual(told, want) {
		t.Errorf("it reported %v left, want %v", told, want)
	}
}

// A NOTE ENDS ON THE RESULTS ITS AGENT WAS NOT GIVEN, the engine's own words first: a
// sub-agent it says has finished has its answer in the same message, kept as handed
// over; one whose answers cannot be read goes alone, that said, and a later message
// hands them over. A run whose rollout was not found is told its note.
//
// Mutations, each red: leave them out; hand over the one still at work; hold the note
// back where they cannot be read.
func TestANoteEndsOnTheResultsItsAgentWasNotGiven(t *testing.T) {
	t.Parallel()
	const note = "Work you started has finished: /root/kid. Read the result and go on with it.\n"
	for name, c := range map[string]struct {
		unread, unfound bool
		want, errs      string
	}{
		"given":                 {want: note + "\n\n" + answeredBy("/root/kid", "answered", "kid-result")},
		"unread":                {unread: true, want: note, errs: "results: "},
		"its rollout not found": {unfound: true, want: note},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			run, spawned := settleFixture(t, "0.180.0", "v2-atend")
			standsAt(t, run, 25)
			app := newFakeAppServer(t, "", 0)
			app.held = map[string]heldThread{"run": {path: run}, "busy": {parent: "run", agent: "/root/busy", active: true}}
			for id, sub := range spawned {
				app.held[id] = heldThread{parent: "run", path: sub.Path, agent: sub.agent}
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("X-Crewlet-Engine", "1")
				_ = json.NewEncoder(w).Encode(map[string]any{"do": "say", "say": note, "said": 1, "wait_seconds": 60})
			}))
			defer srv.Close()
			f := settleFlags(t, app, run)
			dir := t.TempDir()
			f.holdEnv, f.tries, f.say = "CREWLET_HOLD_URL", filepath.Join(dir, "tries"), filepath.Join(dir, "say")
			switch {
			case c.unread:
				f.handed = dir
			case c.unfound:
				f.rollout = ""
			}
			var stdout, stderr bytes.Buffer
			if status := runCodexHold(t.Context(), f, nil, &stdout, &stderr, func(string) string { return srv.URL }); status != exitDone ||
				stdout.String() != "say 1 1\n" {
				t.Fatalf("it exited %d saying %q (%s)", status, &stdout, &stderr)
			}
			if got := boundaries.ReplaceAllString(contents(t, f.say), "untrusted"); got != c.want {
				t.Errorf("the agent is told %q, want %q", got, c.want)
			}
			if got := stderr.String(); !strings.Contains(got, c.errs) || c.errs == "" && got != "" {
				t.Errorf("it says %q of the results, want %q", got, c.errs)
			}
			if kept := contents(t, f.handed+map[bool]string{true: "/none"}[c.unread]); (kept != "") != (name == "given") {
				t.Errorf("it kept %q as handed over", kept)
			}
		})
	}
}

// A SERVER CODEX-HOLD CANNOT DIAL TOOK THE RUN'S WORK WITH IT: it exits lost
// once its dial's budget is spent, never as an error the script reads as the
// run's end with nothing held.
//
// Mutation: exit as an error on a dial that fails.
func TestAServerCodexHoldCannotDialIsLost(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		dir := t.TempDir()
		thread := filepath.Join(dir, "thread")
		writeThread(t, thread, "run")
		f := flags{holdEnv: "CREWLET_HOLD_URL", tries: filepath.Join(dir, "tries"), say: filepath.Join(dir, "say")}
		f.socket, f.threadFile = filepath.Join(dir, "gone.sock"), thread
		var stderr bytes.Buffer
		status := runCodexHold(t.Context(), f, nil, io.Discard, &stderr,
			func(string) string { return "https://engine.example.com/mcp/tok/hold" })
		if status != exitLost {
			t.Errorf("with no server to dial it exited %d (%s), want %d", status, stderr.String(), exitLost)
		}
	})
}

// A SERVER CODEX-HOLD CANNOT JOIN TOOK THE RUN'S WORK WITH IT as well: one that
// takes the connection and hangs up before the session opens is lost too.
//
// Mutation: exit as an error on a join that fails.
func TestAServerCodexHoldCannotJoinIsLost(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	thread, sock := filepath.Join(dir, "thread"), filepath.Join(dir, "s.sock")
	writeThread(t, thread, "run")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			_ = conn.Close()
		}
	}()
	f := flags{holdEnv: "CREWLET_HOLD_URL", tries: filepath.Join(dir, "tries"), say: filepath.Join(dir, "say")}
	f.socket, f.threadFile = sock, thread
	var stderr bytes.Buffer
	status := runCodexHold(t.Context(), f, nil, io.Discard, &stderr,
		func(string) string { return "https://engine.example.com/mcp/tok/hold" })
	if status != exitLost || !strings.Contains(stderr.String(), "WebSocket") {
		t.Errorf("with a server that hangs up it exited %d (%s), want %d on the join", status, stderr.String(), exitLost)
	}
}
