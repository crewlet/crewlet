//go:build unix

package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/procgroup"
	"github.com/crewlet/crewlet/internal/procgroup/procgrouptest"
	"github.com/crewlet/crewlet/internal/shellword"
)

// trapsUSR1 is a shell line that writes its pid into pid once its traps are
// set, "heard" into heard on SIGUSR1, and heard's witness on SIGUSR2
// ([unsignalled]): a run's script's end protocol in miniature.
func trapsUSR1(heard, pid string) string {
	return `trap 'echo heard > ` + shellword.Quote(heard) + `' USR1; trap 'echo witnessed > ` +
		shellword.Quote(witnessOf(heard)) + `' USR2; echo $$ > ` + shellword.Quote(pid) + `; while :; do sleep 0.05; done`
}

// witnessOf is the file a [trapsUSR1] shell writes when it is sent SIGUSR2.
func witnessOf(heard string) string { return heard + ".witness" }

// readPID waits for path to hold a pid, and returns it.
func readPID(t *testing.T, path string) int {
	t.Helper()
	var pid int
	waitFor(t, 30*time.Second, func() bool {
		raw, err := os.ReadFile(path) //nolint:gosec // the case's own file
		if err != nil {
			return false
		}
		pid, err = strconv.Atoi(strings.TrimSpace(string(raw)))
		return err == nil && pid > 1
	}, "no pid was written to "+path)
	return pid
}

// startStrangerTrapping starts a process in a group of its own, no box's,
// that writes "heard" into heard on SIGUSR1, and returns its pid once its trap
// is set.
func startStrangerTrapping(t *testing.T, dir string) (int, string) {
	t.Helper()
	heard, pidFile := filepath.Join(dir, "stranger-heard"), filepath.Join(dir, "stranger.pid")
	cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", trapsUSR1(heard, pidFile))
	procgroup.Set(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatalf("starting the stranger: %v", err)
	}
	t.Cleanup(func() {
		_ = procgroup.Kill(cmd.Process.Pid)
		_ = cmd.Wait()
	})
	return readPID(t, pidFile), heard
}

// unsignalled fails the case if the [trapsUSR1] shell at pid, whose heard
// file is heard, was sent SIGUSR1 before now. It sends SIGUSR2 and waits for
// the witness: the kernel delivers the lower-numbered pending signal first and
// the shell runs its traps in that order, so an earlier SIGUSR1 has written
// heard by then. Not a quiet window: a loaded runner delays a trap past any
// window, so no window shows that nothing was sent.
func unsignalled(t *testing.T, pid int, heard, what string) {
	t.Helper()
	witness := witnessOf(heard)
	if err := syscall.Kill(pid, syscall.SIGUSR2); err != nil {
		t.Fatalf("sending pid %d its witness signal: %v", pid, err)
	}
	waitFor(t, 10*time.Second, func() bool {
		_, err := os.Stat(witness)
		return err == nil
	}, fmt.Sprintf("pid %d never wrote its witness %s", pid, witness))
	if _, err := os.Stat(heard); err == nil {
		t.Fatal(what)
	}
}

// A DIRECT BOX ENDS ONLY A PROCESS OF ITS JOB. The pid is the job's own word,
// and a direct job runs as the engine's user, so it could name any of that
// user's processes. The request reaches only a member of the job's recorded
// group; a process outside it, a pid below 2 and a handle the box's record
// does not name are [ErrNotJobProcess] and sent nothing. No handle (a start
// that failed once its job began answered none) names the group recorded.
//
// Mutations, each red: signal the pid as it was read, past the group check,
// and the stranger's trap writes its file; refuse a request naming no handle.
func TestADirectBoxEndsOnlyAProcessOfItsJob(t *testing.T) {
	t.Parallel()
	local := newDirect(t)
	box := mustCreate(t, local, Spec{})
	work := filepath.Join(box.Home(), WorkspaceSubdir)
	heard, scriptFile := filepath.Join(work, "heard"), filepath.Join(work, "script.pid")
	handle, err := box.StartBackground(t.Context(), "sh -c "+shellword.Quote(trapsUSR1(heard, scriptFile)), ExecOptions{})
	if err != nil {
		t.Fatalf("StartBackground: %v", err)
	}
	script := readPID(t, scriptFile)
	stranger, strangerHeard := startStrangerTrapping(t, t.TempDir())

	if err := box.EndJob(t.Context(), handle, stranger); !errors.Is(err, ErrNotJobProcess) {
		t.Fatalf("an end request to a process outside the job was answered %v, want ErrNotJobProcess", err)
	}
	if err := box.EndJob(t.Context(), handle, 1); !errors.Is(err, ErrNotJobProcess) {
		t.Fatalf("an end request to pid 1 was answered %v, want ErrNotJobProcess", err)
	}
	if err := box.EndJob(t.Context(), "2", script); !errors.Is(err, ErrNotJobProcess) {
		t.Fatalf("an end request for a job the box's record does not name was answered %v, "+
			"want ErrNotJobProcess", err)
	}
	if err := box.EndJob(t.Context(), "", stranger); !errors.Is(err, ErrNotJobProcess) {
		t.Fatalf("an end request naming no handle, to a process outside the job, was answered %v, "+
			"want ErrNotJobProcess", err)
	}
	unsignalled(t, script, heard, "the script was signalled for a job the record does not name")

	if err := box.EndJob(t.Context(), "", script); err != nil {
		t.Fatalf("EndJob of the job's own script, naming no handle: %v", err)
	}
	waitFor(t, 5*time.Second, func() bool {
		_, err := os.Stat(heard)
		return err == nil
	}, "the job's script never heard its end request")
	unsignalled(t, stranger, strangerHeard, "the process outside the job was signalled")
}

