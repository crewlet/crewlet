package livestate

import "slices"

// boundedSet is an insertion-ordered set of keys with a cap, evicting
// oldest-first: the marks an entity's opener or a feed gap clears (the package
// doc's ORDERING).
//
// It exists because the obvious structure — a plain map never pruned — is a
// slow leak in an API process that stays up for weeks. The cap only ever has to
// cover the window a straggler of an ended entity can arrive in: minutes, not
// the process lifetime.
type boundedSet struct {
	limit int
	items map[string]struct{}
	order []string
}

func newBoundedSet(limit int) *boundedSet {
	return &boundedSet{limit: limit, items: make(map[string]struct{}, limit/8+1)}
}

// put records a key, evicting the oldest once past the cap.
//
// Re-putting an existing key does not move it in the order. That is
// deliberate: the order is an eviction order, not a recency ranking, and
// promoting a key on every write would let a hot key hold the map open while
// the cap silently stopped bounding anything.
func (b *boundedSet) put(key string) {
	if _, seen := b.items[key]; seen {
		return
	}
	b.order = append(b.order, key)
	b.items[key] = struct{}{}
	// Re-sliced forward rather than compacted, and that is sufficient: a
	// forward re-slice REDUCES the remaining capacity, so the next append
	// past it reallocates and the old backing array is released. The array
	// therefore oscillates around the limit rather than accumulating every
	// key ever put — which an added compaction step was written to prevent
	// and, measured, prevented nothing.
	for len(b.order) > b.limit {
		oldest := b.order[0]
		b.order = b.order[1:]
		delete(b.items, oldest)
	}
}

func (b *boundedSet) has(key string) bool {
	_, ok := b.items[key]
	return ok
}

// remove forgets a key: its entity's opener arrived. A scan of the order, which
// the cap keeps short, so a later put of the key is evicted in its own place.
func (b *boundedSet) remove(key string) {
	if _, ok := b.items[key]; !ok {
		return
	}
	delete(b.items, key)
	if i := slices.Index(b.order, key); i >= 0 {
		b.order = slices.Delete(b.order, i, i+1)
	}
}

// reset forgets every key.
func (b *boundedSet) reset() {
	clear(b.items)
	b.order = nil
}

func (b *boundedSet) len() int { return len(b.items) }
