package memory

import (
	"context"
	"errors"
	"slices"

	"github.com/crewlet/crewlet/internal/coord"
)

// ---- the object store ------------------------------------------------- //

// RecordObjectCollection stores the collector's last report.
func (f *Fleet) RecordObjectCollection(_ context.Context, value []byte) error {
	if len(value) == 0 {
		return errors.New("coord/memory: a collection report needs a value")
	}
	if err := coord.HoldValue("the collection report", len(value), coord.SmallValueBytes); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.objectCollection = slices.Clone(value)
	return nil
}

// ObjectCollection reads the collector's last report.
func (f *Fleet) ObjectCollection(context.Context) ([]byte, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.objectCollection == nil {
		return nil, false, nil
	}
	return slices.Clone(f.objectCollection), true, nil
}
