package walled

import (
	"strings"
	"syscall"
)

// Keep is what a process has left once it has started itself again ([StartAgain]).
type Keep struct {
	// Dir is the folder it still reads, and Writes whether it writes there too.
	Dir    string
	Writes bool

	// Room is how many bytes of addresses it may map beside those it has, and Good
	// whether that holds for good or until it is held again ([Hold]).
	Room int64
	Good bool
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
// it was not (runtime.newSpanSPMC). The race detector has words of its own.
func OutOfMemory(said string) bool {
	return strings.Contains(said, "cannot allocate memory") || strings.Contains(said, "out of memory") ||
		strings.Contains(said, "pthread_create failed") ||
		strings.Contains(said, "SIGSEGV: segmentation violation\nPC=") && strings.Contains(said, "\nruntime.(*spanQueue).") ||
		raceBuild && strings.Contains(said, "ThreadSanitizer failed to allocate")
}

// yield has the engine, and whatever else serves on this machine, go before the thread
// that calls it and all it starts wherever there are too few processors: what computes
// without an end has them only while nobody else wants them.
func yield() {
	// It fails for an engine that yields more than this already, whose processes do too.
	_ = syscall.Setpriority(syscall.PRIO_PROCESS, 0, Niceness)
}

// Niceness gives a thread of such a process a tenth of what the engine's gets where both
// want one processor.
const Niceness = 10
