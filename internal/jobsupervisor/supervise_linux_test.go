package jobsupervisor_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/jobsupervisor"
	"github.com/crewlet/crewlet/internal/procgroup"
	"github.com/crewlet/crewlet/internal/procgroup/procgrouptest"
	"github.com/crewlet/crewlet/internal/shellword"
)

// shortGrace is the grace the cases give what a job leaves: long enough for a
// shell to act on a SIGTERM, short for the cases that ignore one.
const shortGrace = 500 * time.Millisecond

// within bounds a wait whose running out only fails the case.
const within = 20 * time.Second

// start runs script under a supervisor, leading its own session as a box
// starts it, and closes over once the supervisor has exited.
func start(t *testing.T, grace time.Duration, script string) (pid int, over <-chan struct{}) {
	t.Helper()
	argv := jobsupervisor.Argv("/proc/self/exe", grace, []string{"/bin/sh", "-c", script})
	cmd := exec.CommandContext(t.Context(), argv[0], argv[1:]...)
	cmd.Stderr = os.Stderr
	procgroup.Detach(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatalf("starting a supervisor: %v", err)
	}
	ended := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(ended)
	}()
	return cmd.Process.Pid, ended
}

// await fails the case where over does not close.
func await(t *testing.T, over <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-over:
	case <-time.After(within): //fixedwait:liveness
		t.Fatal(what)
	}
}

// pidIn is the pid a script wrote to path, waited for.
func pidIn(t *testing.T, path string) int {
	t.Helper()
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) { //fixedwait:measure a poll's own deadline, whose firing only fails the case
		if raw, err := os.ReadFile(path); err == nil && strings.HasSuffix(string(raw), "\n") { //nolint:gosec // the case's own file
			pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
			if err != nil {
				t.Fatalf("%s holds %q, not a pid", path, raw)
			}
			return pid
		}
		time.Sleep(10 * time.Millisecond) //fixedwait:liveness
	}
	t.Fatalf("no pid was written to %s", path)
	return 0
}

// escape is one way a job's process leaves the job: script starts it and
// returns with it running, its pid in the file the script is given.
type escape struct {
	name   string
	script func(pidFile string) string
}

// escapes is every way out the supervisor is held to. Each ends by waiting for
// the escaped process's pid, so the job is never over before it is out.
func escapes() []escape {
	stay := "while :; do sleep 0.05; done"
	out := func(start string) func(string) string {
		return func(pidFile string) string {
			return strings.ReplaceAll(start, "PIDFILE", pidFile) + "\nwhile ! [ -s " + pidFile + " ]; do sleep 0.02; done"
		}
	}
	inner := func(body string) string { return "/bin/sh -c " + shellword.Quote("echo $$ > PIDFILE; "+body) }
	return []escape{
		{"a session of its own", out("setsid " + inner(stay) + " &")},
		{"a double fork", out("(setsid /bin/sh -c " + shellword.Quote(inner(stay)+" &") + " &)")},
		{"an empty environment", out("env -i " + setsid() + " " + inner("PATH=/usr/bin:/bin; "+stay) + " &")},
		{"one that ignores SIGTERM", out("setsid " + inner("trap '' TERM HUP INT; "+stay) + " &")},
		{"one that stopped itself", out("setsid " + inner("kill -STOP $$; "+stay) + " &")},
	}
}

// setsid is setsid(1) by its path, for a command whose environment is empty.
func setsid() string {
	path, err := exec.LookPath("setsid")
	if err != nil {
		return "setsid"
	}
	return path
}

// NOTHING A JOB STARTED OUTLIVES IT, however it left the job's process group:
// the supervisor is every orphan's nearest subreaper, so each is below it when
// the job ends, and the supervisor exits only once none is.
//
// Mutation: drop the subreaper call, and every case's process runs on.
func TestNothingAJobDetachedOutlivesIt(t *testing.T) {
	t.Parallel()
	for _, e := range escapes() {
		t.Run(e.name, func(t *testing.T) {
			t.Parallel()
			pidFile := filepath.Join(t.TempDir(), "pid")
			_, over := start(t, shortGrace, e.script(pidFile))
			await(t, over, "the supervisor never exited")
			pid := pidIn(t, pidFile)
			if running, err := procgrouptest.Running(pid); err != nil || running {
				_ = syscall.Kill(pid, syscall.SIGKILL)
				t.Fatalf("pid %d is still running (%v) once its job's supervisor has exited", pid, err)
			}
		})
	}
}

