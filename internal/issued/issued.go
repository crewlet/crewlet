// Package issued holds the credentials an issuer gave out, for as long as each is
// good and its vendor has not taken it away.
//
// An issuer (GitHub's installation tokens, an AWS session, a Google access token)
// asks its vendor once and serves every reader from what it holds, so a credential its
// vendor took away would be handed out for as long as it has the life a reader asks
// for. [Cache.Withdraw] takes it from every reader.
//
// ONLY THE VENDOR'S CLEAR NO WITHDRAWS, which is the issuer's to tell: a vendor that
// did not answer said nothing of what it issued before.
//
// AN ASK UNDER WAY AS A NO ARRIVES IS OVERTAKEN BY IT ([Ask.Answered]): its answer may
// have been given before the credential was withdrawn, and nothing tells that apart
// from one given after. It is answered with the no, which costs one ask where the
// credential is back, and never hands on one that is gone.
package issued

import (
	"sync"
	"time"
)

// Cache is what one issuer holds, by what a credential is good for. The zero Cache
// holds nothing and is ready. Safe for concurrent use.
type Cache[K comparable, V any] struct {
	mu     sync.Mutex
	held   map[K]credential[V]
	asking map[K]map[*Ask[K, V]]struct{}
}

// credential is one value held and when its vendor expires it.
type credential[V any] struct {
	value   V
	expires time.Time
}

// Held is the credential held for key that is good past until, and whether there is
// one. Every one run out by now is dropped here, on the path each reader takes, so
// the cache is bounded by what was asked for while a credential lasts.
func (c *Cache[K, V]) Held(key K, now, until time.Time) (V, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, held := range c.held {
		if !held.expires.After(now) {
			delete(c.held, k)
		}
	}
	held, ok := c.held[key]
	if !ok || !held.expires.After(until) {
		var none V
		return none, false
	}
	return held.value, true
}

// Withdraw drops what is held for key, and has every ask for it under way answered
// with no, its vendor's.
func (c *Cache[K, V]) Withdraw(key K, no error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.held, key)
	for ask := range c.asking[key] {
		ask.no = no
	}
}

// Ask is one request to the vendor for key's credential, begun before the request
// is made. The caller ends it ([Ask.End]).
type Ask[K comparable, V any] struct {
	cache *Cache[K, V]
	key   K
	no    error
}

// Ask begins an ask for key's credential.
func (c *Cache[K, V]) Ask(key K) *Ask[K, V] {
	c.mu.Lock()
	defer c.mu.Unlock()
	ask := &Ask[K, V]{cache: c, key: key}
	if c.asking == nil {
		c.asking = map[K]map[*Ask[K, V]]struct{}{}
	}
	if c.asking[key] == nil {
		c.asking[key] = map[*Ask[K, V]]struct{}{}
	}
	c.asking[key][ask] = struct{}{}
	return ask
}

// Answered holds value, the vendor's answer, until it expires, in place of any other.
// Where the vendor said no to another ask meanwhile, that no is returned and value is
// the caller's to drop.
func (a *Ask[K, V]) Answered(value V, expires time.Time) error {
	a.cache.mu.Lock()
	defer a.cache.mu.Unlock()
	if a.no != nil {
		return a.no
	}
	if a.cache.held == nil {
		a.cache.held = map[K]credential[V]{}
	}
	a.cache.held[a.key] = credential[V]{value: value, expires: expires}
	return nil
}

// End ends the ask, whatever came of it.
func (a *Ask[K, V]) End() {
	a.cache.mu.Lock()
	defer a.cache.mu.Unlock()
	delete(a.cache.asking[a.key], a)
	if len(a.cache.asking[a.key]) == 0 {
		delete(a.cache.asking, a.key)
	}
}
