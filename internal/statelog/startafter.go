package statelog

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// ErrStartUnproven is a log that did not show where rows have to follow it from:
// the leader that answered "nothing newer" lacks a record the log's end names.
var ErrStartUnproven = errors.New("the log did not show where to follow it from")

// ErrCopyUnusable is a snapshot no log read can make usable, apart from a log that
// could not be read.
var ErrCopyUnusable = errors.New("the copy cannot follow the log")

// StartAfter is the first sequence rows have to read log from when they were applied
// up to checkpoint, the newest record of it stored at newest ([Checkpoint.NewestAt]):
// checkpoint+1, or at or below checkpoint on a log brought back from an older copy.
//
// BY THE BROKER'S INSTANT: a restored log gives a sequence out twice and an instant
// once. Without one (zero) the checkpoint is followed as it is.
//
// THE END IS READ FIRST. A leader the cluster has just replaced still answers from its
// copy, and its "nothing newer" under a newer end would skip what lies between. So that
// answer counts only where the record at the end is older too, or the log holds nothing
// up to its end; anything else is [ErrStartUnproven].
func StartAfter(ctx context.Context, log CheckpointLog, checkpoint uint64, newest time.Time) (uint64, error) {
	next := checkpoint + 1
	if checkpoint == 0 || newest.IsZero() {
		return next, nil
	}
	first, last, err := log.Bounds(ctx)
	if err != nil {
		return 0, fmt.Errorf("statelog: read the log's ends to place a checkpoint on it: %w", err)
	}
	after := pastInstant(newest)
	seq, answered, ok, err := log.Since(ctx, after)
	switch {
	case err != nil:
		return 0, fmt.Errorf("statelog: read the log's first record since %s: %w",
			after.UTC().Format(time.RFC3339Nano), err)
	case ok && (seq > checkpoint || !answered.Before(after)):
		return min(next, seq), nil
	case last < first || last == 0:
		return min(next, last+1), nil
	}
	_, _, storedAt, held, err := log.At(ctx, last)
	switch {
	case err != nil:
		return 0, fmt.Errorf("statelog: read the log's last record, at %d: %w", last, err)
	case !held:
		return 0, fmt.Errorf("statelog: %w: nothing is stored since %s, and the leader does not hold "+
			"the record at the log's end, %d", ErrStartUnproven, after.UTC().Format(time.RFC3339Nano), last)
	case !storedAt.Before(after):
		return 0, fmt.Errorf("statelog: %w: the leader holds nothing since %s, and the record at the "+
			"log's end, %d, was stored at %s", ErrStartUnproven, after.UTC().Format(time.RFC3339Nano),
			last, storedAt.UTC().Format(time.RFC3339Nano))
	}
	return min(next, last+1), nil
}
