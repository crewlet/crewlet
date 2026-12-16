package memory

import (
	"context"
	"errors"

	"github.com/crewlet/crewlet/internal/coord"
)

// ---- the kept kubernetes homes ------------------------------------------ //

// The model retries' class machinery (modelrecords.go), keyed by the turn that
// left the home. Nothing watches them.

func newKeptHomeRecords() entryRecords[coord.KeptHome, coord.KeptHome] {
	return entryRecords[coord.KeptHome, coord.KeptHome]{
		stamp: func(h coord.KeptHome, version uint64) coord.KeptHome {
			h.Version = version
			return h
		},
	}
}

var errNoKeptTurn = errors.New("coord/memory: a kept home's record is read per turn")

// KeptHome is turn's record, false where it left no home.
func (f *Fleet) KeptHome(_ context.Context, turn string) (coord.KeptHome, bool, error) {
	if turn == "" {
		return coord.KeptHome{}, false, errNoKeptTurn
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	h, ok := f.keptHomes.records[turn]
	return h, ok, nil
}

// ListKeptHomes is every record, by turn.
func (f *Fleet) ListKeptHomes(context.Context) ([]coord.KeptHome, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.keptHomes.sortedLocked(), nil
}

// CreateKeptHome writes h only where its turn has no record.
func (f *Fleet) CreateKeptHome(_ context.Context, h coord.KeptHome) (bool, error) {
	h.Version = 0
	return f.writeKeptHome(h)
}

// UpdateKeptHome writes h over its turn's record at h.Version.
func (f *Fleet) UpdateKeptHome(_ context.Context, h coord.KeptHome) (bool, error) {
	if h.Version == 0 {
		return false, h.Validate()
	}
	return f.writeKeptHome(h)
}

// writeKeptHome writes h, stamped on the twin's clock as the register stamps
// it, where its turn's record stands at h.Version: zero for none.
func (f *Fleet) writeKeptHome(h coord.KeptHome) (bool, error) {
	if err := h.Validate(); err != nil {
		return false, err
	}
	if err := holdRecord(coord.KeptHomeKey(h.Turn), h, coord.SmallValueBytes); err != nil {
		return false, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if held := f.keptHomes.records[h.Turn]; held.Version != h.Version {
		return false, nil
	}
	h.StoredAt = stamp[coord.InPositions](f)
	f.keptHomes.storeLocked(f, h.Turn, h)
	return true, nil
}

// DeleteKeptHome removes turn's record at a version.
func (f *Fleet) DeleteKeptHome(_ context.Context, turn string, version uint64) (bool, error) {
	if turn == "" {
		return false, errNoKeptTurn
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	held, ok := f.keptHomes.records[turn]
	if !ok || version == 0 || held.Version != version {
		return false, nil
	}
	f.keptHomes.removeLocked(turn)
	return true, nil
}
