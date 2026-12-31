// Package keylock lets one at a time work on each thing: a lock for each key, which whoever waits for it
// gives up with their context.
//
// A [sync.Mutex] can't be given up, so a caller that has left would still wait behind a slow holder. And one
// mutex for each key has to be forgotten again some time, or a process that runs for a year keeps one for
// every key there ever was. Here a key that nobody holds costs nothing.
package keylock

import (
	"context"
	"sync"
)

// Lock is a lock for each key. The zero value is ready.
type Lock[K comparable] struct {
	mu   sync.Mutex
	held map[K]chan struct{} // closed once its key is free
}

// Take takes key once nobody holds it, and waits for that as long as ctx lasts, whose error is the only one. A
// free key is taken whatever ctx is, and stays taken until release is called, once, whatever becomes of ctx.
//
// NOBODY IS IN LINE: of those who wait any may be the next.
func (l *Lock[K]) Take(ctx context.Context, key K) (release func(), err error) {
	for {
		l.mu.Lock()
		free, held := l.held[key]
		if !held {
			free = make(chan struct{})
			if l.held == nil {
				l.held = map[K]chan struct{}{}
			}
			l.held[key] = free
			l.mu.Unlock()
			return func() {
				l.mu.Lock()
				delete(l.held, key)
				l.mu.Unlock()
				close(free)
			}, nil
		}
		l.mu.Unlock()
		select {
		case <-free:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}
