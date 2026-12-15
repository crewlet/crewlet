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
	return f.writeKeptHome(h, true)
}

// PutKeptHome writes h over whatever its turn's record says.
func (f *Fleet) PutKeptHome(_ context.Context, h coord.KeptHome) error {
	_, err := f.writeKeptHome(h, false)
	return err
}

// writeKeptHome writes h, stamped on the twin's clock as the register stamps
// it, only where its turn has no record where fresh says so.
func (f *Fleet) writeKeptHome(h coord.KeptHome, fresh bool) (bool, error) {
	if err := h.Validate(); err != nil {
		return false, err
	}
	if err := holdRecord(coord.KeptHomeKey(h.Turn), h, coord.SmallValueBytes); err != nil {
		return false, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, held := f.keptHomes.records[h.Turn]; held && fresh {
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
