package statelog

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
)

// BadKind is why nobody who reads the log in order gets past a record by waiting.
type BadKind string

const (
	// BadForged is a record whose signature fails under a key this node holds ([StopForged]).
	BadForged BadKind = "forged"

	// BadUnreadable is one whose envelope says too little to keep it back by ([StopUnreadable]).
	BadUnreadable BadKind = "unreadable"

	// BadUnknownKey is a gate signed under a key this node doesn't hold ([StopUnknownKey]).
	BadUnknownKey BadKind = "unknown_key"

	// BadMissing is a record the log lost, which no node that counts has applied either.
	BadMissing BadKind = "missing"

	// BadRowMissing is a record that builds on a row these rows don't hold ([RowMissingError]).
	BadRowMissing BadKind = "row_missing"
)

// BadRecord is the record an applier stands at for good: every try meets it again.
type BadRecord struct {
	Kind BadKind

	// At is where it is, and Through the last of a run that is missing, At's own sequence for any other. NOT ALWAYS THE
	// ONE AFTER THE CHECKPOINT: good records fetched with one that doesn't apply are rolled back with it.
	At      Position
	Through uint64

	// Row is what a [BadRowMissing] one builds on.
	Row Subject

	// By is the peers that applied a [BadMissing] one: a snapshot of any of them gets this node past it, unless it is gone for good.
	By []string
}

// without is whether nothing gets this node past b once node is evicted, whose snapshot nobody takes then.
func (b BadRecord) without(node string) bool {
	return b.Kind != "" && !slices.ContainsFunc(b.By, func(peer string) bool { return peer != node })
}

// said is the record in a sentence about the node that stands at it.
func (b BadRecord) said() string {
	switch b.Kind {
	case BadForged:
		return fmt.Sprintf("the record at %s is not signed by this fleet", b.At)
	case BadUnreadable:
		return fmt.Sprintf("the record at %s can't be read by any build", b.At)
	case BadUnknownKey:
		return fmt.Sprintf("the record at %s evicts or readmits a node and is signed under a key this node does not hold", b.At)
	case BadMissing:
		if b.Through > b.At.Seq {
			return fmt.Sprintf("the log lost the records from %s through %d", b.At, b.Through)
		}
		return fmt.Sprintf("the log lost the record at %s", b.At)
	case BadRowMissing:
		return fmt.Sprintf("the record at %s builds on %s, which this node has no row of", b.At, b.Row)
	}
	return fmt.Sprintf("this node can't apply the record at %s", b.At)
}

// KeepAtBadRecord is what somebody does about a log no command gets past yet: nothing that loses what is left.
// THE TRIM WAITS FOR A NODE THAT COUNTS, so the one that stands there keeps the record on the log. IT NAMES NO COMMAND: the
// dashboard shows it word for word.
const KeepAtBadRecord = "Nothing gets this log past such a record yet, so keep what there is. Don't evict this node, since the " +
	"trim waits for it. Don't delete the log or restore another copy over it, which loses everything written after the record. " +
	"And copy each data node's databases with their `-wal` files while that node is stopped"

// remedy is what ends the stop at b, as far as anything does.
func (b BadRecord) remedy() string {
	switch b.Kind {
	case BadUnknownKey:
		return "Put the key that the record names back into `secrets.keys` of this node and restart it, and it reads on. Where that key is " +
			"lost for good: " + KeepAtBadRecord
	case BadMissing:
		return "Check whether the broker still holds the record: if it does, restart this node, which reads on. Where it doesn't: " +
			KeepAtBadRecord
	case BadRowMissing:
		return rowMissingWays
	}
	return KeepAtBadRecord
}

// rowMissingWays is what ends [StopRowMissing]. NOTHING ON THIS NODE TELLS the two causes apart, a row nobody ever had and
// one this database lost: both are a read that finds nothing. Another node's rows do, once they are past the record.
const rowMissingWays = "Look first how far another data node has read this log. Where that one is past the record, this " +
	"node's own database lost the row: " + ReplacesFile + ". Where none is, perhaps nobody ever had it: " + KeepAtBadRecord

