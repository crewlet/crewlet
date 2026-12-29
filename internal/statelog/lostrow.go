package statelog

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
)

// Builder is an [Applier] whose records build on rows that other records created.
//
// ASKED ONLY OF A RECORD THAT WAS DECIDED FROM ROWS A REANCHOR GAVE UP ([reanchorRows.lostTo]). Under a
// strict replay what a record builds on lies below it, so everywhere else a missing row is the applier's
// own mistake, which it has to say itself: a rule that covered it would hide the mistake.
type Builder interface {
	// BuildsOn is each row that rec needs and another record made, none for one that needs none. A record
	// is left out WHOLE where one of them is missing.
	//
	// NOTHING FOR A RECORD THAT TAKES AWAY OR FORBIDS (an erase, a purge), which has to hold for what is
	// missing too, nor for a row whose absence the applier has an answer to, since it goes missing any day.
	BuildsOn(rec Record) ([]Subject, error)

	// Makes is each such row that rec makes.
	Makes(rec Record) ([]Subject, error)

	// HoldsRow is whether the rows in tx hold row. It reads only, and every node that stands in the
	// generation has to answer the same.
	HoldsRow(ctx context.Context, tx *sql.Tx, row Subject) (bool, error)
}

// lostTo is whether a record of generation gen was decided from rows that a reanchor went on without, and
// the generation the newest such reanchor opened.
//
// BELOW THAT GENERATION ONLY: whoever wrote in it, or in one after it, had the rows the reanchor kept.
func (rows reanchorRows) lostTo(gen uint32) (opened uint32, lost bool) {
	for i, r := range rows {
		if gen < r.opened && r.wentWithout(rows[i+1:]) {
			return r.opened, true
		}
	}
	return 0, false
}

// wentWithout is whether the rows r re-anchored went on without records that others were told are applied:
// those a restored log had and they didn't, those a trim had taken, or what the rows of the generation
// they went on over had read. OLDER is the reanchors before r, the newest first. Rows that had read none of
// the newest one's generation are a database that was replaced, or an evicted node's ([Followed]).
func (r reanchorRow) wentWithout(older reanchorRows) bool {
	return r.lacked > 0 && r.lacked < r.openerSeq || len(r.missed) > 0 ||
		len(older) > 0 && r.held.Generation < older[0].opened
}

// LeftOut is the records that were left out because they build on what a reanchor gave up ([ReasonRowLost]).
type LeftOut struct {
	// Generation is the one that reanchor opened.
	Generation uint32 `json:"generation,omitempty"`

	// Count is how many, and Newest the last of them.
	Count  uint64     `json:"count,omitempty"`
	Newest TailRecord `json:"newest,omitzero"`
}

// add counts rec.
func (l *LeftOut) add(rec Record) {
	l.Count++
	l.Newest = TailRecord{Seq: rec.Position.Seq, Kind: rec.Kind, Subject: rec.Subject.String(), Writer: rec.Writer,
		OpID: rec.OpID, StoredAt: rec.StoredAt}
}

// lacks is whether rec builds on a row that these rows went on without, and the generation the reanchor that
// gave it up opened. False too where nothing was given up.
func (r *Runner) lacks(ctx context.Context, tx *sql.Tx, rec Record) (opened uint32, lacks bool, err error) {
	builder, builds := r.applier.(Builder)
	if !builds {
		return 0, false, nil
	}
	opened, lost := r.reanchors.lostTo(rec.Gen)
	if !lost {
		return 0, false, nil
	}
	needs, err := builder.BuildsOn(rec)
	if err != nil {
		return 0, false, fmt.Errorf("statelog: read what the record at %s builds on: %w", rec.Position, err)
	}
	for _, row := range needs {
		held, err := builder.HoldsRow(ctx, tx, row)
		if err != nil {
			return 0, false, fmt.Errorf("statelog: read whether %s is held, for the record at %s: %w", row,
				rec.Position, err)
		}
		if !held {
			return opened, true, nil
		}
	}
	return 0, false, nil
}

// countLeftOut adds rec to what the reanchor into generation opened left out, in the transaction that leaves
// it out: a count of its own would miss one, or count one twice, wherever a node stops between the two.
func (t tables) countLeftOut(ctx context.Context, tx *sql.Tx, opened uint32, rec Record) error {
	var text string
	if err := tx.QueryRowContext(ctx, `SELECT left_out FROM statelog_reanchored WHERE stream = ? AND generation = ?`,
		t.stream, int64(opened)).Scan(&text); err != nil {
		return fmt.Errorf("statelog: read what %s's reanchor into generation %d left out: %w", t.stream, opened, err)
	}
	var out LeftOut
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		return fmt.Errorf("statelog: decode what %s's reanchor into generation %d left out: %w", t.stream, opened, err)
	}
	out.add(rec)
	encoded, err := json.Marshal(out)
	if err != nil {
		return fmt.Errorf("statelog: encode what %s's reanchor into generation %d left out: %w", t.stream, opened, err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE statelog_reanchored SET left_out = ? WHERE stream = ? AND generation = ?`,
		string(encoded), t.stream, int64(opened)); err != nil {
		return fmt.Errorf("statelog: count what %s's reanchor into generation %d left out: %w", t.stream, opened, err)
	}
	return nil
}

// noteLeftOut is [tables.countLeftOut] in this process's memory, once its transaction committed.
func (r *Runner) noteLeftOut(rec Record) {
	r.mu.Lock()
	defer r.mu.Unlock()
	opened, _ := r.reanchors.lostTo(rec.Gen)
	// A COPY: whoever asks about a record reads the rows it took, without this lock ([Runner.Voided]).
	r.reanchors = slices.Clone(r.reanchors)
	for i := range r.reanchors {
		if r.reanchors[i].opened == opened {
			r.reanchors[i].leftOut.add(rec)
		}
	}
}

// MayLeaveOut is whether a record of generation gen is left out where what it builds on was given up ([Voids]).
func (r *Runner) MayLeaveOut(gen uint32) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, lost := r.reanchors.lostTo(gen)
	return lost && r.LeavesOut()
}

// LeavesOut is whether this log's applier can say what a record builds on ([Builder]), so that one is left
// out where that was given up.
func (r *Runner) LeavesOut() bool {
	_, builds := r.applier.(Builder)
	return builds
}

// LeftOut is what each reanchor these rows stand after left out so far, the newest first, without those that
// left out nothing.
func (r *Runner) LeftOut() (out []LeftOut) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, row := range r.reanchors {
		if row.leftOut.Count > 0 {
			left := row.leftOut
			left.Generation = row.opened
			out = append(out, left)
		}
	}
	return out
}
