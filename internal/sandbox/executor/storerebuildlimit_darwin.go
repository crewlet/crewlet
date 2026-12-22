package executor

import (
	"fmt"
	"syscall"
)

// holdCPU holds this process to seconds of CPU time and a grace
// ([storeRebuildCPUGraceSeconds]): XNU sends one SIGXCPU at the soft limit
// and never kills at the hard one, so both are set there and the child kills
// itself on the signal ([killOnCPULimit]), the death Linux's kernel gives it.
func holdCPU(seconds uint64) error {
	limit := seconds + storeRebuildCPUGraceSeconds
	killOnCPULimit()
	if err := syscall.Setrlimit(syscall.RLIMIT_CPU, &syscall.Rlimit{Cur: limit, Max: limit}); err != nil {
		return fmt.Errorf("holding the rebuild's CPU time to %d: %w", limit, err)
	}
	return nil
}

// holdData holds a store's rebuild to no data limit: macOS holds no process
// to one, so the rebuild there is held by its file size, its CPU time and the
// life the engine gives it alone. A box's schema could take the engine's
// memory meanwhile, a risk taken so a macOS engine keeps its sessions' stores.
func holdData(uint64) error { return nil }

// holdStack leaves the stack limit as it is: its size matters to the data a
// rebuild holds, and macOS holds it to no data limit ([holdData]).
func holdStack() error { return nil }
