package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/fleettime"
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
	room := &storageRoom{records: fleet, now: func() time.Time { return clock },
		clock: fleettime.New(func() time.Time { return clock }, nil)}
	store, err := objstore.NewStore(memobj.New())
	if err != nil {
		t.Fatal(err)
	}
	store.LimitRoom(room)
	put := func(n int) error {
		_, err := store.Put(ctx, bytes.NewReader(make([]byte, n)), 1<<20, objstore.PutMeta{})
		return err
	}
	left := func() int64 { t.Helper(); return storageLeft(t, room) }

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
	if got := left(); got != 0 {
		t.Errorf("left after the count = %d, want 0", got)
	}
	// THE LIMIT LOWERED BELOW WHAT IS STORED refuses every put, the
	// smallest included, and deletes nothing.
	setLimit(400, false)
	if err := put(0); !errors.Is(err, objstore.ErrStorageLimit) {
		t.Errorf("a put under a lowered limit = %v, want it refused", err)
	}
	// BACKUPS COUNT ONLY WHERE THE LIMITS SAY SO.
	count(100, 250, now.Add(3*time.Second))
	if got := left(); got != 300 {
		t.Errorf("left with backups not counted = %d, want 300", got)
	}
	setLimit(400, true)
	if got := left(); got != 50 {
		t.Errorf("left with backups counted = %d, want 50", got)
	}
}

// storageLeft is what room has left under its limit, as a hold opened now sees
// it.
func storageLeft(t *testing.T, room *storageRoom) int64 {
	t.Helper()
	h, err := room.Hold(t.Context())
	if err != nil || h == nil {
		t.Fatalf("a hold under a limit = %v, %v", h, err)
	}
	held := h.(*storageHold)
	room.mu.Lock()
	defer room.mu.Unlock()
	return held.limit - room.used(held.backups)
}

// limitedFleet is a coordination store holding a storage limit and a count of
// the company's files.
func limitedFleet(t *testing.T, limit, counted int64, at time.Time) *coordmemory.Fleet {
	t.Helper()
	fleet := coordmemory.NewFleet()
	if _, ok, err := fleet.SetOperatorLimits(t.Context(), coord.OperatorLimits{MaxStorageBytes: &limit,
		SetAt: at}); err != nil || !ok {
		t.Fatalf("premise: set the limit: %v, %v", ok, err)
	}
	if err := fleet.RecordStorageCount(t.Context(), coord.StorageCount{Node: "node-a", Bytes: counted,
		CountedAt: at}); err != nil {
		t.Fatal(err)
	}
	return fleet
}

// PUTS AT ONCE ON ONE NODE STORE NO MORE THAN THE LIMIT LEAVES: each takes its
// room under the room's lock as its bytes move, so eight 1000-byte puts
// against 1000 bytes left store one file, and the room ends holding exactly
// what was stored and nothing taken.
//
// Mutation: check the room once before the bytes move and count the put only
// once it ends, and the eight store 8000 bytes.
func TestPutsAtOnceOnOneNodeStoreNoMoreThanTheLimit(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	room := &storageRoom{records: limitedFleet(t, 1000, 0, now), now: func() time.Time { return now.Add(time.Second) },
		clock: fleettime.New(func() time.Time { return now.Add(time.Second) }, nil)}
	store, err := objstore.NewStore(memobj.New())
	if err != nil {
		t.Fatal(err)
	}
	store.LimitRoom(room)
	var (
		wg     sync.WaitGroup
		mu     sync.Mutex
		stored int64
	)
	start := make(chan struct{})
	for range 8 {
		wg.Go(func() {
			<-start
			o, err := store.Put(t.Context(), iotest.OneByteReader(bytes.NewReader(make([]byte, 1000))), 1<<20,
				objstore.PutMeta{})
			switch {
			case err == nil:
				mu.Lock()
				stored += o.Size
				mu.Unlock()
			case !errors.Is(err, objstore.ErrStorageLimit):
				t.Errorf("a put past the limit = %v, want a full store", err)
			}
		})
	}
	close(start)
	wg.Wait()
	room.mu.Lock()
	defer room.mu.Unlock()
	if stored > 1000 || room.tookBytes != stored || room.taking != 0 {
		t.Errorf("puts at once stored %d bytes against 1000 left; the room counts %d stored and %d taking",
			stored, room.tookBytes, room.taking)
	}
}

