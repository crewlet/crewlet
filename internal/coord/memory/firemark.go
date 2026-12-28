package memory

import (
	"context"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
)

// firesMark is the scheduler's mark as stored: its record, when, and where it
// stands. The revision outlives a drop, as a bucket's does.
type firesMark struct {
	raw      []byte
	at       time.Time
	revision uint64
}

// FireMark reads how far the fleet's schedules are settled.
func (f *Fleet) FireMark(context.Context) (coord.FireMark, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fireMark.raw == nil {
		return coord.FireMark{}, nil
	}
	return coord.DecodeFireMark(f.fireMark.raw, f.fireMark.at, f.fireMark.revision), nil
}

// MoveFireMark writes the mark over the revision it was read at.
func (f *Fleet) MoveFireMark(_ context.Context, m coord.FireMark) (uint64, bool, error) {
	raw, err := coord.EncodeFireMark(m)
	if err != nil {
		return 0, false, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	held := f.fireMark.revision
	if f.fireMark.raw == nil {
		held = 0
	}
	if held != m.Revision {
		return 0, false, nil
	}
	f.fireMark = firesMark{raw: raw, at: f.storedNow(), revision: f.fireMark.revision + 1}
	return f.fireMark.revision, true, nil
}

// DropFireMark removes the mark.
func (f *Fleet) DropFireMark(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fireMark = firesMark{revision: f.fireMark.revision + 1}
	return nil
}
