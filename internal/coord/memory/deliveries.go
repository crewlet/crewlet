package memory

import (
	"context"

	"github.com/crewlet/crewlet/internal/coord"
)

// ---- the delivery memory ------------------------------------------------ //

// The twin keeps every record: no test outlives [coord.DeliveryRetention],
// which the KV backend's bucket age enforces.

// RememberDelivery writes the delivery's record.
func (f *Fleet) RememberDelivery(_ context.Context, key string) error {
	if err := coord.ValidDeliveryKey(key); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.taken[key] = stamp[coord.InDeliveries](f)
	return nil
}

// DeliveryTaken reads the instant the twin took the delivery's record.
func (f *Fleet) DeliveryTaken(_ context.Context, key string) (coord.Stored[coord.InDeliveries], bool, error) {
	if err := coord.ValidDeliveryKey(key); err != nil {
		return coord.Stored[coord.InDeliveries]{}, false, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	at, ok := f.taken[key]
	return at, ok, nil
}

// EdgeServing reads the edge's serving record.
func (f *Fleet) EdgeServing(context.Context) (coord.EdgeRecord, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.edge, nil
}

// MarkEdgeServing writes rec at its version, false when it moved first.
func (f *Fleet) MarkEdgeServing(_ context.Context, rec coord.EdgeRecord) (coord.EdgeRecord, bool, error) {
	if err := rec.Validate(); err != nil {
		return coord.EdgeRecord{}, false, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if rec.Version != f.edge.Version {
		return coord.EdgeRecord{}, false, nil
	}
	rec.StoredAt = coord.Stored[coord.InDeliveries]{}
	rec.Version = f.edge.Version + 1
	f.edge = rec.Resolved(stamp[coord.InDeliveries](f))
	return rec, true, nil
}
