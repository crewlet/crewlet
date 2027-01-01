package sandbox

import (
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/unix"
)

// SelfExe is this very binary, whatever its path holds now: an upgrade that
// replaced the file under a running engine starts no other version's
// supervisor or store rebuild (internal/sandbox/executor), and one that
// removed it still starts this one. A process started by it has the binary's
// name all the same ([binaryName]).
func SelfExe() string { return "/proc/self/exe" }

// A PROCESS STARTED BY [SelfExe] TAKES ITS BINARY'S NAME. The kernel calls a
// process by the last part of the path it was started by, which would be `exe`:
// in `top`, in the node's own list of programs (internal/machine), and in the
// kernel's word on the one it ended when memory ran out. Its name is its first
// thread's, and only an init function is sure to run on that one
// ([runtime.LockOSThread]).
func init() {
	var is [16]byte // TASK_COMM_LEN
	if unix.Prctl(unix.PR_GET_NAME, uintptr(unsafe.Pointer(&is)), 0, 0, 0) != nil ||
		unix.ByteSliceToString(is[:]) != filepath.Base(SelfExe()) {
		return
	}
	if name, err := unix.BytePtrFromString(binaryName()); err == nil {
		// The kernel cuts a longer one, and where it takes none the process is `exe`.
		_ = unix.Prctl(unix.PR_SET_NAME, uintptr(unsafe.Pointer(name)), 0, 0, 0)
	}
}

// binaryName is what this binary's file is called, or was before it was removed.
func binaryName() string {
	path, err := os.Readlink(SelfExe())
	if err != nil {
		return filepath.Base(SelfExe())
	}
	return filepath.Base(strings.TrimSuffix(path, " (deleted)"))
}
