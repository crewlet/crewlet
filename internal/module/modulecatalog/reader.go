package modulecatalog

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"
	"golang.org/x/sync/singleflight"

	"github.com/crewlet/crewlet/internal/lru"
	"github.com/crewlet/crewlet/internal/module/pack"
	"github.com/crewlet/crewlet/internal/module/registry"
)

const (
	// keptFor is how long a list is shown before it is asked for again.
	// Modules are published by the day, not by the minute.
	keptFor = time.Hour

	// retryAfter is how soon a file that could not be read is asked for
	// again: somebody who reloads the page wants it tried, and a page open in
	// ten windows must not send ten requests a second.
	retryAfter = 10 * time.Second

	// answerWithin bounds one fetch, while somebody looks at the page.
	answerWithin = 30 * time.Second

	// keptBytes bounds the files beside the list that a node keeps, which are strangers'
	// words and drawings: a few thousand logos, or some hundred modules' details.
	keptBytes = 16 << 20

	// filesAtOnce bounds the requests of one who reads every file of a catalog.
	filesAtOnce = 8
)

// ErrNone is a node whose settings say it reads no list.
var ErrNone = errors.New("this node reads no list of modules")

// Listing is what a page shows.
type Listing struct {
	*List

	ReadAt time.Time

	// Late is why the list could not be read again since, and nil for one
	// that is still fresh.
	Late error
}

// Registry fetches the files ([registry.Client]).
type Registry interface {
	Resolve(ctx context.Context, r registry.Reference) (string, error)
	Fetch(ctx context.Context, r registry.Reference, digest string) ([]byte, error)
	FetchWithin(ctx context.Context, r registry.Reference, digest string, most int64) ([]byte, error)
}

// Reader keeps the list one address serves, and the files it names there.
type Reader struct {
	at   *registry.Reference
	keys []ed25519.PublicKey
	from Registry
	now  func() time.Time

	flight singleflight.Group
	files  *lru.Cache[string, kept]

	mu      sync.Mutex
	held    Listing
	digest  string
	triedAt time.Time
	failed  error
}

// kept is one file the list names, or why it could not be read at a time. What a file
// holds its digest says, so one that was read is never asked for again.
type kept struct {
	file  []byte
	err   error
	tried time.Time
}

func (k kept) size() int64 { return int64(len(k.file)) + 256 }

// None is the address of a node that reads no list.
const None = "none"

// NewReader reads the list published at address through from.
func NewReader(address string, keys []ed25519.PublicKey, from Registry) (*Reader, error) {
	r := &Reader{keys: keys, from: from, now: time.Now, files: lru.New[string](keptBytes, kept.size)}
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
	r.at = &at
	return r, nil
}

// Tag is what a catalog publishes its list under.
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
	if _, err := r.once(ctx, "", func(ctx context.Context) (any, error) {
		if _, _, known := r.known(); !known {
			r.fetch(ctx)
		}
		return nil, nil //nolint:nilnil // Every caller reads the answer where it is held.
	}); err != nil {
		return Listing{}, err
	}
	listing, err, _ := r.known()
	return listing, err
}

// once has one caller of many do what key names, and the others wait. IT OUTLIVES WHO
// ASKED: somebody closing the page must not fail it for the others who wait on the same one.
func (r *Reader) once(ctx context.Context, key string, do func(context.Context) (any, error)) (any, error) {
	done := r.flight.DoChan(key, func() (any, error) {
		within, cancel := context.WithTimeout(context.WithoutCancel(ctx), answerWithin)
		defer cancel()
		return do(within)
	})
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case got := <-done:
		return got.Val, got.Err
	}
}

// Details are what the page of one module of the list shows.
func (r *Reader) Details(ctx context.Context, of Item) (*Details, error) {
	file, err := r.file(ctx, of.Name, of.Details)
	if err != nil {
		return nil, err
	}
	return openDetails(file)
}

// Logo is the logo of one module of the list, an SVG file.
func (r *Reader) Logo(ctx context.Context, of Item) (string, error) {
	file, err := r.file(ctx, of.Name, of.Logo)
	return string(file), err
}

