package boxhelpertest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/prereqtest"
)

// psTimeout bounds one ps: it answers at once, so past this it hangs.
const psTimeout = 10 * time.Second

// errNoCommandLine is a process with no command line to read: gone, exited, a
// kernel thread, started with none, or one the kernel hides from this account.
var errNoCommandLine = errors.New("no command line")

// startsWithin is how long one reading of command lines waits, in all, for
// processes still starting their programs: 0.9 s is the longest measured,
// under four busy loops a core, so past a minute something holds one, never a
// slow machine.
const startsWithin = time.Minute

// linuxProcs is the processes of a Linux host: proc is its /proc, or a case's
// stand-in for one, and within bounds a reading as [startsWithin] says.
type linuxProcs struct {
	proc   fs.FS
	within time.Duration
}

var hostProcs = linuxProcs{proc: os.DirFS("/proc"), within: startsWithin}

// commandLine is the arguments the kernel holds for pid, executable first:
// exactly, from /proc, on Linux, unless the process rewrote its title into
// one string, as Chromium does in its new headless mode; elsewhere, and
// then, that one line split on spaces, which is exact for arguments holding
// no space. A process with none is errNoCommandLine.
//
// ONLY LINUX SHOWS A STARTING PROCESS WITH NONE ([linuxProcs.args]): macOS's
// ps showed 43,539 processes, each read as its Start returned, by their own.
func commandLine(pid int) ([]string, error) {
	if runtime.GOOS == "linux" {
		return hostProcs.args(pid, time.Now().Add(hostProcs.within))
	}
	ctx, cancel := context.WithTimeout(context.Background(), psTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "/bin/ps", "-ww", "-o", "command=", "-p", strconv.Itoa(pid)).Output()
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit) && ctx.Err() == nil:
		return nil, fmt.Errorf("pid %d: %w: ps lists no such process", pid, errNoCommandLine)
	case err != nil:
		return nil, fmt.Errorf("ps of pid %d: %w", pid, err)
	}
	return strings.Split(strings.TrimSpace(string(out)), " "), nil
}

// args is [commandLine] on Linux. An execve empties the command line as it
// takes the old program's memory and fills it once it has laid out the new
// one's, and [exec.Cmd.Start] returns between the two: so an empty one is read
// again, no later than until, unless the process's own record says it has none.
func (p linuxProcs) args(pid int, until time.Time) ([]string, error) {
	dir := strconv.Itoa(pid)
	for {
		raw, err := p.read(dir + "/cmdline")
		if err != nil {
			return nil, fmt.Errorf("pid %d: %w", pid, err)
		}
		if len(raw) == 0 {
			if raw, err = p.unnamed(dir); err != nil {
				return nil, fmt.Errorf("pid %d: %w", pid, err)
			}
		}
		if len(raw) > 0 {
			args := strings.Split(strings.TrimSuffix(string(raw), "\x00"), "\x00")
			if len(args) == 1 {
				args = strings.Split(args[0], " ")
			}
			return args, nil
		}
		if time.Now().After(until) { //fixedwait:measure a poll's own deadline: its caller fails or reports the error
			return nil, fmt.Errorf("pid %d has not exited, and its command line still reads empty %s on: it is "+
				"still starting its program, or ending", pid, p.within)
		}
		time.Sleep(pollEvery) //fixedwait:liveness
	}
}

