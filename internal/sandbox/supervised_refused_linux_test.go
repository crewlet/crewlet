package sandbox

import (
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"

	"github.com/crewlet/crewlet/internal/logging"
)

// refusedEnv runs [TestAHostThatRefusesASubreaperSaysSo] again in a process of
// its own, which refuses itself the call first: a filter is for good.
const refusedEnv = "CREWLET_TEST_REFUSE_SUBREAPER"

// A HOST THAT REFUSES A SUPERVISOR ITS CALL SAYS SO, where a cell's readiness is
// read and once in the engine's log: the filter here refuses the value a
// supervisor asks with and allows the one that changes nothing, so a probe of
// the second would call the host whole. Its jobs run all the same.
//
// Mutation: probe with 0; drop the log, or say it for every job; fail the start.
func TestAHostThatRefusesASubreaperSaysSo(t *testing.T) {
	t.Parallel()
	if os.Getenv(refusedEnv) == "" {
		cmd := exec.CommandContext(t.Context(), SelfExe(), "-test.run=^TestAHostThatRefusesASubreaperSaysSo$", "-test.v")
		cmd.Env = append(os.Environ(), refusedEnv+"=1")
		out, err := cmd.CombinedOutput()
		if err != nil || !strings.Contains(string(out), "--- PASS: TestAHostThatRefusesASubreaperSaysSo") {
			t.Fatalf("the case in its own process: %v\n%s", err, out)
		}
		if said := strings.Count(string(out), "local_sandbox_job_unsupervised"); said != 1 {
			t.Fatalf("the log says it %d times for two jobs, want once:\n%s", said, out)
		}
		return
	}

	refuseSubreaper(t)
	if err := unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 0, 0, 0, 0); err != nil {
		t.Fatalf("the premise, a filter that allows the call with 0: %v", err)
	}
	logging.Configure(slog.LevelWarn, logging.FormatText, os.Stderr)
	got := ProbeDirect(t.TempDir(), nil)
	if !got.Ready || !strings.Contains(got.Detail, "refused PR_SET_CHILD_SUBREAPER") {
		t.Errorf("the cell reads %+v, want it ready and naming the refusal", got)
	}
	for range 2 {
		box := mustCreate(t, newDirect(t), Spec{})
		ran := filepath.Join(t.TempDir(), "ran")
		if _, err := box.StartBackground(t.Context(), "echo ran > "+ran, ExecOptions{}); err != nil {
			t.Fatalf("StartBackground: %v", err)
		}
		waitFor(t, 20*time.Second, func() bool { return fileSize(ran) > 0 }, "the job never ran")
	}
}

// refuseSubreaper has the kernel refuse this process, and all it starts,
// PR_SET_CHILD_SUBREAPER with 1, and nothing else.
func refuseSubreaper(t *testing.T) {
	t.Helper()
	// The low halves of the call's number and its first two arguments, in
	// struct seccomp_data on a little-endian machine.
	const number, option, value = 0, 16, 24
	load := func(at uint32) unix.SockFilter {
		return unix.SockFilter{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: at}
	}
	// is goes on where what was loaded is k, and otherwise skips to the allowance.
	is := func(k uint32, skip uint8) unix.SockFilter {
		return unix.SockFilter{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, Jf: skip, K: k}
	}
	ret := func(k uint32) unix.SockFilter { return unix.SockFilter{Code: unix.BPF_RET | unix.BPF_K, K: k} }
	filter := []unix.SockFilter{
		load(number), is(unix.SYS_PRCTL, 5),
		load(option), is(unix.PR_SET_CHILD_SUBREAPER, 3),
		load(value), is(1, 1),
		ret(unix.SECCOMP_RET_ERRNO | uint32(unix.EPERM)),
		ret(unix.SECCOMP_RET_ALLOW),
	}
	prog := unix.SockFprog{Len: uint16(len(filter)), Filter: &filter[0]}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		t.Fatalf("no new privileges: %v", err)
	}
	// On every thread of this process, whichever starts the next one.
	if _, _, errno := unix.Syscall(unix.SYS_SECCOMP, unix.SECCOMP_SET_MODE_FILTER,
		unix.SECCOMP_FILTER_FLAG_TSYNC, uintptr(unsafe.Pointer(&prog))); errno != 0 { //nolint:gosec // the call's own argument
		t.Fatalf("installing the filter: %v", errno)
	}
	runtime.KeepAlive(filter)
}
