package main

import (
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// A STORE'S REBUILD IS DISPATCHED UNDER THE NAME A TAKE STARTS IT BY: a
// rename on one side would refuse every session store a take keeps.
func TestTheStoreRebuildIsDispatchedUnderItsOwnName(t *testing.T) {
	t.Parallel()
	if !slices.Contains(dispatchedCommands(t), executor.StoreRebuildCommand) {
		t.Fatalf("runIn() dispatches no %q, the command a take rebuilds a store under", executor.StoreRebuildCommand)
	}
}
