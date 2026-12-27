package host

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"unsafe"

	"golang.org/x/sys/unix"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// confine gives up every file but those a worker still reads, and starts this binary
// again as the same worker, which is then held as a whole from its first instruction:
// Landlock holds one thread and what that thread starts, and Go cannot run a call on
// every thread of a binary that loads C libraries, as this one does for its database
// ([syscall.AllThreadsSyscall] refuses). It returns only where it failed.
func confine(s settings) error {
	// The thread that is held is the one that starts the binary again.
	runtime.LockOSThread()
	yield()
	if err := keepDescriptors(); err != nil {
		return err
	}
	// What a worker holds is a company's, so none of it is written to a core file.
	if err := unix.Setrlimit(unix.RLIMIT_CORE, &unix.Rlimit{}); err != nil {
		return fmt.Errorf("giving up core files: %w", err)
	}
	// The kernel then ends a worker before it ends the engine.
	if _, err := sandbox.RaiseOOMScoreAsBox(); err != nil {
		return err
	}
	// For good where it only compiles, and else until its engine knows what the
	// program holds. This start of the binary stands for the next, give or take a
	// piece of heap: behind Landlock that one cannot read what it has mapped.
	if err := hold(os.Getpid(), s.room, s.compile); err != nil {
		return err
	}
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return fmt.Errorf("giving up new privileges: %w", err)
	}
	wall, err := landlock(s.dir, s.compile)
	if err != nil {
		return err
	}
	s.again, s.wall = true, wall
	err = unix.Exec(sandbox.SelfExe(), append([]string{os.Args[0], WorkerCommand}, s.args()...), os.Environ())
	return fmt.Errorf("starting itself again: %w", err)
}

// keepDescriptors has every descriptor past the standard three closed when this
// process starts itself again. The engine opens each of its own that way, so this is
// for one of a library's.
func keepDescriptors() error {
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		return fmt.Errorf("listing its descriptors: %w", err)
	}
	for _, e := range entries {
		if fd, err := strconv.Atoi(e.Name()); err == nil && fd > 2 {
			unix.CloseOnExec(fd)
		}
	}
	return nil
}

// landlock leaves this thread, and what it starts, no file but this binary with what
// it is linked to and dir, no TCP, and no signal to a process outside. It returns what
// it is called where a person reads it, or nothing on a kernel that has none.
func landlock(dir string, writes bool) (string, error) {
	version, _, errno := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, 0, 0, unix.LANDLOCK_CREATE_RULESET_VERSION)
	if errno != 0 {
		// Older than Linux 5.13, not compiled in, not switched on, or kept
		// from a container. The filter still stands ([giveUp]).
		return "", nil
	}
	// Each version of it knows more, and refuses a ruleset that names what it does
	// not know.
	size := uintptr(8)
	rules := unix.LandlockRulesetAttr{Handled_access_fs: unix.LANDLOCK_ACCESS_FS_MAKE_SYM<<1 - 1}
	if version >= 2 {
		rules.Handled_access_fs |= unix.LANDLOCK_ACCESS_FS_REFER
	}
	if version >= 3 {
		rules.Handled_access_fs |= unix.LANDLOCK_ACCESS_FS_TRUNCATE
	}
	if version >= 4 {
		size = 16
		rules.Handled_access_net = unix.LANDLOCK_ACCESS_NET_BIND_TCP | unix.LANDLOCK_ACCESS_NET_CONNECT_TCP
	}
	if version >= 5 {
		rules.Handled_access_fs |= unix.LANDLOCK_ACCESS_FS_IOCTL_DEV
	}
	if version >= 6 {
		size = 24
		rules.Scoped = unix.LANDLOCK_SCOPE_ABSTRACT_UNIX_SOCKET | unix.LANDLOCK_SCOPE_SIGNAL
	}
	set, _, errno := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, uintptr(unsafe.Pointer(&rules)), size, 0)
	if errno != 0 {
		return "", fmt.Errorf("making a Landlock ruleset: %w", errno)
	}
	defer func() { _ = unix.Close(int(set)) }()

	linked, err := executable()
	if err != nil {
		return "", err
	}
	for _, file := range linked {
		if err := leave(int(set), file, unix.LANDLOCK_ACCESS_FS_READ_FILE|unix.LANDLOCK_ACCESS_FS_EXECUTE); err != nil {
			return "", err
		}
	}
	// What a dynamic loader reads to find those files.
	for _, file := range []string{"/etc/ld.so.cache", "/etc/ld.so.preload", "/etc/ld-musl-" + muslArch + ".path"} {
		if err := leave(int(set), file, unix.LANDLOCK_ACCESS_FS_READ_FILE); err != nil && !errors.Is(err, unix.ENOENT) {
			return "", err
		}
	}
	folder := uint64(unix.LANDLOCK_ACCESS_FS_READ_FILE | unix.LANDLOCK_ACCESS_FS_READ_DIR)
	if writes {
		folder |= unix.LANDLOCK_ACCESS_FS_WRITE_FILE | unix.LANDLOCK_ACCESS_FS_REMOVE_FILE |
			unix.LANDLOCK_ACCESS_FS_MAKE_REG | unix.LANDLOCK_ACCESS_FS_MAKE_DIR |
			rules.Handled_access_fs&unix.LANDLOCK_ACCESS_FS_TRUNCATE
	}
	if err := leave(int(set), dir, folder); err != nil {
		return "", err
	}
	if _, _, errno = unix.Syscall(unix.SYS_LANDLOCK_RESTRICT_SELF, set, 0, 0); errno != 0 {
		return "", fmt.Errorf("holding itself to a Landlock ruleset: %w", errno)
	}
	return "landlock-" + strconv.Itoa(int(version)), nil
}

