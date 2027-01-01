package iamdomain

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/statelog"
)

// Judge decides whether a write may be made at all, on the rows it is decided
// from: nil admits it, and its error is the write's answer.
type Judge func(ctx context.Context, rows *Reader) error

// Judged is this writer with every record asked of may FIRST, inside the
// snapshot the record is formed in and again on each fresh one, so no record is
// decided on rows that no longer let its author make it. rows is the node's own
// reader, which may is handed over that snapshot, AND IT HOLDS ALL THAT THE LOG DID as
// the write was asked for ([statelog.Request.WholeLog]): an end of its author's that
// these rows lack would be missed otherwise.
//
// For a write whose caller was admitted on other rows than these: at another
// node's door, or at this one's before their request had come in whole. A record
// the ledger already holds is answered without one: it was judged when it was made.
func (w *Writer) Judged(rows *Reader, may Judge) *Writer {
	next := *w
	next.judge = func(ctx context.Context, tx *sql.Tx) error {
		in, err := rows.in(ctx, tx)
		if err != nil {
			return err
		}
		return may(ctx, in)
	}
	return &next
}

// in is this reader over one snapshot already open, its position that
// snapshot's own.
func (r *Reader) in(ctx context.Context, tx *sql.Tx) (*Reader, error) {
	prefix, err := statelog.PrefixIn(ctx, tx, Domain{})
	if err != nil {
		return nil, fmt.Errorf("iamdomain: read how much of the log a snapshot holds: %w", err)
	}
	_, keyedTo := r.reachedOn()
	at := func() statelog.Position { return prefix.Settled }
	return &Reader{db: r.db, tx: tx, lag: r.lag, unread: r.unread, reached: at,
		reachedOn: func() (statelog.Position, time.Time) { return at(), keyedTo }}, nil
}

// Suspend moves a person to [iam.StageSuspended], which ends all they hold, and
// answers the revocation epoch it moved them to.
func (w *Writer) Suspend(ctx context.Context, person, opID, reason string) (Ended, error) {
	return w.setStage(ctx, person, iam.StageSuspended, opID, reason)
}
