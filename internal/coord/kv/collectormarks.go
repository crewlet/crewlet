package kv

import (
	"context"

	"github.com/crewlet/crewlet/internal/coord"
)

// ---- the marks of the company's collectors ---------------------------------- //

// collectorMarksClass is internal/coord's collectormarks.go, a positions-register class of its own over [entryClass] with an
// entry for each object store.
var collectorMarksClass = entryClass[coord.CollectorMarks]{
	name:   "the marks of the company's collectors",
	filter: coord.DocumentFilter(coord.CollectorMarksClass),
	key:    coord.CollectorMarksKey,
	entry:  coord.CollectorMarksEntryOf,
	stored: func(m coord.CollectorMarks, _ string, version uint64) coord.CollectorMarks {
		m.Version = version
		return m
	},
}

// CollectorMarks reads which marks the company's collectors left, by the store.
func (f *FleetStore) CollectorMarks(ctx context.Context) ([]coord.CollectorMarks, error) {
	return collectorMarksClass.list(ctx, f)
}

// SetCollectorMarks writes which they left in one at the version it was read at.
func (f *FleetStore) SetCollectorMarks(ctx context.Context, m coord.CollectorMarks) (coord.CollectorMarks, bool, error) {
	if err := m.Validate(); err != nil {
		return coord.CollectorMarks{}, false, err
	}
	entry := coord.CollectorMarksEntry(m.Store)
	if m.Version == 0 {
		return collectorMarksClass.create(ctx, f, entry, m)
	}
	return collectorMarksClass.update(ctx, f, entry, m, m.Version)
}