// RowMissingError is a record an applier failed on while a row it builds on ([Builder]) was missing: its own error, and what
// the rows lacked as it ran. Any other failure may be the disk, or pass.
type RowMissingError struct {
	At  Position
	Row Subject
	Err error
}

func (e *RowMissingError) Error() string { return e.Err.Error() }
func (e *RowMissingError) Unwrap() error { return e.Err }

// overMissingRow is failed, the error rec was not applied for, as a [RowMissingError] where a row it builds on is missing.
// ASKED IN THE TRANSACTION THAT FAILED, since the records before it in there may have made the row.
func (r *Runner) overMissingRow(ctx context.Context, tx *sql.Tx, rec Record, failed error) error {
	builder, builds := r.applier.(Builder)
	if !builds {
		return failed
	}
	row, missing, err := missingRow(ctx, tx, builder, rec)
	if err != nil || !missing {
		return failed // the rows can't say, and the failure is the one to tell
	}
	return &RowMissingError{At: rec.Position, Row: row, Err: failed}
}

// missingRow is the first row that rec builds on and the rows in tx don't hold, false where they hold all.
func missingRow(ctx context.Context, tx *sql.Tx, builder Builder, rec Record) (Subject, bool, error) {
	needs, err := builder.BuildsOn(rec)
	if err != nil {
		return Subject{}, false, fmt.Errorf("statelog: read what the record at %s builds on: %w", rec.Position, err)
	}
	for _, row := range needs {
		held, err := builder.HoldsRow(ctx, tx, row)
		if err != nil {
			return Subject{}, false, fmt.Errorf("statelog: read whether %s is held, for the record at %s: %w", row,
				rec.Position, err)
		}
		if !held {
			return row, true, nil
		}
	}
	return Subject{}, false, nil
}

// LogGap is the records a log lost right after this node's checkpoint. By is the peers that applied them, whose snapshot
// brings them. The zero value is no gap.
type LogGap struct {
	From, Through uint64
	By            []string
}

// ObserveGap tells the runner what the log holds after its checkpoint, as the heartbeat reads it: a log too quiet to fill
// the reorder buffer stops no applier that waits for a record it lost.
func (r *Runner) ObserveGap(gap LogGap) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.gap = gap
}

// StandsAt is the record this applier stands at for good, false for one that waiting, a snapshot or a verdict on the log
// itself gets it past. A record a peer's snapshot brings is named beside that false: the gate that evicts just that peer makes
// it one for good. THE ONE PLACE THAT SAYS SO: a node gate ([Publisher.leftBehind]), a reanchor ([ReanchorInputs.StandsAt])
// and the alarm's words go by it.
func (r *Runner) StandsAt() (BadRecord, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.lost != nil || r.unplaced != nil ||
		findingOf(r.foreign, r.passed, r.diverged, r.lostRead, r.ahead) != foundNothing {
		return BadRecord{}, false
	}
	if lacks := r.rowless; r.stopped == nil && lacks != nil {
		return BadRecord{Kind: BadRowMissing, At: lacks.At, Through: lacks.At.Seq, Row: lacks.Row}, true
	}
	kind := badKindOf(stopCauseOf(r.stopped))
	gap := r.gap
	found := gap.From > 0 && gap.From == r.cursor.Seq+1
	if !found {
		gap = LogGap{} // read before the rows went on
	}
	switch {
	case kind == "" && r.stopped != nil:
		return BadRecord{}, false
	case kind == BadMissing || kind == "":
		if !found && kind == "" {
			return BadRecord{}, false
		}
		at := r.cursor
		at.Stream, at.Seq = r.spec.Name, at.Seq+1
		return BadRecord{Kind: BadMissing, At: at, Through: max(at.Seq, gap.Through), By: gap.By}, len(gap.By) == 0
	}
	at := stoppedAt(r.stopped)
	return BadRecord{Kind: kind, At: at, Through: at.Seq}, true
}

// badKindOf is the kind of record a stop is at, "" for a stop that isn't at one.
func badKindOf(cause StopCause) BadKind {
	switch cause {
	case StopForged:
		return BadForged
	case StopUnreadable:
		return BadUnreadable
	case StopUnknownKey:
		return BadUnknownKey
	case StopHole:
		return BadMissing
	}
	return ""
}
