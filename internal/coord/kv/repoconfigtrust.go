package kv

import (
	"context"
	"errors"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
)

// ---- the repository configs each seat trusts --------------------------- //

// One record per (seat, repository, harness, digest), in the positions
// register under its own class (internal/coord's repoconfigtrust.go). Its
// [entryClass] "entry" is the whole key, as an accepted definition's is.

var repoConfigTrustClass = entryClass[coord.RepoConfigTrust]{
	name:   "the repository config trusts",
	filter: coord.DocumentFilter(coord.RepoConfigTrustClass),
	key:    func(key string) string { return key },
	entry: func(key string) (string, bool) {
		_, _, _, ok := coord.RepoConfigTrustOf(key)
		return key, ok
	},
	// THE KEY NAMES THE SEAT, HARNESS AND DIGEST; a record cannot say
	// otherwise.
	stored: func(t coord.RepoConfigTrust, key string, version uint64) coord.RepoConfigTrust {
		t.Seat, t.Harness, t.Digest, _ = coord.RepoConfigTrustOf(key)
		t.At, t.Version = t.At.UTC(), version
		return t
	},
}

// PutRepoConfigTrust writes a trust at a version: zero creates it only where
// none is held, any other replaces it only at that version.
func (f *FleetStore) PutRepoConfigTrust(ctx context.Context, t coord.RepoConfigTrust,
	version uint64) (coord.RepoConfigTrust, bool, error) {

	t = t.Bounded()
	if err := t.Validate(); err != nil {
		return coord.RepoConfigTrust{}, false, err
	}
	key := coord.RepoConfigTrustKey(t.Ref())
	if version == 0 {
		return repoConfigTrustClass.create(ctx, f, key, t)
	}
	return repoConfigTrustClass.update(ctx, f, key, t, version)
}

// DeleteRepoConfigTrust removes the trust ref names at a version.
func (f *FleetStore) DeleteRepoConfigTrust(ctx context.Context, ref coord.RepoConfigTrustRef,
	version uint64) (bool, error) {

	if err := ref.Validate(); err != nil {
		return false, err
	}
	return repoConfigTrustClass.remove(ctx, f, coord.RepoConfigTrustKey(ref), version)
}

// RepoConfigTrustsOf is every trust of seat, read under its seat's filter.
func (f *FleetStore) RepoConfigTrustsOf(ctx context.Context, seat uuid.UUID) ([]coord.RepoConfigTrust, error) {
	if seat == uuid.Nil {
		return nil, errors.New("coord/kv: repository config trusts are read per seat")
	}
	out, err := repoConfigTrustClass.listUnder(ctx, f, coord.RepoConfigTrustFilter(seat))
	if err != nil {
		return nil, err
	}
	coord.SortRepoConfigTrusts(out)
	return out, nil
}

// ListRepoConfigTrusts is every trust of every seat.
func (f *FleetStore) ListRepoConfigTrusts(ctx context.Context) ([]coord.RepoConfigTrust, error) {
	out, err := repoConfigTrustClass.list(ctx, f)
	if err != nil {
		return nil, err
	}
	coord.SortRepoConfigTrusts(out)
	return out, nil
}