// unnamed judges the process dir names, whose command line read empty, by its
// stat line, whose fields are numbered as proc(5) numbers them: the command
// line another of its threads still shows, where the main one has exited and
// it runs on; nothing yet, where it is starting its program or exiting; and
// errNoCommandLine, where none will come.
//
// A kernel thread (field 9's flags) reads empty for good, and a host lists
// hundreds. So does a process whose execve set out no arguments (fields 48 and
// 49, arg_start and arg_end, equal), said only once start_code, field 26, is
// set, which the kernel does after them.
func (p linuxProcs) unnamed(dir string) ([]byte, error) {
	const stateField, flagsField, threadsField, codeField, startField, endField = 3, 9, 20, 26, 48, 49
	const kernelThread = 0x00200000 // PF_KTHREAD, include/linux/sched.h
	stat, err := p.read(dir + "/stat")
	if err != nil {
		return nil, err
	}
	// The command, field 2, may hold spaces and parentheses.
	fields := strings.Fields(string(stat[bytes.LastIndexByte(stat, ')')+1:]))
	if len(fields) <= endField-stateField {
		return nil, fmt.Errorf("its stat line holds %d fields after its command: %q", len(fields), stat)
	}
	field := func(n int) string { return fields[n-stateField] }
	flags, err := strconv.ParseUint(field(flagsField), 10, 32)
	if err != nil {
		return nil, fmt.Errorf("its stat line's flags, %q, are no number", field(flagsField))
	}
	switch {
	case flags&kernelThread != 0:
		return nil, fmt.Errorf("%w: a kernel thread", errNoCommandLine)
	case field(stateField) == "Z" && field(threadsField) != "1" && field(threadsField) != "0":
		// The state is the main thread's alone (internal/procgroup's
		// parseProcStat says why).
		return p.otherThreads(dir)
	case strings.Contains("ZXx", field(stateField)):
		return nil, fmt.Errorf("%w: it has exited", errNoCommandLine)
	case field(codeField) != "0" && field(startField) == field(endField):
		return nil, fmt.Errorf("%w: it was started with none", errNoCommandLine)
	}
	return nil, nil
}

// otherThreads is the command line as the first of the process's threads that
// still holds it shows it, or nothing.
func (p linuxProcs) otherThreads(dir string) ([]byte, error) {
	threads, err := fs.ReadDir(p.proc, dir+"/task")
	if err != nil {
		return nil, gone(err)
	}
	for _, thread := range threads {
		raw, err := p.read(dir + "/task/" + thread.Name() + "/cmdline")
		if len(raw) > 0 || (err != nil && !errors.Is(err, errNoCommandLine)) {
			return raw, err
		}
	}
	return nil, nil
}

// read reads one file of proc, a process that is gone or hidden being
// errNoCommandLine.
func (p linuxProcs) read(name string) ([]byte, error) {
	raw, err := fs.ReadFile(p.proc, name)
	return raw, gone(err)
}

// gone is err, as errNoCommandLine where it says that the process is gone, by
// its entry missing or by ESRCH, a read's answer once it is reaped between the
// open and the read, or that the kernel hides it.
func gone(err error) error {
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ESRCH) || errors.Is(err, fs.ErrPermission) {
		return fmt.Errorf("%w: %w", errNoCommandLine, err)
	}
	return err
}

// carrying is [processesCarrying] on Linux.
func (p linuxProcs) carrying(arg string) ([]int, error) {
	entries, err := fs.ReadDir(p.proc, ".")
	if err != nil {
		return nil, err
	}
	var pids []int
	var errs []error
	until := time.Now().Add(p.within)
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		args, err := p.args(pid, until)
		switch {
		case errors.Is(err, errNoCommandLine):
		case err != nil:
			errs = append(errs, err)
		case slices.Contains(args[1:], arg):
			pids = append(pids, pid)
		}
	}
	return pids, errors.Join(errs...)
}

// processesCarrying is every process whose arguments hold arg, as commandLine
// reads them: from /proc on Linux, one process at a time, one with no command
// line passed over and one that could not be told named in the error beside
// the rest; elsewhere from one ps of every process.
func processesCarrying(arg string) ([]int, error) {
	if runtime.GOOS == "linux" {
		return hostProcs.carrying(arg)
	}
	var pids []int
	ctx, cancel := context.WithTimeout(context.Background(), psTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "/bin/ps", "-A", "-ww", "-o", "pid=,command=").Output()
	if err != nil {
		return nil, fmt.Errorf("ps of every process: %w", err)
	}
	for _, line := range strings.Split(string(out), "\n") {
		pid, command, _ := strings.Cut(strings.TrimSpace(line), " ")
		args := strings.Fields(command)
		if n, err := strconv.Atoi(pid); err == nil && len(args) > 1 && slices.Contains(args[1:], arg) {
			pids = append(pids, n)
		}
	}
	return pids, nil
}