// leave has a ruleset allow access to path, and to what is under it.
func leave(set int, path string, access uint64) error {
	fd, err := unix.Open(path, unix.O_PATH|unix.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("opening %s for a Landlock rule: %w", path, err)
	}
	defer func() { _ = unix.Close(fd) }()
	rule := unix.LandlockPathBeneathAttr{Allowed_access: access, Parent_fd: int32(fd)} //nolint:gosec // a descriptor
	if _, _, errno := unix.Syscall6(unix.SYS_LANDLOCK_ADD_RULE, uintptr(set), unix.LANDLOCK_RULE_PATH_BENEATH,
		uintptr(unsafe.Pointer(&rule)), 0, 0, 0); errno != 0 {
		return fmt.Errorf("a Landlock rule for %s: %w", path, errno)
	}
	return nil
}

// executable is this binary and the files it is linked to: its loader and the
// libraries that one mapped.
func executable() ([]string, error) {
	maps, err := os.Open("/proc/self/maps")
	if err != nil {
		return nil, fmt.Errorf("reading what this binary is linked to: %w", err)
	}
	defer func() { _ = maps.Close() }()
	self, err := os.Readlink("/proc/self/exe")
	if err != nil {
		return nil, fmt.Errorf("reading what this binary is: %w", err)
	}
	files := []string{sandbox.SelfExe()}
	for lines := bufio.NewScanner(maps); lines.Scan(); {
		// An address, its rights, an offset, a device, an inode, and a path.
		fields := strings.SplitN(lines.Text(), " ", 6)
		if len(fields) < 6 || !strings.Contains(fields[1], "x") {
			continue
		}
		path := strings.TrimSpace(fields[5])
		if filepath.IsAbs(path) && path != self && !slices.Contains(files, path) {
			files = append(files, path)
		}
	}
	return files, nil
}

// refuseStarts has this process open no socket and start no program, from before it
// reads a module's. It is what Landlock leaves out: that knows TCP alone, which a
// socket for multipath TCP, or for UDP, is not, and a kernel can be without it.
func refuseStarts() error {
	return seccomp(slices.Concat(ownNumbers, each(refuse, unix.SYS_SOCKET, unix.SYS_EXECVE, unix.SYS_EXECVEAT, unix.SYS_PTRACE,
		// What makes calls of its own, past any filter, and what opens a
		// process or a program to this one.
		unix.SYS_IO_URING_SETUP, unix.SYS_BPF, unix.SYS_PIDFD_OPEN, unix.SYS_PROCESS_VM_READV, unix.SYS_PROCESS_VM_WRITEV),
		[]unix.SockFilter{bpfEnd(allow)}))
}

// giveUp leaves this process the system calls a Go program makes to run on what it
// already has, and refuses every other: it opens nothing, connects nowhere, starts
// nothing, and maps no memory it could write code to. It holds every thread, is never
// undone, and returns what it is called where a person reads it.
//
// A LIST OF WHAT IS ALLOWED, since a list of what is not would let through each call
// Linux has yet to grow.
func giveUp() (string, error) {
	if err := seccomp(computing(uint32(os.Getpid()))); err != nil { //nolint:gosec // a process id
		return "", err
	}
	// Asked, not assumed: a program runs only behind a filter seen to refuse.
	if fd, err := unix.Open("/", unix.O_RDONLY|unix.O_CLOEXEC, 0); !errors.Is(err, unix.EPERM) {
		return "", fmt.Errorf("the system call filter let it open a file (descriptor %d, %w)", fd, err)
	}
	if fd, err := unix.Socket(unix.AF_INET, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, 0); !errors.Is(err, unix.EPERM) {
		return "", fmt.Errorf("the system call filter let it open a socket (descriptor %d, %w)", fd, err)
	}
	return "seccomp", nil
}

