package statelog

import (
	"context"
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/words"
)

// LostRows is what this node's rows hold of one log that the log itself does not:
// the records of a tail a broker restored from an older copy came back without, or
// of a stream that was deleted and built again.
//
// NOTHING SAYS WHETHER ANOTHER NODE HOLDS THEM, so only an operator can give them
// up: a reanchor of the log anywhere is that decision.
type LostRows struct {
	// Stream is the log, and To the last record the rows hold.
	Stream string
	To     uint64

	// From is the first record the log lost, zero where that is unknown: another
	// history was written over them, the whole stream is another one, or the reanchor
	// that passed these rows names no position ([RowsPast]).
	From uint64
}

// RowsPast is what rows at `at` hold past weighed, the furthest position the reanchor
// that passed them knew of. A reanchor that knew of none says nothing about where its
// peers' records end, so the first one in question is unknown and not the log's first.
func RowsPast(at Position, weighed uint64) *LostRows {
	rows := &LostRows{Stream: at.Stream, To: at.Seq}
	if weighed > 0 {
		rows.From = weighed + 1
	}
	return rows
}

// String names the records as an operator reads them.
func (l LostRows) String() string {
	switch l.From {
	case 0:
		return fmt.Sprintf("records of %s up to %d", l.Stream, l.To)
	case l.To:
		return fmt.Sprintf("record %d of %s", l.To, l.Stream)
	}
	return fmt.Sprintf("records %d to %d of %s", l.From, l.To, l.Stream)
}

// LostRowsSaid names several logs' records in one phrase.
func LostRowsSaid(lost []LostRows) string {
	said := make([]words.Said, len(lost))
	for i, l := range lost {
		said[i] = words.Said(l.String())
	}
	return words.And(said)
}

// RowsTheLogLost is what the rows at checkpoint cp hold of its log that the log,
// whose stream was created at created, does not; nil where it holds them all, or
// where nothing can be compared ([CheckpointDiverged]).
//
// THE RECORDED DIVERGENCE FIRST: the log can lose the record that showed it
// ([Runner.recallDiverged]). For a caller with no runner: a boot's join runs
// before any is built.
//
// A tail of read barriers alone counts too. It wrote no row, but nothing left on
// the node tells it from one that did.
// The ends are the caller's reading: a boot waits for this on every log.
func RowsTheLogLost(ctx context.Context, log CheckpointLog, node NodeEstate, created time.Time,
	ends LogEnds, cp Checkpoint) (*LostRows, error) {

	lost := &LostRows{Stream: cp.At.Stream, To: cp.At.Seq}
	if cp.At.Seq == 0 {
		return nil, nil
	}
	if IdentityOf(cp.KeyedTo, created, true) == StreamRecreated {
		return lost, nil
	}
	recorded, found, err := readDiverged(ctx, node, cp.At.Stream)
	if err != nil {
		return nil, err
	}
	if found && recorded.about(cp.At, cp.StoredAt) {
		return lost, nil
	}
	if pastEnd(cp.At.Seq, ends.Last) {
		lost.From = ends.Last + 1
		return lost, nil
	}
	check, _, err := compareRecord(ctx, log, cp, ends, nil)
	if err != nil || check != checkpointDiverged {
		return nil, err
	}
	return lost, nil
}