// A DIRECT BOX KILLS EVERY PROCESS OF ITS JOB AND KEEPS THE BOX. The read
// after a kill still reads the box, so the kill is a teardown's signals
// without the teardown: a member ignoring SIGTERM is taken by SIGKILL past the
// grace, nothing of the group is left, and the box's files remain.
//
// Mutation: kill through Close, and the box's files are gone; return once
// SIGTERM is sent, and the member that ignores it is left running.
func TestADirectBoxKillsEveryProcessOfItsJobAndKeepsTheBox(t *testing.T) {
	t.Parallel()
	box := mustCreate(t, newDirect(t), Spec{})
	stubbornFile := filepath.Join(box.Home(), WorkspaceSubdir, "stubborn.pid")
	handle, err := box.StartBackground(t.Context(),
		"sh -c "+shellword.Quote(`trap '' TERM; echo $$ > `+shellword.Quote(stubbornFile)+`; while :; do sleep 0.05; done`)+
			" & sleep 300", ExecOptions{})
	if err != nil {
		t.Fatalf("StartBackground: %v", err)
	}
	stubborn := readPID(t, stubbornFile)
	kept := filepath.Join(box.Home(), ".crewlet", "kept")
	if err := box.WriteFile(t.Context(), kept, []byte("what the read reads")); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	job := recordedLeader(t, box)

	if err := box.KillJob(t.Context(), handle); err != nil {
		t.Fatalf("KillJob: %v", err)
	}
	if running, err := procgrouptest.Running(stubborn); err != nil || running {
		t.Fatalf("the member that ignores SIGTERM outlived the kill (%v)", err)
	}
	if current, err := job.Current(); err != nil || current {
		t.Fatalf("the job's group is still current after the kill (%v): a member was left running", err)
	}
	got, err := box.ReadFile(t.Context(), kept)
	if err != nil || string(got) != "what the read reads" {
		t.Fatalf("the box's file reads %q (%v) after the kill, want it kept for the read", got, err)
	}
}

// killSent reports whether pid has been sent SIGKILL: it has exited (zombie
// or gone), is exiting, or a SIGKILL is pending. On Linux the pending sets in
// /proc/<pid>/status hold a group SIGKILL from kill(2)'s return until the
// exit begins, and the stat record's flags say PF_EXITING from then until it
// is a zombie: a kill in a bubble returns in no real time, and a large process
// takes a while to exit, in which the kernel drops a signal sent to it.
// Elsewhere only exit counts.
func killSent(t *testing.T, pid int) bool {
	t.Helper()
	proc, found, err := procgroup.Inspect(pid)
	if err != nil {
		t.Fatalf("reading pid %d: %v", pid, err)
	}
	if !found || proc.Zombie {
		return true
	}
	if runtime.GOOS != "linux" {
		return false
	}
	if exiting(t, pid) {
		return true
	}
	status, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/status")
	if errors.Is(err, fs.ErrNotExist) {
		return true
	}
	if err != nil {
		t.Fatalf("reading pid %d's pending signals: %v", pid, err)
	}
	for line := range strings.Lines(string(status)) {
		name, mask, ok := strings.Cut(line, ":")
		if !ok || (name != "SigPnd" && name != "ShdPnd") {
			continue
		}
		pending, parseErr := strconv.ParseUint(strings.TrimSpace(mask), 16, 64)
		if parseErr != nil {
			t.Fatalf("pid %d's %s mask %q: %v", pid, name, mask, parseErr)
		}
		if pending&(1<<(syscall.SIGKILL-1)) != 0 {
			return true
		}
	}
	return false
}

