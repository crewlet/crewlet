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

	"github.com/crewlet/crewlet/internal/prereqtest"
)

// beatSelf runs this test binary as the note helper (TestMain's
// NOTEHELPER_TEST_ARGS), args on its command line too, so the process table
// names it a beat as a box's does.
func beatSelf(t *testing.T) func(context.Context, ...string) (*exec.Cmd, error) {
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
		cmd.Env = append(os.Environ(), "NOTEHELPER_TEST_ARGS="+string(raw))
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
	f := hookFlags(t, dir)
	write(t, f.holdFile, srv.URL+"\n")
	const rested = "100.00"
	write(t, f.tries, "100.00 - 200 "+rested+"\n")
	ask := stopAsk{holder: newHolder, beat: startBeat(beatSelf(t)), stopBeat: stopBeat}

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

// A BEAT IS TOLD BY ITS COMMAND LINE WITH /proc OR WITHOUT: /proc's names it
// where the box keeps one; where its table has no such process (a darwin box)
// ps's does, and a process of its id that is no beat, an earlier one's id
// taken again, another box's beat (a Direct box shares its host's ids), or a
// ps that takes no -p (busybox's), is never this box's beat. A process is gone
// by signal 0, which needs no /proc.
//
// Mutations: take a process /proc has not for a beat, as before; any ps
// line for one; any beat for this box's, on either read.
func TestABeatIsToldByItsCommandLineWithProcOrWithout(t *testing.T) {
	t.Parallel()
	proc := t.TempDir()
	write(t, filepath.Join(proc, "7", "cmdline"), "/w/notehelper\x00-adapter\x00hook-beat\x00-beat\x00/w/b\x00")
	write(t, filepath.Join(proc, "8", "cmdline"), "/usr/bin/sleep\x00300\x00")
	write(t, filepath.Join(proc, "13", "cmdline"), "/v/notehelper\x00-adapter\x00hook-beat\x00-beat\x00/v/b\x00")
	write(t, filepath.Join(proc, "14", "cmdline"), "/w/notehelper\x00-adapter\x00hook-beat\x00-beat\x00/w/b2\x00")
	ps := func(lines map[int]string) func(int) ([]byte, error) {
		return func(pid int) ([]byte, error) {
			line, ok := lines[pid]
			if !ok {
				return nil, errors.New("ps: invalid option -- 'p'")
			}
			return []byte(line + "\n"), nil
		}
	}
	listed := ps(map[int]string{7: "sleep 300", 9: "/w/notehelper -adapter hook-beat -beat /w/b", 10: "sleep 300",
		11: "/usr/bin/grep hook-beats", 15: "/v/notehelper -adapter hook-beat -beat /v/b",
		16: "/w/notehelper -adapter hook-beat -beat /w/b2"})
	for pid, want := range map[int]bool{7: true, 8: false, 9: true, 10: false, 11: false, 12: false, 13: false, 14: false,
		15: false, 16: false} {
		if got := beatIn(proc, pid, "/w/b", listed); got != want {
			t.Errorf("process %d is a beat: %v, want %v", pid, got, want)
		}
	}

	prereqtest.OnPath(t, "ps", "a box without /proc names a beat by it", "install procps")
	child := exec.CommandContext(t.Context(), "sh", "-c", "sleep 300; :", "hook-beat", "-beat", "/w/b")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	pid := child.Process.Pid
	if processGone(pid) {
		t.Errorf("a process that runs is gone")
	}
	if !beatIn(t.TempDir(), pid, "/w/b", psArgs) {
		t.Errorf("ps's line for a process with the words hook-beat and -beat /w/b is no beat of /w/b's")
	}
	if beatIn(t.TempDir(), pid, "/v/b", psArgs) {
		t.Errorf("ps's line for a beat of /w/b's is taken for one of /v/b's")
	}
	_ = child.Process.Kill()
	_ = child.Wait()
	if !processGone(pid) {
		t.Errorf("a process reaped is not gone")
	}
}
