package coord

import (
	"context"
	"errors"
	"slices"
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
	// RememberDelivery records that the delivery under key was taken now,
	// the instant the memory takes the write. A second call rewrites the
	// record, which restarts its age: a resend is a fresh entry in the
	// vendor's log, so its own window starts again.
	RememberDelivery(ctx context.Context, key string) error

	// DeliveryTaken reports the instant the memory took the delivery under
	// key last, and false for one the fleet does not remember.
	DeliveryTaken(ctx context.Context, key string) (Stored[InDeliveries], bool, error)

	// EdgeServing reads the edge's serving record, its stamps resolved; the
	// zero record, at version zero, when there is none.
	EdgeServing(ctx context.Context) (EdgeRecord, error)

	// MarkEdgeServing writes rec at the version it names (zero creates),
	// reporting false when another writer moved the record first. Its
	// answer is told no stamp rec did not carry.
	MarkEdgeServing(ctx context.Context, rec EdgeRecord) (EdgeRecord, bool, error)
}

// EdgeRecord is when the fleet's webhook edge last served, and the spans in which no
// node served for at least [EdgeAwayThreshold], every instant the delivery memory's own,
// as a delivery's is, so the two compare on one clock (ADR-0210).
type EdgeRecord struct {
	// StoredAt is the instant the memory took this revision: when a node
	// last reported its edge serving. Zero on a write's answer; not encoded.
	StoredAt Stored[InDeliveries] `json:"-"`
	// Absences are the long ones that still say something, the newest last
	// ([EdgeRecord.WentAway]).
	Absences []EdgeAbsence `json:"absences,omitempty"`
	// RememberedSince is when the memory began, a failure older than it
	// may have been taken unremembered: written zero, read as the first
	// revision's stamp, and carried forward after.
	RememberedSince Stored[InDeliveries] `json:"remembered_since,omitzero"`
	// Version is the store's version of the record; never encoded.
	Version uint64 `json:"-"`
}

// EdgeAbsence is a span in which no node served.
type EdgeAbsence struct {
	// From is the stamp of the revision before it. Until is written zero beside it, read
	// as the stamp of the revision that ended it, and carried forward after.
	From  Stored[InDeliveries] `json:"from,omitzero"`
	Until Stored[InDeliveries] `json:"until,omitzero"`
}

// Lasted is how long it was.
func (a EdgeAbsence) Lasted() time.Duration { return a.Until.Since(a.From) }

// WentAway is r with the absence that its next write ends, on the memory's clock read as now.
//
// A LONGER ONE STAYS BESIDE IT, for a vendor that gives up only after that long: the new one
// says nothing of such a vendor. One no longer than the new one says nothing more, and one
// that ended a [DeliveryRetention] ago nothing at all.
func (r EdgeRecord) WentAway(now StoreNow[InDeliveries]) EdgeRecord {
	kept := slices.DeleteFunc(slices.Clone(r.Absences), func(a EdgeAbsence) bool {
		return a.Until.StoodFor(now, DeliveryRetention) || r.StoredAt.StoodFor(now, a.Lasted())
	})
	r.Absences = slices.Concat(kept, []EdgeAbsence{{From: r.StoredAt}})
	return r
}

// Away is the newest absence that lasted at least that long, and false for none.
func (r EdgeRecord) Away(long time.Duration) (EdgeAbsence, bool) {
	for _, a := range slices.Backward(r.Absences) {
		if a.Lasted() >= long {
			return a, true
		}
	}
	return EdgeAbsence{}, false
}

// Validate refuses a record with an absence that has no start or runs backwards, or one
// before the newest that has no end.
func (r EdgeRecord) Validate() error {
	for i, a := range r.Absences {
		switch {
		case a.From.IsZero():
			return errors.New("coord: an edge record's absence has no start")
		case a.Until.IsZero() && i < len(r.Absences)-1:
			return errors.New("coord: an edge record's absence has no end, and another came after it")
		case !a.Until.IsZero() && a.Until.Before(a.From):
			return errors.New("coord: an edge record's absence ends before it begins")
		}
	}
	return nil
}

// Resolved is r read off its revision stamped at: the stamps it was written
// without resolved to that one ([EdgeRecord]'s fields). For a backend's read.
func (r EdgeRecord) Resolved(at Stored[InDeliveries]) EdgeRecord {
	r.StoredAt = at
	if r.RememberedSince.IsZero() {
		r.RememberedSince = at
	}
	if n := len(r.Absences); n > 0 && r.Absences[n-1].Until.IsZero() {
		r.Absences = slices.Clone(r.Absences) // The caller's own stays as it wrote it.
		r.Absences[n-1].Until = at
	}
	return r
}

// EdgeAwayThreshold is how long the edge must have served nothing for the
// absence to be recorded: some apps, Slack among them, switch an app's events
// off after an hour of failed deliveries, and only a person can switch them on again.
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