// pfExiting is the kernel's PF_EXITING, set in a process's flags as its exit
// begins (include/linux/sched.h).
const pfExiting = 0x4

// exiting reports whether pid's exit has begun, read off the flags of its
// stat record, the ninth field; a pid gone is past it.
func exiting(t *testing.T, pid int) bool {
	t.Helper()
	stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if errors.Is(err, fs.ErrNotExist) {
		return true
	}
	if err != nil {
		t.Fatalf("reading pid %d's flags: %v", pid, err)
	}
	words := strings.Fields(string(stat[strings.LastIndexByte(string(stat), ')')+1:]))
	if len(words) < 7 {
		t.Fatalf("pid %d's stat record %q has no flags", pid, stat)
	}
	flags, err := strconv.ParseUint(words[6], 10, 64)
	if err != nil {
		t.Fatalf("pid %d's flags %q: %v", pid, words[6], err)
	}
	return flags&pfExiting != 0
}

// containerRig is a container box that SHARES THE HOST'S PROCESSES, as an
// operator's `--pid host` has it: a stand-in runtime runs each `exec` on the
// engine host as its own session leader, as runc does (nsexec.c's setsid), and
// lists the container as running. A kill there goes by the job's process group
// alone; a box with processes of its own is sweep_linux_test.go's. calls logs
// every call the runtime is handed.
type containerRig struct {
	box   *containerBox
	dir   string
	calls string
}

func newContainerRig(t *testing.T) containerRig {
	t.Helper()
	// The exec becomes its command, so the shell leads the session runHost
	// started the runtime in, as runc's first process of a `docker exec` does.
	return containerRigOn(t, `exec "$@"`)
}

// containerRigOn is a container box whose stand-in runtime runs each `exec`'s
// command, "$@", as the shell text run does.
func containerRigOn(t *testing.T, run string) containerRig {
	t.Helper()
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	runtime := filepath.Join(dir, "runtime")
	name := ContainerPrefix + "box1"
	writeExecutable(t, runtime, "#!/bin/sh\necho \"$*\" >> "+shellword.Quote(calls)+"\n"+
		"case \"$1\" in\n"+
		"exec) shift; while [ $# -gt 0 ]; do case \"$1\" in -w) shift 2;; -i) shift;; *) break;; esac; done; "+
		"shift; "+run+";;\n"+
		"ps) printf '%s\\trunning\\n' "+shellword.Quote(name)+";;\n"+
		"esac\n")
	layout := boxLayout{id: "box1", root: filepath.Join(dir, "box")}
	for _, d := range []string{layout.home(), layout.records()} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return containerRig{box: &containerBox{layout: layout, cli: containerCLI{path: runtime}, container: name},
		dir: dir, calls: calls}
}

// recordedGroup is the process group the start of job pid recorded, killed with
// the test.
func recordedGroup(t *testing.T, rig containerRig, pid int) int {
	t.Helper()
	group := int(containerJobStart(rig.box.layout, pid).group)
	if group < 2 {
		raw, _ := os.ReadFile(rig.box.layout.startFile())
		t.Fatalf("the job's start recorded no process group (%q)", raw)
	}
	t.Cleanup(func() { _ = syscall.Kill(-group, syscall.SIGKILL) })
	return group
}

func (r containerRig) logged() string {
	raw, _ := os.ReadFile(r.calls)
	return string(raw)
}

// startMain starts a process that is none of the job's, in a group of its own,
// and returns its pid.
func startMain(t *testing.T) int {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "sleep", "300")
	procgroup.Set(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatalf("starting a process that is none of the job's: %v", err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	return cmd.Process.Pid
}

// livingIn lists the processes of group pgid that have not exited, read off
// /proc — false where there is none to read.
func livingIn(pgid int) ([]int, bool) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, false
	}
	var living []int
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		proc, found, err := procgroup.Inspect(pid)
		if err == nil && found && proc.Group == pgid && !proc.Zombie {
			living = append(living, pid)
		}
	}
	return living, true
}

