package walled

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/net/bpf"
	"golang.org/x/sys/unix"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// deciding is what a filter answers a call, run by somebody else's idea of the language.
func deciding(t *testing.T, prog []unix.SockFilter) func(arch, nr uint32, args ...uint64) uint32 {
	t.Helper()
	instructions := make([]bpf.RawInstruction, len(prog))
	for i, in := range prog {
		instructions[i] = bpf.RawInstruction{Op: in.Code, Jt: in.Jt, Jf: in.Jf, K: in.K}
	}
	read, all := bpf.Disassemble(instructions)
	if !all {
		t.Fatalf("the filter is no program: %v", read)
	}
	vm, err := bpf.NewVM(read)
	if err != nil {
		t.Fatal(err)
	}
	return func(arch, nr uint32, args ...uint64) uint32 {
		// struct seccomp_data: the number, the architecture, an address, and six
		// arguments. The kernel has it in the machine's order of bytes and that
		// language in the network's, so the low half of an argument is put where a
		// machine of the kind there is has it.
		call := binary.BigEndian.AppendUint32(nil, nr)
		call = binary.BigEndian.AppendUint32(call, arch)
		call = binary.BigEndian.AppendUint64(call, 0)
		for _, arg := range slices.Concat(args, make([]uint64, 6-len(args))) {
			call = binary.BigEndian.AppendUint32(call, uint32(arg))
			call = binary.BigEndian.AppendUint32(call, uint32(arg>>32))
		}
		answer, err := vm.Run(call)
		if err != nil {
			t.Fatal(err)
		}
		return uint32(answer)
	}
}

// numbers are more calls than Linux has, on either architecture.
const numbers = 2000

// A PROCESS THAT TALKS HAS THESE CALLS AND NO OTHER, whatever Linux grows. A filter is a list
// so that this is so, and this case is one so that a call added to it is seen.
func TestTheCallsOfAProcessThatTalks(t *testing.T) {
	const pid = 4321
	answer := deciding(t, talking(pid))
	free := slices.Concat(often, seldom, []uintptr{unix.SYS_GETSOCKNAME, unix.SYS_SHUTDOWN})
	// These are answered by their arguments, below.
	asked := []uintptr{unix.SYS_MADVISE, unix.SYS_MMAP, unix.SYS_MPROTECT, unix.SYS_CLONE, unix.SYS_TGKILL, unix.SYS_CLONE3,
		unix.SYS_RECVMSG, unix.SYS_FCNTL, unix.SYS_GETSOCKOPT}
	for nr := range uint32(numbers) {
		want := refuse
		if slices.Contains(free, uintptr(nr)) {
			want = allow
		}
		if slices.Contains(asked, uintptr(nr)) {
			continue
		}
		if got := answer(auditArch, nr); got != want {
			t.Errorf("call %d is answered %#x, want %#x", nr, got, want)
		}
	}
	// Of clone3 it only says that there is none.
	if n := len(free) + len(asked) - 1; n != 38 {
		t.Errorf("there are %d calls, and the package doc says 38", n)
	}

	const high = 1 << 32 // what the kernel does not look at in an argument that is an int
	for _, c := range []struct {
		what string
		nr   uint32
		args []uint64
		want uint32
	}{
		{"map memory", unix.SYS_MMAP, []uint64{0, 4096, unix.PROT_READ | unix.PROT_WRITE}, allow},
		{"map code", unix.SYS_MMAP, []uint64{0, 4096, unix.PROT_READ | unix.PROT_EXEC}, refuse},
		{"make memory readable", unix.SYS_MPROTECT, []uint64{0, 4096, unix.PROT_READ}, allow},
		{"make memory code", unix.SYS_MPROTECT, []uint64{0, 4096, unix.PROT_EXEC}, refuse},
		{"start a thread", unix.SYS_CLONE, []uint64{unix.CLONE_VM | unix.CLONE_FILES | unix.CLONE_THREAD}, allow},
		{"start one with a file table of its own", unix.SYS_CLONE, []uint64{unix.CLONE_VM | unix.CLONE_THREAD}, refuse},
		{"start a process that shares its files", unix.SYS_CLONE, []uint64{unix.CLONE_VM | unix.CLONE_FILES}, refuse},
		{"start a process", unix.SYS_CLONE, []uint64{uint64(unix.SIGCHLD)}, refuse},
		{"start either, in a way no filter can read", unix.SYS_CLONE3, nil, unknown},
		{"signal itself", unix.SYS_TGKILL, []uint64{pid}, allow},
		{"signal its engine", unix.SYS_TGKILL, []uint64{pid + 1}, refuse},
		{"signal a group", unix.SYS_TGKILL, []uint64{1<<32 - pid}, refuse},
		{"take in what it is handed", unix.SYS_RECVMSG, []uint64{0, 0, unix.MSG_CMSG_CLOEXEC}, allow},
		{"receive what is out of band", unix.SYS_RECVMSG, []uint64{0, 0, unix.MSG_OOB}, refuse},
		{"receive an error's", unix.SYS_RECVMSG, []uint64{0, 0, unix.MSG_ERRQUEUE | unix.MSG_CMSG_CLOEXEC}, refuse},
		{"receive as it likes", unix.SYS_RECVMSG, []uint64{0, 0, 0}, refuse},
		{"ask how a file waits", unix.SYS_FCNTL, []uint64{3, unix.F_GETFL}, allow},
		{"the same, dressed up", unix.SYS_FCNTL, []uint64{3, unix.F_GETFL | high}, allow},
		{"have a file twice", unix.SYS_FCNTL, []uint64{3, unix.F_DUPFD_CLOEXEC}, allow},
		{"have one twice that others inherit", unix.SYS_FCNTL, []uint64{3, unix.F_DUPFD}, refuse},
		{"say who hears of a socket", unix.SYS_FCNTL, []uint64{3, unix.F_SETOWN, 1}, refuse},
		{"say by which signal", unix.SYS_FCNTL, []uint64{3, unix.F_SETSIG, uint64(unix.SIGKILL)}, refuse},
		{"change how a file waits", unix.SYS_FCNTL, []uint64{3, unix.F_SETFL}, refuse},
		{"make a pipe larger", unix.SYS_FCNTL, []uint64{3, unix.F_SETPIPE_SZ}, refuse},
		{"seal a file", unix.SYS_FCNTL, []uint64{3, unix.F_ADD_SEALS}, refuse},
		{"ask what a socket is", unix.SYS_GETSOCKOPT, []uint64{3, unix.SOL_SOCKET, unix.SO_TYPE}, allow},
		{"ask for its other side's process", unix.SYS_GETSOCKOPT, []uint64{3, unix.SOL_SOCKET, unix.SO_PEERPIDFD}, refuse},
		{"ask TCP by the same number", unix.SYS_GETSOCKOPT, []uint64{3, unix.IPPROTO_TCP, unix.SO_TYPE}, refuse},
	} {
		if got := answer(auditArch, c.nr, c.args...); got != c.want {
			t.Errorf("to %s is answered %#x, want %#x", c.what, got, c.want)
		}
	}
}

