package sandbox

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/executorkeep"
)

// awaitReserve starts a reservation of n in its own goroutine, its outcome
// sent on the channel it returns.
func awaitReserve(ctx context.Context, r *rebuildRoom, n int64) <-chan error {
	done := make(chan error, 1)
	go func() {
		release, err := r.reserve(ctx, n)
		if err == nil {
			defer release()
		}
		done <- err
	}()
	return done
}

// still says whether a reservation started by [awaitReserve] is still waiting,
// once every goroutine of the bubble has done all it can; its outcome stays
// on the channel.
func still(done <-chan error) bool {
	synctest.Wait()
	return len(done) == 0
}

// THE ROOM IS SHARED BY THE BYTE: stores of a few hundred KiB, as a session's
// usually are, rebuild side by side beside a large one holding most of the
// room, at once; a large one that does not fit waits for room and is served
// once it is given back; and a small one asked while it waits is served at
// once, never queued behind it. The kept bound's store fits the empty room.
//
// Mutations, each red: a first-come room (semaphore.Weighted); a give that
// wakes no waiter; a store at the bound refused.
func TestTheRebuildRoomIsSharedByTheByte(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		r := newRebuildRoom()
		whole, err := r.reserve(t.Context(), executorkeep.StoreMaxBytes)
		if err != nil {
			t.Fatalf("a store at the kept bound in the empty room: %v", err)
		}
		whole()
		began := time.Now()
		large, err := r.reserve(t.Context(), 128<<20)
		if err != nil {
			t.Fatal(err)
		}
		var small []func()
		for range 4 {
			release, err := r.reserve(t.Context(), 460<<10)
			if err != nil {
				t.Fatalf("a small store beside a large one: %v", err)
			}
			small = append(small, release)
		}
		if waited := time.Since(began); waited != 0 {
			t.Errorf("the small stores waited %s beside the large one, want none", waited)
		}
		second := awaitReserve(t.Context(), r, 128<<20)
		if !still(second) {
			t.Fatal("a second large store was served with the room full, want it waiting")
		}
		release, err := r.reserve(t.Context(), 460<<10)
		if err != nil || time.Since(began) != 0 {
			t.Fatalf("a small store asked while a large one waited came to %v after %s, want served at once",
				err, time.Since(began))
		}
		release()
		large()
		if still(second) {
			t.Fatal("the waiting large store was not served once the room came back")
		}
		if err := <-second; err != nil {
			t.Errorf("the waiting large store: %v", err)
		}
		for _, release := range small {
			release()
		}
		if disk, memory := r.freeBytes(); disk != rebuildRoomBytes || memory != rebuildRoomMemoryBytes {
			t.Errorf("the room holds %d bytes of disk and %d of memory free once all are given back, "+
				"want its %d and %d", disk, memory, rebuildRoomBytes, rebuildRoomMemoryBytes)
		}
	})
}

// THE REBUILDS OF A PROCESS HOLD ONE AT THE BOUND'S MEMORY AT MOST, the
// line internal/nodebudget keeps for them, however small their stores: stores
// of a few hundred KiB, whose disk the room has for a hundred, rebuild side
// by side as far as their memory fits, and the next waits. Each reserves its
// data AND its main stack, which the kernel counts apart from its data
// (executorkeep.StoreRebuildStackBytes): twelve fit, where their data alone
// would let a thirteenth in.
//
// Mutations, each red: reserve no memory; reserve the data without the stack,
// and the next is served past the line.
func TestTheRebuildRoomHoldsOneRebuildsDataAtMost(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		r := newRebuildRoom()
		small := int64(460 << 10)
		each := executorkeep.StoreRebuildDataBytes(small) + executorkeep.StoreRebuildStackBytes
		fit := rebuildRoomMemoryBytes / each
		if fit*executorkeep.StoreRebuildBytes(small) >= rebuildRoomBytes/2 {
			t.Fatalf("%d small stores take half the room's disk, so its disk, not its memory, is tested",
				fit)
		}
		if rebuildRoomMemoryBytes/executorkeep.StoreRebuildDataBytes(small) == fit {
			t.Fatalf("as many small stores' data as their data and stacks fit the room, %d, so the stack's "+
				"share is not tested", fit)
		}
		for range fit {
			release, err := r.reserve(t.Context(), small)
			if err != nil {
				t.Fatalf("a small store beside others within the memory: %v", err)
			}
			defer release()
		}
		next := awaitReserve(t.Context(), r, small)
		if !still(next) {
			t.Errorf("a store past the room's memory was served beside %d others, want it waiting", fit)
		}
	})
}

