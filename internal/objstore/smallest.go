package objstore

import "container/heap"

// Smallest keeps the n smallest of the keys it is given, each with what came with it first: one window of a listing.
//
// A store that keeps no order can only say which of its names come first by showing all of them. So a pass that goes
// through them in order lists such a store once a window, and holds a window of it in memory, never the whole.
type Smallest[K comparable, V any] struct {
	n       int
	held    map[K]V
	largest largestFirst[K]
	more    bool
}

// NewSmallest is an empty one that keeps n keys, at least one, in the order that compare says.
func NewSmallest[K comparable, V any](n int, compare func(a, b K) int) *Smallest[K, V] {
	return &Smallest[K, V]{n: max(n, 1), held: map[K]V{}, largest: largestFirst[K]{compare: compare}}
}

// Add gives it k with v, and reports false where k is larger than every one of the n keys it holds: a listing in order
// has nothing more for it then. For a key that it holds already the first v stands.
func (s *Smallest[K, V]) Add(k K, v V) bool {
	if _, again := s.held[k]; again {
		return true
	}
	if len(s.held) == s.n {
		s.more = true
		if s.largest.compare(k, s.largest.keys[0]) > 0 {
			return false
		}
		delete(s.held, heap.Pop(&s.largest).(K))
	}
	s.held[k] = v
	heap.Push(&s.largest, k)
	return true
}

// Held is what it keeps.
func (s *Smallest[K, V]) Held() map[K]V { return s.held }

// Through is the largest key that it keeps, and whether it was given one that it doesn't: the next window begins after
// the one then, and there is none otherwise.
func (s *Smallest[K, V]) Through() (largest K, more bool) {
	if len(s.largest.keys) > 0 {
		largest = s.largest.keys[0]
	}
	return largest, s.more
}

// largestFirst is the heap of its keys, so the one it gives up is always the largest.
type largestFirst[K any] struct {
	keys    []K
	compare func(a, b K) int
}

func (h *largestFirst[K]) Len() int           { return len(h.keys) }
func (h *largestFirst[K]) Less(i, j int) bool { return h.compare(h.keys[i], h.keys[j]) > 0 }
func (h *largestFirst[K]) Swap(i, j int)      { h.keys[i], h.keys[j] = h.keys[j], h.keys[i] }
func (h *largestFirst[K]) Push(x any)         { h.keys = append(h.keys, x.(K)) }
func (h *largestFirst[K]) Pop() any {
	last := len(h.keys) - 1
	k := h.keys[last]
	h.keys = h.keys[:last]
	return k
}
