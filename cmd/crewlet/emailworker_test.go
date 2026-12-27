package main

import (
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/email/mailserver"
)

// THE WORKER IS DISPATCHED UNDER THE NAME THE ENGINE STARTS IT BY: a rename on one side
// would leave every email starting a command the binary does not answer.
func TestTheEmailWorkerIsDispatchedUnderItsOwnName(t *testing.T) {
	t.Parallel()
	if !slices.Contains(dispatchedCommands(t), mailserver.WorkerCommand) {
		t.Fatalf("runIn() dispatches no %q, the command an email is opened in", mailserver.WorkerCommand)
	}
}
