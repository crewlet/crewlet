package call

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/module"
)

const (
	// spare is how long before its end a credential is fetched again: what a
	// request and its tries take at most. One that lives a few minutes is
	// used for three quarters of them instead.
	spare = 2 * time.Minute

	// unsaid is how long one is held whose answer did not say its end.
	unsaid = time.Minute

	// refusedFor is how long a vendor's no to a fetch answers whoever asks
	// for the same: ten calls at once with a dead key are one request, and a
	// key replaced meanwhile is another fetch.
	refusedFor = 10 * time.Second
)

// fetchKey is what a fetched credential is held under: whose it is, and a
// digest of all its request was filled with.
type fetchKey struct {
	agent, place string
	from         [sha256.Size]byte
}

// fetch is one credential in a request, for the vendor's no to name.
type fetch struct {
	key   fetchKey
	value string
}

// fetches are the credentials this caller holds, in memory alone.
//
// Not [issued.Cache], which drops whatever it holds on a no and fails a fetch
// that is under way: here a no names the credential it was for, so a late one
// for the last credential leaves the next alone.
type fetches struct {
	mu    sync.Mutex
	held  map[fetchKey]fetched
	turns map[fetchKey]*turn
}

type fetched struct {
	value string
	err   error
	until time.Time
}

// turn lets one caller at a time fetch a credential, so that those who miss it
// together make one request. Some vendors end the last one as they give a new
// one, and two at once would then take each other's away.
type turn struct {
	free chan struct{}
	in   int
}

// get is what is held for key, a failure included.
func (f *fetches) get(key fetchKey, now time.Time) (fetched, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for k, h := range f.held {
		if !h.until.After(now) {
			delete(f.held, k)
		}
	}
	h, ok := f.held[key]
	return h, ok
}

func (f *fetches) put(key fetchKey, h fetched) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.held == nil {
		f.held = map[fetchKey]fetched{}
	}
	f.held[key] = h
}

// drop forgets the credentials a vendor refused, where they are still held.
func (f *fetches) drop(refused []fetch) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, r := range refused {
		if f.held[r.key].value == r.value {
			delete(f.held, r.key)
		}
	}
}

// take waits for key's turn, as long as ctx lasts. done ends it.
func (f *fetches) take(ctx context.Context, key fetchKey) (done func(), err error) {
	f.mu.Lock()
	if f.turns == nil {
		f.turns = map[fetchKey]*turn{}
	}
	t := f.turns[key]
	if t == nil {
		t = &turn{free: make(chan struct{}, 1)}
		f.turns[key] = t
	}
	t.in++
	f.mu.Unlock()
	leave := func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		if t.in--; t.in == 0 {
			delete(f.turns, key)
		}
	}
	select {
	case t.free <- struct{}{}:
		return func() { <-t.free; leave() }, nil
	case <-ctx.Done():
		leave()
		return nil, ctx.Err()
	}
}

// fetch is the credential i brings for a place, from what is held where that
// is still good.
func (c *Caller) fetch(ctx context.Context, agent, place string, i *module.Issued) (string, fetch, error) {
	key, err := c.basis(ctx, agent, place, &i.Request)
	if err != nil {
		return "", fetch{}, err
	}
	h, ok := c.fetches.get(key, c.now())
	if !ok {
		done, err := c.fetches.take(ctx, key)
		if err != nil {
			return "", fetch{}, fmt.Errorf("fetching {%s}: %w", place, err)
		}
		defer done()
		if h, ok = c.fetches.get(key, c.now()); !ok {
			h = c.ask(ctx, agent, place, i)
			if !h.until.IsZero() {
				c.fetches.put(key, h)
			}
		}
	}
	return h.value, fetch{key: key, value: h.value}, h.err
}

// ask makes i's request. until is zero for a failure that nobody else should
// be answered with.
func (c *Caller) ask(ctx context.Context, agent, place string, i *module.Issued) fetched {
	answer, err := c.Send(ctx, &i.Request, For{Agent: agent})
	now := c.now()
	if err != nil {
		if no, ok := errors.AsType[*Error](err); ok {
			// Whatever became of this one, the request that needed it never
			// went out.
			no.Unsure = false
		}
		h := fetched{err: fmt.Errorf("fetching {%s}: %w", place, err)}
		if no, ok := errors.AsType[*Error](err); ok && no.Outcome != module.Down && no.Outcome != module.Busy {
			h.until = now.Add(refusedFor)
		}
		return h
	}
	value, _ := i.Value.First(answer.Doc)
	if value == "" {
		return fetched{err: fmt.Errorf("fetching {%s}: the answer has nothing at %s", place, i.Value), until: now.Add(refusedFor)}
	}
	lasts := i.Lasts
	if said, ok := i.Expires.First(answer.Doc); ok && !i.Expires.IsZero() {
		if ends, ok := module.Ends(said, now); ok {
			lasts = ends.Sub(now)
		}
	}
	if lasts <= 0 {
		lasts = unsaid
	}
	return fetched{value: value, until: now.Add(lasts - min(spare, lasts/4))}
}

// basis is the key for what r fetches with the values as they stand.
func (c *Caller) basis(ctx context.Context, agent, place string, r *module.Request) (fetchKey, error) {
	h := sha256.New()
	for _, of := range c.filledWith(r.Places(), r.As) {
		v, ok, err := c.value(ctx, nil, For{Agent: agent}, of)
		if err != nil {
			return fetchKey{}, err
		}
		fmt.Fprintf(h, "%q %t %q\n", of, ok, fmt.Sprint(v))
	}
	return fetchKey{agent: agent, place: place, from: [sha256.Size]byte(h.Sum(nil))}, nil
}

// filledWith is every place that something with places of its own, which goes
// out as as, is filled with.
func (c *Caller) filledWith(places []string, as string) []string {
	if a := c.auths[as]; a != nil {
		places = slices.Concat(places, a.Places())
	}
	slices.Sort(places)
	return slices.Compact(places)
}
