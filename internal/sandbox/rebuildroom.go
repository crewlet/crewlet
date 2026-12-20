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
// shares, of disk ([rebuildRoomBytes]) and of address space
// ([rebuildRoomAddressBytes]), BY THE BYTE: each rebuild reserves what its
// store needs of both, so small stores rebuild side by side, only a large one
// waits, and a process's rebuilds never hold more address space than one at the
// bound, internal/nodebudget's line. A waiter is served whenever its need fits,
// never queued behind a larger one as [semaphore.Weighted] would.
//
// LOCK ORDER: spool room, then rebuild room. A take reserves it holding its
// spool room ([spoolHold.scrubbing] is the only way to it), and a rebuild takes
// spool room only from its own hold, which refuses rather than waits
// ([spoolHold.takeLocked]); so no holder of either waits for the other.
type rebuildRoom struct {
	// disk and address are the whole room, free and space what is free of it.
	disk, address int64
	mu            sync.Mutex
	free, space   int64
	// freed is closed, and replaced, whenever room is given back.
	freed chan struct{}
}

// newRebuildRoom is an empty room of [rebuildRoomBytes] and
// [rebuildRoomAddressBytes].
func newRebuildRoom() *rebuildRoom {
	return newRebuildRoomOf(rebuildRoomBytes, rebuildRoomAddressBytes)
}

// newRebuildRoomOf is an empty room of disk and address bytes.
func newRebuildRoomOf(disk, address int64) *rebuildRoom {
	return &rebuildRoom{disk: disk, address: address, free: disk, space: address, freed: make(chan struct{})}
}

// pastRoom says what of the whole room a rebuild needing disk and space is
// past, each need beside its room, or "" for a need the room holds.
func (r *rebuildRoom) pastRoom(disk, space int64) string {
	var past []string
	if disk > r.disk {
		past = append(past, fmt.Sprintf("%d bytes of disk asked, the room is %d", disk, r.disk))
	}
	if space > r.address {
		past = append(past, fmt.Sprintf("%d bytes of address space asked, the room is %d", space, r.address))
	}
	return strings.Join(past, "; ")
}

// reserve takes the room a store and its log of n bytes rebuild in, waiting
// for it at most [spoolRoomWait] within ctx and holding nothing while it
// waits, and returns what gives it back (safe to call twice). A need past the
// whole room is refused at once.
func (r *rebuildRoom) reserve(ctx context.Context, n int64) (release func(), err error) {
	disk, space := executorkeep.StoreRebuildBytes(n), executorkeep.StoreRebuildAddressBytes(n)
	if past := r.pastRoom(disk, space); past != "" {
		return nil, fmt.Errorf("%w (%s)", errRebuildPastRoom, past)
	}
	began := time.Now()
	wait, cancel := context.WithTimeout(ctx, spoolRoomWait)
	defer cancel()
	for {
		r.mu.Lock()
		if disk <= r.free && space <= r.space {
			r.free -= disk
			r.space -= space
			r.mu.Unlock()
			return sync.OnceFunc(func() { r.give(disk, space) }), nil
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
			return nil, fmt.Errorf("%w (%d bytes of disk, %d of address space) for %s, so the session store, "+
				"%d bytes, was not kept", errRebuildRoomHeld, r.disk, r.address,
				time.Since(began).Round(time.Second), n)
		}
	}
}

// give returns disk and space to the room and wakes every waiter to look
// again.
func (r *rebuildRoom) give(disk, space int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.free += disk
	r.space += space
	close(r.freed)
	r.freed = make(chan struct{})
}

// freeBytes is what the room holds free now, of disk and of address space.
func (r *rebuildRoom) freeBytes() (disk, space int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.free, r.space
}