// A NODE KEEPS NOTHING WHILE NO LIMIT IS SET, the default: ten thousand puts
// leave the room empty, and lifting a limit lets go of what it kept.
//
// Mutation: count every put whether or not a limit holds, and the room keeps
// ten thousand entries.
func TestANodeKeepsNothingWhileNoLimitIsSet(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	fleet := coordmemory.NewFleet()
	room := &storageRoom{records: fleet, now: time.Now, clock: fleettime.New(nil, nil)}
	store, err := objstore.NewStore(memobj.New())
	if err != nil {
		t.Fatal(err)
	}
	store.LimitRoom(room)
	for range 10_000 {
		if _, err := store.Put(ctx, strings.NewReader("x"), 1, objstore.PutMeta{}); err != nil {
			t.Fatal(err)
		}
	}
	room.Named(5)
	if n := len(room.took); n != 0 {
		t.Fatalf("with no limit the room kept %d puts", n)
	}
	limit := int64(1 << 20)
	if _, ok, err := fleet.SetOperatorLimits(ctx, coord.OperatorLimits{MaxStorageBytes: &limit,
		SetAt: time.Now()}); err != nil || !ok {
		t.Fatalf("premise: %v, %v", ok, err)
	}
	if _, err := store.Put(ctx, strings.NewReader("x"), 1, objstore.PutMeta{}); err != nil {
		t.Fatal(err)
	}
	if n := len(room.took); n != 1 {
		t.Fatalf("under a limit the room kept %d puts, want the one", n)
	}
	held, _, err := fleet.OperatorLimits(ctx)
	if err != nil {
		t.Fatal(err)
	}
	held.MaxStorageBytes = nil
	if _, ok, err := fleet.SetOperatorLimits(ctx, held); err != nil || !ok {
		t.Fatalf("premise: lift the limit: %v, %v", ok, err)
	}
	if _, err := store.Put(ctx, strings.NewReader("x"), 1, objstore.PutMeta{}); err != nil {
		t.Fatal(err)
	}
	if n, sum := len(room.took), room.tookBytes; n != 0 || sum != 0 {
		t.Errorf("the lifted limit left %d puts (%d bytes) kept", n, sum)
	}
}

// AN UPLOAD'S RESERVATION COUNTS AGAINST THE LIMIT until it lapses or a record
// names its bytes, which then count as this node's own until a count does: a
// put never takes room a reservation holds, and the bytes are never counted by
// neither. A ledger older than the one held, answered after it, changes nothing.
//
// Mutation: leave the ledger out of what is used, take an older ledger over a
// newer one, or count a lapsed hold, and a step here names it.
func TestAnUploadsReservationCountsAgainstTheLimit(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	clock := now.Add(time.Second)
	fleet := limitedFleet(t, 1000, 0, now)
	room := &storageRoom{records: fleet, now: func() time.Time { return clock },
		clock: fleettime.New(func() time.Time { return clock }, nil)}
	ledger := func(bytes int64, until time.Time) uint64 {
		t.Helper()
		_, rev, err := fleet.UploadLedger(ctx)
		if err != nil {
			t.Fatal(err)
		}
		raw := fmt.Sprintf(`{"v":1,"holds":[{"upload":"u-1","principal":"p","bytes":%d,"until":%q,`+
			`"expires":%q,"attempt":1}]}`, bytes, until.Format(time.RFC3339), until.Format(time.RFC3339))
		wrote, err := fleet.SwapUploadLedger(ctx, []byte(raw), rev)
		if err != nil || wrote == 0 {
			t.Fatalf("premise: write the ledger: %d, %v", wrote, err)
		}
		return wrote
	}
	first := ledger(600, now.Add(time.Hour))
	if got := storageLeft(t, room); got != 400 {
		t.Fatalf("left beside a 600-byte reservation = %d, want 400", got)
	}
	// A FINALIZE names the 600 bytes, then writes the hold down to none.
	room.Named(600)
	second := ledger(0, now.Add(time.Hour))
	room.Reserved(clock, second, 0, func() bool { return false })
	room.Reserved(clock, first, 600, func() bool { return true })
	room.mu.Lock()
	used := room.used(false)
	room.mu.Unlock()
	if used != 600 {
		t.Errorf("used once the record named the bytes = %d, want them counted once", used)
	}
	// A COUNT THAT READ THE ROWS names them, and lets this node's go.
	if err := fleet.RecordStorageCount(ctx, coord.StorageCount{Node: "node-a", Bytes: 600,
		CountedAt: clock.Add(time.Second)}); err != nil {
		t.Fatal(err)
	}
	clock = clock.Add(2 * time.Second)
	if got := storageLeft(t, room); got != 400 {
		t.Errorf("left after the count = %d, want 400", got)
	}
	// A HOLD THAT LAPSED counts for nothing.
	ledger(300, clock.Add(-time.Second))
	if got := storageLeft(t, room); got != 400 {
		t.Errorf("left beside a lapsed reservation = %d, want 400", got)
	}
}

