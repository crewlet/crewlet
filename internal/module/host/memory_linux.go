package host

import (
	"bytes"
	"fmt"
	"os"
	"strconv"

	"golang.org/x/sys/unix"
)

// footprint is what a process holds of memory.
type footprint struct {
	// resident is what it has of its own in RAM, the files it maps aside.
	resident int64
	// mapped is all the addresses it has, which RLIMIT_AS counts.
	mapped int64
}

func footprintOf(pid int) (footprint, error) {
	status, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/status")
	if err != nil {
		return footprint{}, err
	}
	var f footprint
	for name, to := range map[string]*int64{"\nRssAnon:": &f.resident, "\nVmSize:": &f.mapped} {
		_, rest, ok := bytes.Cut(status, []byte(name))
		if !ok {
			return footprint{}, fmt.Errorf("the status of process %d says no%s", pid, name[1:len(name)-1])
		}
		kib, err := strconv.ParseInt(string(bytes.Fields(rest)[0]), 10, 64)
		if err != nil {
			return footprint{}, fmt.Errorf("the status of process %d: %w", pid, err)
		}
		*to = kib << 10
	}
	return f, nil
}

// hold has the kernel refuse process pid more than room bytes of addresses beside those
// it has now, for good or until it is held again. It bounds what a run's cap does not: a
// program's tables, its call stack, and what the runtime holds for it.
//
// ADDRESSES (RLIMIT_AS), though a process holds less than it maps, AND NOT DATA
// (RLIMIT_DATA): Go sets a piece of its heap aside before it maps it, and the kernel
// takes what a mapping replaces for given back, whatever that was. So one allocation of
// any size goes past a limit on data, and only the next is refused.
func hold(pid int, room int64, good bool) error {
	now, err := footprintOf(pid)
	if err != nil {
		return err
	}
	if raceBuild {
		// The detector keeps a shadow of the heap, so that 64 MiB of it take 224.
		// A test's worker needs a piece or two.
		room = 2*room + 128<<20
	}
	var was unix.Rlimit
	if err := unix.Prlimit(pid, unix.RLIMIT_AS, nil, &was); err != nil {
		return fmt.Errorf("reading the memory limit of process %d: %w", pid, err)
	}
	limit := unix.Rlimit{Cur: min(uint64(now.mapped+room), was.Max), Max: was.Max} //nolint:gosec // a machine's memory
	if good {
		limit.Max = limit.Cur
	}
	if err := unix.Prlimit(pid, unix.RLIMIT_AS, &limit, nil); err != nil {
		return fmt.Errorf("holding process %d to %d MiB of addresses: %w", pid, limit.Cur>>20, err)
	}
	return nil
}
