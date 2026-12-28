package host

import (
	"golang.org/x/sys/unix"

	"github.com/tetratelabs/wazero/experimental"
)

// linear is an instance's memory, mapped for it alone: all it may ever have is an
// address range, of which it holds what it asked for. So memory grows in place where
// Go's heap would copy it, is the operating system's again when the instance ends
// and not at some later collection, and one that asks for more than there is hears no
// ([linear.Reallocate]). A worker that had answered 200 runs, up to eight at once, held
// 162 MiB so, and 325 where the memory was Go's.
type linear struct{ all []byte }

// allocate is the [experimental.MemoryAllocator] of every instance.
func allocate(_, most uint64) experimental.LinearMemory {
	all, err := unix.Mmap(-1, 0, int(most), unix.PROT_NONE, unix.MAP_PRIVATE|unix.MAP_ANON) //nolint:gosec // at most the cap
	if err != nil {
		return &linear{}
	}
	return &linear{all: all}
}

// Reallocate makes the first size bytes usable, or answers nil.
func (l *linear) Reallocate(size uint64) []byte {
	if size > uint64(len(l.all)) {
		return nil
	}
	if size > 0 && unix.Mprotect(l.all[:size], unix.PROT_READ|unix.PROT_WRITE) != nil {
		return nil
	}
	return l.all[:size]
}

// Free gives it all back.
func (l *linear) Free() {
	if l.all != nil {
		_ = unix.Munmap(l.all)
		l.all = nil
	}
}
