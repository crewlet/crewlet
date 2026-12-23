package statelog

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// reanchorRow is one reanchor these rows stand after, a row of `statelog_reanchored`: what
// it made VOID, in two rules, and the record that opened its generation.
type reanchorRow struct {
	// opened is the generation it opened and from the one its rows stood at before
	// ([ReanchorPlan.From]): it ABANDONED those strictly between.
	opened, from uint32

	// staleAfter is, for a RESTORED one, the sequence of its generation record, past
	// which it overtook every record of a generation below opened
	// ([ReanchorPlan.StaleAfter]); zero for any other.
	staleAfter uint64

	// openerSeq and openerAt name the generation record it appended, zero on a log that
	// keeps none ([Opener]).
	openerSeq uint64
	openerAt  time.Time
}

// reanchorRows are one log's, the newest first.
type reanchorRows []reanchorRow

// voids is whether a reanchor made a record of generation gen at seq void, and which rule
// did. EVERY ROW IS ASKED: a reanchor that left the checkpoint where it was has the same
// records still to come as the one before it.
func (rows reanchorRows) voids(gen uint32, seq uint64) (Reason, bool) {
	for _, r := range rows {
		if gen > r.from && gen < r.opened {
			return ReasonAbandoned, true
		}
	}
	for _, r := range rows {
		if r.staleAfter > 0 && seq > r.staleAfter && gen < r.opened {
			return ReasonOvertaken, true
		}
	}
	return "", false
}

// opener is the newest reanchor's [Opener] for rows at checkpoint seq: zero once they
// consumed that record, since it then stands at or below the checkpoint like any other.
func (rows reanchorRows) opener(seq uint64) Opener {
	if len(rows) == 0 || rows[0].openerSeq <= seq {
		return Opener{}
	}
	return rows[0].openerOf()
}

// openerOf is the row's generation record, whether or not the rows consumed it.
func (r reanchorRow) openerOf() Opener {
	return Opener{Seq: r.openerSeq, StoredAt: r.openerAt, From: r.from, Restored: r.staleAfter > 0}
}

// readReanchors reads the reanchors the rows on stream stand after.
func readReanchors(ctx context.Context, tx *sql.Tx, stream string) (reanchorRows, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT generation, from_generation, stale_after, opener_seq, opener_stored_at
		FROM statelog_reanchored WHERE stream = ? ORDER BY generation DESC`, stream)
	if err != nil {
		return nil, fmt.Errorf("statelog: read %s's reanchors: %w", stream, err)
	}
	defer func() { _ = rows.Close() }()
	var out reanchorRows
	for rows.Next() {
		var opened, from, staleAfter, openerSeq, openerAt int64
		if err := rows.Scan(&opened, &from, &staleAfter, &openerSeq, &openerAt); err != nil {
			return nil, fmt.Errorf("statelog: read %s's reanchors: %w", stream, err)
		}
		out = append(out, reanchorRow{opened: uint32(opened), from: uint32(from), staleAfter: uint64(staleAfter),
			openerSeq: uint64(openerSeq), openerAt: decodeInstant(openerAt)})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("statelog: read %s's reanchors: %w", stream, err)
	}
	return out, nil
}

// writeReanchor puts r in place of the reanchors before it, in the transaction that places
// its checkpoint.
func (t tables) writeReanchor(ctx context.Context, tx *sql.Tx, r reanchorRow) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM statelog_reanchored WHERE stream = ?`, t.stream); err != nil {
		return fmt.Errorf("statelog: drop the reanchors %s's generation %d replaces: %w", t.stream, r.opened, err)
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO statelog_reanchored
			(stream, generation, from_generation, stale_after, opener_seq, opener_stored_at)
		VALUES (?, ?, ?, ?, ?, ?)`, t.stream, int64(r.opened), int64(r.from), int64(r.staleAfter),
		int64(r.openerSeq), encodeInstant(r.openerAt)); err != nil {
		return fmt.Errorf("statelog: write the reanchor of %s into generation %d: %w", t.stream, r.opened, err)
	}
	return nil
}
