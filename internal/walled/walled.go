package walled

import (
	"errors"
	"fmt"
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

// NameFolder is err with this process's folder under the name that its engine has for it, also
// where the process was told another ([Here]). It is for what keeps a process from being ready:
// behind [GiveUp] it can no longer find out.
func NameFolder(err error) error {
	dir, no := os.Readlink(Here)
	if no != nil {
		return err
	}
	return errors.New(strings.ReplaceAll(err.Error(), Here, dir))
}

// Closed is err with what there is to do where it comes of a file that root's process may not read.
// Its engine can, by a right that the process has given up ([StartAgain]).
func Closed(err error) error { return closedTo(os.Geteuid(), err) }

// closedTo is [Closed] for a process of the user uid. It goes by the words, which are all that a
// dynamic loader has.
func closedTo(uid int, err error) error {
	if uid != 0 || !strings.Contains(strings.ToLower(err.Error()), syscall.EACCES.Error()) {
		return err
	}
	return fmt.Errorf("%w (this process has none of root's rights: what it reads has to be root's own, or open to "+
		"everybody with the folders above it, chmod -R o+rX)", err)
}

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
	return errors.New("a system call filter ended its process: one around the engine has to allow seccomp, " +
		"landlock_create_ruleset, landlock_add_rule, landlock_restrict_self and, where the engine has a right of root's, " +
		"capset (the kernel's audit log names the call that it ended it for)")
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