// A JOB THAT KEEPS FORKING AWAY IS ENDED TOO: each generation starts the next
// in a session of its own and exits, so no signal sent to one that was listed
// reaches its child. Every generation carries the case's mark, by which
// anything left is found whatever its parent.
//
// Mutation: signal one listing's processes and exit.
func TestAJobThatKeepsForkingAwayIsEnded(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	script, pidFile := filepath.Join(dir, "next"), filepath.Join(dir, "pid")
	// SIGTERM ignored, which its children inherit: only the kill ends it.
	if err := os.WriteFile(script, []byte("trap '' TERM HUP\necho $$ > "+pidFile+"\nsleep 0.01\nsetsid /bin/sh "+script+" &\n"),
		0o600); err != nil {
		t.Fatal(err)
	}
	mark := "JOBSUPERVISOR_CASE=" + dir
	_, over := start(t, shortGrace, "export "+mark+"; setsid /bin/sh "+script+" & while ! [ -s "+pidFile+" ]; do sleep 0.02; done")
	await(t, over, "the supervisor never ended a job that keeps forking")
	left, err := procgroup.WithEnv(mark)
	if err != nil {
		t.Fatal(err)
	}
	if len(left) > 0 {
		_ = procgroup.End(t.Context(), func() ([]procgroup.Running, error) { return procgroup.WithEnv(mark) }, 0, shortGrace)
		t.Fatalf("%d generations of the job are still running once its supervisor has exited", len(left))
	}
}

// A SIGTERM TO THE SUPERVISOR ENDS THE JOB, its command and what it detached:
// how the engine ends a job that is still at work.
//
// Mutation: drop the SIGTERM case, and the job runs on.
func TestASupervisorAskedToEndsItsWholeJob(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	detached, command := filepath.Join(dir, "detached"), filepath.Join(dir, "command")
	supervisor, over := start(t, shortGrace, escapes()[0].script(detached)+
		"; echo $$ > "+command+"; while :; do sleep 0.05; done")
	pids := []int{pidIn(t, detached), pidIn(t, command)}
	if err := syscall.Kill(supervisor, syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	await(t, over, "the supervisor never ended its job")
	for _, pid := range pids {
		if running, err := procgrouptest.Running(pid); err != nil || running {
			t.Errorf("pid %d of the job is still running (%v)", pid, err)
		}
	}
}

// WHAT A JOB LEFT IS ASKED BEFORE IT IS KILLED, so a server writes out what it
// holds: it is sent SIGTERM, and once alone, since a second one means "now" to
// some (Codex's app-server).
//
// Mutation: start at SIGKILL, and nothing is heard; send SIGTERM on every
// listing, and it is heard more than once.
func TestWhatAJobLeftIsAskedOnceToEnd(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	pidFile, heard := filepath.Join(dir, "pid"), filepath.Join(dir, "heard")
	// Its trap outlasts several listings before it exits.
	body := "n=0; trap 'echo term >> " + heard + "; n=1' TERM; echo $$ > " + pidFile +
		"; while [ $n -eq 0 ]; do sleep 0.02; done; i=0; while [ $i -lt 20 ]; do sleep 0.02; i=$((i+1)); done"
	_, over := start(t, within, "setsid /bin/sh -c "+shellword.Quote(body)+" &\nwhile ! [ -s "+pidFile+" ]; do sleep 0.02; done")
	await(t, over, "the supervisor never exited")
	if got, err := os.ReadFile(heard); err != nil || string(got) != "term\n" { //nolint:gosec // the case's own file
		t.Fatalf("the process a job left heard %q (%v), want SIGTERM once", got, err)
	}
}

// A JOB THAT LEFT NOTHING IS OVER WHEN ITS COMMAND IS: no grace is waited for
// where nobody is left to be given it.
func TestAJobThatLeftNothingIsOverAtOnce(t *testing.T) {
	t.Parallel()
	_, over := start(t, time.Hour, "exit 3")
	await(t, over, "the supervisor of a command that left nothing waited")
}

// A command line the engine never writes is refused before anything runs.
func TestASupervisorRefusesACommandLineItCannotRun(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{nil, {"5s"}, {"soon", "/bin/true"}, {"0s", "/bin/true"}, {"-1s", "/bin/true"}} {
		if err := jobsupervisor.Run(args, &strings.Builder{}); err == nil {
			t.Errorf("Run(%q) ran", args)
		}
	}
}
