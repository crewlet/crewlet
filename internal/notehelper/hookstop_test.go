package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// museHoldEnv is a Muse Code main thread's Stop hook environment, the hold
// route set.
func museHoldEnv(name string) string {
	switch name {
	case "MUSE_THREAD_ID", "MUSE_SESSION_ID":
		return "s-main"
	}
	return hookEnv(name)
}

// museStop is a Muse Code Stop's input: the adapter reads its event alone.
const museStop = `{"hook_event_name":"Stop"}`

// agyStopBox is a Stop hook's flags and the recorded Antigravity CLI Stop
// (testdata/agy/1.5.30/hold-stop.json) naming a transcript of lines lines of
// the recorded one's.
func agyStopBox(t *testing.T, lines int) (flags, string, string) {
	t.Helper()
	dir := t.TempDir()
	f := hookFlags(t, dir)
	write(t, f.config, "{}")
	transcript := filepath.Join(dir, "transcript.jsonl")
	write(t, transcript, strings.Join(strings.SplitAfter(readFixture(t, "agy/1.5.30/hold-transcript.jsonl"), "\n")[:lines], ""))
	return f, strings.ReplaceAll(readFixture(t, "agy/1.5.30/hold-stop.json"), "@TRANSCRIPT@", transcript), transcript
}

// museStopBox is a Muse Code Stop hook's flags, its pointer naming the
// recorded session (testdata/muse/1.4.25/hold-session.jsonl) as the run's.
func museStopBox(t *testing.T) flags {
	t.Helper()
	dir := t.TempDir()
	f := hookFlags(t, dir)
	write(t, f.config, "{}")
	main := filepath.Join(dir, "session.jsonl")
	write(t, main, readFixture(t, "muse/1.4.25/hold-session.jsonl"))
	f.pointer = filepath.Join(dir, "count-record")
	write(t, f.pointer, main+"\n0\n")
	return f
}

// fireOn runs one firing of hook on stop, and is its stdout and stderr.
func fireOn(ctx context.Context, hook func(context.Context, flags, io.Reader, io.Writer, io.Writer,
	func(string) string, stopAsk) int, f flags, ask stopAsk, stop string, env func(string) string) (string, string) {
	var out, errs bytes.Buffer
	hook(ctx, f, strings.NewReader(stop), &out, &errs, env, ask)
	return out.String(), errs.String()
}

// ONLY THE RUN'S OWN LINES ARE READ: a record's lines at the launch, an
// earlier job's, are passed over by count, one past the line bound counted
// among them, so neither a Muse Code shell nor an Antigravity CLI step an
// earlier job left `RUNNING` is reported, and this run's are.
//
// Mutations: a long line passed over uncounted; agy's transcript read whole.
func TestOnlyTheRunsOwnLinesAreRead(t *testing.T) {
	t.Parallel()
	t.Run("muse", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		lines := strings.SplitAfter(readFixture(t, "muse/1.4.25/hold-session.jsonl"), "\n")
		main := filepath.Join(dir, "session.jsonl")
		write(t, main, strings.Repeat("x", hookLineBytes+1)+"\n"+lines[0]+lines[7])
		pointer := filepath.Join(dir, "count-record")
		write(t, pointer, main+"\n2\n")
		work, err := newMuseWatch(pointer).look(t.Context())
		if err != nil || len(work) != 1 || work[0].ID != "01a287a5-6e7b-7960-a73d-51a1976857cc" || work[0].Kind != "shell" {
			t.Errorf("the look is %+v (%v), want this run's shell alone", work, err)
		}
	})
	t.Run("agy", func(t *testing.T) {
		t.Parallel()
		f, _, transcript := agyStopBox(t, 7)
		step, _ := json.Marshal(map[string]any{"step_index": 12, "source": "MODEL", "status": "RUNNING",
			"content": "Tool is running as a background task with task id: c0ffee00-0000-4000-8000-000000000001/task-9\n" +
				"Task Description: make watch\nTask logs are available at: file:///box/task-9.log"})
		raw, _ := os.ReadFile(transcript) //nolint:gosec // the case's own file
		write(t, transcript, string(raw)+string(step)+"\n")
		f.pointer = filepath.Join(t.TempDir(), "agy-transcript-start")
		write(t, f.pointer, transcript+"\n7\n")
		work, err := newAgyWatch(transcript, false, f.pointer).look(t.Context())
		want := []heldWork{{ID: "c0ffee00-0000-4000-8000-000000000001/task-9", Kind: "shell", Name: "make watch"}}
		if err != nil || !reflect.DeepEqual(work, want) {
			t.Errorf("the look is %+v (%v), want this job's command alone %+v", work, err, want)
		}
	})
}
