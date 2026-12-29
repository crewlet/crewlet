package kv

import (
	"context"

	"github.com/crewlet/crewlet/internal/coord"
)

// ---- how far the company's files have come ---------------------------------- //

// filesMoveClass is internal/coord's filesmove.go, a positions-register class of its own over [entryClass] with its one
// entry.
var filesMoveClass = entryClass[coord.FilesMove]{
	name:   "how far the company's files have come",
	filter: coord.DocumentFilter(coord.FilesMoveClass),
	key:    coord.FilesMoveEntryKey,
	entry:  coord.FilesMoveEntryOf,
	stored: func(m coord.FilesMove, _ string, version uint64) coord.FilesMove {
		m = m.UTC()
		m.Version = version
		return m
	},
}

// filesMoveEntry is the class's one entry, as its key names it.
func filesMoveEntry() string {
	entry, _ := coord.FilesMoveEntryOf(coord.FilesMoveKey())
	return entry
}

// FilesMove reads how far they have come.
func (f *FleetStore) FilesMove(ctx context.Context) (coord.FilesMove, bool, error) {
	return filesMoveClass.read(ctx, f, filesMoveEntry())
}

// SetFilesMove writes how far they have come at the version it was read at.
func (f *FleetStore) SetFilesMove(ctx context.Context, m coord.FilesMove) (coord.FilesMove, bool, error) {
	if err := m.Validate(); err != nil {
		return coord.FilesMove{}, false, err
	}
	if m.Version == 0 {
		return filesMoveClass.create(ctx, f, filesMoveEntry(), m)
	}
	return filesMoveClass.update(ctx, f, filesMoveEntry(), m, m.Version)
}
