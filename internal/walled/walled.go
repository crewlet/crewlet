package walled

import (
	"errors"
	"os"
	"strings"
	"syscall"
)

var (
	// ErrNoLock is a machine that has no lock for a process that cannot do without: it is
	// no Linux, or its kernel has no Landlock. The error says which, and what to do.
	ErrNoLock = errors.New("this machine has no lock for such a process")

	// ErrNotHeld is a lock that does not hold: a process behind it was let do what it
	// must not. The error says what, and by which kernel.
	ErrNotHeld = errors.New("the lock on this process does not hold")
)

// Keep is what a process has left once it has started itself again ([StartAgain]).
type Keep struct {
	// Dir is the folder it still reads, or none, and Writes whether it writes there too.
	Dir    string
	Writes bool

	// Reads are more files and folders that it still reads, such as what a library asks a
	// machine about itself. A relative one lies in Dir, and is named because it can be a link
	// to a file elsewhere. One that is not there, or that this process cannot get at, is
	// passed over.
	Reads []string

	// Prompt is whether a person waits for what it works out. It then weighs as much as its
	// engine, to which every other yields ([Niceness]).
	Prompt bool

	// Must is whether there is no such process where the kernel has no Landlock. It
	// otherwise goes on behind the filters alone.
	Must bool

	// Room is how many bytes of addresses it may map beside those it has, and Good
	// whether that holds for good or until it is held again ([Hold]). With no room
	// it is not held to any: that is left to whoever started it.
	Room int64
	Good bool
}

// Here is the name of [Keep].Dir in a process whose engine has a right of root's ([StartAgain]): a
// link to the folder it is in, whatever is closed above that.
const Here = "/proc/self/cwd"

// Footprint is what a process holds of memory ([FootprintOf]).
type Footprint struct {
	// Resident is what it has of its own in RAM, the files it maps aside.
	Resident int64
	// Mapped is all the addresses it has, which RLIMIT_AS counts.
	Mapped int64
}

// OutOfMemory is whether a Go process that ended with these words did so because the
// kernel gave it no more memory ([Hold]): for its heap, or for the stack of a thread. Go's
// collector does not look whether it was given its queues, and falls over the first that
// it was not (runtime.newSpanSPMC). A race build has words of its own: the detector's, and
// those of a heap that has to lie where the detector looks.
func OutOfMemory(said string) bool {
	return strings.Contains(said, "cannot allocate memory") || strings.Contains(said, "out of memory") ||
		strings.Contains(said, noThread) ||
		strings.Contains(said, "SIGSEGV: segmentation violation\nPC=") && strings.Contains(said, "\nruntime.(*spanQueue).") ||
		raceBuild && (strings.Contains(said, "ThreadSanitizer failed to allocate") || strings.Contains(said, "too many address space collisions"))
}

// noThread is among the words of a Go process that ends because it was refused a thread, for
// whatever reason that was.
const noThread = "pthread_create failed"

// Filtered is why a process ended before it was ready where a system call filter ended it, with
// what there is to do. A systemd unit's does that to whoever makes a call it does not allow, unless
// it names an error to answer with. It is nil for any other end, and for one that nobody knows: a
// wait that fails leaves no state.
func Filtered(ended *os.ProcessState) error {
	if ended == nil {
		return nil
	}
	if status, _ := ended.Sys().(syscall.WaitStatus); status.Signal() != syscall.SIGSYS {
		return nil
	}
	return errors.New("a system call filter ended its process: one around the engine has to allow the call that the kernel's " +
		"audit log names (capset, where the engine has a right of root's)")
}

// yield has the thread that calls it, and each that it starts, weigh less than the engine's
// and whatever else serves on this machine, where there are too few processors for all.
// Each does by itself: many of them still take more of one than a thread of the engine's.
func yield() {
	// It fails for an engine that yields more than this already, whose processes do too.
	_ = syscall.Setpriority(syscall.PRIO_PROCESS, 0, Niceness)
}

// Niceness gives a thread of such a process a tenth of what the engine's gets where both
// want one processor.
const Niceness = 10