// NO WALLED PROCESS STARTS A PROGRAM, OPENS A SOCKET, GETS INTO ANOTHER NAMESPACE OR TAKES MEMORY
// OUT OF THE MACHINE'S USE, whoever its engine runs as, and not while it still loads what it runs
// either. Only the filters are asked here: where a kernel has Landlock, that refuses a program too,
// and hides a filter that does not. NOBODY GIVES THE TWO ADVICES ON MEMORY TO TRY THEM: a kernel
// follows root's, and the page is gone until the machine starts again.
func TestWhatEveryFilterRefuses(t *testing.T) {
	const pid, high = 4321, 1 << 32 // the kernel looks at the low half of both arguments
	thread := uint64(unix.CLONE_VM | unix.CLONE_FS | unix.CLONE_FILES | unix.CLONE_SIGHAND | unix.CLONE_THREAD)
	for name, prog := range map[string][]unix.SockFilter{"loading": loading(), "computing": computing(pid), "talking": talking(pid)} {
		answer := deciding(t, prog)
		wants := func(want uint32, nr uint32, args ...uint64) {
			t.Helper()
			if got := answer(auditArch, nr, args...); got != want {
				t.Errorf("%s: the call %d with %#x is answered %#x, want %#x", name, nr, args, got, want)
			}
		}
		for _, advice := range []uint64{100, 101} { // MADV_HWPOISON and MADV_SOFT_OFFLINE
			wants(refuse, unix.SYS_MADVISE, 0, 4096, advice)
			wants(refuse, unix.SYS_MADVISE, 0, 4096, advice|high)
			wants(refuse, unix.SYS_PROCESS_MADVISE, 3, 0, 1, advice)
		}
		// Go's own (runtime/mem_linux.go), and what comes after the two.
		for _, advice := range []uint64{unix.MADV_DONTNEED, unix.MADV_FREE, unix.MADV_HUGEPAGE, unix.MADV_NOHUGEPAGE,
			unix.MADV_COLLAPSE, 99, 102} {
			wants(allow, unix.SYS_MADVISE, 0, 4096, advice)
		}
		wants(allow, unix.SYS_CLONE, thread)
		for _, namespace := range []uint64{unix.CLONE_NEWTIME, unix.CLONE_NEWNS, unix.CLONE_NEWCGROUP, unix.CLONE_NEWUTS,
			unix.CLONE_NEWIPC, unix.CLONE_NEWUSER, unix.CLONE_NEWPID, unix.CLONE_NEWNET} {
			wants(refuse, unix.SYS_CLONE, thread|namespace)
			wants(refuse, unix.SYS_CLONE, uint64(unix.SIGCHLD)|namespace)
		}
		for _, nr := range []uint32{unix.SYS_EXECVE, unix.SYS_EXECVEAT, unix.SYS_SOCKET, unix.SYS_PTRACE, unix.SYS_IO_URING_SETUP,
			unix.SYS_BPF, unix.SYS_PIDFD_OPEN, unix.SYS_PROCESS_VM_READV, unix.SYS_PROCESS_VM_WRITEV} {
			wants(refuse, nr)
		}
		wants(refuse, unix.SYS_UNSHARE, unix.CLONE_NEWUSER)
		wants(refuse, unix.SYS_SETNS, 3, unix.CLONE_NEWUSER)
		wants(unknown, unix.SYS_CLONE3) // whose flags no filter can read
	}
}