// A STORE PAST THE ROOM IS REFUSED AT ONCE, by name, as too large: it could
// never fit, so it never waits, even with the room empty.
//
// Mutation: drop the check, and the store waits out the minute instead.
func TestAStorePastTheRebuildRoomIsRefusedAtOnce(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		r := newRebuildRoom()
		began := time.Now()
		release, err := r.reserve(t.Context(), executorkeep.StoreMaxBytes+1)
		if err == nil {
			release()
		}
		if !errors.Is(err, errRebuildPastRoom) || !errors.Is(err, executorkeep.ErrSessionTooLarge) ||
			time.Since(began) != 0 {
			t.Errorf("a store past the room came to %v after %s, want refused at once as too large", err,
				time.Since(began))
		}
		if loss, _ := takeRefusal(t.Context(), err, atTextBound); loss != executorkeep.LossTooLarge {
			t.Errorf("the refusal is the loss %q, want %q", loss, executorkeep.LossTooLarge)
		}
	})
}

// A STORE PAST THE ROOM IS TOLD WHAT IT IS PAST: the disk, the memory (its
// data and its main stack) or both, each with what it needs and what the room
// holds, so an operator reads which of the node's rooms to look at.
//
// Mutations, each red: name the disk alone, as a refusal past the data once
// did, and the memory case goes red; ask the data without the stack, and the
// room a byte short of both serves it.
func TestAStorePastTheRebuildRoomIsToldWhatItIsPast(t *testing.T) {
	t.Parallel()
	const n = 1 << 20
	disk := executorkeep.StoreRebuildBytes(n)
	memory := executorkeep.StoreRebuildDataBytes(n) + executorkeep.StoreRebuildStackBytes
	diskPast := fmt.Sprintf("it needs %d bytes of disk, the room holds %d", disk, disk-1)
	memoryPast := fmt.Sprintf("it needs %d bytes of memory, the room holds %d", memory, memory-1)
	for name, c := range map[string]struct {
		disk, memory int64
		want, not    []string
	}{
		"disk":   {disk - 1, memory, []string{diskPast}, []string{"of memory"}},
		"memory": {disk, memory - 1, []string{memoryPast}, []string{"of disk"}},
		"both":   {disk - 1, memory - 1, []string{diskPast, memoryPast}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			release, err := newRebuildRoomOf(c.disk, c.memory).reserve(t.Context(), n)
			if err == nil {
				release()
			}
			if !errors.Is(err, errRebuildPastRoom) {
				t.Fatalf("a store past the room came to %v, want refused as past it", err)
			}
			for _, w := range c.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("the refusal %q does not say %q", err, w)
				}
			}
			for _, w := range c.not {
				if strings.Contains(err.Error(), w) {
					t.Errorf("the refusal %q names %q, which the store is not past", err, w)
				}
			}
		})
	}
}

// A CANCELLED WAIT HOLDS NOTHING: a store waiting for room whose take ends is
// refused naming its take's end, and the room holds what it held before; a
// reservation given back twice is given back once.
//
// Mutations, each red: wait past the take's context; give a reservation back
// on each call.
func TestACancelledRebuildWaitHoldsNothing(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		r := newRebuildRoom()
		held, err := r.reserve(t.Context(), 200<<20)
		if err != nil {
			t.Fatal(err)
		}
		heldDisk, heldMemory := r.freeBytes()
		ctx, cancel := context.WithCancel(t.Context())
		waiting := awaitReserve(ctx, r, 64<<20)
		if !still(waiting) {
			t.Fatal("a store was served with the room full, want it waiting")
		}
		cancel()
		if still(waiting) {
			t.Fatal("a store whose take ended still waits")
		}
		if err := <-waiting; !errors.Is(err, context.Canceled) {
			t.Errorf("a store whose take ended came to %v, want its take's end named", err)
		}
		if disk, memory := r.freeBytes(); disk != heldDisk || memory != heldMemory {
			t.Errorf("the room holds %d and %d free after the cancelled wait, want the %d and %d it held before",
				disk, memory, heldDisk, heldMemory)
		}
		held()
		held()
		if disk, memory := r.freeBytes(); disk != rebuildRoomBytes || memory != rebuildRoomMemoryBytes {
			t.Errorf("the room holds %d and %d free once given back twice, want its %d and %d", disk, memory,
				rebuildRoomBytes, rebuildRoomMemoryBytes)
		}
	})
}

