package walled

import (
	"bytes"
	"fmt"
	"os"
	"strconv"

	"golang.org/x/sys/unix"
)

// FootprintOf is what process pid holds of memory.
func FootprintOf(pid int) (Footprint, error) {
	status, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/status")
	if err != nil {
		return Footprint{}, err
	}
	var f Footprint
	for name, to := range map[string]*int64{"\nRssAnon:": &f.Resident, "\nVmSize:": &f.Mapped} {
		_, rest, ok := bytes.Cut(status, []byte(name))
		if !ok {
			return Footprint{}, fmt.Errorf("the status of process %d says no%s", pid, name[1:len(name)-1])
		}
		kib, err := strconv.ParseInt(string(bytes.Fields(rest)[0]), 10, 64)
		if err != nil {
			return Footprint{}, fmt.Errorf("the status of process %d: %w", pid, err)
		}
		*to = kib << 10
	}
	return f, nil
}

// Hold has the kernel refuse process pid more than room bytes of addresses beside those
// it has now, for good or until it is held again.
//
// ADDRESSES (RLIMIT_AS), though a process holds less than it maps, AND NOT DATA
// (RLIMIT_DATA): Go sets a piece of its heap aside before it maps it, and the kernel
// takes what a mapping replaces for given back, whatever that was. So one allocation of
// any size goes past a limit on data, and only the next is refused.
func Hold(pid int, room int64, good bool) error {
	now, err := FootprintOf(pid)
	if err != nil {
		return err
	}
	if raceBuild {
		// The detector keeps a shadow of the heap, so that 64 MiB of it take 224.
		// A test's process needs a piece or two.
		room = 2*room + 128<<20
	}
	var was unix.Rlimit
	if err := unix.Prlimit(pid, unix.RLIMIT_AS, nil, &was); err != nil {
		return fmt.Errorf("reading the memory limit of process %d: %w", pid, err)
	}
	limit := unix.Rlimit{Cur: min(uint64(now.Mapped+room), was.Max), Max: was.Max} //nolint:gosec // a machine's memory
	if good {
		limit.Max = limit.Cur
	}
	if err := unix.Prlimit(pid, unix.RLIMIT_AS, &limit, nil); err != nil {
		return fmt.Errorf("holding process %d to %d MiB of addresses: %w", pid, limit.Cur>>20, err)
	}
	return nil
}
