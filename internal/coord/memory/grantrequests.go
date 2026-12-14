package memory

import (
	"bytes"
	"context"
	"errors"

	"github.com/crewlet/crewlet/internal/coord"
)

// ---- the agents' grant requests ---------------------------------------- //

// GrantRequest returns one request, and whether there is one.
func (f *Fleet) GrantRequest(_ context.Context, id string) ([]byte, bool, error) {
	if id == "" {
		return nil, false, errors.New("coord/memory: a grant request is read by its id")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	held, ok := f.grantRequests[id]
	return bytes.Clone(held.Value), ok, nil
}

// GrantRequests returns every request, by id, each with its stamp.
func (f *Fleet) GrantRequests(_ context.Context) (map[string]coord.StoredGrantRequest, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make(map[string]coord.StoredGrantRequest, len(f.grantRequests))
	for id, held := range f.grantRequests {
		out[id] = coord.StoredGrantRequest{Value: bytes.Clone(held.Value), StoredAt: held.StoredAt}
	}
	return out, nil
}

// PutGrantRequest stores one request.
func (f *Fleet) PutGrantRequest(_ context.Context, id string, value []byte) error {
	if id == "" {
		return errors.New("coord/memory: a grant request needs its id")
	}
	if err := coord.HoldValue(coord.GrantRequestKey(id), len(value), coord.MaxGrantRequestBytes); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.grantRequests[id] = coord.StoredGrantRequest{Value: bytes.Clone(value),
		StoredAt: stamp[coord.InPositions](f)}
	return nil
}

// DeleteGrantRequest drops one request; deleting one that is not there is the
// outcome asked for.
func (f *Fleet) DeleteGrantRequest(_ context.Context, id string) error {
	if id == "" {
		return errors.New("coord/memory: a grant request needs its id")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.grantRequests, id)
	return nil
}
