package memory

import (
	"context"
	"maps"
	"slices"

	"github.com/crewlet/crewlet/internal/coord"
)

// CollectorMarks reads which marks the company's collectors left, by the store.
func (f *Fleet) CollectorMarks(context.Context) ([]coord.CollectorMarks, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []coord.CollectorMarks
	for _, entry := range slices.Sorted(maps.Keys(f.collectorMarks)) {
		out = append(out, copyOfCollectorMarks(f.collectorMarks[entry]))
	}
	return out, nil
}

// SetCollectorMarks writes which they left in one at the version it was read at.
func (f *Fleet) SetCollectorMarks(_ context.Context, m coord.CollectorMarks) (coord.CollectorMarks, bool, error) {
	if err := m.Validate(); err != nil {
		return coord.CollectorMarks{}, false, err
	}
	entry := coord.CollectorMarksEntry(m.Store)
	if err := holdRecord(coord.CollectorMarksKey(entry), m, coord.SmallValueBytes); err != nil {
		return coord.CollectorMarks{}, false, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if m.Version != f.collectorMarks[entry].Version {
		return coord.CollectorMarks{}, false, nil
	}
	f.version++
	m = copyOfCollectorMarks(m)
	m.Version = f.version
	if f.collectorMarks == nil {
		f.collectorMarks = map[string]coord.CollectorMarks{}
	}
	f.collectorMarks[entry] = m
	return copyOfCollectorMarks(m), true, nil
}

// copyOfCollectorMarks keeps what a caller holds apart from the store's.
func copyOfCollectorMarks(m coord.CollectorMarks) coord.CollectorMarks {
	m.Marks, m.Extra = slices.Clone(m.Marks), maps.Clone(m.Extra)
	return m
}
