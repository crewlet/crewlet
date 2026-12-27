package kv

import (
	"fmt"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/sandboxtest"
)

// TestRunStoreContract runs the detached runs' store's suite over the records a
// fleet keeps them in: real revisions, deletes and lost races, which the memory
// records' run of it (internal/sandbox) does not have. EVERY NODE ON A
// CONNECTION OF ITS OWN, as in [TestFleetContract].
func TestRunStoreContract(t *testing.T) {
	t.Parallel()
	srv, nc := embeddedServer(t)
	admin := jsOf(nc)
	sandboxtest.Run(t, func(t *testing.T) func() coord.SandboxRuns {
		prefix := fmt.Sprintf("r%d", bucketSeq.Add(1))
		dropAtEnd(t, admin, prefix)
		return func() coord.SandboxRuns {
			nc, err := nats.Connect("", nats.InProcessServer(srv))
			if err != nil {
				t.Fatalf("connect a node: %v", err)
			}
			t.Cleanup(nc.Close)
			return openFleetForTest(t, nc, prefix)
		}
	}, func(runs coord.SandboxRuns, now func() time.Time) sandbox.PendingStore {
		return sandbox.NewCoordStore(runs, func() fleettime.Clock { return fleettime.New(time.Now, nil) }).WithClock(now)
	})
}
