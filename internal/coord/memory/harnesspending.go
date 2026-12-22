package memory

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"

	"github.com/crewlet/crewlet/internal/coord"
)

// ---- the harness memory that waits --------------------------------------- //

// pendingCapture is one waiting capture as the KV keeps it: its head ENCODED,
// so a head the KV could not carry is not one this twin hands back.
type pendingCapture struct {
	id      coord.HarnessPendingID
	head    string
	body    []byte
	version uint64
}

func (p pendingCapture) read() (coord.HarnessPendingHead, error) {
	return coord.DecodeHarnessPendingHead(p.id, p.head, p.version)
}

func (p pendingCapture) bytes() int64 {
	return int64(len(coord.HarnessPendingKey(p.id)) + len(p.head) + len(p.body))
}

// HoldHarnessPending holds the queue to most bytes, or has the company keep none
// where most is zero, dropping what waited.
func (f *Fleet) HoldHarnessPending(most int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.harnessMost = most
	if most == 0 {
		clear(f.harnessPending)
	}
}

// writePending stores p under key in place of what it holds, refused past the
// queue's ceiling. Under the lock.
func (f *Fleet) writePending(key string, p coord.HarnessPending, head string) (pendingCapture, error) {
	next := pendingCapture{id: p.ID, head: head, body: bytes.Clone(p.Body), version: f.version + 1}
	held := next.bytes()
	for other, waits := range f.harnessPending {
		if other != key {
			held += waits.bytes()
		}
	}
	if held > f.harnessMost {
		return pendingCapture{}, fmt.Errorf("%w: %d bytes would wait, past the %d the queue holds",
			coord.ErrNoHarnessPendingRoom, held, f.harnessMost)
	}
	f.version++
	f.harnessPending[key] = next
	return next, nil
}

// HarnessPendingHeads is the head of every capture that waits.
func (f *Fleet) HarnessPendingHeads(ctx context.Context) ([]coord.HarnessPendingHead, error) {
	listing, err := f.ListHarnessPending(ctx, "")
	if err != nil {
		return nil, err
	}
	return listing.Whole()
}

// SeatHarnessPendingHeads is the head of every capture of one seat's.
func (f *Fleet) SeatHarnessPendingHeads(ctx context.Context, handle string) ([]coord.HarnessPendingHead, error) {
	if handle == "" {
		return nil, errors.New("coord/memory: a seat's waiting harness memory needs its handle")
	}
	listing, err := f.ListHarnessPending(ctx, handle)
	if err != nil {
		return nil, err
	}
	return listing.Whole()
}

// ListHarnessPending lists what waits, of one seat's or of every one's.
func (f *Fleet) ListHarnessPending(_ context.Context, handle string) (coord.HarnessPendingListing, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out coord.HarnessPendingListing
	for key, p := range f.harnessPending {
		if handle != "" && p.id.Handle != handle {
			continue
		}
		head, err := p.read()
		if err != nil {
			out.Unread = append(out.Unread, coord.UnreadHarnessPending{Key: key, ID: p.id, Version: p.version, Err: err})
			continue
		}
		out.Heads = append(out.Heads, head)
	}
	out.Sort()
	return out, nil
}

// HarnessPending reads one capture whole.
func (f *Fleet) HarnessPending(_ context.Context, id coord.HarnessPendingID) (coord.HarnessPending, bool, error) {
	if err := id.Validate(); err != nil {
		return coord.HarnessPending{}, false, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	p, ok := f.harnessPending[coord.HarnessPendingKey(id)]
	if !ok {
		return coord.HarnessPending{}, false, nil
	}
	head, err := p.read()
	if err != nil {
		return coord.HarnessPending{}, false, err
	}
	return coord.HarnessPending{HarnessPendingHead: head, Body: bytes.Clone(p.body)}, true, nil
}

// CreateHarnessPending files p where nothing waits under its id.
func (f *Fleet) CreateHarnessPending(_ context.Context, p coord.HarnessPending) (bool, error) {
	head, err := coord.EncodeHarnessPending(p)
	if err != nil {
		return false, err
	}
	key := coord.HarnessPendingKey(p.ID)
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, held := f.harnessPending[key]; held {
		return false, nil
	}
	_, err = f.writePending(key, p, head)
	return err == nil, err
}

// UpdateHarnessPending writes p over its record at p.Version.
func (f *Fleet) UpdateHarnessPending(_ context.Context, p coord.HarnessPending) (coord.HarnessPendingHead, bool, error) {
	head, err := coord.EncodeHarnessPending(p)
	if err != nil {
		return coord.HarnessPendingHead{}, false, err
	}
	key := coord.HarnessPendingKey(p.ID)
	f.mu.Lock()
	defer f.mu.Unlock()
	if held, ok := f.harnessPending[key]; !ok || held.version != p.Version {
		return coord.HarnessPendingHead{}, false, nil
	}
	next, err := f.writePending(key, p, head)
	if err != nil {
		return coord.HarnessPendingHead{}, false, err
	}
	written, err := next.read()
	return written, err == nil, err
}

// PurgeHarnessPending removes id's record at or below version.
func (f *Fleet) PurgeHarnessPending(_ context.Context, id coord.HarnessPendingID, version uint64) (bool, error) {
	if err := id.Validate(); err != nil {
		return false, err
	}
	key := coord.HarnessPendingKey(id)
	f.mu.Lock()
	defer f.mu.Unlock()
	if held, ok := f.harnessPending[key]; !ok || held.version > version {
		return false, nil
	}
	delete(f.harnessPending, key)
	return true, nil
}

// PurgeSeatHarnessPending removes what waits under handle's keys.
func (f *Fleet) PurgeSeatHarnessPending(_ context.Context, handle, harness string) (int, error) {
	of, err := coord.HarnessPendingOf(handle, harness)
	if err != nil {
		return 0, err
	}
	under := coord.DocumentKey(of...) + coord.KeySeparator
	f.mu.Lock()
	defer f.mu.Unlock()
	held := len(f.harnessPending)
	maps.DeleteFunc(f.harnessPending, func(key string, _ pendingCapture) bool { return strings.HasPrefix(key, under) })
	return held - len(f.harnessPending), nil
}

// HarnessPendingBytes is what the captures take: each one's key, head and
// body, the KV's own framing left out.
func (f *Fleet) HarnessPendingBytes(context.Context) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var n int64
	for _, p := range f.harnessPending {
		n += p.bytes()
	}
	return n, nil
}
