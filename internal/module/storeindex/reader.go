package storeindex

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/crewlet/crewlet/internal/module/registry"
)

const (
	// keptFor is how long a list is shown before it is asked for again.
	// Modules are published by the day, not by the minute.
	keptFor = time.Hour

	// retryAfter is how soon a list that could not be read is asked for
	// again: somebody who reloads the page wants it tried, and a page open in
	// ten windows must not send ten requests a second.
	retryAfter = 10 * time.Second

	// answerWithin bounds one fetch, while somebody looks at the page.
	answerWithin = 30 * time.Second
)

// ErrNone is a node that reads no list: its settings name none, or its engine
// has no key to check one with.
var ErrNone = errors.New("this node reads no list of modules")

// Listing is what a page shows.
type Listing struct {
	*Index

	ReadAt time.Time

	// Late is why the list could not be read again since, and nil for one
	// that is still fresh.
	Late error
}

// Registry fetches the file ([registry.Client]).
type Registry interface {
	Resolve(ctx context.Context, r registry.Reference) (string, error)
	Fetch(ctx context.Context, r registry.Reference, digest string) ([]byte, error)
}

// Reader keeps the list one address serves.
type Reader struct {
	at   *registry.Reference
	keys []ed25519.PublicKey
	from Registry
	now  func() time.Time

	flight singleflight.Group

	mu      sync.Mutex
	held    Listing
	digest  string
	triedAt time.Time
	failed  error
}

// None is the address of a node that reads no list.
const None = "none"

// NewReader reads the list published at address through from.
func NewReader(address string, keys []ed25519.PublicKey, from Registry) (*Reader, error) {
	r := &Reader{keys: keys, from: from, now: time.Now}
	if address == None {
		return r, nil
	}
	at, err := registry.ParseReference(address)
	if err != nil {
		return nil, err
	}
	if at.Version == "" {
		at.Version = Tag
	}
	// AN ADDRESS IS READ BEFORE THE KEYS ARE COUNTED, so a wrong one is said on
	// an engine that has none too.
	if len(keys) > 0 {
		r.at = &at
	}
	return r, nil
}

// Tag is what a store publishes its list under.
const Tag = "latest"

// Read answers the list, asking for it where the one held is older than an
// hour. One that can't be read again is answered as it was, saying why.
func (r *Reader) Read(ctx context.Context) (Listing, error) {
	if r.at == nil {
		return Listing{}, ErrNone
	}
	if listing, err, known := r.known(); known {
		return listing, err
	}
	// THE FETCH OUTLIVES WHO ASKED: somebody closing the page must not fail
	// it for the others who wait on the same one.
	done := r.flight.DoChan("", func() (any, error) {
		if _, _, known := r.known(); !known {
			r.fetch(context.WithoutCancel(ctx))
		}
		return nil, nil
	})
	select {
	case <-ctx.Done():
		return Listing{}, ctx.Err()
	case <-done:
	}
	listing, err, _ := r.known()
	return listing, err
}

// known answers without asking, and false where it is time to ask.
func (r *Reader) known() (Listing, error, bool) { //nolint:revive // The error is the answer; the bool says whether there is one.
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	switch {
	case r.held.Index != nil && now.Sub(r.held.ReadAt) < keptFor:
		return r.held, nil, true
	case r.failed == nil:
		return Listing{}, nil, false
	}
	recent := now.Sub(r.triedAt) < retryAfter
	if r.held.Index == nil {
		return Listing{}, r.failed, recent
	}
	late := r.held
	late.Late = r.failed
	return late, nil, recent
}

func (r *Reader) fetch(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, answerWithin)
	defer cancel()
	r.mu.Lock()
	had := r.digest
	r.mu.Unlock()
	index, digest, err := r.get(ctx, had)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.triedAt = r.now()
	if index != nil && r.held.Index != nil && index.IssuedAt.Before(r.held.IssuedAt) {
		err = fmt.Errorf("%s has an older list than it had before, of %s", r.at, index.IssuedAt.Format(time.DateOnly))
	}
	if r.failed = err; err != nil {
		return
	}
	r.held.ReadAt = r.triedAt
	if index != nil {
		r.held.Index, r.digest = index, digest
	}
}

// get fetches the list, and answers none where it is still the one had names.
func (r *Reader) get(ctx context.Context, had string) (*Index, string, error) {
	digest, err := r.from.Resolve(ctx, *r.at)
	if err != nil || digest == had {
		return nil, digest, err
	}
	file, err := r.from.Fetch(ctx, *r.at, digest)
	if err != nil {
		return nil, "", err
	}
	index, err := Open(file, r.keys)
	if err != nil {
		return nil, "", fmt.Errorf("%s: %w", r.at, err)
	}
	return index, digest, nil
}
