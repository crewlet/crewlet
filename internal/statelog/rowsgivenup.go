package statelog

import (
	"context"
	"fmt"

	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/words"
)

// RowsGivenUp is what gave a node's rows up as they are, so that it takes a snapshot which may lack their last records and asks no donor
// for them. The zero value is that nobody did, and those records keep the node out until a donor shows them.
type RowsGivenUp struct {
	// Evicted is that an eviction of the node gave them up, and Since that one is in force which doesn't cover
	// them ([Standings.EvictedForGood]).
	Evicted, Since bool

	// By is who re-anchored the log over rows that lack them ([DecidedBy]).
	By []string
}

// Made is whether anybody gave them up.
func (d RowsGivenUp) Made() bool { return d.Evicted || len(d.By) > 0 }

// said is when that was, after "as was decided".
func (d RowsGivenUp) said() string {
	if d.Evicted {
		return "when this node was evicted"
	}
	return fmt.Sprintf("when %s re-anchored", words.And(d.By))
}

// evictedAlready is [evictedAlready] of a node that is evicted and whose rows that didn't give up, "" of any other.
func (d RowsGivenUp) evictedAlready() string {
	if !d.Since || d.Made() {
		return ""
	}
	return evictedAlready
}

// WhoGaveUp is who gave up the rows of node at cp, whose newest consumed record is newest. THE ONE ANSWER for the join, which goes by
// it, and for the reanchor, which says what the join will do: where each had its own, the verb called records safe that the join
// replaced. gone is [Standings.Gone] as the join asks it: A REANCHOR BY ONE THAT THIS NODE GOES ON WITHOUT decides nothing, since
// its generation is abandoned, but that of one evicted while it ran still does.
func WhoGaveUp(ctx context.Context, d Domain, spec StreamSpec, enc GenerationEncoder, db store.ReplicatedReader, log StandingLog,
	node string, cp Checkpoint, newest ConsumedRecord, gone func(ctx context.Context, node string) (bool, error)) (RowsGivenUp, error) {

	standings, err := NewStandings(ctx, d, spec, log, db)
	if err != nil {
		return RowsGivenUp{}, err
	}
	gave, stands, err := standings.EvictedForGood(ctx, node, Position{Stream: spec.Name, Generation: newest.Generation, Seq: newest.Seq}, newest)
	if err != nil || gave {
		return RowsGivenUp{Evicted: gave}, err
	}
	writers, err := DecidedBy(ctx, d, spec, enc, log, node, cp, newest)
	if err != nil {
		return RowsGivenUp{}, err
	}
	var by []string
	for _, writer := range writers {
		out, goneErr := gone(ctx, writer)
		if goneErr != nil {
			return RowsGivenUp{}, goneErr
		}
		if !out {
			by = append(by, writer)
		}
	}
	return RowsGivenUp{By: by, Since: stands}, nil
}

// EvictedForGood is whether an eviction of node is in force, and whether it gave up node's own rows as far as last, a place of theirs.
// newest is the newest record they hold, last itself but where a log lost records from inside.
//
// ONLY WHAT IT HELD BY THEN. An evicted node reads on for as long as it runs, and whoever evicted it agreed to lose none of that. So
// one that these rows read goes by their order: a record above it came later. One they didn't read goes by where it says that node
// stood ([Standings.stoodPast]), and by the broker's instants only where it says nothing of that.
//
// NOR ONE THESE ROWS HOLD THE READMISSION OF: a restore can take the readmission off the
// log and leave the eviction, and what was written since is what the restore lost.
func (s *Standings) EvictedForGood(ctx context.Context, node string, last Position, newest ConsumedRecord) (gave, stands bool, err error) {
	if s.gated && s.gates.evicting(node) {
		return true, true, nil // the eviction that is asked about comes after everything
	}
	word, onLog, err := s.word(ctx, node)
	if err != nil || onLog && !word.evicts || s.rows == nil {
		return word.evicts && err == nil, word.evicts && err == nil, err
	}
	rows, err := s.rows(ctx)
	if err != nil {
		return false, false, err
	}
	for _, row := range rows {
		if row.NodeID != node {
			continue
		}
		// The row keeps microseconds, so the same eviction is a little older there.
		same := onLog && SameRecord(word.at, row.At)
		if row.Back && onLog && (word.at.Before(row.At) || same) {
			return false, false, nil
		}
		if !onLog || same || word.at.Before(row.At) { // the last of these is one that a restore took off the log
			return !row.Back && int64(row.From) >= last.Packed(), !row.Back, nil
		}
	}
	return onLog && s.stoodPast(word, newest), onLog, nil
}

// stoodPast is whether word, an eviction these rows never read, was written once its node held newest, the newest record of its rows.
//
// BY THE PLACE IT NAMES, since that and newest are both places in the node's own log, whichever log the eviction is on. An earlier one,
// or one in another log, isn't past it though the eviction may be: the register is a heartbeat behind, and one eviction too many is
// better than a record given up unasked. Rows that a reanchor of their own moved on stand past all they held before it.
//
// ONE THAT A REANCHOR BROUGHT ALONG isn't either: a generation record says who was evicted and when, and not where that node stood.
// ONE OF ITS OWN THAT NAMES NO PLACE goes by the broker's instants: a node without a row, or whose last word was all that could be
// read ([PeerStands.SaidAt]). Left open is a clock that ran ahead there, which makes an old eviction pass for a later one.
func (s *Standings) stoodPast(word standingRecord, newest ConsumedRecord) bool {
	at := word.names
	if at == nil && (word.carried || word.listed) {
		return false
	}
	if at == nil || at.StreamCreatedAt.IsZero() || !at.SaidAt.IsZero() {
		return !newest.StoredAt.After(word.at)
	}
	switch {
	case !SameRecord(at.StreamCreatedAt, s.cp.KeyedTo):
		return false
	case at.Generation != newest.Generation:
		return at.Generation == s.cp.At.Generation && at.Generation > newest.Generation
	case at.Seq == newest.Seq:
		return SameRecord(at.StoredAt, newest.StoredAt)
	}
	return at.Seq > newest.Seq
}
