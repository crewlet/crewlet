package statelog

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"maps"
	"slices"
	"time"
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

// lostTo is whether a record of generation gen, on the log created at live, was decided from rows that a reanchor
// went on without.
//
// BELOW THE GENERATION THAT ONE OPENED ONLY: whoever wrote in it, or in one after it, had the rows the
// reanchor kept.
func (rows reanchorRows) lostTo(gen uint32, live time.Time) bool {
	for i, r := range rows {
		if gen < r.opened && r.wentWithout(rows[i+1:], live) {
			return true
		}
	}
	return false
}

// openedAfter is the first generation these rows stand after that was opened once gen was, 0 for none. ONE THAT IS OVER
// COUNTS: each generation record names it ([saysRows]), so every node says the same.
func (rows reanchorRows) openedAfter(gen uint32) (opened uint32) {
	for _, r := range rows { // the newest first
		if r.opened > gen {
			opened = r.opened
		}
	}
	return opened
}

// wentWithout is whether the rows r re-anchored went on without records that others were told are applied:
// those a restored log had and they didn't, those a trim had taken, or what the rows of the generation
// they went on over had read. OLDER is the reanchors before r, the newest first. Rows that had read none of
// the newest one's generation are a database that was replaced, or an evicted node's ([Followed]): so are rows of
// another log than the one created at live, whose generation of that number is another one.
func (r reanchorRow) wentWithout(older reanchorRows, live time.Time) bool {
	return r.lacked > 0 && r.lacked < r.openerSeq || len(r.missed) > 0 ||
		len(older) > 0 && (r.held.Generation < older[0].opened || !SameRecord(r.held.StreamCreatedAt, live))
}

// LeftOut is the records that were left out because they build on what a reanchor gave up ([ReasonRowLost]), of
// those written before one generation was opened and since the one before it was.
//
// BY WHEN THEY WERE WRITTEN, never by the reanchor that lost what they build on. Rows that ran through know
// which one that was, and rows that read the log again don't: the newest generation record says what all of
// them lack together ([ReanchoredRows.Missed]). Which generations were opened, both know.
type LeftOut struct {
	// Generation is the one that was opened next.
	Generation uint32 `json:"generation"`

	// Count is how many, and Newest the last of them.
	Count  uint64     `json:"count"`
	Newest TailRecord `json:"newest"`
}

// add counts more, of which newest is the last.
func (l *LeftOut) add(count uint64, newest TailRecord) {
	l.Count += count
	if newest.Seq > l.Newest.Seq {
		l.Newest = newest
	}
}

// lacks is whether rec builds on a row that these rows went on without, false too where nothing was given up.
func (r *Runner) lacks(ctx context.Context, tx *sql.Tx, rec Record) (bool, error) {
	builder, builds := r.applier.(Builder)
	if !builds || !r.reanchors.lostTo(rec.Gen, r.StreamCreatedAt()) {
		return false, nil
	}
	needs, err := builder.BuildsOn(rec)
	if err != nil {
		return false, fmt.Errorf("statelog: read what the record at %s builds on: %w", rec.Position, err)
	}
	for _, row := range needs {
		held, err := builder.HoldsRow(ctx, tx, row)
		if err != nil {
			return false, fmt.Errorf("statelog: read whether %s is held, for the record at %s: %w", row,
				rec.Position, err)
		}
		if !held {
			return true, nil
		}
	}
	return false, nil
}

// noteLeftOut is [tables.nameLeftOut] in this process's memory, once its transaction committed.
func (r *Runner) noteLeftOut(rec Record) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.leftOut == nil {
		r.leftOut = map[uint32]LeftOut{}
	}
	left := r.leftOut[rec.Gen]
	left.add(1, TailRecord{Seq: rec.Position.Seq, Kind: rec.Kind, Subject: rec.Subject.String(), Writer: rec.Writer,
		OpID: rec.OpID, StoredAt: AppliedInstant(rec.StoredAt)})
	r.leftOut[rec.Gen] = left
}

// MayLeaveOut is whether a record of generation gen is left out where what it builds on was given up ([Voids]).
func (r *Runner) MayLeaveOut(gen uint32) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.reanchors.lostTo(gen, r.created) && r.LeavesOut()
}

// LeavesOut is whether this log's applier can say what a record builds on ([Builder]), so that one is left
// out where that was given up.
func (r *Runner) LeavesOut() bool {
	_, builds := r.applier.(Builder)
	return builds
}

// LeftOut is what these rows left out so far, by the generation that was opened next, the newest first.
func (r *Runner) LeftOut() []LeftOut {
	r.mu.Lock()
	defer r.mu.Unlock()
	next := map[uint32]LeftOut{}
	for gen, left := range r.leftOut {
		opened := r.reanchors.openedAfter(gen)
		sum := next[opened]
		sum.Generation = opened
		sum.add(left.Count, left.Newest)
		next[opened] = sum
	}
	return slices.SortedFunc(maps.Values(next), func(a, b LeftOut) int { return cmp.Compare(b.Generation, a.Generation) })
}
