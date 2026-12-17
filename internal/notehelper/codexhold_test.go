package main

import (
	"bytes"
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
	work, left, err := codexWork(t.Context(), a, "run", flags{})
	if err != nil {
		t.Fatal(err)
	}
	want := []heldWork{{ID: "busy", Kind: "subagent", Name: "survey the code"}, {ID: "call_1", Kind: "shell", Name: "make watch"},
		{ID: "call_2", Kind: "shell", Name: "tail -f log"}, {ID: "call_4", Kind: "shell", Name: "sleep 600"}}
	if !reflect.DeepEqual(work, want) || left != nil {
		t.Errorf("the run's work is %+v (%v left), want %+v", work, left, want)
	}
	if hello := app.hello.all(); len(hello) != 1 || !bytes.Contains(hello[0], []byte(`"experimentalApi":true`)) {
		t.Errorf("it joined with %s", hello)
	}
}
