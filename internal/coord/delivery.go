package coord

import (
	"context"
	"errors"
	"time"
)

// THE DELIVERY MEMORY is the fleet's record of the inbound webhook deliveries
// it took, by the vendor's own delivery id, and of when its webhook edge last
// served (ADR-0193, internal/redeliver).
//
// A [Claims] claim covers a delivery in flight, for [ClaimTTL]. A vendor that
// redelivers keeps the delivery's id, and is asked to redeliver for days, so
// the record that a delivery was already taken lives here, in a bucket whose
// age is [DeliveryRetention]: every record goes with the bucket's age, so the
// memory holds what one retention's deliveries bring and never more.

// Deliveries is the delivery memory and the edge's serving record.
type Deliveries interface {
	// RememberDelivery records that the delivery under key was taken at at.
	// A second call rewrites the record, which restarts its age: a resend is
	// a fresh entry in the vendor's log, so its own window starts again.
	RememberDelivery(ctx context.Context, key string, at time.Time) error

	// DeliveryTaken reports when the delivery under key was last remembered,
	// and false for one the fleet does not remember.
	DeliveryTaken(ctx context.Context, key string) (time.Time, bool, error)

	// EdgeServing reads the edge's serving record; the zero record, at
	// version zero, when there is none.
	EdgeServing(ctx context.Context) (EdgeRecord, error)

	// MarkEdgeServing writes rec at the version it names (zero creates),
	// reporting false when another writer moved the record first.
	MarkEdgeServing(ctx context.Context, rec EdgeRecord) (EdgeRecord, bool, error)
}

// EdgeRecord is when the fleet's webhook edge last served, and the last span
// in which no node served for at least [EdgeAwayThreshold].
type EdgeRecord struct {
	// ServedAt is the last instant a node reported its edge serving.
	ServedAt time.Time `json:"served_at"`
	// AwayFrom and AwayUntil bound the last long absence; zero for none.
	AwayFrom  time.Time `json:"away_from,omitzero"`
	AwayUntil time.Time `json:"away_until,omitzero"`
	// RememberedSince is when the record was first written, and so when the
	// memory began: a failure older than it may have been taken unremembered.
	RememberedSince time.Time `json:"remembered_since,omitzero"`
	// Version is the store's version of the record; never encoded.
	Version uint64 `json:"-"`
}

// Away reports whether the record holds a long absence.
func (r EdgeRecord) Away() bool {
	return !r.AwayFrom.IsZero() && r.AwayUntil.Sub(r.AwayFrom) >= EdgeAwayThreshold
}

// Validate refuses a record whose absence runs backwards.
func (r EdgeRecord) Validate() error {
	if r.ServedAt.IsZero() {
		return errors.New("coord: an edge record names when the edge served")
	}
	if r.AwayUntil.Before(r.AwayFrom) {
		return errors.New("coord: an edge record's absence ends before it begins")
	}
	return nil
}

// EdgeAwayThreshold is how long the edge must have served nothing for the
// absence to be recorded: Slack switches an app's events off after an hour of
// failed deliveries, and only a person can switch them on again.
const EdgeAwayThreshold = time.Hour

// MaxDeliveryKeyBytes bounds a delivery key: a source, a separator and a
// vendor's id, which is a UUID for every vendor the memory serves.
const MaxDeliveryKeyBytes = 256

// ValidDeliveryKey refuses an empty or oversized key.
func ValidDeliveryKey(key string) error {
	switch {
	case key == "":
		return errors.New("coord: a delivery key names a delivery")
	case len(key) > MaxDeliveryKeyBytes:
		return errors.New("coord: a delivery key is longer than MaxDeliveryKeyBytes")
	}
	return nil
}
