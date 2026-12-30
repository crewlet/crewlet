package kvtest

import (
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/kv"
	js "github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
)

// AcrossALoss is a lease's number, and the number of the next lease of the same resource, taken once
// every record of the bucket that counts them was lost.
func AcrossALoss(t testing.TB) (older, newer int64) {
	t.Helper()
	server, err := js.StartServer(t.Context(), js.Config{ServerName: "one", StoreDir: brokertest.TempDir(t),
		StoreMaxBytes: brokertest.StoreMaxBytes, FleetAuth: fleetAuth()})
	if err != nil {
		t.Fatalf("start a broker: %v", err)
	}
	t.Cleanup(server.Shutdown)
	c := client(t, "broker", server)
	const prefix = "loss"
	leases, err := kv.Open(t.Context(), c, c, kv.Config{TTL: time.Minute, BucketPrefix: prefix, Reach: kv.InProcess})
	if err != nil {
		t.Fatalf("open the leases: %v", err)
	}
	t.Cleanup(leases.Close)
	older = heldOnce(t, leases, "one")
	// THE STREAM ITSELF, so that no mark of the records is left either.
	counted, err := c.Stream(t.Context(), "KV_"+prefix+"_epochs")
	if err != nil {
		t.Fatalf("the bucket that counts them: %v", err)
	}
	if err := counted.Purge(t.Context()); err != nil {
		t.Fatalf("lose what it holds: %v", err)
	}
	return older, heldOnce(t, leases, "two")
}

// heldOnce is the number of one hold of the counted lease by owner, given back.
func heldOnce(t testing.TB, leases *kv.Store, owner string) int64 {
	t.Helper()
	resource := coord.WorkerResource("counted")
	lease, refused, err := leases.TryAcquire(t.Context(), resource, coord.AcquireOptions{Owner: owner, TTL: time.Minute})
	if err != nil || lease == nil {
		t.Fatalf("claim the lease for %s: %v, %q, %v", owner, lease, refused, err)
	}
	if ok, err := leases.Release(t.Context(), resource, owner, lease.Epoch); err != nil || !ok {
		t.Fatalf("release it: %v, %v", ok, err)
	}
	return lease.Epoch
}
