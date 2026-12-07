package memory

import (
	"context"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
)

// ---- the delivery memory ------------------------------------------------ //

// The twin keeps every record: no test outlives [coord.DeliveryRetention],
// which the KV backend's bucket age enforces.

// RememberDelivery writes the delivery's record.
func (f *Fleet) RememberDelivery(_ context.Context, key string, at time.Time) error {
	if err := coord.ValidDeliveryKey(key); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.taken[key] = at.UTC()
	return nil
}

// DeliveryTaken reads the delivery's record.
func (f *Fleet) DeliveryTaken(_ context.Context, key string) (time.Time, bool, error) {
	if err := coord.ValidDeliveryKey(key); err != nil {
		return time.Time{}, false, err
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
	rec.ServedAt, rec.AwayFrom, rec.AwayUntil = rec.ServedAt.UTC(), rec.AwayFrom.UTC(), rec.AwayUntil.UTC()
	rec.RememberedSince = rec.RememberedSince.UTC()
	rec.Version = f.edge.Version + 1
	f.edge = rec
	return rec, true, nil
}