// A WAIT PAST THE MINUTE IS REFUSED BY NAME, as a take refused spool room is:
// the store is not kept, the loss `no_spool_room`.
//
// Mutation: classify the refusal as any other loss.
func TestARebuildWaitPastTheMinuteIsRefusedByName(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		r := newRebuildRoom()
		held, err := r.reserve(t.Context(), executorkeep.StoreMaxBytes)
		if err != nil {
			t.Fatal(err)
		}
		defer held()
		began := time.Now()
		release, err := r.reserve(t.Context(), 1<<20)
		if err == nil {
			release()
		}
		if !errors.Is(err, errRebuildRoomHeld) || time.Since(began) != spoolRoomWait {
			t.Errorf("a store the room stayed full for came to %v after %s, want refused after %s", err,
				time.Since(began), spoolRoomWait)
		}
		if loss, _ := takeRefusal(t.Context(), err, atTextBound); loss != executorkeep.LossNoSpoolRoom {
			t.Errorf("the refusal is the loss %q, want %q", loss, executorkeep.LossNoSpoolRoom)
		}
	})
}

// TWO TAKES REBUILDING AT ONCE NEITHER BLOCK THE OTHER: spool room first, then
// rebuild room. A take holding its spool room and waiting for the rebuild room
// leaves the take that holds the rebuild room spooling from its own room
// without a wait, and is served once that take gives its rebuild room back.
//
// Mutation: a spool take that waits for the node's room, and the holder of
// the rebuild room waits on the take waiting for it.
func TestTwoTakesRebuildingAtOnceNeitherBlocksTheOther(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		room := newSpoolRoom(nil)
		holds := make([]*spoolHold, 0, maxConcurrentSaves+1)
		for range maxConcurrentSaves + 1 {
			if !room.sem.TryAcquire(takeRoomBytes) {
				t.Fatal("the spool room holds fewer takes than its count")
			}
			holds = append(holds, newSpoolHold(room, takeRoomBytes))
		}
		defer func() {
			for _, h := range holds {
				h.release()
			}
		}()
		first, second := holds[0].scrubbing(t.TempDir()), holds[1].scrubbing(t.TempDir())
		rebuilding, err := first.Rebuild(t.Context(), executorkeep.StoreMaxBytes)
		if err != nil {
			t.Fatal(err)
		}
		waiting := make(chan error, 1)
		go func() {
			release, err := second.Rebuild(t.Context(), 1<<20)
			if err == nil {
				release()
			}
			waiting <- err
		}()
		if !still(waiting) {
			t.Fatal("the second take was served its rebuild room while the first held it all")
		}
		began := time.Now()
		for range 8 {
			if err := first.Take(1 << 20); err != nil {
				t.Fatalf("the take holding the rebuild room spooling from its own room: %v", err)
			}
		}
		first.Give(8 << 20)
		if time.Since(began) != 0 {
			t.Errorf("the take holding the rebuild room waited %s to spool", time.Since(began))
		}
		rebuilding()
		if still(waiting) {
			t.Fatal("the second take was not served once the first gave its rebuild room back")
		}
		if err := <-waiting; err != nil {
			t.Errorf("the second take's rebuild: %v", err)
		}
		if disk, memory := room.rebuild.freeBytes(); disk != rebuildRoomBytes || memory != rebuildRoomMemoryBytes {
			t.Errorf("the rebuild room holds %d and %d free once both are done, want its %d and %d", disk, memory,
				rebuildRoomBytes, rebuildRoomMemoryBytes)
		}
	})
}