// Argv is the arguments the kernel holds for the process pid, a browser the
// case laid out as executable, after its executable: exact on Linux, and on
// macOS ps's line with executable stripped as a prefix it knows, the rest
// split on single spaces, exact for switches and paths holding no space.
func Argv(t testing.TB, pid int, executable string) []string {
	t.Helper()
	if runtime.GOOS == "linux" {
		args, err := commandLine(pid)
		if err != nil {
			t.Fatal(err)
		}
		return args[1:]
	}
	ctx, cancel := context.WithTimeout(t.Context(), psTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "/bin/ps", "-ww", "-o", "command=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		t.Fatalf("ps of pid %d: %v", pid, err)
	}
	rest, ok := strings.CutPrefix(strings.TrimSpace(string(out)), executable+" ")
	if !ok {
		t.Fatalf("pid %d runs %q, not %s", pid, out, executable)
	}
	return strings.Split(rest, " ")
}

// EnvironNames is the name of every variable in pid's environment as the
// kernel holds it, read from /proc; on another platform, which keeps it from
// another process, it is the error ErrNoEnviron.
func EnvironNames(pid int) ([]string, error) {
	if runtime.GOOS != "linux" {
		return nil, ErrNoEnviron
	}
	raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/environ")
	if err != nil {
		return nil, err
	}
	var names []string
	for _, kv := range bytes.Split(bytes.TrimSuffix(raw, []byte{0}), []byte{0}) {
		name, _, _ := strings.Cut(string(kv), "=")
		names = append(names, name)
	}
	return names, nil
}

// ErrNoEnviron is a platform that does not show a process's environment.
var ErrNoEnviron = errors.New("boxhelpertest: only Linux shows another process's environment")

// SandboxRuns is whether Chromium's own sandbox can start on this host, told
// independently of the helper: on Linux whether an unprivileged process can
// make a user namespace and map itself root in it, as Chromium's namespace
// sandbox does (`unshare --user --map-root-user true`), which Ubuntu's
// AppArmor restriction, user namespaces turned off or a container's seccomp
// profile each refuse; on macOS always, since its sandbox needs none.
func SandboxRuns(t testing.TB) bool {
	t.Helper()
	if runtime.GOOS != "linux" {
		return true
	}
	unshare := prereqtest.OnPath(t, "unshare", "it tells whether Chromium's own sandbox can start on this host",
		"install util-linux, which every Linux distribution ships")
	ctx, cancel := context.WithTimeout(t.Context(), psTimeout)
	defer cancel()
	return exec.CommandContext(ctx, unshare, "--user", "--map-root-user", "true").Run() == nil
}

// SandboxCause is the first cause this host shows for a sandbox that
// [SandboxRuns] says cannot start, read here from what the kernel says, so a
// case holds the cause the helper names to it: root; Ubuntu's AppArmor
// restriction on unprivileged user namespaces; user namespaces turned off; a
// seccomp filter on this process, which a box's processes inherit; else
// unknown.
func SandboxCause() browser.EnsureCause {
	read := func(file string) string {
		raw, err := os.ReadFile(file)
		if err != nil {
			return ""
		}
		return strings.TrimSpace(string(raw))
	}
	switch {
	case os.Getuid() == 0:
		return browser.CauseRoot
	case read("/proc/sys/kernel/apparmor_restrict_unprivileged_userns") == "1":
		return browser.CauseAppArmor
	case read("/proc/sys/user/max_user_namespaces") == "0" || read("/proc/sys/kernel/unprivileged_userns_clone") == "0":
		return browser.CauseUserns
	case slices.Contains(strings.Split(read("/proc/self/status"), "\n"), "Seccomp:\t2"):
		return browser.CauseSeccomp
	}
	return browser.CauseUnknown
}
