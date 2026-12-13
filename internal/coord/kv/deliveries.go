package kv

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/coord"
)

// ---- the delivery memory ------------------------------------------------ //

// The deliveries bucket ([coord.Deliveries]): one record per taken delivery,
// under a key of its own family, and the edge's one serving record.

// deliveryRecord is one remembered delivery. Empty: when it was taken is the
// instant the memory took the entry (ADR-0210).
type deliveryRecord struct{}

// edgeKey holds the edge's serving record; a delivery key never takes it,
// since every one is spelled under [deliveryKey]'s prefix.
const edgeKey = "edge"

// deliveryKey is the key a delivery's record is filed under.
func deliveryKey(key string) string { return encodeKey("taken:" + key) }

// RememberDelivery writes the delivery's record, restarting its age.
func (f *FleetStore) RememberDelivery(ctx context.Context, key string) error {
	if err := coord.ValidDeliveryKey(key); err != nil {
		return err
	}
	raw, err := json.Marshal(deliveryRecord{})
	if err != nil {
		return fmt.Errorf("coord/kv: encode the delivery record: %w", err)
	}
	if _, err := f.deliveries.Put(ctx, deliveryKey(key), raw); err != nil {
		return unavailable("remember the delivery", err)
	}
	return nil
}

// DeliveryTaken reads the instant the memory took the delivery's record.
func (f *FleetStore) DeliveryTaken(ctx context.Context, key string) (coord.Stored[coord.InDeliveries], bool, error) {
	if err := coord.ValidDeliveryKey(key); err != nil {
		return coord.Stored[coord.InDeliveries]{}, false, err
	}
	entry, err := f.get(ctx, f.deliveries, deliveryKey(key))
	switch {
	case errors.Is(err, jetstream.ErrKeyNotFound):
		return coord.Stored[coord.InDeliveries]{}, false, nil
	case err != nil:
		return coord.Stored[coord.InDeliveries]{}, false, unavailable("read the delivery record", err)
	}
	return stampOf[coord.InDeliveries](entry), true, nil
}

// EdgeServing reads the edge's serving record.
func (f *FleetStore) EdgeServing(ctx context.Context) (coord.EdgeRecord, error) {
	entry, err := f.get(ctx, f.deliveries, edgeKey)
	switch {
	case errors.Is(err, jetstream.ErrKeyNotFound):
		return coord.EdgeRecord{}, nil
	case err != nil:
		return coord.EdgeRecord{}, unavailable("read the edge record", err)
	}
	var rec coord.EdgeRecord
	if err := json.Unmarshal(entry.Value(), &rec); err != nil {
		return coord.EdgeRecord{}, fmt.Errorf("coord/kv: decode the edge record: %w", err)
	}
	rec.Version = entry.Revision()
	return rec.Resolved(stampOf[coord.InDeliveries](entry)), nil
}

// MarkEdgeServing writes rec at its version: a create at zero, an update
// otherwise, false when the key moved first.
func (f *FleetStore) MarkEdgeServing(ctx context.Context, rec coord.EdgeRecord) (coord.EdgeRecord, bool, error) {
	if err := rec.Validate(); err != nil {
		return coord.EdgeRecord{}, false, err
	}
	rec.StoredAt = coord.Stored[coord.InDeliveries]{}
	raw, err := json.Marshal(rec)
	if err != nil {
		return coord.EdgeRecord{}, false, fmt.Errorf("coord/kv: encode the edge record: %w", err)
	}
	var revision uint64
	if rec.Version == 0 {
		revision, err = f.create(ctx, f.deliveries, edgeKey, raw)
	} else {
		revision, err = f.deliveries.Update(ctx, edgeKey, raw, rec.Version)
	}
	switch {
	case errors.Is(err, jetstream.ErrKeyExists), errors.Is(err, jetstream.ErrKeyRevisionMismatch):
		return coord.EdgeRecord{}, false, nil
	case err != nil:
		return coord.EdgeRecord{}, false, unavailable("write the edge record", err)
	}
	rec.Version = revision
	return rec, true, nil
}
