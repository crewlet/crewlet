package jetstream

import (
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
)

// A BROKER'S CLAIM ON ITS VOLUME IS ITS LIMIT LESS WHAT IT STORES, AND ONLY A
// BROKER WITH A VOLUME HAS ONE.
//
// A neighbour on the broker's disk (the code cache) must leave the broker what
// it may still write, in bytes, never ceilings: a reservation holding nothing
// has written nothing, and an accepted message has spent the disk whatever its
// stream reserved. An in-memory or external broker holds none of this disk.
//
// Mutation: report the reservations instead of the bytes stored, and the
// reservation moves the claim.
func TestAVolumeClaimIsWhatTheBrokerMayStillWrite(t *testing.T) {
	t.Parallel()
	const declared = int64(9) << 30
	dir := brokertest.TempDir(t)
	q := newQueueWith(t, Config{StoreDir: dir, StoreMaxBytes: declared})

	before, found, err := q.VolumeClaim()
	if err != nil || !found {
		t.Fatalf("VolumeClaim = (%+v, %t, %v), want the file store's claim", before, found, err)
	}
	if before.Dir != dir || before.Limit != declared || before.Unclaimed() != declared-before.Stored {
		t.Fatalf("claim = %+v (unclaimed %d), want %s's %d-byte limit less what it stores",
			before, before.Unclaimed(), dir, declared)
	}

	const ceiling = int64(1) << 30
	if err := q.EnsureDomainStream(t.Context(), budgetLog("CLAIM", ceiling)); err != nil {
		t.Fatalf("EnsureDomainStream: %v", err)
	}
	reserved, _, err := q.VolumeClaim()
	if err != nil {
		t.Fatalf("VolumeClaim: %v", err)
	}
	if before.Unclaimed()-reserved.Unclaimed() >= ceiling {
		t.Fatalf("a %d-byte reservation took %d bytes from the claim: the volume is spent "+
			"by bytes written, never by a ceiling", ceiling, before.Unclaimed()-reserved.Unclaimed())
	}

	payload := make([]byte, 256<<10)
	for range 4 {
		if _, err := q.js.Publish(t.Context(), "crewlet.budget.CLAIM.x", payload); err != nil {
			t.Fatalf("Publish: %v", err)
		}
	}
	wrote, _, err := q.VolumeClaim()
	if err != nil {
		t.Fatalf("VolumeClaim: %v", err)
	}
	if spent := reserved.Unclaimed() - wrote.Unclaimed(); spent < 4*int64(len(payload)) {
		t.Fatalf("a mebibyte written took %d bytes from the claim", spent)
	}

	if claim, found, err := newQueue(t).VolumeClaim(); err != nil || found {
		t.Errorf("a broker holding its streams in memory: VolumeClaim = (%+v, %t, %v), "+
			"want none", claim, found, err)
	}
	// An external queue is one with no embedded server, the field
	// VolumeClaim branches on.
	external := newQueueWith(t, Config{StoreDir: brokertest.TempDir(t), StoreMaxBytes: brokertest.StoreMaxBytes})
	server := external.embedded
	external.embedded = nil
	claim, found, err := external.VolumeClaim()
	external.embedded = server
	if err != nil || found {
		t.Errorf("an external broker: VolumeClaim = (%+v, %t, %v), want none", claim, found, err)
	}
}

// A CLAIM'S ROOM NEVER GOES BELOW NOTHING, AND A SERVER HOLDING TO NO LIMIT
// MAY TAKE THE WHOLE VOLUME.
func TestAVolumeClaimsRoom(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		claim VolumeClaim
		want  int64
	}{
		{VolumeClaim{Limit: 10, Stored: 4}, 6},
		{VolumeClaim{Limit: 10, Stored: 12}, 0},
		{VolumeClaim{Limit: -1, Stored: 12}, -1},
	} {
		if got := tc.claim.Unclaimed(); got != tc.want {
			t.Errorf("%+v.Unclaimed() = %d, want %d", tc.claim, got, tc.want)
		}
	}
}

// THE COORDINATION RECORDS' ROOM IS WHAT NO STREAM MAY COME TO HOLD: a log's
// whole ceiling is out of it before a byte is written and writing into the log
// moves nothing, while a stream with no ceiling takes what it stores. A broker
// that holds no file streams of this node's says none.
//
// Mutations, each red: count only what is stored; count only the ceilings.
func TestTheCoordinationRoomLeavesEveryStreamItsCeiling(t *testing.T) {
	t.Parallel()
	const declared, ceiling = int64(9) << 30, int64(1) << 30
	q := newQueueWith(t, Config{StoreDir: brokertest.TempDir(t), StoreMaxBytes: declared})
	room := func() int64 {
		t.Helper()
		left, holds, err := q.CoordinationRoom()
		if err != nil || !holds {
			t.Fatalf("CoordinationRoom = (%d, %t, %v), want the file store's", left, holds, err)
		}
		return left
	}
	empty := room()
	if empty > declared {
		t.Fatalf("%d bytes are left of a %d-byte limit", empty, declared)
	}
	if err := q.EnsureDomainStream(t.Context(), budgetLog("ROOM", ceiling)); err != nil {
		t.Fatalf("EnsureDomainStream: %v", err)
	}
	reserved := room()
	if empty-reserved != ceiling {
		t.Errorf("a log of a %d-byte ceiling took %d from the room", ceiling, empty-reserved)
	}
	payload := make([]byte, 256<<10)
	if _, err := q.js.Publish(t.Context(), "crewlet.budget.ROOM.x", payload); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if wrote := room(); wrote != reserved {
		t.Errorf("a write into the log's own ceiling moved the room by %d", reserved-wrote)
	}
	if _, err := q.js.CreateStream(t.Context(), jetstream.StreamConfig{Name: "UNBOUNDED",
		Subjects: []string{"unbounded.>"}, Storage: jetstream.FileStorage}); err != nil {
		t.Fatalf("CreateStream: %v", err)
	}
	if _, err := q.js.Publish(t.Context(), "unbounded.x", payload); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if took := reserved - room(); took < int64(len(payload)) {
		t.Errorf("%d bytes stored under no ceiling took %d from the room", len(payload), took)
	}
	if left, holds, err := newQueue(t).CoordinationRoom(); err != nil || holds {
		t.Errorf("an in-memory broker's room = (%d, %t, %v), want none", left, holds, err)
	}
}
