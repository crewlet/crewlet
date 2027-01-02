// Package lru is a byte-bounded least-recently-used cache, for what a node has already
// read and would otherwise read again for everybody who looks at it.
package lru

import (
	"container/list"
	"sync"
)

// Cache keeps values up to a number of bytes, and drops those that were not asked for
// the longest.
//
// NOTHING HERE EXPIRES: a value stays until it is the oldest or another is put in its
// place. So a key names what never changes, such as a digest of it, or whoever keeps a
// value that can go stale says so in the value and looks at that.
type Cache[K comparable, V any] struct {
	mu     sync.Mutex
	max    int64
	size   int64
	sizeOf func(V) int64
	order  *list.List
	items  map[K]*list.Element
}

type entry[K comparable, V any] struct {
	key  K
	val  V
	size int64
}

// New builds a cache holding at most max bytes, each value weighed by
// sizeOf. A value heavier than a quarter of the cache is never kept: one large
// file must not evict every small one a page is made of.
func New[K comparable, V any](max int64, sizeOf func(V) int64) *Cache[K, V] {
	return &Cache[K, V]{max: max, sizeOf: sizeOf, order: list.New(), items: map[K]*list.Element{}}
}

// Get is the value under key, and false where none is kept.
func (c *Cache[K, V]) Get(key K) (V, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e, ok := c.items[key]; ok {
		c.order.MoveToFront(e)
		return e.Value.(*entry[K, V]).val, true
	}
	var zero V
	return zero, false
}

// Put keeps val under key, in place of the one there.
func (c *Cache[K, V]) Put(key K, val V) {
	size := c.sizeOf(val)
	if size > c.max/4 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if e, ok := c.items[key]; ok {
		had := e.Value.(*entry[K, V])
		c.size += size - had.size
		had.val, had.size = val, size
		c.order.MoveToFront(e)
	} else {
		c.items[key] = c.order.PushFront(&entry[K, V]{key: key, val: val, size: size})
		c.size += size
	}
	for c.size > c.max {
		oldest := c.order.Back()
		last := oldest.Value.(*entry[K, V])
		c.order.Remove(oldest)
		delete(c.items, last.key)
		c.size -= last.size
	}
}

// RemoveIf drops every entry whose key matches.
func (c *Cache[K, V]) RemoveIf(match func(K) bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for key, e := range c.items {
		if match(key) {
			c.order.Remove(e)
			delete(c.items, key)
			c.size -= e.Value.(*entry[K, V]).size
		}
	}
}
