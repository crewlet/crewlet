package memory

import (
	"context"

	"github.com/crewlet/crewlet/internal/coord"
)

// RecordStorageCount replaces the last count.
func (f *Fleet) RecordStorageCount(_ context.Context, c coord.StorageCount) error {
	if err := c.Validate(); err != nil {
		return err
	}
	c.CountedAt = c.CountedAt.UTC()
	f.mu.Lock()
	defer f.mu.Unlock()
	f.storageCount = &c
	return nil
}

// StorageCount reads the last count.
func (f *Fleet) StorageCount(context.Context) (coord.StorageCount, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.storageCount == nil {
		return coord.StorageCount{}, false, nil
	}
	return *f.storageCount, true, nil
}
