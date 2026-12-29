package statelog

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
)

// WHICH RECORDS THESE ROWS LEFT OUT ([ReasonRowLost]), one by one: `statelog_left_out`, by the generation each was
// written in. ROWS AND NO COUNT, so two nodes at one record of one generation say the same, however theirs got there.
//
// One goes in with the checkpoint that passes its record, and out as [tables.placeCursor] puts one where the log
// doesn't hold it, or below it: a restored log's ([ReanchorRestored], [ReanchorRepeated]), one that rows put back go
// on from ([Followed]), or a copy's ([placeCopy]). A log built again drops all ([ReanchorRecreated], [Followed.Anew]).
// The other cases drop none, since that log still holds what the rows read ([ReanchorPassed], [ReanchorLost],
// [ReanchorAbandoned], [ReanchorServed]). A SNAPSHOT BRINGS ITS OWN, with the checkpoint they belong to.

// nameLeftOut names rec as left out, in the transaction whose checkpoint passes it.
func (t tables) nameLeftOut(ctx context.Context, tx *sql.Tx, rec Record) error {
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO statelog_left_out (stream, seq, generation, kind, subject, writer, op_id, stored_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (stream, seq) DO UPDATE SET generation = excluded.generation, kind = excluded.kind,
			subject = excluded.subject, writer = excluded.writer, op_id = excluded.op_id,
			stored_at = excluded.stored_at`, t.stream, int64(rec.Position.Seq), int64(rec.Gen), rec.Kind,
		rec.Subject.String(), rec.Writer, rec.OpID, encodeInstant(rec.StoredAt)); err != nil {
		return fmt.Errorf("statelog: name the record at %s as left out: %w", rec.Position, err)
	}
	return nil
}

// dropLeftOut removes the ones from sequence from on.
func (t tables) dropLeftOut(ctx context.Context, tx *sql.Tx, from uint64) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM statelog_left_out WHERE stream = ? AND seq >= ?`, t.stream,
		int64(min(from, math.MaxInt64))); err != nil {
		return fmt.Errorf("statelog: drop what %s left out from sequence %d on: %w", t.stream, from, err)
	}
	return nil
}

// readLeftOut is how many there are of each generation, and the newest.
func (t tables) readLeftOut(ctx context.Context, tx *sql.Tx) (map[uint32]LeftOut, error) {
	out := map[uint32]LeftOut{}
	rows, err := tx.QueryContext(ctx, `SELECT seq, generation, kind, subject, writer, op_id, stored_at
		FROM statelog_left_out WHERE stream = ? ORDER BY seq`, t.stream)
	if err != nil {
		return nil, fmt.Errorf("statelog: read what %s left out: %w", t.stream, err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var newest TailRecord
		var seq, gen, storedAt int64
		if err := rows.Scan(&seq, &gen, &newest.Kind, &newest.Subject, &newest.Writer, &newest.OpID, &storedAt); err != nil {
			return nil, fmt.Errorf("statelog: read what %s left out: %w", t.stream, err)
		}
		newest.Seq, newest.StoredAt = uint64(seq), decodeInstant(storedAt)
		left := out[uint32(gen)]
		left.add(1, newest)
		out[uint32(gen)] = left
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("statelog: read what %s left out: %w", t.stream, err)
	}
	return out, nil
}

// leftOutPast is the first sequence from which rows about to go on after cursor drop what they left out: past cursor
// they read it again, and the log of in no longer holds the rest. PARTED is where they parted from that log as far as
// a reanchor says it, 0 for nothing said: the records themselves say it only while the log holds them.
//
// FROM THE NEWEST DOWN TO THE FIRST THE LOG HOLDS, since a copy is a prefix of their history.
func (d ReanchorDeps) leftOutPast(ctx context.Context, t tables, in ReanchorInputs, cursor, parted uint64) (uint64, error) {
	from := min(cursor, in.LastSeq) + 1
	if parted > 0 {
		from = min(from, parted)
	}
	for {
		var seq, storedAt int64
		err := d.DB.Read(ctx, func(tx *sql.Tx) error {
			return tx.QueryRowContext(ctx, `SELECT seq, stored_at FROM statelog_left_out
				WHERE stream = ? AND seq < ? ORDER BY seq DESC LIMIT 1`, t.stream, int64(from)).Scan(&seq, &storedAt)
		})
		switch {
		case errors.Is(err, sql.ErrNoRows):
			return from, nil
		case err != nil:
			return 0, fmt.Errorf("statelog: read what %s left out below %d: %w", t.stream, from, err)
		}
		_, _, held, ok, err := d.Stream.At(ctx, uint64(seq))
		if err != nil {
			return 0, fmt.Errorf("statelog: read whether %s holds the record at %d that was left out: %w", t.stream, seq, err)
		}
		if !ok || SameRecord(held, decodeInstant(storedAt)) {
			return from, nil // or a trim took it, so nothing says it was another
		}
		from = uint64(seq)
	}
}

// parted is the first record that a restored log lost of what rows at generation gen may have read, by the reanchors
// after it, 0 for none: where each of those went on without one, and is not over ([RowEnd]).
func (rows reanchorRows) parted(gen uint32) (seq uint64) {
	for _, r := range rows {
		if r.opened > gen && r.lacked > 0 && r.end == 0 && (seq == 0 || r.lacked < seq) {
			seq = r.lacked
		}
	}
	return seq
}