// A CONTAINER BOX THAT SHARES THE HOST'S PROCESSES KILLS ITS JOB'S GROUP AND
// NOTHING ELSE. The start records the process group its exec leads. An
// end request reaches the script by its pid in the container, a pid not there
// is [ErrNotJobProcess], and the kill ends the job's group and spares the
// container's main process, which the read after it still execs beside.
//
// Mutation: kill the job's first process alone, past its recorded group, and a
// member of the job is left running; sweep by the start time where the box
// shares its processes, and the main process goes too.
func TestABoxSharingTheHostsProcessesKillsItsJobsGroupAlone(t *testing.T) {
	t.Parallel()
	rig := newContainerRig(t)
	heard, scriptFile := filepath.Join(rig.dir, "heard"), filepath.Join(rig.dir, "script.pid")
	handle, err := rig.box.StartBackground(t.Context(),
		"sh -c "+shellword.Quote("sleep 300 & "+trapsUSR1(heard, scriptFile))+" > /dev/null 2>&1", ExecOptions{})
	if err != nil {
		t.Fatalf("StartBackground: %v", err)
	}
	pid, _ := strconv.Atoi(handle)
	t.Cleanup(func() { _ = syscall.Kill(-pid, syscall.SIGKILL) })
	group := recordedGroup(t, rig, pid)
	script := readPID(t, scriptFile)
	// A stranger's process, started after the job, on the host both share.
	main := startMain(t)

	gone := exec.CommandContext(t.Context(), "true")
	if err := gone.Run(); err != nil {
		t.Fatal(err)
	}
	if err := rig.box.EndJob(t.Context(), handle, gone.Process.Pid); !errors.Is(err, ErrNotJobProcess) {
		t.Fatalf("an end request to a pid that is not there was answered %v, want ErrNotJobProcess", err)
	}
	if err := rig.box.EndJob(t.Context(), handle, 1); !errors.Is(err, ErrNotJobProcess) {
		t.Fatalf("an end request to pid 1 was answered %v, want ErrNotJobProcess", err)
	}
	if strings.Contains(rig.logged(), "kill -USR1 1 ") {
		t.Fatalf("pid 1 was sent the end request:\n%s", rig.logged())
	}
	// NAMING NO HANDLE, as a start that failed once its job began does.
	if err := rig.box.EndJob(t.Context(), "", script); err != nil {
		t.Fatalf("EndJob of the job's script: %v", err)
	}
	waitFor(t, 5*time.Second, func() bool {
		_, err := os.Stat(heard)
		return err == nil
	}, "the job's script never heard its end request")

	if err := rig.box.KillJob(t.Context(), handle); err != nil {
		t.Fatalf("KillJob: %v", err)
	}
	waitFor(t, 10*time.Second, func() bool {
		living, readable := livingIn(group)
		return readable && len(living) == 0
	}, "a process of the job's group outlived the kill")
	if proc, found, err := procgroup.Inspect(main); err != nil || !found || proc.Zombie {
		t.Fatalf("a process that was none of the job's went with it (%+v, %v, %v)", proc, found, err)
	}
}

// ownGroupEnv makes this test binary, re-executed, move to a process group of
// its own (no session's) and exec `/bin/sh -c` of the variable's value: a
// job's first process as a runtime whose exec makes no session leaves it
// ([startJobInOwnGroup]).
const ownGroupEnv = "CREWLET_SANDBOX_OWN_GROUP"

// An init rather than TestMain's dispatch, which every platform runs: leaving
// a process group is unix's alone, as this file is. It acts only with
// [ownGroupEnv] set, and never returns there.
func init() {
	script, ok := os.LookupEnv(ownGroupEnv)
	if !ok {
		return
	}
	if err := syscall.Setpgid(0, 0); err != nil {
		fmt.Fprintln(os.Stderr, "leaving the process group:", err)
		os.Exit(2)
	}
	_ = os.Unsetenv(ownGroupEnv)
	err := syscall.Exec("/bin/sh", []string{"sh", "-c", script}, os.Environ())
	fmt.Fprintln(os.Stderr, "becoming the job's shell:", err)
	os.Exit(2)
}