// THE LEDGER THAT COUNTS IS THE ONE THE STORE HAS. Of two that were on their
// way at once that is the one of the higher revision, whichever was answered
// last. One that was asked for after the other was told counts whatever its
// revision: a broker put back from an older copy of its store counts on from
// there.
//
// Mutations: go by the revisions alone; by when each was asked for alone; by
// which was told last; have one count from when it was asked for on.
func TestTheLedgerThatCountsIsTheOneTheStoreHas(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	type ledger struct {
		asked, told int // seconds after start
		revision    uint64
		bytes       int64
	}
	for name, tc := range map[string]struct {
		is   []ledger
		want int64
	}{
		"a read answered after a write that it missed":      {[]ledger{{2, 3, 6, 700}, {1, 4, 5, 600}}, 700},
		"the same, sent while the write was on its way":     {[]ledger{{1, 3, 6, 700}, {2, 4, 5, 600}}, 700},
		"a write answered after a read that missed it":      {[]ledger{{2, 3, 5, 600}, {1, 4, 6, 700}}, 700},
		"a write answered after a read that found more":     {[]ledger{{2, 3, 7, 900}, {1, 4, 6, 700}}, 900},
		"a read that found more, answered after a write":    {[]ledger{{1, 3, 6, 700}, {2, 4, 7, 900}}, 900},
		"one after the other":                               {[]ledger{{1, 2, 5, 600}, {3, 4, 6, 100}}, 100},
		"once the store went back":                          {[]ledger{{1, 2, 500, 900}, {3, 4, 40, 700}}, 700},
		"once the store went back to before there was one":  {[]ledger{{1, 2, 500, 900}, {3, 4, 0, 0}}, 0},
		"what follows in a store that went back":            {[]ledger{{1, 2, 500, 900}, {3, 4, 40, 700}, {5, 6, 41, 200}}, 200},
		"a late answer among those of a store that is back": {[]ledger{{1, 2, 500, 900}, {4, 5, 41, 700}, {3, 6, 40, 200}}, 700},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			clock := start
			room := &storageRoom{now: func() time.Time { return clock }}
			for _, l := range tc.is {
				clock = start.Add(time.Duration(l.told) * time.Second)
				room.Reserved(start.Add(time.Duration(l.asked)*time.Second), l.revision, l.bytes, func() bool { return true })
			}
			if used := room.used(false); used != tc.want {
				t.Errorf("%d bytes count as reserved, want %d", used, tc.want)
			}
		})
	}
}

// ledgerOf is a fleet whose upload ledger is what says answers.
type ledgerOf struct {
	*coordmemory.Fleet
	says func() (bytes int64, until time.Time, revision uint64)
}

func (l *ledgerOf) UploadLedger(context.Context) ([]byte, uint64, error) {
	bytes, until, revision := l.says()
	return fmt.Appendf(nil, `{"v":1,"holds":[{"upload":"u-1","principal":"p","bytes":%d,"until":%q,"expires":%q,"attempt":1}]}`,
		bytes, until.Format(time.RFC3339), until.Format(time.RFC3339)), revision, nil
}

// A HOLD GOES BY THE LEDGER IT READ, at once where the broker was put back
// from an older copy of its store: what was reserved in the copy counts for as
// long as it holds there, and nothing of what was reserved since. What this node
// wrote while the hold read the ledger stands before what the hold read.
//
// Mutations: keep the ledger of the highest revision; date the reading when
// it was answered.
func TestAHoldGoesByTheLedgerOfAStoreThatWentBack(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	clock := now
	fleet := &ledgerOf{Fleet: limitedFleet(t, 1000, 0, now)}
	room := &storageRoom{records: fleet, now: func() time.Time { return clock },
		clock: fleettime.New(func() time.Time { return clock }, nil)}
	left := func(want int64, when string) {
		t.Helper()
		clock = clock.Add(time.Second)
		if got := storageLeft(t, room); got != want {
			t.Errorf("left %s = %d, want %d", when, got, want)
		}
	}
	fleet.says = func() (int64, time.Time, uint64) { return 600, now.Add(time.Hour), 500 }
	left(400, "beside a 600-byte reservation")
	fleet.says = func() (int64, time.Time, uint64) { return 300, now.Add(3 * time.Hour), 40 }
	left(700, "once the store went back to one of 300 bytes")
	clock = now.Add(2 * time.Hour)
	left(700, "once the reservation that is gone would have lapsed")
	fleet.says = func() (int64, time.Time, uint64) {
		clock = clock.Add(time.Second)
		room.Reserved(clock, 41, 800, func() bool { return true })
		clock = clock.Add(time.Second)
		return 300, now.Add(3 * time.Hour), 40
	}
	left(200, "beside 800 bytes that were reserved while the hold read the ledger")
}

