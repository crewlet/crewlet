package statelog

import (
	"context"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
)

// StoodIn is how far db's rows have read its log, zero for nowhere. IN A GENERATION ONCE THEY CONSUMED THE
// RECORD THAT OPENED IT: one they only saw opened, or were passed by, isn't theirs.
func StoodIn(ctx context.Context, db ReadEstate, stream string) (coord.StoodIn, error) {
	cp, reanchors, held, err := reanchoredCheckpoint(ctx, db, stream)
	if err != nil || !held || cp.At.Seq == 0 {
		return coord.StoodIn{}, err
	}
	if cp.At.Generation > 0 && !slices.ContainsFunc(reanchors, func(r reanchorRow) bool {
		return r.opened == cp.At.Generation && r.openerSeq > 0 && r.openerSeq <= cp.At.Seq
	}) {
		return coord.StoodIn{}, nil
	}
	return coord.StoodIn{StreamCreatedAt: cp.KeyedTo, Generation: cp.At.Generation, Seq: cp.At.Seq, StoredAt: cp.StoredAt}, nil
}

// StoodSince is what a node's row says of where it stood once its rows say now, was what the row before said and
// live the creation instant of the log. ONLY FORWARD: a database replaced by an older copy says less than was,
// which is all that is left of what it had read. An earlier log's gives way only to a generation of a later one:
// a node that came up there with an empty database never decided to go on without what it had read.
func StoodSince(was, now coord.StoodIn, live time.Time) coord.StoodIn {
	switch {
	case now.Seq == 0:
		return was
	case was.Seq == 0:
		return now
	case SameRecord(was.StreamCreatedAt, now.StreamCreatedAt):
		// BY WHEN IT WAS STORED in one generation: a restore gives its sequences, and its number, out again.
		if now.Generation > was.Generation || now.Generation == was.Generation && !was.StoredAt.After(now.StoredAt) {
			return now
		}
	case now.Generation > 0 && (SameRecord(now.StreamCreatedAt, live) ||
		!SameRecord(was.StreamCreatedAt, live) && now.StreamCreatedAt.After(was.StreamCreatedAt)):
		return now
	}
	return was
}
