package objstore

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"

	"golang.org/x/sync/semaphore"
)

// Buffers is the budget of bytes a backend's puts hold in buffers of their
// own, which the node's memory lines count whole (the package doc's "The
// buffers a put holds"). ONE IMPLEMENTATION for every backend, each sized by
// its own constant.
//
// FIRST COME, FIRST SERVED: [semaphore.Weighted] lets a take past a waiting
// one only where none waits (its Acquire), and a release admits waiters from
// the front, stopping at the first that does not fit (its notifyWaiters), so
// a put waiting for a whole part is never passed by smaller ones behind it.
type Buffers struct {
	sem  *semaphore.Weighted
	size int64
}

// NewBuffers is a budget of size bytes, which no take may pass.
func NewBuffers(size int64) *Buffers {
	return &Buffers{sem: semaphore.NewWeighted(size), size: size}
}

// Size is the bytes b lets its puts hold at once.
func (b *Buffers) Size() int64 { return b.size }

// errBufferTake refuses a take no budget can admit: none, or more than the
// whole budget, which would wait for ever.
var errBufferTake = errors.New("objstore: a put's buffer is outside its backend's budget")

// Take waits, in arrival order and within ctx, for n bytes of b: the buffer a
// put is about to allocate. The release gives them back once, when the put
// lets the buffer go: never earlier, since the bytes are held until then.
//
// A TAKE IS NEVER NESTED: a put takes once, before it reads its body, and
// gives back before it returns, and no body a put reads makes a put of its
// own (the package doc's "The buffers a put holds"), so no put waits for
// bytes while it holds some, which an exhausted budget would deadlock.
func (b *Buffers) Take(ctx context.Context, n int64) (func(), error) {
	if n <= 0 || n > b.size {
		return nil, fmt.Errorf("%w: a buffer of %d bytes, of a budget of %d", errBufferTake, n, b.size)
	}
	if err := b.sem.Acquire(ctx, n); err != nil {
		return nil, fmt.Errorf("objstore: wait for a put's buffer of %d bytes: %w", n, context.Cause(ctx))
	}
	return sync.OnceFunc(func() { b.sem.Release(n) }), nil
}

// Bounded is a body that knows the most bytes it yields: a put's reader
// ([Store.Put] hands every backend one), so a backend allocates and takes a
// buffer no larger than the body needs.
type Bounded interface {
	Most() (n int64, known bool)
}

// MostOf is the most bytes r yields, where r says: a [Bounded], or a reader
// that tells what it holds unread (bytes.Reader, strings.Reader,
// bytes.Buffer), as net/http reads a request body's length.
func MostOf(r io.Reader) (int64, bool) {
	switch r := r.(type) {
	case Bounded:
		return r.Most()
	case interface{ Len() int }:
		return int64(r.Len()), true
	}
	return 0, false
}
