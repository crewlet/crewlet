package sandbox

import (
	"context"
	"errors"
	"fmt"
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
// shares ([rebuildRoomBytes]), BY THE BYTE: each rebuild reserves what its
// store needs (executorkeep.StoreRebuildBytes), so the usual stores of a few
// hundred KiB rebuild side by side and only a large one waits. A waiter is
// served whenever its need fits, never behind a larger one ahead of it, as a
// first-come [semaphore.Weighted] would queue it.
//
// LOCK ORDER: spool room, then rebuild room. A take reserves it holding its
// spool room ([spoolHold.scrubbing] is the only way to it), and a rebuild
// takes spool room only from its own hold, which refuses rather than waits
// ([spoolHold.takeLocked]); so no holder of either waits for the other.
type rebuildRoom struct {
	mu   sync.Mutex
	free int64
	// freed is closed, and replaced, whenever room is given back.
	freed chan struct{}
}

// newRebuildRoom is an empty room of [rebuildRoomBytes].
func newRebuildRoom() *rebuildRoom {
	return &rebuildRoom{free: rebuildRoomBytes, freed: make(chan struct{})}
}

// reserve takes n bytes of the room, waiting for them at most [spoolRoomWait]
// within ctx and holding nothing while it waits, and returns what gives them
// back (safe to call twice). A need past the whole room is refused at once.
func (r *rebuildRoom) reserve(ctx context.Context, n int64) (release func(), err error) {
	if n > rebuildRoomBytes {
		return nil, fmt.Errorf("%w (%d bytes asked, the room is %d)", errRebuildPastRoom, n, rebuildRoomBytes)
	}
	began := time.Now()
	wait, cancel := context.WithTimeout(ctx, spoolRoomWait)
	defer cancel()
	for {
		r.mu.Lock()
		if n <= r.free {
			r.free -= n
			r.mu.Unlock()
			return sync.OnceFunc(func() { r.give(n) }), nil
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
			return nil, fmt.Errorf("%w (%d bytes) for %s, so the session store, %d bytes to rebuild, was "+
				"not kept", errRebuildRoomHeld, rebuildRoomBytes, time.Since(began).Round(time.Second), n)
		}
	}
}

// give returns n bytes to the room and wakes every waiter to look again.
func (r *rebuildRoom) give(n int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.free += n
	close(r.freed)
	r.freed = make(chan struct{})
}

// freeBytes is what the room holds free now.
func (r *rebuildRoom) freeBytes() int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.free
}
