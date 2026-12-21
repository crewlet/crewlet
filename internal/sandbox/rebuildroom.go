package sandbox

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/executorkeep"
)

// errRebuildPastRoom is a store whose rebuild needs more than the whole room:
// it can never fit, so it is refused at once, never left waiting.
var errRebuildPastRoom = fmt.Errorf("%w: the session store needs more room to rebuild than this node's "+
	"rebuild room holds", executorkeep.ErrSessionTooLarge)

// errRebuildRoomHeld is a store whose rebuild found no room within
// [spoolRoomWait]: the take keeps nothing, as one refused spool room does
// ([executorkeep.LossNoSpoolRoom]).
var errRebuildRoomHeld = errors.New("sandbox: this node's rebuild room stayed held by other rebuilds")

// rebuildRoom is the room every rebuild of a kept session store on one process
// shares, of disk ([rebuildRoomBytes]) and of memory, its data and main stack
// ([rebuildRoomMemoryBytes]), BY THE BYTE: each rebuild reserves what its store
// needs of both, so small stores rebuild side by side, only a large one waits,
// and a process's rebuilds never hold more memory than one at the bound,
// internal/nodebudget's line. A waiter is served whenever its need fits, never
// queued behind a larger one as [semaphore.Weighted] would.
//
// LOCK ORDER: spool room, then rebuild room. A take reserves it holding its
// spool room ([spoolHold.scrubbing] is the only way to it), and a rebuild takes
// spool room only from its own hold, which refuses rather than waits
// ([spoolHold.takeLocked]); so no holder of either waits for the other.
type rebuildRoom struct {
	// disk and memory are the whole room; freeDisk and freeMemory what is
	// free of each.
	disk, memory         int64
	mu                   sync.Mutex
	freeDisk, freeMemory int64
	// freed is closed, and replaced, whenever room is given back.
	freed chan struct{}
}

// newRebuildRoom is an empty room of [rebuildRoomBytes] and
// [rebuildRoomMemoryBytes].
func newRebuildRoom() *rebuildRoom {
	return newRebuildRoomOf(rebuildRoomBytes, rebuildRoomMemoryBytes)
}

// newRebuildRoomOf is an empty room of disk and memory bytes.
func newRebuildRoomOf(disk, memory int64) *rebuildRoom {
	return &rebuildRoom{disk: disk, memory: memory, freeDisk: disk, freeMemory: memory, freed: make(chan struct{})}
}

// pastRoom says what of the whole room a rebuild needing disk and memory is
// past, each need beside its room, or "" for a need the room holds.
func (r *rebuildRoom) pastRoom(disk, memory int64) string {
	var past []string
	if disk > r.disk {
		past = append(past, fmt.Sprintf("it needs %d bytes of disk, the room holds %d", disk, r.disk))
	}
	if memory > r.memory {
		past = append(past, fmt.Sprintf("it needs %d bytes of memory, the room holds %d", memory, r.memory))
	}
	return strings.Join(past, "; ")
}

// reserve takes the room a store and its log of n bytes rebuild in, waiting
// for it at most [spoolRoomWait] within ctx and holding nothing while it
// waits, and returns what gives it back (safe to call twice). A need past the
// whole room is refused at once.
func (r *rebuildRoom) reserve(ctx context.Context, n int64) (release func(), err error) {
	disk, memory := executorkeep.StoreRebuildBytes(n), executorkeep.StoreRebuildMemoryBytes(n)
	if past := r.pastRoom(disk, memory); past != "" {
		return nil, fmt.Errorf("%w (%s)", errRebuildPastRoom, past)
	}
	began := time.Now()
	wait, cancel := context.WithTimeout(ctx, spoolRoomWait)
	defer cancel()
	for {
		r.mu.Lock()
		if disk <= r.freeDisk && memory <= r.freeMemory {
			r.freeDisk -= disk
			r.freeMemory -= memory
			r.mu.Unlock()
			return sync.OnceFunc(func() { r.give(disk, memory) }), nil
		}
		freed := r.freed
		r.mu.Unlock()
		select {
		case <-freed:
		case <-wait.Done():
			if err := ctx.Err(); err != nil {
				return nil, fmt.Errorf("sandbox: the take ended while its session store waited for room to "+
					"rebuild: %w", err)
			}
			return nil, fmt.Errorf("%w (%d bytes of disk, %d of memory) for %s, so the session store, "+
				"%d bytes, was not kept", errRebuildRoomHeld, r.disk, r.memory,
				time.Since(began).Round(time.Second), n)
		}
	}
}

// give returns disk and memory to the room and wakes every waiter to look
// again.
func (r *rebuildRoom) give(disk, memory int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.freeDisk += disk
	r.freeMemory += memory
	close(r.freed)
	r.freed = make(chan struct{})
}

// freeBytes is what the room holds free now, of disk and of memory.
func (r *rebuildRoom) freeBytes() (disk, memory int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.freeDisk, r.freeMemory
}