// startJobInOwnGroup starts script as a job in rig's container, its first
// process in a group no exec's session leads, with nothing recorded, as a
// start whose record failed leaves one on such a runtime. It answers the job's handle
// and its group, the first process's pid.
func startJobInOwnGroup(t *testing.T, rig containerRig, script string) (string, int) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	handle, err := rig.box.StartBackground(t.Context(),
		ownGroupEnv+"="+shellword.Quote(script)+" "+shellword.Quote(self)+" > /dev/null 2>&1", ExecOptions{})
	if err != nil {
		t.Fatalf("StartBackground: %v", err)
	}
	pid, _ := strconv.Atoi(handle)
	t.Cleanup(func() { _ = syscall.Kill(-pid, syscall.SIGKILL) })
	waitFor(t, 10*time.Second, func() bool {
		proc, found, err := procgroup.Inspect(pid)
		return err == nil && found && proc.Group == pid
	}, "the job's first process never left its exec's group")
	recordedGroup(t, rig, pid)
	if err := removeRecord(rig.box.layout, startRecord); err != nil {
		t.Fatal(err)
	}
	return handle, pid
}

// startJobWithNoGroupRecorded starts script as a job in rig's container, its
// first process in the group its exec's own session leads as runc makes it,
// and leaves it with nothing recorded, as a start whose record failed does. It
// answers the job's handle and that group.
func startJobWithNoGroupRecorded(t *testing.T, rig containerRig, script string) (string, int) {
	t.Helper()
	handle, err := rig.box.StartBackground(t.Context(), script+" > /dev/null 2>&1", ExecOptions{})
	if err != nil {
		t.Fatalf("StartBackground: %v", err)
	}
	pid, _ := strconv.Atoi(handle)
	group := recordedGroup(t, rig, pid)
	if err := removeRecord(rig.box.layout, startRecord); err != nil {
		t.Fatal(err)
	}
	return handle, group
}

// awaitMembers waits for group to hold at least n living processes.
func awaitMembers(t *testing.T, group, n int) {
	t.Helper()
	waitFor(t, 10*time.Second, func() bool {
		living, readable := livingIn(group)
		return readable && len(living) >= n
	}, fmt.Sprintf("the job's group never held %d living processes", n))
}

// A CONTAINER JOB THAT RECORDED NO GROUP IS KILLED BY THE GROUP ITS EXEC LEADS.
// Its first process is the runner's wrapper, the script and harness its
// children, so the kill reads off it the group its exec's session leads and
// kills all of it, the container's main process spared.
//
// Mutation: signal the first process alone, and the job's other processes
// outlive the kill.
func TestAContainerJobThatRecordedNoGroupIsKilledByTheGroupItsExecLeads(t *testing.T) {
	t.Parallel()
	rig := newContainerRig(t)
	main := startMain(t)
	handle, group := startJobWithNoGroupRecorded(t, rig,
		"sh -c "+shellword.Quote("sleep 300 & while :; do sleep 0.05; done"))
	awaitMembers(t, group, 2)

	if err := rig.box.KillJob(t.Context(), handle); err != nil {
		t.Fatalf("KillJob: %v", err)
	}
	waitFor(t, 10*time.Second, func() bool {
		living, readable := livingIn(group)
		return readable && len(living) == 0
	}, "a process of the job outlived the kill of a job that recorded no group")
	if proc, found, err := procgroup.Inspect(main); err != nil || !found || proc.Zombie {
		t.Fatalf("a process that was none of the job's went with it (%+v, %v, %v)", proc, found, err)
	}
}

// A CONTAINER JOB WHOSE GROUP NO EXEC LEADS IS SIGNALLED NOTHING. With no
// group recorded and none an exec's session leads, the box can name no group
// as the job's alone, and its first process alone is no kill of it: the kill
// signals nothing, says so ([ErrJobUnidentified]), and the job still reads as
// running.
//
// Mutation: signal the first process alone where no group is named, and the
// job reads as ended while its other processes run.
func TestAContainerJobWhoseGroupNoExecLeadsIsSignalledNothing(t *testing.T) {
	t.Parallel()
	rig := newContainerRig(t)
	// Two processes that stay: a member exiting by itself would read as one
	// the kill signalled.
	handle, pid := startJobInOwnGroup(t, rig, "sleep 300 & wait")
	awaitMembers(t, pid, 2)
	members, _ := livingIn(pid)

	if err := rig.box.KillJob(t.Context(), handle); !errors.Is(err, ErrJobUnidentified) {
		t.Fatalf("the kill of a job whose group no exec leads answered %v, want ErrJobUnidentified", err)
	}
	for _, member := range members {
		if running, err := procgrouptest.Running(member); err != nil || !running {
			t.Fatalf("process %d of the job was signalled by a kill that named no group of it (%v, %v)",
				member, running, err)
		}
	}
	if state, err := rig.box.Job(t.Context(), handle); err != nil || state != JobRunning {
		t.Fatalf("the job reads %q (%v) after a kill that signalled nothing, want it running", state, err)
	}
}

