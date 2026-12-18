//go:build unix

package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
)

// beatSelf runs this test binary as the note helper (TestMain's
// NOTEHELPER_TEST_ARGS), args on its command line too, so the process table
// names it a beat as a box's does, its hold route route.
func beatSelf(t *testing.T, route string) func(context.Context, ...string) (*exec.Cmd, error) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return func(ctx context.Context, args ...string) (*exec.Cmd, error) {
		raw, err := json.Marshal(args)
		if err != nil {
			return nil, err
		}
		cmd := exec.CommandContext(ctx, exe, args...) //nolint:gosec // this test binary
		cmd.Env = append(os.Environ(), "NOTEHELPER_TEST_ARGS="+string(raw), "CREWLET_HOLD_URL="+route)
		return cmd, nil
	}
}

// exitOf waits for process pid, this test's child, and is its exit status, -1
// for one a signal ended.
func exitOf(t *testing.T, pid int) int {
	t.Helper()
	var status syscall.WaitStatus
	for {
		_, err := syscall.Wait4(pid, &status, 0, nil)
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		if err != nil {
			t.Fatalf("waiting for the beat: %v", err)
		}
		if !status.Exited() {
			return -1
		}
		return status.ExitStatus()
	}
}

// beatPID is the process the beat's file names.
func beatPID(t *testing.T, path string) int {
	t.Helper()
	raw, err := os.ReadFile(path) //nolint:gosec // the case's own file
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	return pid
}

// A TURN'S BEAT IS A PROCESS OF ITS OWN UNTIL THE NEXT STOP OR THE RUN'S END:
// started for the agent's turn after a note, it reports the agent working within
// every wait the engine gives and never moves the record's rest; the next
// Stop ends it, which removes its file after its last try and exits by
// itself; and one left once the engine forgot the run (404) ends itself.
//
// Mutations: a beat that reports at rest; a Stop that leaves the beat
// running; a beat that outlives a 404.
func TestATurnsBeatIsAProcessOfItsOwnUntilTheNextStopOrTheRunsEnd(t *testing.T) {
	t.Parallel()
	var forgot atomic.Bool
	reports := make(chan holdReport, 64)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var report holdReport
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &report)
		reports <- report
		if forgot.Load() {
			w.Header().Set("X-Crewlet-Engine", "1") // the engine's own 404, never a gateway's
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = io.WriteString(w, `{"do":"hold","wait_seconds":1}`)
	}))
	t.Cleanup(srv.Close)
	dir := t.TempDir()
	f := hookFlags(dir)
	const rested = "100.00"
	write(t, f.tries, "100.00 - 200 "+rested+"\n")
	ask := stopAsk{holder: newHolder, beat: startBeat(beatSelf(t, srv.URL)), stopBeat: stopBeat}

	ask.given(t.Context(), f, 3, io.Discard)
	pid := beatPID(t, f.beat)
	for range 2 {
		if r := <-reports; !r.Working || r.Said != 3 {
			t.Errorf("the beat reported %+v, want working on the last note heard, 3", r)
		}
	}
	ask.rest(f)()
	if code := exitOf(t, pid); code != 0 {
		t.Errorf("the next Stop's end left the beat to exit %d, want 0: told, not killed", code)
	}
	if _, err := os.Stat(f.beat); !os.IsNotExist(err) {
		t.Errorf("the beat's file stands after the Stop: %v", err)
	}
	raw, _ := os.ReadFile(f.tries)
	if fields := strings.Fields(string(raw)); len(fields) != 4 || fields[3] != rested || fields[0] == rested {
		t.Errorf("the record reads %q, want its last try the beat's and its rest still %s", fields, rested)
	}

	for len(reports) > 0 {
		<-reports // the ended beat's
	}
	ask.given(t.Context(), f, 3, io.Discard)
	pid = beatPID(t, f.beat)
	<-reports
	forgot.Store(true)
	if code := exitOf(t, pid); code != 0 {
		t.Errorf("a beat answered 404 exited %d, want 0", code)
	}
	if _, err := os.Stat(filepath.Clean(f.beat)); !os.IsNotExist(err) {
		t.Errorf("a beat answered 404 left its file: %v", err)
	}
}
