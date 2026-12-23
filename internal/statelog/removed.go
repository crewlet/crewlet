package statelog

import (
	"context"
	"fmt"
	"time"
)

// Removed is what the trim removed of a log that claims no identity
// ([Domain.ClaimsIdentity]), as its floor row states it. The zero value is nothing.
//
// THE WITNESS WHERE THE LOG HOLDS NONE. A log restored from an older copy, written past
// some rows and trimmed past them again shows nothing at or below their checkpoint, like
// any trimmed log. But rows that consumed all of it up to there consumed the newest
// record removed below it too, so one they never saw was of another history.
type Removed struct {
	// Below is how far records were removed, exclusive.
	Below uint64

	// NewestAt is the broker's instant of the newest record removed.
	NewestAt time.Time
}

// RemovedOf reads it of the stream created at created, ending at last. It is asked AFTER
// the log: the trim writes its row before it removes, so a record found gone is in it.
type RemovedOf func(ctx context.Context, created time.Time, last uint64) (Removed, error)

// Newer reports that a record newer than newest was removed, newest being the newest one
// some rows consumed ([Checkpoint.NewestAt]); false where that is unknown.
func (r Removed) Newer(newest time.Time) bool {
	return !newest.IsZero() && !r.NewestAt.Before(pastInstant(newest))
}

// missedBy reports that rows at checkpoint, past everything removed, never consumed the
// newest of it. Rows short of that are only behind, whatever was removed.
func (r Removed) missedBy(checkpoint uint64, newest time.Time) bool {
	return r.Below > 0 && Replayable(checkpoint, r.Below) && r.Newer(newest)
}

// removedUnseen is [Removed.missedBy] for checkpoint cp on a log that ends at last, and
// the instant of the record that shows it.
func removedUnseen(ctx context.Context, removed RemovedOf, cp Checkpoint, last uint64) (time.Time, bool, error) {
	if removed == nil || cp.NewestAt.IsZero() {
		return time.Time{}, false, nil
	}
	gone, err := removed(ctx, cp.KeyedTo, last)
	if err != nil {
		return time.Time{}, false, fmt.Errorf("statelog: read what the trim removed of %s to verify the "+
			"checkpoint %s: %w", cp.At.Stream, cp.At, err)
	}
	return gone.NewestAt, gone.missedBy(cp.At.Seq, cp.NewestAt), nil
}
