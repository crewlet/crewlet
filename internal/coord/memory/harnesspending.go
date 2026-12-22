package memory

import (
	"bytes"
	"context"
	"errors"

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

// HarnessPendingHeads is the head of every capture that waits.
func (f *Fleet) HarnessPendingHeads(context.Context) ([]coord.HarnessPendingHead, error) {
	return f.harnessPendingOf(func(coord.HarnessPendingID) bool { return true })
}

// SeatHarnessPendingHeads is the head of every capture of one seat's.
func (f *Fleet) SeatHarnessPendingHeads(_ context.Context, handle string) ([]coord.HarnessPendingHead, error) {
	if handle == "" {
		return nil, errors.New("coord/memory: a seat's waiting harness memory needs its handle")
	}
	return f.harnessPendingOf(func(id coord.HarnessPendingID) bool { return id.Handle == handle })
}

func (f *Fleet) harnessPendingOf(which func(coord.HarnessPendingID) bool) ([]coord.HarnessPendingHead, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []coord.HarnessPendingHead
	for _, p := range f.harnessPending {
		if !which(p.id) {
			continue
		}
		head, err := p.read()
		if err != nil {
			return nil, err
		}
		out = append(out, head)
	}
	coord.SortHarnessPending(out)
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
	f.version++
	f.harnessPending[key] = pendingCapture{id: p.ID, head: head, body: bytes.Clone(p.Body), version: f.version}
	return true, nil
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
	f.version++
	next := pendingCapture{id: p.ID, head: head, body: bytes.Clone(p.Body), version: f.version}
	f.harnessPending[key] = next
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

// HarnessPendingBytes is what the captures take: each one's key, head and
// body, the KV's own framing left out.
func (f *Fleet) HarnessPendingBytes(context.Context) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var n int64
	for key, p := range f.harnessPending {
		n += int64(len(key) + len(p.head) + len(p.body))
	}
	return n, nil
}