// A RESERVATION COUNTS ON A NODE AHEAD UNTIL ITS HOLD PASSES ON THE FLEET'S
// TIME: the hold was minted on the fleet's time, so a node whose own clock
// runs an hour ahead, measured, still counts a hold with ten minutes left,
// and lets its bytes go once the hold passes there.
//
// Mutation: judge the hold on the node's own clock, and the room counts none
// of the 600 reserved bytes while their hold still stands.
func TestAReservationCountsOnANodeAheadUntilItsHoldPasses(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	const ahead = time.Hour
	at := now.Add(ahead)
	fleet := limitedFleet(t, 1000, 0, now)
	room := &storageRoom{records: fleet, now: func() time.Time { return at },
		clock: fleettime.New(func() time.Time { return at },
			func() (time.Duration, time.Duration, bool) { return ahead, time.Second, true })}
	until := now.Add(10 * time.Minute).Format(time.RFC3339)
	raw := fmt.Sprintf(`{"v":1,"holds":[{"upload":"u-1","principal":"p","bytes":600,"until":%q,`+
		`"expires":%q,"attempt":1}]}`, until, until)
	_, rev, err := fleet.UploadLedger(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if wrote, err := fleet.SwapUploadLedger(ctx, []byte(raw), rev); err != nil || wrote == 0 {
		t.Fatalf("premise: write the ledger: %d, %v", wrote, err)
	}
	if got := storageLeft(t, room); got != 400 {
		t.Errorf("left beside a hold with ten minutes left, on a node an hour ahead = %d, want 400", got)
	}
	at = at.Add(10*time.Minute + time.Second)
	if got := storageLeft(t, room); got != 1000 {
		t.Errorf("left once the hold passed on the fleet's time = %d, want 1000", got)
	}
}

// A COUNT IS THE BYTES THE ROWS NAME AND EACH NODE'S NEWEST BACKUP, recorded
// for every node's store to read. What else the rows keep in the store is
// counted apart, but for a box that a reader goes on without.
//
// Mutations: leave the backups out of the count; hold the company to what is
// kept beside its files; leave out what was replaced, or what the engine can
// build again; count the boxes.
func TestACountRecordsTheFilesAndTheBackups(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	fleet := coordmemory.NewFleet()
	for owner, size := range map[string]int64{"node-a": 70, "node-b": 30} {
		if err := fleet.PutBackupPoint(ctx, coord.BackupPoint{Owner: owner, At: provedAt(time.Now()),
			Streams:  map[string]coord.Position{"CREWLET_TRACKER_LOG": {Stream: "CREWLET_TRACKER_LOG", Generation: 1, Seq: 1}},
			Verified: true, Bytes: size}); err != nil {
			t.Fatalf("premise: %v", err)
		}
	}
	e := &Engine{id: "node-a", backends: &Backends{Fleet: fleet}}
	e.countStorage(ctx, collect.References{
		&storedSource{takes: map[objstore.Standing]int64{objstore.Required: 1234, objstore.Retired: 5, objstore.Expendable: 900}},
		&storedSource{takes: map[objstore.Standing]int64{objstore.Required: 66, objstore.Derived: 7}}})
	got, found, err := fleet.StorageCount(ctx)
	got.CountedAt = time.Time{}
	if want := (coord.StorageCount{Node: "node-a", Files: 2, Bytes: 1300, OtherFiles: 2, OtherBytes: 12, BackupBytes: 100}); err != nil || !found || got != want {
		t.Errorf("the count recorded = %+v (found %v, %v), want %+v", got, found, err, want)
	}
}

// storedSource is a domain whose tables of each standing here name one object, which takes so many bytes.
type storedSource struct {
	namedNothing
	takes map[objstore.Standing]int64
}

func (s *storedSource) Stored(_ context.Context, of ...objstore.Standing) (n objstore.Amount, complete bool, _ error) {
	for _, standing := range of {
		if bytes, has := s.takes[standing]; has {
			n.Add(1, bytes)
		}
	}
	return n, true, nil
}
