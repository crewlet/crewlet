package door

import (
	"context"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/email"
)

// checks are the checks under way. A CHECK IS THEIRS AND NOT THE TALK'S that wanted its
// word, so it goes on where that one could wait no longer, and it ends with [checks.close].
type checks struct {
	mu      sync.Mutex
	closed  bool
	under   map[[32]byte]*check // by the word that each will give (book.Prints)
	running sync.WaitGroup
}

// check is one of them.
type check struct {
	stop    context.CancelFunc
	waiting int           // the talks that wait for its word
	ended   chan struct{} // closed once what stands below is said

	word  email.Word
	looks []email.Look
}

// join is the check that gives the word called print, for one that waits for it
// ([checks.wait]). Where none is under way it began one, by calling run in a goroutine of
// its own whose context ends with [checks.close]. It is nil once they are closed.
func (c *checks) join(ctx context.Context, print [32]byte, run func(context.Context, *check)) (k *check, began bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil, false
	}
	k = c.under[print]
	if began = k == nil; began {
		own, stop := context.WithCancel(context.WithoutCancel(ctx))
		k = &check{stop: stop, ended: make(chan struct{})}
		if c.under == nil {
			c.under = map[[32]byte]*check{}
		}
		c.under[print] = k
		c.running.Go(func() {
			defer stop()
			run(own, k)
		})
	}
	k.waiting++
	return k, began
}

// end says what a check came to, and whether nobody waits for that any more. The next one
// that wants the same word begins another check, or finds the word in the book.
func (c *checks) end(print [32]byte, k *check, word email.Word, looks []email.Look) (left bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	k.word, k.looks = word, looks
	delete(c.under, print)
	close(k.ended)
	return k.waiting == 0
}

// wait waits for the end of a check, for at most the time given, and leaves it. There is
// nothing where it has not ended.
func (c *checks) wait(ctx context.Context, k *check, most time.Duration) (email.Word, []email.Look) {
	ctx, stop := context.WithTimeout(ctx, most)
	defer stop()
	select {
	case <-k.ended:
	case <-ctx.Done():
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	k.waiting--
	return k.word, k.looks
}

// areOver is whether they are closed.
func (c *checks) areOver() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closed
}

// close ends every check, and returns once they have.
func (c *checks) close() {
	c.mu.Lock()
	c.closed = true
	for _, k := range c.under {
		k.stop()
	}
	c.mu.Unlock()
	c.running.Wait()
}
