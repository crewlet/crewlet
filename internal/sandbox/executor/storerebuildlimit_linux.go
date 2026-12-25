package executor

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"strconv"
	"syscall"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// storeRebuildStackMarker marks a rebuild started again under its stack
// limit ([holdStack]): one that still finds another refuses rather than
// starting a third time.
const storeRebuildStackMarker = "CREWLET_STORE_REBUILD_STACK"

// setStack sets RLIMIT_STACK; a test plants a refusal or a kernel ignoring it.
var setStack = func(l *syscall.Rlimit) error { return syscall.Setrlimit(syscall.RLIMIT_STACK, l) }

// holdStack runs this process under RLIMIT_STACK
// executorkeep.StoreRebuildStackBytes, as its stacks were sized when it
// started: the C library the driver loads sizes every thread's stack by the
// limit at exec, and the main thread's, outside RLIMIT_DATA, grows to it. A
// child started under another sets it and starts this binary again, once,
// before it reads its request; one that cannot set it refuses, naming it.
func holdStack() error {
	want := uint64(executorkeep.StoreRebuildStackBytes)
	var l syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_STACK, &l); err != nil {
		return fmt.Errorf("reading the rebuild's stack limit (RLIMIT_STACK): %w", err)
	}
	if l.Cur == want {
		return nil
	}
	if os.Getenv(storeRebuildStackMarker) != "" {
		return fmt.Errorf("started again under a stack limit (RLIMIT_STACK) of %d bytes, it runs under %d", want,
			l.Cur)
	}
	if err := setStack(&syscall.Rlimit{Cur: want, Max: want}); err != nil {
		return fmt.Errorf("holding the rebuild's stack to %d bytes (RLIMIT_STACK): %w", want, err)
	}
	err := syscall.Exec(sandbox.SelfExe(), os.Args, append(os.Environ(), storeRebuildStackMarker+"=1"))
	return fmt.Errorf("starting the rebuild again under its stack limit: %w", err)
}

// holdCPU holds this process to seconds of CPU time, its kernel killing it a
// grace past them ([storeRebuildCPUGraceSeconds]) at the hard limit; the
// SIGXCPU the soft one sends meanwhile, the Go runtime ignores.
func holdCPU(seconds uint64) error {
	hard := seconds + storeRebuildCPUGraceSeconds
	if err := syscall.Setrlimit(syscall.RLIMIT_CPU, &syscall.Rlimit{Cur: seconds, Max: hard}); err != nil {
		return fmt.Errorf("holding the rebuild's CPU time to %d: %w", hard, err)
	}
	return nil
}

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
// shadow as data, so it is held to what it holds, twice the rest
// and one arena's shadow ([raceBuild]).
func dataLimit(limit uint64) (uint64, error) {
	held, err := heldData()
	if err != nil {
		return 0, err
	}
	return dataLimitOf(limit, held, raceBuild)
}

// dataLimitOf is [dataLimit] for a process holding held bytes of data, built
// with the race detector or not. A child past its base says so as the bug it
// is: its stack limit is always [executorkeep.StoreRebuildStackBytes] here
// ([holdStack]), so nothing an operator sets moves what it starts with.
func dataLimitOf(limit, held uint64, race bool) (uint64, error) {
	base := uint64(executorkeep.StoreRebuildBaseBytes)
	if race {
		return held + storeRebuildRaceFactor*(max(limit, base)-base) + storeRebuildRaceStepBytes, nil
	}
	if held > base {
		return 0, fmt.Errorf("it holds %d bytes of data before its limit, past the %d a rebuild's base allows "+
			"(executorkeep.StoreRebuildBaseBytes): this build starts a rebuild heavier than its base was "+
			"measured at, a bug to report", held, base)
	}
	return limit, nil
}

// probeData maps n bytes private, writable and unbacked and unmaps them
// again, answering the kernel's refusal; a test plants a kernel that holds no
// limit. Under vm.overcommit_memory=2 the kernel ignores MAP_NORESERVE, so a
// mapping refused for want of commit charge reads as the limit enforced too.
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