// NO FILTER READS ANOTHER ARCHITECTURE'S NUMBERS AS ITS OWN. On amd64 a call has a second
// number, x32's, that comes under this architecture's name.
func TestACallByAnotherNumber(t *testing.T) {
	const pid = 4321
	for name, prog := range map[string][]unix.SockFilter{"loading": loading(), "computing": computing(pid), "talking": talking(pid)} {
		answer := deciding(t, prog)
		for nr := range uint32(numbers) {
			for _, arch := range []uint32{unix.AUDIT_ARCH_I386, unix.AUDIT_ARCH_ARM, 0} {
				if got := answer(arch, nr); got != unix.SECCOMP_RET_KILL_PROCESS {
					t.Fatalf("%s: call %d of the architecture %#x is answered %#x", name, nr, arch, got)
				}
			}
			if otherNumbers == 0 {
				continue
			}
			want := uint32(unix.SECCOMP_RET_KILL_PROCESS)
			if name == "talking" {
				want = refuse
			}
			if got := answer(auditArch, otherNumbers|nr); got != want {
				t.Fatalf("%s: call %d by its other number is answered %#x, want %#x", name, nr, got, want)
			}
		}
	}
}

// LANDLOCK LEAVES A PROCESS THIS BINARY, ITS LIBRARIES AND ITS FOLDER, what a loader reads to
// find those, and what is named for it, where a link in its folder leads to included. The filter
// behind it opens nothing, so of one more path only this case tells.
func TestWhatLandlockLeaves(t *testing.T) {
	const (
		reads  = unix.LANDLOCK_ACCESS_FS_READ_FILE
		runs   = reads | unix.LANDLOCK_ACCESS_FS_EXECUTE
		lists  = reads | unix.LANDLOCK_ACCESS_FS_READ_DIR
		writes = unix.LANDLOCK_ACCESS_FS_WRITE_FILE | unix.LANDLOCK_ACCESS_FS_REMOVE_FILE |
			unix.LANDLOCK_ACCESS_FS_MAKE_REG | unix.LANDLOCK_ACCESS_FS_MAKE_DIR
		cuts = unix.LANDLOCK_ACCESS_FS_TRUNCATE // from its third version on
	)
	loader := []string{"/etc/ld.so.cache", "/etc/ld.so.preload", "/etc/ld-musl-" + muslArch + ".path"}
	own := t.TempDir()
	linked := filepath.Join(own, "linked")
	if err := os.Symlink("/proc/cpuinfo", linked); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		keep          Keep
		known, folder uint64
	}{
		{known: cuts},
		{keep: Keep{Dir: "/own"}, known: cuts, folder: lists},
		{keep: Keep{Dir: "/own", Writes: true}, known: cuts, folder: lists | writes | cuts},
		{keep: Keep{Dir: "/own", Writes: true}, folder: lists | writes},
		{keep: Keep{Dir: own, Reads: []string{"/proc/cpuinfo", "/proc/self", "/is/not/there", "linked", "nor/is/this"}}, known: cuts, folder: lists},
	} {
		left, err := granted(c.keep, c.known)
		if err != nil {
			t.Fatal(err)
		}
		self := false
		for _, r := range left {
			want := rule{path: r.path}
			switch {
			case r.path == sandbox.SelfExe():
				self, want.access = true, runs
			case slices.Contains(loader, r.path):
				want.access, want.maybe = reads, true
			case strings.Contains(filepath.Base(r.path), ".so"): // a library, or the loader
				want.access = runs
			case r.path == c.keep.Dir:
				want.access = c.folder
			case r.path == "/proc/cpuinfo", r.path == linked:
				want.access = reads
			case r.path == "/proc/self":
				want.access = lists
			}
			if r != want {
				t.Errorf("%+v leaves a process %+v, want %+v", c, r, want)
			}
		}
		for _, path := range []string{"/proc/cpuinfo", "/proc/self", linked} {
			if is := slices.ContainsFunc(left, func(r rule) bool { return r.path == path }); is != (c.keep.Reads != nil) {
				t.Errorf("%+v leaves a process something of %s: %t", c, path, is)
			}
		}
		if is := slices.ContainsFunc(left, func(r rule) bool { return r.path == c.keep.Dir }); is != (c.keep.Dir != "") {
			t.Errorf("%+v leaves a process something of its folder: %t", c, is)
		}
		if !self {
			t.Errorf("%+v leaves a process %+v", c, left)
		}
	}
}
