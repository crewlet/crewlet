package walled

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

// StartAgain gives up what this process has but for keep, and starts this binary again
// with the arguments that argv makes of the wall's name and of what [Keep].Dir is called from
// then on. That one is held as a whole from its first instruction: Landlock holds one thread
// and what that thread starts, as giving up root's rights does, and Go cannot run a call on
// every thread of a binary that loads C libraries, as this one does for its database
// ([syscall.AllThreadsSyscall] refuses). It returns only where it failed.
func StartAgain(keep Keep, argv func(wall, dir string) []string) error {
	// The thread that is held is the one that starts the binary again.
	runtime.LockOSThread()
	if !keep.Prompt {
		yield()
	}
	if err := keepDescriptors(); err != nil {
		return err
	}
	// What a process like this holds is a company's, so none of it is written to a
	// core file.
	if err := unix.Setrlimit(unix.RLIMIT_CORE, &unix.Rlimit{}); err != nil {
		return fmt.Errorf("giving up core files: %w", err)
	}
	// The kernel then ends it before it ends the engine.
	if _, err := sandbox.RaiseOOMScoreAsBox(); err != nil {
		return err
	}
	// This start of the binary stands for the next, give or take a piece of heap:
	// behind Landlock that one cannot read what it has mapped.
	if keep.Room > 0 {
		if err := Hold(os.Getpid(), keep.Room, keep.Good); err != nil {
			return err
		}
	}
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return fmt.Errorf("giving up new privileges: %w", err)
	}
	var err error
	if keep.Dir, err = giveUpRights(keep.Dir); err != nil {
		return err
	}
	wall, err := landlock(keep)
	if err != nil {
		return err
	}
	if wall == "" && keep.Must {
		return ErrNoLock
	}
	err = unix.Exec(sandbox.SelfExe(), append([]string{os.Args[0]}, argv(wall, keep.Dir)...), os.Environ())
	if errors.Is(err, unix.EACCES) {
		self, _ := os.Readlink(sandbox.SelfExe())
		err = fmt.Errorf("%w: %s has to be root's own, or executable for everybody (chmod a+x)", err, self)
	}
	return fmt.Errorf("starting itself again, with no right of root's: %w", err)
}

// giveUpRights leaves this thread, and what it starts, none of root's rights
// (capabilities(7)), whether its engine has them all or the one to listen at port 25. New
// privileges have to be given up before: a program that root starts would else have them all
// again. What it could be given (its bounding set) stays, since the kernel starts no binary
// that has a right of its own, by setcap, where that is not in there.
//
// Root gets through somebody else's closed folders by such a right, so the process first goes
// to dir, and what is returned names that without a way there.
func giveUpRights(dir string) (string, error) {
	// Read here, since capget leaves out what an AppArmor profile keeps from use.
	own, err := os.ReadFile("/proc/thread-self/status")
	if err != nil {
		return "", fmt.Errorf("reading which of root's rights it has: %w", err)
	}
	// An ordinary user has none, and a service's filter can end him for the call.
	if !entitled(own) {
		return dir, nil
	}
	if dir != "" {
		if err := unix.Chdir(dir); err != nil {
			return "", fmt.Errorf("going to its folder %s: %w", dir, err)
		}
		dir = Here
	}
	version := unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}
	var none [2]unix.CapUserData // of the 64 there can be, in two halves
	if err := unix.Capset(&version, &none[0]); err != nil {
		return "", fmt.Errorf("giving up root's rights, for which a filter around the engine has to let it call capset: %w", err)
	}
	return dir, nil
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

// landlockVersion is how much this kernel's Landlock knows, or why there is none:
// Linux is older than 5.13, does not have it compiled in or switched on, or something
// keeps it from this process.
func landlockVersion() (int, error) {
	version, _, errno := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, 0, 0, unix.LANDLOCK_CREATE_RULESET_VERSION)
	if errno != 0 {
		return 0, errno
	}
	return int(version), nil
}

