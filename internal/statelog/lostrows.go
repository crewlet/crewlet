package statelog

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/words"
)

// LostRows is what this node's rows hold of one log that the log itself does not:
// the records of a tail a broker restored from an older copy came back without, of a
// stream that was deleted and built again, or gone from between two the log holds.
//
// OF THE FIRST TWO NOTHING SAYS WHETHER ANOTHER NODE HOLDS THEM, so only an operator can
// give them up: a reanchor of the log anywhere is that decision. Of the last a peer's
// position does, at one generation, since an applier steps over no gap.
type LostRows struct {
	// Stream is the log, and To the last record the rows hold.
	Stream string
	To     uint64

	// From is the first record the log lost, zero where that is unknown: another
	// history was written over them, the whole stream is another one, or they are too
	// many to name.
	From uint64

	// Count is how many are lost where the log still holds others between From and To,
	// zero where all of them are.
	Count uint64

	// SinceEvicted is that this node is evicted, and that nothing shows its eviction to cover the newest of them ([Standings.EvictedForGood]).
	SinceEvicted bool

	// Untold is that nothing says how far the rows go, which leaves the rest zero: they may hold
	// records that the log lost, and nobody can tell.
	Untold bool
}

// String names the records as an operator reads them.
func (l LostRows) String() string {
	if l.Untold {
		return "records of " + l.Stream + ", nobody can tell up to which"
	}
	switch l.From {
	case 0:
		return fmt.Sprintf("records of %s up to %d", l.Stream, l.To)
	case l.To:
		return fmt.Sprintf("record %d of %s", l.To, l.Stream)
	}
	if l.Count > 0 && l.Count <= l.To-l.From {
		return fmt.Sprintf("%d records of %s from %d to %d", l.Count, l.Stream, l.From, l.To)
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

// UnreadSaid is what follows [LostRowsSaid] where the logs streams could not be asked, so
// that a list somebody decides by never reads as whole when it is not; empty for none.
func UnreadSaid(streams []string) string {
	if len(streams) == 0 {
		return ""
	}
	said := make([]words.Said, len(streams))
	for i, stream := range streams {
		said[i] = words.Said(stream)
	}
	return ". Whether this node's rows also hold records that " + words.And(said) + " lost couldn't be read yet"
}

// evictedAlready is WHAT ENDS IT for a node whose eviction doesn't cover all it holds, after the words that say so: told to evict it,
// somebody who sees that it is would do nothing.
const evictedAlready = ". This node is evicted already, but nothing shows that this covers all it has read. To give that up, evict it once more"

// afterReadingOn follows every text that sends an evicted node to a snapshot and is said elsewhere, where nobody can tell what it has read
// since: it takes none over that by itself, and only its own alarm says so.
const afterReadingOn = "If it takes none, since it had read on after its eviction, its alarm `log_stopped` says so: evict it once more then"

// unlessKept follows an answer that has this node take a peer's snapshot without going into what its own rows hold: the join keeps out
// one that would give up what nobody decided about, an evicted node's too where it had read on.
const unlessKept = "Where this node's rows hold what that snapshot lacks, and nobody gave that up, it takes none until you decide, and its " +
	"alarm `log_stopped` says so"

// BesidesSaid is what follows [LostRowsSaid] of kept: [UnreadSaid] of unread, and [evictedAlready] of a node that is.
func BesidesSaid(kept []LostRows, unread []string) string {
	said := UnreadSaid(unread)
	if slices.ContainsFunc(kept, func(l LostRows) bool { return l.SinceEvicted }) {
		said += evictedAlready
	}
	return said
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
	ends LogEnds, cp Checkpoint, trim TrimWord) (*LostRows, error) {

	// ONE HELD, THE OTHER GONE: rows below the record that opened their generation keep
	// what its reanchor kept, though the log holds the one at their checkpoint.
	opener := cp.Opener.Seq > cp.At.Seq
	cp = cp.Judged()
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
	if found && recorded.about(cp) {
		return lost, nil
	}
	if pastEnd(cp.At.Seq, ends.Last) {
		if !opener {
			lost.From = ends.Last + 1
		}
		return lost, nil
	}
	check, _, err := compareRecord(ctx, log, cp, ends, trim)
	if err != nil || check != checkpointDiverged {
		return nil, err
	}
	return lost, nil
}
