package executor

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"strconv"
	"syscall"

	"github.com/crewlet/crewlet/internal/executorkeep"
)

// heldData is the data this process holds now: VmData off /proc/self/status,
// the private writable mappings RLIMIT_DATA counts.
func heldData() (uint64, error) {
	status, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return 0, fmt.Errorf("reading the rebuild's data: %w", err)
	}
	for line := range bytes.Lines(status) {
		rest, ok := bytes.CutPrefix(line, []byte("VmData:"))
		if !ok {
			continue
		}
		fields := bytes.Fields(rest)
		if len(fields) != 2 || string(fields[1]) != "kB" {
			return 0, fmt.Errorf("reading the rebuild's data off %q", bytes.TrimSpace(line))
		}
		kib, err := strconv.ParseUint(string(fields[0]), 10, 64)
		if err != nil {
			return 0, fmt.Errorf("reading the rebuild's data: %w", err)
		}
		return kib << 10, nil
	}
	return 0, errors.New("reading the rebuild's data: /proc/self/status holds no VmData")
}

// holdData holds this process to the data a store's rebuild asked to hold
// ([dataLimit]), which the kernel must be seen to enforce ([dataLimitHeld]).
func holdData(asked uint64) error {
	limit, err := dataLimit(asked)
	if err != nil {
		return err
	}
	if err := syscall.Setrlimit(syscall.RLIMIT_DATA, &syscall.Rlimit{Cur: limit, Max: limit}); err != nil {
		return fmt.Errorf("holding the rebuild's data to %d: %w", limit, err)
	}
	return dataLimitHeld(limit)
}

// dataLimit is the RLIMIT_DATA a store's rebuild asked to hold limit bytes in
// all (executorkeep.StoreRebuildDataBytes) sets: limit itself, absolute, and
// refused while the process already holds more than its base
// (executorkeep.StoreRebuildBaseBytes). A race build holds the detector's
// shadow as data, so it is held to what it holds and twice the rest
// ([raceBuild]).
func dataLimit(limit uint64) (uint64, error) {
	held, err := heldData()
	if err != nil {
		return 0, err
	}
	return dataLimitOf(limit, held, raceBuild)
}

// dataLimitOf is [dataLimit] for a process holding held bytes of data, built
// with the race detector or not.
func dataLimitOf(limit, held uint64, race bool) (uint64, error) {
	base := uint64(executorkeep.StoreRebuildBaseBytes)
	if race {
		return held + storeRebuildRaceFactor*(max(limit, base)-base), nil
	}
	if held > base {
		return 0, fmt.Errorf("it holds %d bytes of data before its limit, past the %d a rebuild's base allows",
			held, base)
	}
	return limit, nil
}

// probeData maps n bytes private, writable and unbacked and unmaps them
// again, answering the kernel's refusal; a test plants a kernel that holds no
// limit.
var probeData = func(n int) error {
	b, err := syscall.Mmap(-1, 0, n, syscall.PROT_READ|syscall.PROT_WRITE,
		syscall.MAP_PRIVATE|syscall.MAP_ANONYMOUS|syscall.MAP_NORESERVE)
	if err != nil {
		return err
	}
	return syscall.Munmap(b)
}

// dataLimitHeld refuses a rebuild the kernel does not hold to limit: a
// mapping a page past what the limit leaves, never touched, is refused where
// it is enforced. Before Linux 4.7 RLIMIT_DATA counted the heap alone, and the
// ignore_rlimit_data parameter makes it a warning.
func dataLimitHeld(limit uint64) error {
	held, err := heldData()
	if err != nil {
		return err
	}
	n := int(max(limit, held)-held) + os.Getpagesize()
	switch err := probeData(n); {
	case errors.Is(err, syscall.ENOMEM):
		return nil
	case err != nil:
		return fmt.Errorf("probing the rebuild's data limit: %w", err)
	}
	return fmt.Errorf("the kernel does not hold the rebuild to its data limit of %d bytes (a mapping of %d "+
		"past it was made): a store's rebuild needs Linux 4.7 or later with ignore_rlimit_data unset", limit, n)
}
