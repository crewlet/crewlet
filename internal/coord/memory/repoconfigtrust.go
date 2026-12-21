package memory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
)

// ---- the repository configs each seat trusts --------------------------- //

// Kept by the whole key, as the KV store files it. No watch reads them: a
// launch reads the store each time.
func newRepoConfigTrustRecords() entryRecords[coord.RepoConfigTrust, coord.RepoConfigTrust] {
	return entryRecords[coord.RepoConfigTrust, coord.RepoConfigTrust]{
		stamp: func(v coord.RepoConfigTrust, version uint64) coord.RepoConfigTrust {
			v.At, v.Version = v.At.UTC(), version
			return v
		},
		update: func(v *coord.RepoConfigTrust, _ string, _ bool) coord.RepoConfigTrust {
			if v == nil {
				return coord.RepoConfigTrust{}
			}
			return *v
		},
	}
}

// PutRepoConfigTrust writes a trust at a version: zero creates it only where
// none is held.
func (f *Fleet) PutRepoConfigTrust(_ context.Context, t coord.RepoConfigTrust,
	version uint64) (coord.RepoConfigTrust, bool, error) {

	t = t.Bounded()
	if err := t.Validate(); err != nil {
		return coord.RepoConfigTrust{}, false, err
	}
	key := coord.RepoConfigTrustKey(t.Ref())
	if err := holdRecord(key, t, coord.SmallValueBytes); err != nil {
		return coord.RepoConfigTrust{}, false, err
	}
	// Through JSON, as the KV store keeps it.
	raw, err := json.Marshal(t)
	if err != nil {
		return coord.RepoConfigTrust{}, false, fmt.Errorf("coord/memory: encode the trust of %s: %w", t.RepoKey, err)
	}
	var stored coord.RepoConfigTrust
	if err := json.Unmarshal(raw, &stored); err != nil {
		return coord.RepoConfigTrust{}, false, fmt.Errorf("coord/memory: decode the trust of %s: %w", t.RepoKey, err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	held, found := f.repoConfigTrusts.records[key]
	if (version == 0 && found) || (version != 0 && (!found || held.Version != version)) {
		return coord.RepoConfigTrust{}, false, nil
	}
	return f.repoConfigTrusts.storeLocked(f, key, stored), true, nil
}

// DeleteRepoConfigTrust removes the trust ref names at a version.
func (f *Fleet) DeleteRepoConfigTrust(_ context.Context, ref coord.RepoConfigTrustRef, version uint64) (bool, error) {
	if err := ref.Validate(); err != nil {
		return false, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	key := coord.RepoConfigTrustKey(ref)
	held, ok := f.repoConfigTrusts.records[key]
	if !ok || version == 0 || held.Version != version {
		return false, nil
	}
	f.repoConfigTrusts.removeLocked(key)
	return true, nil
}

// RepoConfigTrustsOf is every trust of seat.
func (f *Fleet) RepoConfigTrustsOf(_ context.Context, seat uuid.UUID) ([]coord.RepoConfigTrust, error) {
	if seat == uuid.Nil {
		return nil, errors.New("coord/memory: repository config trusts are read per seat")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []coord.RepoConfigTrust
	for _, t := range f.repoConfigTrusts.sortedLocked() {
		if t.Seat == seat {
			out = append(out, t)
		}
	}
	coord.SortRepoConfigTrusts(out)
	return out, nil
}

// ListRepoConfigTrusts is every trust of every seat.
func (f *Fleet) ListRepoConfigTrusts(context.Context) ([]coord.RepoConfigTrust, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.repoConfigTrusts.sortedLocked()
	coord.SortRepoConfigTrusts(out)
	return out, nil
}
