package statelog

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/store"
)

// Placement is where an adopted copy's rows follow one log from, when that is not the
// checkpoint the copy states: the log came back from an older copy, and the first
// record it was given since stands at or below that checkpoint.
//
// In the generation AFTER the copy's, as a reanchor's checkpoint is, so what the log
// was given since outranks every row of the tail it lost. No row is rewritten.
type Placement struct {
	// At is the new checkpoint, one below the first record to read.
	At Position

	// KeyedTo is the live stream's creation instant, and Names the broker's instant
	// for the record at At, zero where the log holds none there.
	KeyedTo, Names time.Time

	// From is the generation the copy stated.
	From uint32
}

// PlaceCopy is where a copy at `at` follows log from, nil where that is its own
// checkpoint, as on every log that was never restored. For a log that claims no
// identity alone ([Domain.ClaimsIdentity]): on any other one node's rows are the
// history, and a restored log is an operator's to decide ([ReanchorRestored]).
//
// A LOG THAT HOLDS NOTHING OLDER THAN THE FIRST NEW RECORD does not show whether the
// trim removed newer ones below it, so it is refused, except from its first sequence.
// The trim removes only what some node's snapshot holds, so another copy covers it. So is
// one the log was written past since, where the trim removed records it never held.
func PlaceCopy(ctx context.Context, log CheckpointLog, at DomainPosition, removed RemovedOf) (*Placement, error) {
	start, err := StartAfter(ctx, log, at.Seq, at.NewestStoredAt)
	if err != nil {
		return nil, err
	}
	// AFTER THE SEARCH: a record trimmed since only raises it, which refuses.
	first, last, err := log.Bounds(ctx)
	if err != nil {
		return nil, fmt.Errorf("statelog: read the log's ends to place a copy on it: %w", err)
	}
	lacks := first > 1 && start <= first
	switch {
	case start > at.Seq && first <= at.Seq:
		return nil, nil
	case start > at.Seq:
		_, lacks, err = removedUnseen(ctx, log, TrimWord{Of: removed}, Checkpoint{
			At:      Position{Stream: at.Stream, Generation: at.Generation, Seq: at.Seq},
			KeyedTo: at.StreamCreatedAt, NewestAt: at.NewestStoredAt,
		}, LogEnds{First: first, Last: last})
		if err != nil || !lacks {
			return nil, err
		}
	}
	if lacks {
		return nil, fmt.Errorf("%w: the log was restored after the copy was made and starts at %d, "+
			"so records written since may have been removed below it. Re-anchor it on the snapshot's "+
			"donor (`crewlet retention reanchor`), and the one it takes next is one to adopt",
			ErrCopyUnusable, first)
	}
	if at.Generation >= MaxGeneration {
		return nil, fmt.Errorf("%w: it is at generation %d, the last a position can carry",
			ErrCopyUnusable, at.Generation)
	}
	place := &Placement{
		At:      Position{Stream: at.Stream, Generation: at.Generation + 1, Seq: start - 1},
		KeyedTo: at.StreamCreatedAt, From: at.Generation,
	}
	if place.At.Seq > 0 {
		_, _, storedAt, held, err := log.At(ctx, place.At.Seq)
		if err != nil {
			return nil, fmt.Errorf("statelog: read the record at %d, which a copy's new checkpoint "+
				"names: %w", place.At.Seq, err)
		}
		if held {
			place.Names = AppliedInstant(storedAt)
		}
	}
	return place, nil
}

// CopyDiverged reports that the log holds, at the copy's checkpoint, another record
// than the one the copy applied there, or held one until removed took it: the log was
// restored from before the copy and written past it. False where nothing can be compared
// ([CheckpointDiverged]). For a log that claims an identity alone.
func CopyDiverged(ctx context.Context, log CheckpointLog, at DomainPosition, ends LogEnds, removed RemovedOf) (bool, error) {
	check, _, err := compareRecord(ctx, log, Checkpoint{
		At:       Position{Stream: at.Stream, Generation: at.Generation, Seq: at.Seq},
		KeyedTo:  at.StreamCreatedAt,
		StoredAt: at.CheckpointStoredAt, NewestAt: at.NewestStoredAt,
	}, ends, TrimWord{Of: removed, Exact: true})
	return check == checkpointDiverged, err
}

// placeCopy writes places into the artefact at path, each over the checkpoint the file
// states.
//
// BEFORE THE RENAME, so no moment has this node live on a checkpoint past the log's
// end. A failure is this node's own disk ([ownFault]).
func placeCopy(ctx context.Context, path string, domains map[string]Registered,
	places map[string]Placement, now time.Time) error {

	if len(places) == 0 {
		return nil
	}
	db, err := store.OpenEstate(ctx, store.EstateReplicated, path, store.Options{})
	if err != nil {
		return ownFault(fmt.Errorf("statelog: open %s to place its checkpoints: %w", path, err))
	}
	defer func() { _ = db.Close() }()
	err = db.Tx(ctx, func(tx *sql.Tx) error {
		for name, place := range places {
			reg, ok := domains[name]
			if !ok {
				return fmt.Errorf("%s is no log this build registers", name)
			}
			t, tableErr := newTables(reg.Domain, reg.Spec)
			if tableErr != nil {
				return tableErr
			}
			if placeErr := t.reanchorCursor(ctx, tx,
				Checkpoint{At: place.At, KeyedTo: place.KeyedTo, StoredAt: place.Names},
				reanchorRow{from: place.From}, 0, now); placeErr != nil {
				return placeErr
			}
		}
		return nil
	})
	if err != nil {
		return ownFault(fmt.Errorf("statelog: place the checkpoints of %s: %w", path, err))
	}
	return nil
}