// file is one that the list has of the module named name, fetched from beside the list and
// kept.
func (r *Reader) file(ctx context.Context, name string, of File) ([]byte, error) {
	if r.at == nil {
		return nil, ErrNone
	}
	if had, known := r.had(of); known {
		return had.file, had.err
	}
	file, err := r.once(ctx, of.Digest, func(ctx context.Context) (any, error) {
		if had, known := r.had(of); known {
			return had.file, had.err
		}
		at := registry.Reference{Host: r.at.Host, Repository: r.at.Repository, Version: name}
		got, err := r.from.FetchWithin(ctx, at, of.Digest, of.Size)
		// ONLY WHAT THE LIST NAMES IS SHOWN, whatever fetched it: the signature holds for
		// a file through its digest alone.
		if err == nil && pack.Digest(got) != of.Digest {
			got, err = nil, fmt.Errorf("%s: %w: asked for %s", at, registry.ErrOtherBytes, of.Digest)
		}
		r.files.Put(of.Digest, kept{file: got, err: err, tried: r.now()})
		return got, err
	})
	got, _ := file.([]byte)
	return got, err
}

// had is what is kept of a file, and false where it is time to ask for it.
func (r *Reader) had(of File) (kept, bool) {
	had, known := r.files.Get(of.Digest)
	return had, known && (had.err == nil || r.now().Sub(had.tried) < retryAfter)
}

// Index is the list and every file that it names, in one as [Build] made it and as it
// takes over from. A module with a file that can't be read is left out, and log told why.
func (r *Reader) Index(ctx context.Context, log func(line string)) (*Index, error) {
	listing, err := r.Read(ctx)
	if err != nil {
		return nil, err
	}
	entries, faults := make([]Entry, len(listing.Modules)), make([]error, len(listing.Modules))
	var reading errgroup.Group
	reading.SetLimit(filesAtOnce)
	for i, item := range listing.Modules {
		reading.Go(func() error {
			entries[i], faults[i] = r.entry(ctx, item)
			return nil
		})
	}
	_ = reading.Wait()
	index := &Index{Format: listing.Format, IssuedAt: listing.IssuedAt, Modules: []Entry{}}
	for i, e := range entries {
		if faults[i] != nil {
			log(fmt.Sprintf("nothing is taken over of %s: %v", listing.Modules[i].Name, faults[i]))
			continue
		}
		index.Modules = append(index.Modules, e)
	}
	return index, nil
}

func (r *Reader) entry(ctx context.Context, of Item) (Entry, error) {
	details, err := r.Details(ctx, of)
	if err != nil {
		return Entry{}, err
	}
	logo, err := r.Logo(ctx, of)
	return Entry{Name: of.Name, Title: of.Title, Summary: of.Summary, Category: of.Category, Publisher: of.Publisher,
		Logo: logo, Readme: details.Readme, Licence: details.Licence, Versions: details.Versions}, err
}

// known answers without asking, and false where it is time to ask.
func (r *Reader) known() (Listing, error, bool) { //nolint:revive // The error is the answer; the bool says whether there is one.
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	switch {
	case r.held.List != nil && now.Sub(r.held.ReadAt) < keptFor:
		return r.held, nil, true
	case r.failed == nil:
		return Listing{}, nil, false
	}
	recent := now.Sub(r.triedAt) < retryAfter
	if r.held.List == nil {
		return Listing{}, r.failed, recent
	}
	late := r.held
	late.Late = r.failed
	return late, nil, recent
}

func (r *Reader) fetch(ctx context.Context) {
	r.mu.Lock()
	had := r.digest
	r.mu.Unlock()
	list, digest, err := r.get(ctx, had)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.triedAt = r.now()
	if list != nil && r.held.List != nil && list.IssuedAt.Before(r.held.IssuedAt) {
		err = fmt.Errorf("%s has an older list than it had before, of %s", r.at, list.IssuedAt.Format(time.DateOnly))
	}
	if r.failed = err; err != nil {
		return
	}
	r.held.ReadAt = r.triedAt
	if list != nil {
		r.held.List, r.digest = list, digest
	}
}

// get fetches the list, and answers none where it is still the one had names.
func (r *Reader) get(ctx context.Context, had string) (*List, string, error) {
	digest, err := r.from.Resolve(ctx, *r.at)
	if err != nil || digest == had {
		return nil, digest, err
	}
	file, err := r.from.Fetch(ctx, *r.at, digest)
	if err != nil {
		return nil, "", err
	}
	list, err := Open(file, r.keys)
	if err != nil {
		return nil, "", fmt.Errorf("%s: %w", r.at, err)
	}
	return list, digest, nil
}
