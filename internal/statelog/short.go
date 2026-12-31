package statelog

import (
	"context"
	"fmt"
	"slices"
	"time"
)

// shortRows is what a log that keeps one record a subject lost right after these rows
// ([Removed.GoneBelow]), while the loop holds the records past it.
//
// THE LOOP HAS TO SEE IT ITSELF. A gap is ordinary on such a log, so nothing else stops
// it, and a checkpoint past the gap shows nothing of it: the rows would lack those
// records for good. Held, the checkpoint stays where the heartbeat and the join find the
// same and fetch a peer's snapshot, and a restart meanwhile lands in the same place.
type shortRows struct {
	// after is the last sequence held without a gap, and through the last one gone.
	after, through uint64

	// from and to are the instants the gone records were written between.
	from, to time.Time

	// since is when the loop began to hold.
	since time.Time

	// none is the asks in a row that found no peer with a snapshot to give
	// ([Runner.SnapshotAsked]).
	none failures
}

// over reports that no snapshot is to be waited for any longer at now: no peer had one
// ask after ask, or those that said one was coming have sent none for [SnapshotAwaited].
func (s shortRows) over(now time.Time) bool {
	return s.none.lasting(now) || now.Sub(s.since) > SnapshotAwaited
}

// firstGap is the last sequence run carries on from cp without a gap, the instant of the
// record there, and the first record past the gap; false where there is none.
func firstGap(cp Checkpoint, run []Record) (after uint64, at time.Time, next Record, gap bool) {
	after, at = cp.At.Seq, cp.StoredAt
	// Redelivered records ride a run in the order they came.
	for _, rec := range slices.SortedFunc(slices.Values(run), func(a, b Record) int {
		switch {
		case a.Position.Seq < b.Position.Seq:
			return -1
		case a.Position.Seq > b.Position.Seq:
			return 1
		}
		return 0
	}) {
		switch {
		case rec.Position.Seq <= after:
		case rec.Position.Seq == after+1:
			after, at = rec.Position.Seq, rec.StoredAt
		default:
			return after, at, rec, true
		}
	}
	return after, at, Record{}, false
}

// holdsShort reports whether run waits for a snapshot, because the log lost records
// between these rows and it that only a peer's holds. Asked of every run with a gap,
// before anything of it is applied; one without costs nothing.
func (r *Runner) holdsShort(ctx context.Context, run []Record) (bool, error) {
	if r.trim.Exact || r.trim.Of == nil {
		return false, nil
	}
	r.mu.Lock()
	cp, givenUp := r.checkpointLocked(), r.givenUp
	r.mu.Unlock()
	after, at, next, gap := firstGap(cp, run)
	if !gap {
		return false, nil
	}
	first, last, err := r.log.Bounds(ctx)
	if err != nil {
		return false, fmt.Errorf("statelog: read %s's ends to tell what the gap after %d is: %w",
			r.spec.Name, after, err)
	}
	if Replayable(after, first) {
		return false, nil
	}
	// AFTER THE ENDS: the trim writes its row before it removes ([RemovedOf]).
	gone, err := r.trim.Of(ctx, cp.KeyedTo, last)
	if err != nil {
		return false, fmt.Errorf("statelog: read what the trim removed of %s to tell what the gap after "+
			"%d is: %w", r.spec.Name, after, err)
	}
	now := r.now()
	below := gone.GoneBelow(first, at, cp.KeyedTo, r.spec.MaxAge, now)
	if Replayable(after, below) || below <= givenUp {
		return false, nil
	}
	r.mu.Lock()
	news := r.short == nil || r.short.after != after || r.short.through != below-1
	if news {
		held := shortRows{since: now}
		if r.short != nil {
			// The same wait, over more: the trim went on meanwhile.
			held.since, held.none = r.short.since, r.short.none
		}
		held.after, held.through, held.from, held.to = after, below-1, at, next.StoredAt
		r.short = &held
	}
	short := *r.short
	over := short.over(now)
	if over {
		r.short, r.givenUp = nil, below
	}
	r.mu.Unlock()
	args := []any{"domain", r.domain.Name(), "stream", r.spec.Name, "from", short.after + 1,
		"through", short.through, "written_after", short.from, "written_before", short.to}
	switch {
	case over:
		lost := "what they said is missing here for good"
		if !gone.told() {
			lost = "what they said may be missing here, since nothing says any more whether a trim " +
				"removed them or newer records only replaced them"
		}
		r.logger.WarnContext(ctx, "statelog_records_given_up", append(args,
			"waited", now.Sub(short.since).Round(time.Second),
			"detail", "the log no longer holds these records and no peer gave this node a snapshot that "+
				"does, so its rows go on without them: "+lost)...)
	case news:
		r.logger.WarnContext(ctx, "statelog_records_awaited", append(args,
			"detail", "the log no longer holds these records and this node never applied them, so it "+
				"applies nothing past them and adopts a peer's snapshot; where no peer has one it goes "+
				"on without them and says so")...)
	}
	return !over, nil
}

// shortAsked takes what an ask for a snapshot came to where the loop holds for one: none
// is an ask no peer had one to give for, and any other answer starts that count again.
func (r *Runner) shortAsked(none bool) {
	at := r.now()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.short == nil {
		return
	}
	next := *r.short
	if next.none = (failures{}); none {
		next.none = r.short.none.another(at)
	}
	r.short = &next
}
