package memory

import (
	"context"
	"slices"

	"github.com/crewlet/crewlet/internal/coord"
)

// FilesMove reads how far the company's files have come.
func (f *Fleet) FilesMove(context.Context) (coord.FilesMove, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return copyOfFilesMove(f.filesMove), f.filesMove.Version != 0, nil
}

// SetFilesMove writes how far they have come at the version it was read at.
func (f *Fleet) SetFilesMove(_ context.Context, m coord.FilesMove) (coord.FilesMove, bool, error) {
	if err := m.Validate(); err != nil {
		return coord.FilesMove{}, false, err
	}
	if err := holdRecord(coord.FilesMoveKey(), m, coord.SmallValueBytes); err != nil {
		return coord.FilesMove{}, false, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if m.Version != f.filesMove.Version {
		return coord.FilesMove{}, false, nil
	}
	f.version++
	f.filesMove = copyOfFilesMove(m)
	f.filesMove.Version = f.version
	return copyOfFilesMove(f.filesMove), true, nil
}

// copyOfFilesMove keeps what a caller holds apart from the store's.
func copyOfFilesMove(m coord.FilesMove) coord.FilesMove {
	m = m.UTC() // Its look is a copy by that.
	if m.Pass != nil {
		for _, found := range []*coord.FilesFound{&m.Pass.Damaged, &m.Pass.Failed, &m.Pass.Lost} {
			found.First = slices.Clone(found.First)
		}
	}
	return m
}
