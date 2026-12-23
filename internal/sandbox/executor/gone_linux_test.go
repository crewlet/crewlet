package executor_test

import (
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/procgroup/procgrouptest"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// A PROCESS IS GONE ONCE ITS LAST THREAD IS: one whose main thread alone has
// exited, as a process's main thread does through its exit, runs on, and
// `gone`, which ends Hermes's gateway stop and decides its SIGKILL and judges
// a Codex run's helper, takes it for running; once it is over, a zombie its
// parent has not reaped, for gone. Under every sh a box may run the script
// with; Linux alone, where `gone` reads /proc.
//
// Mutation: read ps's STAT, the main thread's state on Linux, and the first
// reading takes the process for gone; or `kill -0`, and the zombie runs on.
func TestAProcessIsGoneOnceItsLastThreadIs(t *testing.T) {
	t.Parallel()
	forEachShell(t, func(t *testing.T, sh boxShell) {
		proc := procgrouptest.StartExitedMainThread(t, nil)
		if processGone(t, sh, proc) {
			t.Errorf("gone takes a process whose main thread alone has exited, pid %d, for gone", proc)
		}
		if err := syscall.Kill(proc, syscall.SIGKILL); err != nil {
			t.Fatalf("ending the process: %v", err)
		}
		if !procgrouptest.AwaitGone(t, proc, time.Minute) {
			t.Fatalf("the process, pid %d, runs on after SIGKILL", proc)
		}
		if !processGone(t, sh, proc) {
			t.Errorf("gone takes a process that is over, a zombie, pid %d, for running", proc)
		}
	})
}

// A PROCESS WHOSE /proc RECORD CANNOT BE READ RUNS UNLESS NOTHING ANSWERS TO ITS
// ID ANY MORE, under every sh: one that went between the look and the read is
// gone, and a live one is never taken for gone, or the loop beside a run that
// keeps its holds live would end under it.
//
// Mutation: take a record that cannot be read for a process that is gone, or for
// one that runs.
func TestAProcessWhoseRecordCannotBeReadRunsWhileItsIDAnswers(t *testing.T) {
	t.Parallel()
	const record = `/proc/"$1"/stat`
	if n := strings.Count(executor.GoneFunction, record); n != 1 {
		t.Fatalf("gone reads %s %d times, want once:\n%s", record, n, executor.GoneFunction)
	}
	gone := strings.Replace(executor.GoneFunction, record, `/proc/none/"$1"/stat`, 1)
	forEachShell(t, func(t *testing.T, sh boxShell) {
		if goneUnder(t, sh, gone, os.Getpid()) {
			t.Error("gone takes a live process whose record it cannot read for gone")
		}
		if !goneUnder(t, sh, `looks=0; kill() { looks=$((looks+1)); [ "$looks" -eq 1 ]; }`+"\n"+gone, os.Getpid()) {
			t.Error("gone takes a process that went as its record was read for running")
		}
	})
}

// processGone is what `gone` answers of pid under sh.
func processGone(t *testing.T, sh boxShell, pid int) bool {
	t.Helper()
	return goneUnder(t, sh, executor.GoneFunction, pid)
}

// goneUnder is what `gone`, as defined, answers of pid under sh.
func goneUnder(t *testing.T, sh boxShell, defined string, pid int) bool {
	t.Helper()
	argv := sh.argv
	if len(argv) == 0 {
		argv = []string{"sh"}
	}
	script := sh.prelude + defined + "if gone " + strconv.Itoa(pid) + "; then echo gone; else echo runs; fi\n"
	cmd := exec.CommandContext(t.Context(), argv[0], append(slices.Clone(argv[1:]), "-c", script)...) //nolint:gosec // the script under test
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("gone under %s: %v\n%s", sh.name, err, out)
	}
	switch strings.TrimSpace(string(out)) {
	case "gone":
		return true
	case "runs":
		return false
	}
	t.Fatalf("gone under %s answered %q", sh.name, out)
	return false
}
