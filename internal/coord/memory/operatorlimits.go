package memory

import (
	"context"

	"github.com/crewlet/crewlet/internal/coord"
)

// OperatorLimits reads the company's operator limits.
func (f *Fleet) OperatorLimits(context.Context) (coord.OperatorLimits, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.operatorLimits == nil {
		return coord.OperatorLimits{}, false, nil
	}
	return *f.operatorLimits, true, nil
}

// SetOperatorLimits writes the limits at the version they were read at.
func (f *Fleet) SetOperatorLimits(_ context.Context, l coord.OperatorLimits) (coord.OperatorLimits, bool, error) {
	if err := l.Validate(); err != nil {
		return coord.OperatorLimits{}, false, err
	}
	if err := holdRecord(coord.OperatorLimitsKey(), l, coord.SmallValueBytes); err != nil {
		return coord.OperatorLimits{}, false, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	held := uint64(0)
	if f.operatorLimits != nil {
		held = f.operatorLimits.Version
	}
	if l.Version != held {
		return coord.OperatorLimits{}, false, nil
	}
	f.version++
	l.SetAt, l.Version = l.SetAt.UTC(), f.version
	f.operatorLimits = &l
	return l, true, nil
}
