package main

import (
	"bytes"
	"context"
	"errors"
	"reflect"
	"testing"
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
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go watchCodex(ctx, a, "run", 3, src, quickPacing)
	<-src.changed
	r, _, err := src.now()
	if want := (&holdReport{Work: []heldWork{{ID: "call_1", Kind: "shell", Name: "make watch"}}, Said: 3}); err != nil ||
		!reflect.DeepEqual(r, want) {
		t.Fatalf("after two refused looks it says %+v (%v), want %+v", r, err, want)
	}
	for _, c := range app.conns.all() {
		_ = c.Close()
	}
	for {
		<-src.changed
		if _, _, err = src.now(); err != nil {
			break
		}
	}
	if !errors.Is(err, errHoldSourceGone) {
		t.Errorf("with the server gone its source ends with %v, want errHoldSourceGone", err)
	}
}
