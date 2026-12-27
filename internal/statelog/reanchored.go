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

	// held and lacked are [ReanchoredRows.Held] and [ReanchoredRows.Lacked].
	held   HeldRecord
	lacked uint64

	// evicted is who stood evicted at its generation record, which rows that read the log again
	// take as they consume that record ([Followed]); nil where these stood there themselves.
	evicted []EvictionRow

	// until is the sequence from which it judges nothing any more ([reanchorRows.bounded]), 0 for none.
	until uint64
}

// ends is whether r says nothing of the record at seq any more.
func (r reanchorRow) ends(seq uint64) bool { return r.until > 0 && seq >= r.until }

// lacks is whether the rows r re-anchored went on without the record at seq for good.
func (r reanchorRow) lacks(seq uint64) bool {
	return r.lacked > 0 && seq >= r.lacked && seq < r.openerSeq && !r.ends(seq)
}

// takenGate names one record a reanchor took unread, StoredAt as [encodeInstant] has it.
type takenGate struct {
	Seq      uint64 `json:"seq"`
	StoredAt int64  `json:"stored_at"`
}

// reanchorRows are one log's, the newest first.
type reanchorRows []reanchorRow

// bounded is rows with where each stops judging ([reanchorRow.until]): the LOWEST record of a restored
// reanchor after it, never only the next one's. Each put the checkpoint past all it had to judge, and what
// follows on a log that was cut again further down is newer than every record it judged.
func (rows reanchorRows) bounded() reanchorRows {
	until := uint64(0)
	for i, r := range rows {
		rows[i].until = until
		if r.staleAfter > 0 && (until == 0 || r.openerSeq < until) {
			until = r.openerSeq
		}
	}
	return rows
}

// wentWithout is what rows never read of a log that has lost it since: sure is what a restored log's reanchor of theirs
// says that they lacked, and maybe what they may have, nil for none.
type wentWithout struct{ sure, maybe *GoneRecords }

func (w wentWithout) all() *GoneRecords { return w.sure.with(w.maybe) }

// without is what rows through these at generation at went on without, of the log created at live that begins at first,
// where rows that had read up to held may have read it. EACH REANCHOR WENT ON FROM WHERE ITS ROWS HAD READ, so a trim
// that had taken what comes next by then left it out, and no row says so. Nothing where held's rows went through the
// same reanchor, or read what a restore took and theirs did too, since they lack the same.
func (rows reanchorRows) without(at uint32, held HeldRecord, live time.Time, first uint64) (out wentWithout) {
	for _, r := range rows {
		if r.opened > at {
			continue // another copy went through it
		}
		if held.Generation >= r.opened {
			break
		}
		same, read := SameRecord(r.held.StreamCreatedAt, live), r.held.Seq
		if !same {
			read = 0
		}
		last := min(held.Seq, max(first, 1)-1, max(r.openerSeq, 1)-1)
		if r.lacked > 0 {
			// OR BOTH READ THE TAIL THAT THE RESTORE TOOK, and lacked the same: what landed instead of it was
			// stored after all of it, and below r's own record.
			lacked := &GoneRecords{From: r.lacked, To: last}
			switch {
			case !held.StoredAt.After(r.held.StoredAt) || held.Seq >= r.openerSeq:
			case held.Seq > r.held.Seq:
				out.maybe = out.maybe.with(lacked) // further along that tail, or on what landed since
			default:
				out.sure = out.sure.with(lacked)
			}
			last = min(last, r.lacked-1)
		}
		out.maybe = out.maybe.with(&GoneRecords{From: read + 1, To: last})
		if !same || r.held.nothing() {
			break
		}
		at = r.held.Generation
	}
	return out
}

