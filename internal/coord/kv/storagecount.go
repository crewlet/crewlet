package kv

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/crewlet/crewlet/internal/coord"

	"github.com/nats-io/nats.go/jetstream"
)

// ---- the storage count ------------------------------------------------ //

// storageCountKey is the last storage count, kept in the objects bucket beside
// the collector's report ([collectionKey]): a duty's whole account, replaced
// by each count, and read by every node's object store before a put.
const storageCountKey = "storage-count"

// RecordStorageCount replaces the last count ([coord.StorageCounts]).
func (f *FleetStore) RecordStorageCount(ctx context.Context, c coord.StorageCount) error {
	if err := c.Validate(); err != nil {
		return err
	}
	c.CountedAt = c.CountedAt.UTC()
	value, err := json.Marshal(c)
	if err != nil {
		return fmt.Errorf("coord/kv: encode the storage count: %w", err)
	}
	if _, err := f.objects.Put(ctx, storageCountKey, value); err != nil {
		return unavailable("record the storage count", err)
	}
	return nil
}

// StorageCount reads the last count from the leader: a replica behind it
// would let a put past a cap the last count already reached.
func (f *FleetStore) StorageCount(ctx context.Context) (coord.StorageCount, bool, error) {
	entry, err := f.get(ctx, f.objects, storageCountKey)
	switch {
	case errors.Is(err, jetstream.ErrKeyNotFound):
		return coord.StorageCount{}, false, nil
	case err != nil:
		return coord.StorageCount{}, false, unavailable("read the storage count", err)
	}
	var c coord.StorageCount
	if err := json.Unmarshal(entry.Value(), &c); err != nil {
		return coord.StorageCount{}, false, fmt.Errorf("coord/kv: the storage count does not decode: %w", err)
	}
	return c, true, nil
}
