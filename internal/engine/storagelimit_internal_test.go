package engine

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/objstore/collect"
	"github.com/crewlet/crewlet/internal/objstore/memobj"
)

// THE STORAGE LIMIT HOLDS AT, OVER AND UNDER A LOWERED LIMIT: a node's store
// refuses a put once the last count reaches the limit, one that would pass it,
// and every put once the limit is lowered below what is stored, while a put
// that fits is stored and counted at once, before the next count names it.
//
// Mutation: drop this node's own puts from what is used, or read a limit
// lowered below the count as room, and a case here names it.
func TestAStoreIsHeldToTheCompanysStorageLimit(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	fleet := coordmemory.NewFleet()
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	setLimit := func(limit int64, backups bool) {
		t.Helper()
		held, _, err := fleet.OperatorLimits(ctx)
		if err != nil {
			t.Fatal(err)
		}
		held.MaxStorageBytes, held.StorageCountsBackups, held.SetAt = &limit, backups, now
		if _, ok, err := fleet.SetOperatorLimits(ctx, held); err != nil || !ok {
			t.Fatalf("premise: set the limit: %v, %v", ok, err)
		}
	}
	count := func(bytes, backups int64, at time.Time) {
		t.Helper()
		if err := fleet.RecordStorageCount(ctx, coord.StorageCount{Node: "node-a", Bytes: bytes,
			BackupBytes: backups, CountedAt: at}); err != nil {
			t.Fatal(err)
		}
	}
	clock := now
	room := &storageRoom{records: fleet, now: func() time.Time { return clock }}
	store, err := objstore.NewStore(memobj.New())
	if err != nil {
		t.Fatal(err)
	}
	store.LimitRoom(room)
	put := func(n int) error {
		_, err := store.Put(ctx, bytes.NewReader(make([]byte, n)), 1<<20, objstore.PutMeta{})
		return err
	}

	if err := put(500); err != nil {
		t.Fatalf("a put with no limit set = %v", err)
	}
	count(900, 0, now)
	setLimit(1000, false)
	if err := put(101); !errors.Is(err, objstore.ErrStorageLimit) {
		t.Errorf("a put over what is left = %v, want it refused as a full store", err)
	}
	clock = now.Add(time.Second)
	if err := put(100); err != nil {
		t.Errorf("a put of exactly what is left = %v, want it stored", err)
	}
	// AT THE LIMIT by this node's own put, before any count names it.
	if err := put(1); !errors.Is(err, objstore.ErrStorageLimit) {
		t.Errorf("a put at the limit = %v, want it refused", err)
	}
	// A COUNT THAT READ THE ROWS AFTER THAT PUT names it: counted once.
	count(1000, 0, now.Add(2*time.Second))
	if left, capped, err := room.Left(ctx); err != nil || !capped || left != 0 {
		t.Errorf("Left after the count = %d, %v, %v; want 0 under a limit", left, capped, err)
	}
	// THE LIMIT LOWERED BELOW WHAT IS STORED refuses every put, the
	// smallest included, and deletes nothing.
	setLimit(400, false)
	if err := put(0); !errors.Is(err, objstore.ErrStorageLimit) {
		t.Errorf("a put under a lowered limit = %v, want it refused", err)
	}
	// BACKUPS COUNT ONLY WHERE THE LIMITS SAY SO.
	count(100, 250, now.Add(3*time.Second))
	if left, _, _ := room.Left(ctx); left != 300 {
		t.Errorf("Left with backups not counted = %d, want 300", left)
	}
	setLimit(400, true)
	if left, _, _ := room.Left(ctx); left != 50 {
		t.Errorf("Left with backups counted = %d, want 50", left)
	}
}

// A COUNT IS THE BYTES THE ROWS NAME AND EACH NODE'S NEWEST BACKUP, recorded
// for every node's store to read.
//
// Mutation: leave the backups out of the count, and this names it.
func TestACountRecordsTheFilesAndTheBackups(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	fleet := coordmemory.NewFleet()
	for owner, size := range map[string]int64{"node-a": 70, "node-b": 30} {
		if err := fleet.PutBackupPoint(ctx, coord.BackupPoint{Owner: owner, At: time.Now(),
			Streams:  map[string]coord.Position{"CREWLET_TRACKER_LOG": {Stream: "CREWLET_TRACKER_LOG", Generation: 1, Seq: 1}},
			Verified: true, Bytes: size}); err != nil {
			t.Fatalf("premise: %v", err)
		}
	}
	e := &Engine{id: "node-a", backends: &Backends{Fleet: fleet}}
	e.countStorage(ctx, collect.References{&storedSource{bytes: 1234}, &storedSource{bytes: 66}})
	got, found, err := fleet.StorageCount(ctx)
	if err != nil || !found || got.Bytes != 1300 || got.BackupBytes != 100 || got.Node != "node-a" {
		t.Errorf("the count recorded = %+v (found %v, %v), want 1300 bytes and 100 of backups", got, found, err)
	}
}

// storedSource is a domain whose required tables name bytes, and nothing else.
type storedSource struct {
	namedNothing
	bytes int64
}

func (s *storedSource) StoredBytes(context.Context) (int64, bool, error) { return s.bytes, true, nil }
