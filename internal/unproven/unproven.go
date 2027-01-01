// Package unproven holds the connections of a listener that haven't yet shown who they are, up to a number
// of them. Past it the next one taken closes the OLDEST, never itself: so callers that say nothing hold no
// place that somebody with a credential needs, who shows it at once and gives its place up.
package unproven

import (
	"io"
	"slices"
	"sync"
)

// Conns is the connections a listener holds unproven, oldest first.
type Conns struct {
	most int

	mu   sync.Mutex
	held []io.Closer
}

// New holds at most that many.
func New(most int) *Conns { return &Conns{most: most} }

// Take holds c until [Conns.Leave], closing the oldest where there is no room left.
func (u *Conns) Take(c io.Closer) {
	u.mu.Lock()
	var oldest io.Closer
	if len(u.held) == u.most {
		oldest, u.held = u.held[0], u.held[1:]
	}
	u.held = append(u.held, c)
	u.mu.Unlock()
	// Whoever serves the closed one finds its read ended.
	if oldest != nil {
		_ = oldest.Close()
	}
}

// Leave gives up c's place, where it still holds one: it has proven itself, or has ended.
func (u *Conns) Leave(c io.Closer) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if i := slices.Index(u.held, c); i >= 0 {
		u.held = slices.Delete(u.held, i, i+1)
	}
}

// Len is how many are held.
func (u *Conns) Len() int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return len(u.held)
}
