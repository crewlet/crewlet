package main

import (
	"slices"
	"testing"

	modulehost "github.com/crewlet/crewlet/internal/module/host"
)

// THE WORKER IS DISPATCHED UNDER THE NAME THE ENGINE STARTS IT BY: a rename on one side
// would leave every module's program starting a command the binary does not answer.
func TestTheModuleWorkerIsDispatchedUnderItsOwnName(t *testing.T) {
	t.Parallel()
	if !slices.Contains(dispatchedCommands(t), modulehost.WorkerCommand) {
		t.Fatalf("runIn() dispatches no %q, the command a module's program runs in", modulehost.WorkerCommand)
	}
}
