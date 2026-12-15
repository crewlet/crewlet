package kv

import (
	"context"

	"github.com/crewlet/crewlet/internal/coord"
)

// ---- the kept kubernetes homes ------------------------------------------ //

// keptHomeClass is what became of each kept home, one entry per turn that left
// one.
var keptHomeClass = entryClass[coord.KeptHome]{
	name:   "the kept homes",
	filter: coord.DocumentFilter(coord.KeptHomeClass),
	key:    coord.KeptHomeKey,
	entry:  coord.KeptHomeTurn,
	stored: func(h coord.KeptHome, entry string, version uint64) coord.KeptHome {
		h.Turn, h.Version, h.StoredAt = entry, version, coord.Stored[coord.InPositions]{}
		return h
	},
	took: func(h coord.KeptHome, at coord.Stored[coord.InPositions]) coord.KeptHome {
		h.StoredAt = at
		return h
	},
}

// KeptHome is turn's record, false where it left no home: read from the stream
// leader, so no read answers less than a write already acknowledged.
func (f *FleetStore) KeptHome(ctx context.Context, turn string) (coord.KeptHome, bool, error) {
	return keptHomeClass.read(ctx, f, turn)
}

// ListKeptHomes is every record, by turn.
func (f *FleetStore) ListKeptHomes(ctx context.Context) ([]coord.KeptHome, error) {
	return keptHomeClass.list(ctx, f)
}

// CreateKeptHome writes h only where its turn has no record.
func (f *FleetStore) CreateKeptHome(ctx context.Context, h coord.KeptHome) (bool, error) {
	if err := h.Validate(); err != nil {
		return false, err
	}
	_, created, err := keptHomeClass.create(ctx, f, h.Turn, h)
	return created, err
}

// UpdateKeptHome writes h over its turn's record at h.Version.
func (f *FleetStore) UpdateKeptHome(ctx context.Context, h coord.KeptHome) (bool, error) {
	if err := h.Validate(); err != nil {
		return false, err
	}
	_, updated, err := keptHomeClass.update(ctx, f, h.Turn, h, h.Version)
	return updated, err
}

// DeleteKeptHome removes turn's record at a version.
func (f *FleetStore) DeleteKeptHome(ctx context.Context, turn string, version uint64) (bool, error) {
	return keptHomeClass.remove(ctx, f, turn, version)
}
