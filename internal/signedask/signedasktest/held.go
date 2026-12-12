// Package signedasktest is a signed channel's meter for tests: [Held] counts
// the ids a channel's guards hold (signedask.Meter), as the engine's ids_held
// gauge does, and [Uncounted] binds a count nobody reads.
package signedasktest

import (
	"sync"
	"sync/atomic"
)

// Held counts the ids a node's guards hold, by channel, as the engine's
// ids_held gauge does. Its Meter method is a signedask.Meter a test binds
// where a guard's owner takes one, Of reads what a channel's guards hold now
// and Taken how far their count has risen. The zero Held is ready.
type Held struct {
	mu sync.Mutex
	// now and taken are each channel's ids held and ever taken.
	now, taken map[string]*atomic.Int64
	// binds is how many guards each channel's count was bound to.
	binds map[string]int
}

// Meter binds one guard of channel to its count.
func (h *Held) Meter(channel string) func(by int64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.binds == nil {
		h.binds = map[string]int{}
	}
	h.binds[channel]++
	n, taken := count(&h.now, channel), count(&h.taken, channel)
	return func(by int64) {
		n.Add(by)
		if by > 0 {
			taken.Add(by)
		}
	}
}

// Of is how many ids channel's guards hold.
func (h *Held) Of(channel string) int64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return count(&h.now, channel).Load()
}

// Taken is the sum of the rises of channel's count: every id taken, let go
// or not, except one whose take also dropped a bucket, which moves the count
// by its net change.
func (h *Held) Taken(channel string) int64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return count(&h.taken, channel).Load()
}

// Binds is how many guards of channel were bound.
func (h *Held) Binds(channel string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.binds[channel]
}

// count is channel's counter in by, made on first use. Callers hold h.mu.
func count(by *map[string]*atomic.Int64, channel string) *atomic.Int64 {
	if *by == nil {
		*by = map[string]*atomic.Int64{}
	}
	n := (*by)[channel]
	if n == nil {
		n = &atomic.Int64{}
		(*by)[channel] = n
	}
	return n
}

// Uncounted is a meter whose count nobody reads, for a test that builds a
// guard's owner for something else.
func Uncounted(string) func(by int64) { return func(int64) {} }