// seccomp has the kernel run prog for each system call of every thread of this process
// from now on, beside those it runs already: the strictest answer counts.
func seccomp(prog []unix.SockFilter) error {
	arg := unix.SockFprog{Len: uint16(len(prog)), Filter: &prog[0]} //nolint:gosec // some seventy instructions
	thread, _, errno := unix.Syscall(unix.SYS_SECCOMP, unix.SECCOMP_SET_MODE_FILTER, unix.SECCOMP_FILTER_FLAG_TSYNC,
		uintptr(unsafe.Pointer(&arg)))
	if errno != 0 {
		return fmt.Errorf("setting a system call filter: %w", errno)
	}
	if thread != 0 {
		return fmt.Errorf("setting a system call filter: thread %d is not held by it", thread)
	}
	return nil
}

// allowed are the calls a worker makes whatever their arguments. The most frequent
// come first, since the kernel goes down the list for each call.
var allowed = []uintptr{
	unix.SYS_FUTEX, unix.SYS_READ, unix.SYS_WRITE, unix.SYS_EPOLL_PWAIT, unix.SYS_NANOSLEEP, unix.SYS_SCHED_YIELD,
	unix.SYS_MADVISE, unix.SYS_MUNMAP, unix.SYS_GETPID, unix.SYS_GETTID, unix.SYS_CLOCK_GETTIME, unix.SYS_GETRANDOM,
	unix.SYS_CLOCK_NANOSLEEP, unix.SYS_RESTART_SYSCALL, unix.SYS_MINCORE,
	unix.SYS_CLOSE, unix.SYS_EPOLL_CREATE1, unix.SYS_EPOLL_CTL, unix.SYS_EVENTFD2,
	unix.SYS_RT_SIGRETURN, unix.SYS_RT_SIGPROCMASK, unix.SYS_RT_SIGACTION, unix.SYS_SIGALTSTACK,
	unix.SYS_SET_ROBUST_LIST, unix.SYS_RSEQ, unix.SYS_SCHED_GETAFFINITY, unix.SYS_EXIT, unix.SYS_EXIT_GROUP,
}

// The answers a filter gives. A C library that hears unknown of clone3 starts its
// threads with clone, whose flags a filter can read.
const (
	allow   = unix.SECCOMP_RET_ALLOW
	refuse  = unix.SECCOMP_RET_ERRNO | uint32(unix.EPERM)
	unknown = unix.SECCOMP_RET_ERRNO | uint32(unix.ENOSYS)
)

// Where the kernel puts a call's number and its architecture, for [bpfLoad].
const callNumber, callArchitecture = 0, 4

// argument is where it puts the low half of argument n, on a little-endian machine.
func argument(n uint32) uint32 { return 16 + 8*n }

// bpfLoad loads the word at a place of a call.
func bpfLoad(at uint32) unix.SockFilter {
	return unix.SockFilter{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: at}
}

// bpfWhen skips `not` instructions where the loaded word is not k.
func bpfWhen(k uint32, not uint8) unix.SockFilter {
	return unix.SockFilter{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, K: k, Jf: not}
}

// bpfAny skips them where it has none of k's bits.
func bpfAny(k uint32, not uint8) unix.SockFilter {
	return unix.SockFilter{Code: unix.BPF_JMP | unix.BPF_JSET | unix.BPF_K, K: k, Jf: not}
}

// bpfEnd answers the call.
func bpfEnd(how uint32) unix.SockFilter {
	return unix.SockFilter{Code: unix.BPF_RET | unix.BPF_K, K: how}
}

// ownNumbers begins a filter: it ends a process that makes a call by another number
// than this architecture's own for it, which no filter here would know, and loads the
// number.
var ownNumbers = []unix.SockFilter{bpfLoad(callArchitecture),
	{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, K: auditArch, Jt: 1}, bpfEnd(unix.SECCOMP_RET_KILL_PROCESS),
	bpfLoad(callNumber), bpfAny(otherNumbers, 1), bpfEnd(unix.SECCOMP_RET_KILL_PROCESS)}

// each answers one way for each of the calls.
func each(how uint32, calls ...uintptr) (prog []unix.SockFilter) {
	for _, nr := range calls {
		prog = append(prog, bpfWhen(uint32(nr), 1), bpfEnd(how)) //nolint:gosec // a call's number
	}
	return prog
}

// computing is the filter [giveUp] sets for process pid.
func computing(pid uint32) []unix.SockFilter {
	prog := slices.Concat(ownNumbers, each(allow, allowed...))
	for _, nr := range []uint32{unix.SYS_MMAP, unix.SYS_MPROTECT} {
		prog = append(prog, bpfWhen(nr, 4), bpfLoad(argument(2)), bpfAny(unix.PROT_EXEC, 1), bpfEnd(refuse), bpfEnd(allow))
	}
	return append(prog,
		bpfWhen(unix.SYS_CLONE, 4), bpfLoad(argument(0)), bpfAny(unix.CLONE_THREAD, 1), bpfEnd(allow), bpfEnd(refuse),
		bpfWhen(unix.SYS_TGKILL, 4), bpfLoad(argument(0)), bpfWhen(pid, 1), bpfEnd(allow), bpfEnd(refuse),
		bpfWhen(unix.SYS_CLONE3, 1), bpfEnd(unknown),
		bpfEnd(refuse))
}