// boxPollRunner polls a job as internal/sandbox/executor's runner does (the
// wrapper's done marker, else the box's word on the first process), and its
// script answers no end request, as an older build's does not.
type boxPollRunner struct {
	*FakeRunner
	done string
}

func (r boxPollRunner) Poll(ctx context.Context, box Sandbox, handle RunHandle) (JobState, error) {
	if _, err := os.Stat(r.done); err == nil {
		return JobEnded, nil
	}
	return box.Job(ctx, handle.CommandID)
}

// awaitBeat waits, within the bound every start is given, for the file a
// job's script rewrites every 50 ms to change: the script working. A loaded
// runner delays a beat but never fakes one, so this waits as long as a beat
// needs rather than for a fixed window.
func awaitBeat(t *testing.T, path, what string) {
	t.Helper()
	before, _ := os.ReadFile(path) //nolint:gosec // the case's own file
	waitFor(t, 10*time.Second, func() bool {
		now, _ := os.ReadFile(path) //nolint:gosec // the case's own file
		return len(now) > 0 && string(now) != string(before)
	}, what)
}

// A CONTAINER JOB WITH NO GROUP RECORDED IS READ OVER ONLY ONCE IT IS. The read
// ending a job whose script answers no request and recorded no group takes its
// session final only when the job is over: killed whole by the group its exec
// leads; or, where no exec leads one, signalled nothing and taken as it
// stands, not final, while its script works on, as the log says.
//
// That the script works on is a beat ([awaitBeat]); that it is gone is its
// group holding no living process. A window with no beat proves neither.
//
// Mutation: kill a job with no group recorded by its first process alone, and
// the read takes the job for over, final, while its script still runs.
func TestAContainerJobWithNoGroupRecordedIsReadOverOnlyOnceItIs(t *testing.T) {
	for name, ownGroup := range map[string]bool{"its exec's group": false, "a group no exec leads": true} {
		t.Run(name, func(t *testing.T) {
			logs := captureLogs(t)
			rig := newContainerRig(t)
			beat, done := filepath.Join(rig.dir, "beat"), filepath.Join(rig.dir, "done")
			// The runner's wrapper: the script its child, the done marker
			// written once the script exits.
			wrapper := "sh -c " + shellword.Quote("while :; do date +%s%N > "+shellword.Quote(beat)+"; sleep 0.05; done") +
				"; echo $? > " + shellword.Quote(done)
			var handle string
			group := 0
			if ownGroup {
				handle, _ = startJobInOwnGroup(t, rig, wrapper)
			} else {
				handle, group = startJobWithNoGroupRecorded(t, rig, "sh -c "+shellword.Quote(wrapper))
				// The group holds wrapper and script, so its being empty
				// after the read is the job's end.
				awaitMembers(t, group, 2)
			}
			awaitBeat(t, beat, "the job's script never beat")

			runner := boxPollRunner{FakeRunner: NewFakeRunner("older"), done: done}
			runner.Unheard = true
			coord := &Coordinator{endWait: time.Second, endPoll: 10 * time.Millisecond}
			over := coord.endJob(t.Context(), PendingRun{TurnID: "t1", SandboxID: "box1", CommandID: handle},
				rig.box, runner, nil)
			at := readCapture(BoxReadStop, Result{}, over)

			if ownGroup {
				if over || at.final || !at.pack {
					t.Fatalf("a job its kill signalled nothing of read over %v, its capture final %v and packed "+
						"now %v; want it still running, taken as it stands", over, at.final, at.pack)
				}
				awaitBeat(t, beat, "the premise: the job's script stopped working though nothing of it was signalled")
				for _, line := range []string{"sandbox_job_unidentified", "sandbox_job_unended"} {
					if !strings.Contains(logs.String(), line) {
						t.Errorf("the read did not say %s:\n%s", line, logs.String())
					}
				}
				return
			}
			if !over || !at.final {
				t.Fatalf("a job killed whole read over %v, its capture final %v; want both", over, at.final)
			}
			waitFor(t, 10*time.Second, func() bool {
				living, readable := livingIn(group)
				return readable && len(living) == 0
			}, "the read took the job for over while a process of it, its script's or its wrapper's, still runs")
		})
	}
}
