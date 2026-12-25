package statelog

import (
	"context"
	"database/sql"
	"encoding/json"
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

	// takenOver names the gate and generation records at or below the checkpoint it placed
	// that the rows never consumed, and know what became of by it ([Standings.settled]).
	takenOver []takenGate
}

// takenGate names one record a reanchor took unread, StoredAt as [encodeInstant] has it.
type takenGate struct {
	Seq      uint64 `json:"seq"`
	StoredAt int64  `json:"stored_at"`
}

// reanchorRows are one log's, the newest first.
type reanchorRows []reanchorRow

// voids is whether a reanchor made a record of generation gen at seq void, and which rule
// did. EVERY ROW IS ASKED: a reanchor that left the checkpoint where it was has the same
// records still to come as the one before it.
//
// A NODE GATE ([Domain.NodeGate]) IS NEVER OVERTAKEN: that rule is for what was decided from
// rows the restored log lost, and a gate is decided from none. The node a peer re-anchored
// past evicts that peer in its own, lower generation, and [Standings] counts it. An
// abandoned generation still takes its gates along: the operator gave that history up.
func (rows reanchorRows) voids(gen uint32, seq uint64, nodeGate bool) (Reason, bool) {
	for _, r := range rows {
		if gen > r.from && gen < r.opened {
			return ReasonAbandoned, true
		}
	}
	if nodeGate {
		return "", false
	}
	for _, r := range rows {
		if r.staleAfter > 0 && seq > r.staleAfter && gen < r.opened {
			return ReasonOvertaken, true
		}
	}
	return "", false
}

// tookOver is whether a reanchor took the record at seq, stored at the instant, unread.
func (rows reanchorRows) tookOver(seq uint64, at time.Time) bool {
	for _, r := range rows {
		for _, gate := range r.takenOver {
			if gate.Seq == seq && SameRecord(decodeInstant(gate.StoredAt), at) {
				return true
			}
		}
	}
	return false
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
	return Opener{Generation: r.opened, Seq: r.openerSeq, StoredAt: r.openerAt, From: r.from, Restored: r.staleAfter > 0}
}

// EarlierOpeners is the generation records these rows have still to read of the reanchors
// before the one that placed cp, the newest first: each left the checkpoint where it was.
func EarlierOpeners(ctx context.Context, db ReadEstate, cp Checkpoint) ([]Opener, error) {
	var rows reanchorRows
	if err := db.Read(ctx, func(tx *sql.Tx) (err error) {
		rows, err = readReanchors(ctx, tx, cp.At.Stream)
		return err
	}); err != nil {
		return nil, err
	}
	var out []Opener
	for _, r := range rows {
		if r.opened < cp.Opener.Generation && r.openerSeq > cp.At.Seq {
			out = append(out, r.openerOf())
		}
	}
	return out, nil
}

// LostWith is which of earlier, cp's [EarlierOpeners], a log that ends at last lost along
// with cp's own, the newest first. A copy that kept one kept all before it.
func LostWith(ctx context.Context, log CheckpointLog, cp Checkpoint, earlier []Opener, last uint64,
	removed RemovedOf) ([]Opener, error) {

	for i, opener := range earlier {
		if pastEnd(opener.Seq, last) {
			continue
		}
		cp.Opener = opener
		if _, another, err := CheckpointDiverged(ctx, log, cp, removed); err != nil || !another {
			return earlier[:i], err
		}
	}
	return earlier, nil
}

// readReanchors reads the reanchors the rows on stream stand after.
func readReanchors(ctx context.Context, tx *sql.Tx, stream string) (reanchorRows, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT generation, from_generation, stale_after, opener_seq, opener_stored_at, taken_over
		FROM statelog_reanchored WHERE stream = ? ORDER BY generation DESC`, stream)
	if err != nil {
		return nil, fmt.Errorf("statelog: read %s's reanchors: %w", stream, err)
	}
	defer func() { _ = rows.Close() }()
	var out reanchorRows
	for rows.Next() {
		var opened, from, staleAfter, openerSeq, openerAt int64
		var takenOver string
		if err := rows.Scan(&opened, &from, &staleAfter, &openerSeq, &openerAt, &takenOver); err != nil {
			return nil, fmt.Errorf("statelog: read %s's reanchors: %w", stream, err)
		}
		row := reanchorRow{opened: uint32(opened), from: uint32(from), staleAfter: uint64(staleAfter),
			openerSeq: uint64(openerSeq), openerAt: decodeInstant(openerAt)}
		if err := json.Unmarshal([]byte(takenOver), &row.takenOver); err != nil {
			return nil, fmt.Errorf("statelog: decode the gates %s's reanchor into generation %d took over: %w",
				stream, opened, err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("statelog: read %s's reanchors: %w", stream, err)
	}
	return out, nil
}

// writeReanchor adds r to the reanchors into a generation up to keeps, in the transaction
// that places its checkpoint, and removes the ones after ([ReanchorPlan.keeps]).
func (t tables) writeReanchor(ctx context.Context, tx *sql.Tx, r reanchorRow, keeps uint32) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM statelog_reanchored WHERE stream = ? AND generation > ?`,
		t.stream, int64(keeps)); err != nil {
		return fmt.Errorf("statelog: drop the reanchors %s's generation %d replaces: %w", t.stream, r.opened, err)
	}
	unread := []takenGate{}
	for _, gate := range r.takenOver {
		read, err := t.consumedRecord(ctx, tx, r.opened, gate.Seq, decodeInstant(gate.StoredAt))
		if err != nil {
			return err
		}
		if !read {
			unread = append(unread, gate)
		}
	}
	takenOver, err := json.Marshal(unread)
	if err != nil {
		return fmt.Errorf("statelog: encode the gates %s's reanchor into generation %d takes over: %w", t.stream,
			r.opened, err)
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO statelog_reanchored
			(stream, generation, from_generation, stale_after, opener_seq, opener_stored_at, taken_over)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, t.stream, int64(r.opened), int64(r.from), int64(r.staleAfter),
		int64(r.openerSeq), encodeInstant(r.openerAt), string(takenOver)); err != nil {
		return fmt.Errorf("statelog: write the reanchor of %s into generation %d: %w", t.stream, r.opened, err)
	}
	return nil
}
