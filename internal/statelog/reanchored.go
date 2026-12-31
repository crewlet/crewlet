package statelog

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"slices"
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

	// missed is [ReanchoredRows.Missed].
	missed missedRecords

	// evicted is who stood evicted at its generation record, which rows that read the log again
	// take as they consume that record ([Followed]); nil where these stood there themselves.
	evicted []EvictionRow

	// until is the sequence from which it judges nothing any more ([reanchorRows.bounded]), 0 for none.
	until uint64

	// lacking is, on the newest row, what all of them lack once older ones count again ([reanchorRows.standOn]).
	lacking missedRecords

	// ended is what each later reanchor said of where it ends, and end where it does, 0 for nowhere: by the newest
	// that these rows stand after, or on the log at hand ([reanchorRows.standOn]). unsettled is that no other row
	// tells that there: what it leaves out is for the operator to hear of ([Behind]).
	ended     rowEnds
	end       uint64
	unsettled bool
}

// ends is whether r says nothing of the record at seq any more.
func (r reanchorRow) ends(seq uint64) bool { return r.until > 0 && seq >= r.until }

// abandoned is whether r gave up generation gen, whose record is at seq.
func (r reanchorRow) abandoned(gen uint32, seq uint64) bool {
	return gen > r.from && gen < r.opened && !r.ends(seq)
}

// lacks is whether the rows r re-anchored went on without the record at seq of the log they were on.
func (r reanchorRow) lacks(seq uint64) bool {
	return r.lacked > 0 && seq >= r.lacked && seq < r.openerSeq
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
// follows on a log that was cut again further down is newer than every record it judged. Not one that is over
// ([reanchorRows.standOn]).
func (rows reanchorRows) bounded() reanchorRows {
	until := uint64(0)
	for i, r := range rows {
		rows[i].until = until
		if r.staleAfter > 0 && r.end == 0 && (until == 0 || r.openerSeq < until) {
			until = r.openerSeq
		}
	}
	return rows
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
		if r.abandoned(gen, seq) {
			return ReasonAbandoned, true
		}
	}
	if nodeGate {
		return "", false
	}
	for _, r := range rows {
		if r.overtakes(gen, seq) {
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
		if r.opened < cp.Opener.Generation && r.openerSeq > cp.At.Seq && r.until == 0 && r.end == 0 {
			out = append(out, r.openerOf())
		}
	}
	return out, nil
}

// LostWith is which of earlier, cp's [EarlierOpeners], a log that ends at last lost along
// with cp's own, the newest first. A copy that kept one kept all before it.
func LostWith(ctx context.Context, log CheckpointLog, cp Checkpoint, earlier []Opener, last uint64,
	trim TrimWord) ([]Opener, error) {

	for i, opener := range earlier {
		if pastEnd(opener.Seq, last) {
			continue
		}
		cp.Opener = opener
		if _, another, err := CheckpointDiverged(ctx, log, cp, trim); err != nil || !another {
			return earlier[:i], err
		}
	}
	return earlier, nil
}

// readReanchors reads the reanchors the rows on stream stand after.
func readReanchors(ctx context.Context, tx *sql.Tx, stream string) (reanchorRows, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT generation, from_generation, stale_after, opener_seq, opener_stored_at, taken_over,
		       held, lacked_from, missed, evicted, ended
		FROM statelog_reanchored WHERE stream = ? ORDER BY generation DESC`, stream)
	if err != nil {
		return nil, fmt.Errorf("statelog: read %s's reanchors: %w", stream, err)
	}
	defer func() { _ = rows.Close() }()
	var out reanchorRows
	for rows.Next() {
		var opened, from, staleAfter, openerSeq, openerAt, lacked int64
		var takenOver, held, missed, evicted, ended string
		if err := rows.Scan(&opened, &from, &staleAfter, &openerSeq, &openerAt, &takenOver, &held, &lacked,
			&missed, &evicted, &ended); err != nil {
			return nil, fmt.Errorf("statelog: read %s's reanchors: %w", stream, err)
		}
		row := reanchorRow{opened: uint32(opened), from: uint32(from), staleAfter: uint64(staleAfter),
			openerSeq: uint64(openerSeq), openerAt: decodeInstant(openerAt), lacked: uint64(lacked)}
		for _, column := range []struct {
			text string
			into any
		}{{takenOver, &row.takenOver}, {held, &row.held}, {missed, &row.missed}, {evicted, &row.evicted}, {ended, &row.ended}} {
			if err := json.Unmarshal([]byte(column.text), column.into); err != nil {
				return nil, fmt.Errorf("statelog: decode what %s's reanchor into generation %d says of its rows: %w",
					stream, opened, err)
			}
		}
		row.end = row.ended.as(math.MaxUint32)
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("statelog: read %s's reanchors: %w", stream, err)
	}
	return out.bounded(), nil
}

// Opening is a generation of a log and the one that it was opened over. LEFT is that this log lost its record. It still tells which
// generations it skipped, since nothing after it stood in one of those. That this log's generation of its number is the same it doesn't.
type Opening struct {
	Generation, From uint32
	Left             bool
}

// Openings is the generations that whoever stands in generation gen of the log has behind it, for db's rows at generation at
// ([ReadmissionBound.Openings]). THE ROWS SAY IT, never which records the log holds: a trim takes those. Past the rows the
// record that opened gen does, which lists every reanchor it stands after. One that is over ([reanchorRow.end]) is another
// history's, unless the ones after it were opened over it. Nothing further back than what they say is known.
func Openings(ctx context.Context, db ReadEstate, d Domain, spec StreamSpec, enc GenerationEncoder, log GenerationLog,
	at, gen uint32) ([]Opening, error) {

	var rows reanchorRows
	if gen == at {
		if err := db.Read(ctx, func(tx *sql.Tx) (err error) {
			rows, err = readReanchors(ctx, tx, spec.Name)
			return err
		}); err != nil {
			return nil, err
		}
	} else {
		rec, err := generationAt(ctx, d, spec, enc, log, gen)
		if err != nil {
			return nil, err
		}
		if rec.payload != nil {
			decided, err := enc.GenerationDecided(rec.payload)
			if err != nil {
				return nil, fmt.Errorf("statelog: decode what %s's generation %d was opened over: %w", spec.Name, gen, err)
			}
			for _, said := range decided.Rows {
				rows = append(rows, said.row())
			}
		}
	}
	return rows.openings(gen), nil
}

// openings is [Openings] of rows, for whoever stands in gen.
func (rows reanchorRows) openings(gen uint32) []Opening {
	out, over := []Opening{{Generation: gen, From: gen}}, gen
	for _, r := range slices.SortedStableFunc(slices.Values(rows), func(a, b reanchorRow) int { return cmp.Compare(b.opened, a.opened) }) {
		if r.end > 0 && r.opened != over {
			continue
		}
		out = append(out, Opening{Generation: r.opened, From: r.from, Left: r.end > 0})
		over = r.from
	}
	return out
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
	columns := make([]string, 0, 5)
	for _, value := range []any{unread, r.held, append(missedRecords{}, r.missed...), r.evicted, append(rowEnds{}, r.ended...)} {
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
			 held, lacked_from, missed, evicted, ended)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, t.stream, int64(r.opened), int64(r.from), int64(r.staleAfter),
		int64(r.openerSeq), encodeInstant(r.openerAt), columns[0], columns[1], int64(r.lacked),
		columns[2], columns[3], columns[4]); err != nil {
		return fmt.Errorf("statelog: write the reanchor of %s into generation %d: %w", t.stream, r.opened, err)
	}
	return nil
}
