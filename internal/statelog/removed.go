package statelog

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// Removed is what the trim removed of a log, as its floor row states it. The zero value is
// nothing.
//
// THE WITNESS WHERE THE LOG HOLDS NONE. A log restored from an older copy, written past
// some rows and trimmed past them again shows nothing at or below their checkpoint, like
// any trimmed log. But rows that consumed all of it up to there consumed the newest
// record removed below it too, so one they never saw was of another history.
type Removed struct {
	// Below is how far records were removed, exclusive.
	Below uint64

	// NewestAt is the broker's instant of the newest record removed, on a log that claims
	// no identity ([Domain.ClaimsIdentity]).
	NewestAt time.Time

	// LastAt is the broker's instant of the record right below Below, on every other log.
	// ZERO IS A ROW THAT DOES NOT SAY, never that no record stood there.
	LastAt time.Time

	// LeftAt is, beside LastAt, that of the record AT Below, the first the trim left. ANOTHER
	// ONE THERE, or none, and LastAt says nothing: the log was restored since, from a copy that
	// begins at the same number ([removedUnseen]).
	LeftAt time.Time

	// Unstated is a trim's row that does not say: one that names no stream or a point
	// past the log's end, that this build cannot read, or that isn't there. NEVER "NOTHING
	// WAS REMOVED", which only a row says.
	Unstated bool
}

// GoneBelow is the sequence below which records these rows never applied may be gone
// from a log that starts at first: they lack something exactly where it is not
// [Replayable] from their checkpoint. For a log that keeps one record a subject.
//
// NOT WHERE THE LOG STARTS, which a replaced record raises too, and its newer one is
// still to read. Only the trim and age lose anything. Nothing after consumed, the instant
// of the record these rows stand on (created where they stand on none), can be past
// kept before it is. Where the trim has not said, the log's start is all there is.
func (r Removed) GoneBelow(first uint64, consumed, created time.Time, kept time.Duration, now time.Time) uint64 {
	if consumed.IsZero() {
		consumed = created
	}
	if r.Unstated || kept > 0 && now.Sub(consumed) > kept {
		return first
	}
	// The row is written before the purge, which may not have run.
	return min(r.Below, first)
}

// ErrRemovedUnstated is that nothing says any more what a trim removed of a log ([Removed.Told]). No time ends it: the row
// that the next trim writes has the log's start as its number, until a purge dates one. A backup's next copy stands past that.
var ErrRemovedUnstated = errors.New("statelog: no trim's row says what was removed of this log")

// Told reports whether the trim itself says what it removed of a log that claims no identity.
// NOT WHERE A NUMBER CARRIES NO INSTANT: the trim took that one from the log's first record,
// as the row before didn't say, and replaced records raise that too. Only a purge dates one.
func (r Removed) Told() bool {
	return !r.Unstated && (r.Below == 0 || !r.NewestAt.IsZero())
}

// TrimWord is what the trim says it removed of one log, and how rows are held against that.
// The zero value asks nobody.
type TrimWord struct {
	// Of reads it.
	Of RemovedOf

	// Exact compares rows with the ONE record right below what the trim left, for equality
	// ([Removed.LastAt]), as on every log that claims an identity: there the rows consumed
	// every sequence, so that record is theirs or another history's. By the newest instant a
	// healthy node would stop where the broker's clock went back.
	Exact bool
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

// removedUnseen reports that the trim removed, at or below checkpoint cp of a log with these
// ends, a record its rows never consumed, and the instant of the record that shows it. The
// instant is zero where nothing could be compared.
//
// ASKED ONLY WHERE THE ANSWER DECIDES: an exact word is about the record right below the log's
// first, so rows that end anywhere else start without the store that keeps it.
func removedUnseen(ctx context.Context, log LogReader, trim TrimWord, cp Checkpoint, ends LogEnds) (time.Time, bool, error) {
	if trim.Of == nil || !trim.Exact && cp.NewestAt.IsZero() || trim.Exact && !trim.about(cp, ends) {
		return time.Time{}, false, nil
	}
	gone, err := trim.Of(ctx, cp.KeyedTo, ends.Last)
	if err != nil {
		return time.Time{}, false, fmt.Errorf("statelog: read what the trim removed of %s to verify the "+
			"checkpoint %s: %w: %w", cp.At.Stream, cp.At, ErrUncompared, err)
	}
	if !trim.Exact {
		return gone.NewestAt, gone.missedBy(cp.At.Seq, cp.NewestAt), nil
	}
	if gone.LastAt.IsZero() || gone.Below != cp.At.Seq+1 {
		return time.Time{}, false, nil
	}
	if left, err := HoldsRecord(ctx, log, gone.Below, gone.LeftAt); err != nil || !left {
		return time.Time{}, false, err
	}
	return gone.LastAt, !SameRecord(gone.LastAt, cp.StoredAt), nil
}

// about is whether an exact word can be about the record at checkpoint cp: the last one the
// trim removed of a log with these ends.
func (t TrimWord) about(cp Checkpoint, ends LogEnds) bool {
	return !cp.StoredAt.IsZero() && cp.At.Seq > 0 && cp.At.Seq+1 == ends.First
}
