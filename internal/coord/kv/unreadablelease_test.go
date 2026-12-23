package kv

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/coordtest"
	"github.com/crewlet/crewlet/internal/jsapi"
	js "github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
)

// refusing is a bucket whose every write over a held revision is refused, as a server
// that cannot read the message there refuses it: "wrong last sequence: 0".
type refusing struct{ jetstream.KeyValue }

func (refusing) Update(context.Context, string, []byte, uint64) (uint64, error) {
	return 0, jetstream.ErrKeyRevisionMismatch
}

// A LEASE THE SERVER HOLDS AND CANNOT READ IS NEITHER LOST NOR FREE: its holder's
// renewal is unknown, whether it writes over the revision it last wrote, which the
// server refuses as if the key held nothing, or reads the record first; and nobody
// else's claim of it is granted.
//
// Mutation: take the leader's "no message" for an answer ([jsapi.Leader.Confirm]), and
// each renewal says that the lease is gone.
func TestALeaseTheServerCannotReadIsNeitherLostNorFree(t *testing.T) {
	t.Parallel()
	const holder = "holder"
	resource := coord.SeatResource(uuid.New())
	dir := brokertest.TempDir(t)
	open := func() (*js.Server, *Store) {
		srv, err := js.StartServer(t.Context(), js.Config{ServerName: "member", StoreDir: dir,
			StoreMaxBytes: brokertest.StoreMaxBytes})
		if err != nil {
			t.Fatalf("start the broker: %v", err)
		}
		t.Cleanup(srv.Shutdown)
		nc, err := srv.Conn()
		if err != nil {
			t.Fatalf("connect: %v", err)
		}
		t.Cleanup(nc.Close)
		client, err := jsapi.Embedded().Client(nc)
		if err != nil {
			t.Fatalf("a client: %v", err)
		}
		return srv, openStoreAt(t, client, InProcess, coordtest.LongTTL, "unread")
	}
	srv, first := open()
	lease, refused, err := first.TryAcquire(t.Context(), resource, coord.AcquireOptions{Owner: holder, TTL: coordtest.LongTTL})
	if err != nil || lease == nil {
		t.Fatalf("TryAcquire = %v, %v, %v", lease, refused, err)
	}
	wrote, known := first.known.lookup(first.laneFor(resource), resource, holder)
	if !known {
		t.Fatal("the store does not know the record it just wrote")
	}
	srv.Shutdown()

	_, store := open()
	l := store.laneFor(resource)
	mend := brokertest.Unopenable(t, dir, l.stream)
	answers := l.kv
	l.kv = refusing{answers}
	for how, knows := range map[string]bool{"over the revision it wrote": true, "after a read": false} {
		if knows {
			store.known.remember(l, resource, wrote.revision, wrote.value)
		}
		if held, err := store.Renew(t.Context(), resource, holder, lease.Epoch, coordtest.LongTTL); held || !errors.Is(err,
			coord.ErrUnavailable) {
			t.Errorf("a renewal %s = %v, %v; want ErrUnavailable", how, held, err)
		}
	}
	l.kv = answers
	if taken, _, err := store.TryAcquire(t.Context(), resource, coord.AcquireOptions{Owner: "other", TTL: coordtest.LongTTL}); taken != nil ||
		!errors.Is(err, coord.ErrUnavailable) {
		t.Errorf("another's claim of the lease = %+v, %v; want ErrUnavailable", taken, err)
	}
	mend()
	if held, err := store.Renew(t.Context(), resource, holder, lease.Epoch, coordtest.LongTTL); err != nil || !held {
		t.Errorf("a renewal once the file opens = %v, %v; want the lease still held", held, err)
	}
}