// landlock leaves this thread, and what it starts, no file but this binary with what
// it is linked to and those of keep, no TCP, and no signal to a process outside. It returns
// what it is called where a person reads it, or nothing on a kernel that has none.
func landlock(keep Keep) (string, error) {
	version, err := landlockVersion()
	if err != nil {
		return "", nil //nolint:nilerr // the filter still stands ([GiveUp]), and the caller says whether it is enough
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

	left, err := granted(keep, rules.Handled_access_fs)
	if err != nil {
		return "", err
	}
	for _, r := range left {
		if err := leave(int(set), r); err != nil && (!r.maybe || !errors.Is(err, unix.ENOENT)) {
			return "", err
		}
	}
	if _, _, errno = unix.Syscall(unix.SYS_LANDLOCK_RESTRICT_SELF, set, 0, 0); errno != 0 {
		return "", fmt.Errorf("holding itself to a Landlock ruleset: %w", errno)
	}
	return "landlock-" + strconv.Itoa(version), nil
}

// rule is what a process is left of the file at a path, or of a folder with all that is in it.
type rule struct {
	path   string
	access uint64
	maybe  bool // whether it is not on every machine
}

// granted are all the rules there are: for this binary with what it is linked to, for what a
// dynamic loader reads to find that, and for what keep names. The kernel knows the rights in
// known.
func granted(keep Keep, known uint64) ([]rule, error) {
	linked, err := executable()
	if err != nil {
		return nil, err
	}
	var rules []rule
	for _, file := range linked {
		rules = append(rules, rule{path: file, access: unix.LANDLOCK_ACCESS_FS_READ_FILE | unix.LANDLOCK_ACCESS_FS_EXECUTE})
	}
	for _, file := range []string{"/etc/ld.so.cache", "/etc/ld.so.preload", "/etc/ld-musl-" + muslArch + ".path"} {
		rules = append(rules, rule{path: file, access: unix.LANDLOCK_ACCESS_FS_READ_FILE, maybe: true})
	}
	for _, path := range keep.Reads {
		if !filepath.IsAbs(path) {
			path = filepath.Join(keep.Dir, path)
		}
		is, err := os.Stat(path)
		if err != nil {
			continue
		}
		access := uint64(unix.LANDLOCK_ACCESS_FS_READ_FILE)
		if is.IsDir() { // the kernel refuses a rule that names this right for a file
			access |= unix.LANDLOCK_ACCESS_FS_READ_DIR
		}
		rules = append(rules, rule{path: path, access: access})
	}
	folder := uint64(unix.LANDLOCK_ACCESS_FS_READ_FILE | unix.LANDLOCK_ACCESS_FS_READ_DIR)
	if keep.Writes {
		folder |= unix.LANDLOCK_ACCESS_FS_WRITE_FILE | unix.LANDLOCK_ACCESS_FS_REMOVE_FILE |
			unix.LANDLOCK_ACCESS_FS_MAKE_REG | unix.LANDLOCK_ACCESS_FS_MAKE_DIR |
			known&unix.LANDLOCK_ACCESS_FS_TRUNCATE
	}
	if keep.Dir != "" {
		rules = append(rules, rule{path: keep.Dir, access: folder})
	}
	return rules, nil
}

// leave adds r to a ruleset.
func leave(set int, r rule) error {
	fd, err := unix.Open(r.path, unix.O_PATH|unix.O_CLOEXEC, 0)
	if err != nil {
		return Closed(fmt.Errorf("opening %s for a Landlock rule: %w", r.path, err))
	}
	defer func() { _ = unix.Close(fd) }()
	attr := unix.LandlockPathBeneathAttr{Allowed_access: r.access, Parent_fd: int32(fd)} //nolint:gosec // a descriptor
	if _, _, errno := unix.Syscall6(unix.SYS_LANDLOCK_ADD_RULE, uintptr(set), unix.LANDLOCK_RULE_PATH_BENEATH,
		uintptr(unsafe.Pointer(&attr)), 0, 0, 0); errno != 0 {
		return fmt.Errorf("a Landlock rule for %s: %w", r.path, errno)
	}
	return nil
}

// executable is this binary and the files it is linked to: its loader, the libraries that
// one mapped, and each that this process has loaded since.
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

// RefuseStarts has this process open no socket, start no program, get into no other namespace
// and take no memory out of the machine's use, from before it reads what somebody else wrote. It
// is what Landlock leaves out: that knows TCP alone, which a socket for multipath TCP, or for
// UDP, is not, and a kernel can be without it.
func RefuseStarts() error { return seccomp(loading()) }

// loading is the filter [RefuseStarts] sets.
func loading() []unix.SockFilter {
	return slices.Concat(ownNumbers, each(refuse, unix.SYS_SOCKET, unix.SYS_EXECVE, unix.SYS_EXECVEAT, unix.SYS_PTRACE,
		// What makes calls of its own, past any filter, and what opens a
		// process or a program to this one.
		unix.SYS_IO_URING_SETUP, unix.SYS_BPF, unix.SYS_PIDFD_OPEN, unix.SYS_PROCESS_VM_READV, unix.SYS_PROCESS_VM_WRITEV,
		// What gives a thread that runs another namespace, as [starts] refuses a new one.
		unix.SYS_UNSHARE, unix.SYS_SETNS,
		// What gives an advice as madvise does, to this process too.
		unix.SYS_PROCESS_MADVISE),
		advises, starts(), []unix.SockFilter{bpfEnd(allow)})
}

// GiveUp leaves this process the system calls a Go program makes to run on what it
// already has, and refuses every other: it opens nothing, connects nowhere, starts
// nothing, and maps no memory it could write code to. It holds every thread and is never
// undone. It returns the walls that hold the process, called what a person reads: this one, and
// that which [StartAgain] named, if any.
//
// A LIST OF WHAT IS ALLOWED, since a list of what is not would let through each call
// Linux has yet to grow.
func GiveUp(wall string) ([]string, error) {
	if err := seccomp(computing(uint32(os.Getpid()))); err != nil { //nolint:gosec // a process id
		return nil, err
	}
	// Asked, not assumed: nothing is read but behind a filter seen to refuse.
	if fd, err := unix.Open("/", unix.O_RDONLY|unix.O_CLOEXEC, 0); !errors.Is(err, unix.EPERM) {
		return nil, fmt.Errorf("the system call filter let it open a file (descriptor %d, %w)", fd, err)
	}
	if fd, err := unix.Socket(unix.AF_INET, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, 0); !errors.Is(err, unix.EPERM) {
		return nil, fmt.Errorf("the system call filter let it open a socket (descriptor %d, %w)", fd, err)
	}
	walls := []string{"seccomp"}
	if wall != "" {
		walls = append(walls, wall)
	}
	return walls, nil
}

// seccomp has the kernel run prog for each system call of every thread of this process
// from now on, beside those it runs already: the strictest answer counts.
func seccomp(prog []unix.SockFilter) error {
	arg := unix.SockFprog{Len: uint16(len(prog)), Filter: &prog[0]} //nolint:gosec // some hundred instructions
	thread, _, errno := unix.Syscall(unix.SYS_SECCOMP, unix.SECCOMP_SET_MODE_FILTER, unix.SECCOMP_FILTER_FLAG_TSYNC,
		uintptr(unsafe.Pointer(&arg)))
	if errno != 0 {
		return fmt.Errorf("setting a system call filter, for which one around the engine has to let it call seccomp: %w", errno)
	}
	if thread != 0 {
		return fmt.Errorf("setting a system call filter: thread %d is not held by it", thread)
	}
	return nil
}

// often and seldom are the calls such a process makes whatever their arguments. The most
// frequent come first, since the kernel goes down the list for each call, and madvise
// ([advises]) between the two.
//
// BRK CANNOT BE REFUSED, by which a C library gets memory for its heap. The kernel answers one
// that it does not grant with the heap's end as it is, and glibc takes an error's number for an
// end further on: it then writes where there is no memory.
var often = []uintptr{
	unix.SYS_FUTEX, unix.SYS_READ, unix.SYS_WRITE, unix.SYS_EPOLL_PWAIT, unix.SYS_NANOSLEEP, unix.SYS_SCHED_YIELD,
}

var seldom = []uintptr{
	unix.SYS_MUNMAP, unix.SYS_BRK, unix.SYS_GETPID, unix.SYS_GETTID, unix.SYS_CLOCK_GETTIME, unix.SYS_GETRANDOM,
	unix.SYS_CLOCK_NANOSLEEP, unix.SYS_RESTART_SYSCALL, unix.SYS_MINCORE,
	unix.SYS_CLOSE, unix.SYS_EPOLL_CREATE1, unix.SYS_EPOLL_CTL, unix.SYS_EVENTFD2,
	unix.SYS_RT_SIGRETURN, unix.SYS_RT_SIGPROCMASK, unix.SYS_RT_SIGACTION, unix.SYS_SIGALTSTACK,
	unix.SYS_SET_ROBUST_LIST, unix.SYS_RSEQ, unix.SYS_SCHED_GETAFFINITY, unix.SYS_EXIT, unix.SYS_EXIT_GROUP,
}

// advises allows madvise but for the two advices by which root takes a page of the machine's
// memory out of use. They are refused by name: which others Go and a C library give changes
// with their versions, and none of those is root's alone.
var advises = but(unix.SYS_MADVISE, 2, unix.MADV_HWPOISON, softOffline)

// softOffline is MADV_SOFT_OFFLINE of the kernel's asm-generic/mman-common.h, which
// x/sys/unix does not have.
const softOffline = 101

// namespaces are all the flags that start a thread or a process in a namespace of its own:
// root's alone, but for that of users, where whoever starts one is its root.
const namespaces = unix.CLONE_NEWNS | unix.CLONE_NEWCGROUP | unix.CLONE_NEWUTS | unix.CLONE_NEWIPC |
	unix.CLONE_NEWUSER | unix.CLONE_NEWPID | unix.CLONE_NEWNET | unix.CLONE_NEWTIME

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

// ownArchitecture begins a filter: it ends a process that makes a call under another
// architecture's name, whose numbers no filter here would know, and loads the number.
var ownArchitecture = []unix.SockFilter{bpfLoad(callArchitecture),
	{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, K: auditArch, Jt: 1}, bpfEnd(unix.SECCOMP_RET_KILL_PROCESS),
	bpfLoad(callNumber)}

// ownNumbers ends one as well that makes a call by the second number it has here.
var ownNumbers = slices.Concat(ownArchitecture,
	[]unix.SockFilter{bpfAny(otherNumbers, 1), bpfEnd(unix.SECCOMP_RET_KILL_PROCESS)})

// each answers one way for each of the calls, or whatever else is loaded.
func each(how uint32, calls ...uintptr) (prog []unix.SockFilter) {
	for _, nr := range calls {
		prog = append(prog, bpfWhen(uint32(nr), 1), bpfEnd(how)) //nolint:gosec // a call's number
	}
	return prog
}

// only allows a call where its argument n is one of the values, and else refuses it.
func only(nr, n uint32, values ...uintptr) []unix.SockFilter { return by(nr, n, allow, refuse, values) }

// but refuses a call where its argument n is one of the values, and else allows it.
func but(nr, n uint32, values ...uintptr) []unix.SockFilter { return by(nr, n, refuse, allow, values) }

// by answers a call one way where its argument n is one of the values, and else the other.
func by(nr, n, one, other uint32, values []uintptr) []unix.SockFilter {
	return slices.Concat([]unix.SockFilter{bpfWhen(nr, uint8(2*len(values)+2)), bpfLoad(argument(n))}, //nolint:gosec // a few
		each(one, values...), []unix.SockFilter{bpfEnd(other)})
}

// starts allows a thread or a process that is started with each of the flags in shared, and in
// no namespace of its own.
func starts(shared ...uint32) []unix.SockFilter {
	n := uint8(len(shared)) //nolint:gosec // two at the most
	prog := []unix.SockFilter{bpfWhen(unix.SYS_CLONE, n+4), bpfLoad(argument(0))}
	for i, flag := range shared {
		prog = append(prog, bpfAny(flag, n-uint8(i))) //nolint:gosec // less than n
	}
	return append(prog, bpfAny(namespaces, 1), bpfEnd(refuse), bpfEnd(allow), bpfWhen(unix.SYS_CLONE3, 1), bpfEnd(unknown))
}

// computing is the filter [GiveUp] sets for process pid.
func computing(pid uint32) []unix.SockFilter {
	return slices.Concat(ownNumbers, computes(pid, unix.CLONE_THREAD), []unix.SockFilter{bpfEnd(refuse)})
}

// computes allows what a Go program does to run on what it already has. What it starts has to
// be started with each of the flags in shared.
func computes(pid uint32, shared ...uint32) []unix.SockFilter {
	prog := slices.Concat(each(allow, often...), advises, each(allow, seldom...))
	for _, nr := range []uint32{unix.SYS_MMAP, unix.SYS_MPROTECT} {
		prog = append(prog, bpfWhen(nr, 4), bpfLoad(argument(2)), bpfAny(unix.PROT_EXEC, 1), bpfEnd(refuse), bpfEnd(allow))
	}
	return slices.Concat(prog, only(unix.SYS_TGKILL, 0, uintptr(pid)), starts(shared...))
}

// talking is the filter of a process that computes and talks on the sockets it is handed
// ([Run]): it takes in two sockets at a time with recvmsg, makes a connection of the second
// as [net.FileConn] does, and closes half of that with shutdown. The package doc says what is
// left out and why.
//
// A thread has to have its process's descriptors (CLONE_FILES), as every one has that Go or a C
// library starts. One with a table of its own could fill that up to the limit once more, and so
// could the next.
//
// A call by the second number it has on amd64 is refused as any other, and does not end
// the process as in [computing], so that it is among what is tried at each start.
func talking(pid uint32) []unix.SockFilter {
	return slices.Concat(ownArchitecture, computes(pid, unix.CLONE_THREAD, unix.CLONE_FILES),
		only(unix.SYS_RECVMSG, 2, unix.MSG_CMSG_CLOEXEC),
		only(unix.SYS_FCNTL, 1, unix.F_GETFL, unix.F_DUPFD_CLOEXEC),
		[]unix.SockFilter{bpfWhen(unix.SYS_GETSOCKOPT, 6), bpfLoad(argument(1)), bpfWhen(unix.SOL_SOCKET, 3),
			bpfLoad(argument(2)), bpfWhen(unix.SO_TYPE, 1), bpfEnd(allow), bpfEnd(refuse)},
		each(allow, unix.SYS_GETSOCKNAME, unix.SYS_SHUTDOWN),
		[]unix.SockFilter{bpfEnd(refuse)})
}