// voids is whether a reanchor made a record of generation gen at seq void, and which rule
// did. EVERY ROW IS ASKED: a reanchor that left the checkpoint where it was has the same
// records still to come as the one before it.
//
// A RECORD ITS ROWS NEVER TOOK is overtaken too: every node took those rows, so one that reads
// the log again from below them ([Followed]) drops it as they did.
//
// A NODE GATE ([Domain.NodeGate]) IS NEVER OVERTAKEN: that rule is for what was decided from
// rows the restored log lost, and a gate is decided from none. The node a peer re-anchored
// past evicts that peer in its own, lower generation, and [Standings] counts it. An
// abandoned generation still takes its gates along: the operator gave that history up.
func (rows reanchorRows) voids(gen uint32, seq uint64, nodeGate bool) (Reason, bool) {
	for _, r := range rows {
		if gen > r.from && gen < r.opened && !r.ends(seq) {
			return ReasonAbandoned, true
		}
	}
	if nodeGate {
		return "", false
	}
	for _, r := range rows {
		if r.staleAfter > 0 && seq > r.staleAfter && gen < r.opened && !r.ends(seq) || r.lacks(seq) {
			return ReasonOvertaken, true
		}
	}
	return "", false
}

// evictedAt is who stood evicted at the record at seq, stored at the instant, where rows that read
// the log again take that from the reanchor it is of ([Followed]), and false for any other record.
func (rows reanchorRows) evictedAt(seq uint64, at time.Time) (evicted []EvictionRow, again bool) {
	for _, r := range rows {
		if r.openerSeq == seq && r.evicted != nil && SameRecord(r.openerAt, at) {
			return r.evicted, true
		}
	}
	return nil, false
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
		if r.opened < cp.Opener.Generation && r.openerSeq > cp.At.Seq && r.until == 0 {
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
		SELECT generation, from_generation, stale_after, opener_seq, opener_stored_at, taken_over,
		       held, lacked_from, evicted
		FROM statelog_reanchored WHERE stream = ? ORDER BY generation DESC`, stream)
	if err != nil {
		return nil, fmt.Errorf("statelog: read %s's reanchors: %w", stream, err)
	}
	defer func() { _ = rows.Close() }()
	var out reanchorRows
	for rows.Next() {
		var opened, from, staleAfter, openerSeq, openerAt, lacked int64
		var takenOver, held, evicted string
		if err := rows.Scan(&opened, &from, &staleAfter, &openerSeq, &openerAt, &takenOver, &held, &lacked,
			&evicted); err != nil {
			return nil, fmt.Errorf("statelog: read %s's reanchors: %w", stream, err)
		}
		row := reanchorRow{opened: uint32(opened), from: uint32(from), staleAfter: uint64(staleAfter),
			openerSeq: uint64(openerSeq), openerAt: decodeInstant(openerAt), lacked: uint64(lacked)}
		for _, column := range []struct {
			text string
			into any
		}{{takenOver, &row.takenOver}, {held, &row.held}, {evicted, &row.evicted}} {
			if err := json.Unmarshal([]byte(column.text), column.into); err != nil {
				return nil, fmt.Errorf("statelog: decode what %s's reanchor into generation %d says of its rows: %w",
					stream, opened, err)
			}
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("statelog: read %s's reanchors: %w", stream, err)
	}
	return out.bounded(), nil
}

// writeReanchor adds r to the reanchors into a generation up to keeps, in the transaction
// that places its checkpoint, and removes the ones after ([ReanchorPlan.keeps]).
//
// THEY STAY for as long as the rows hold that history, though a restored one puts the
// checkpoint past all they judged ([reanchorRow.until]): its record says each of them
// ([ReanchoredRows]), for a node that has to read the log again.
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
	columns := make([]string, 0, 3)
	for _, value := range []any{unread, r.held, r.evicted} {
		text, err := json.Marshal(value)
		if err != nil {
			return fmt.Errorf("statelog: encode what %s's reanchor into generation %d says of its rows: %w", t.stream,
				r.opened, err)
		}
		columns = append(columns, string(text))
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO statelog_reanchored
			(stream, generation, from_generation, stale_after, opener_seq, opener_stored_at, taken_over,
			 held, lacked_from, evicted)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, t.stream, int64(r.opened), int64(r.from), int64(r.staleAfter),
		int64(r.openerSeq), encodeInstant(r.openerAt), columns[0], columns[1], int64(r.lacked),
		columns[2]); err != nil {
		return fmt.Errorf("statelog: write the reanchor of %s into generation %d: %w", t.stream, r.opened, err)
	}
	return nil
}
