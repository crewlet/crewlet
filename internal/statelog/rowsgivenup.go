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
	// Evicted is that an eviction of the node is in force ([Standings.EvictedForGood]).
	Evicted bool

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
	if out, evictedErr := standings.EvictedForGood(ctx, node); out || evictedErr != nil {
		return RowsGivenUp{Evicted: out}, evictedErr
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
	return RowsGivenUp{By: by}, nil
}

// EvictedForGood is whether an eviction of node is in force, which gives its own rows up.
//
// NOT ONE THESE ROWS HOLD THE READMISSION OF: a restore can take the readmission off the
// log and leave the eviction, and what was written since is what the restore lost.
func (s *Standings) EvictedForGood(ctx context.Context, node string) (bool, error) {
	evicted, onLog, err := s.Evicted(ctx, node)
	if err != nil || onLog && !evicted || s.rows == nil {
		return evicted && err == nil, err
	}
	rows, err := s.rows(ctx)
	if err != nil {
		return false, err
	}
	at, err := s.EvictedAt(ctx, node)
	if err != nil {
		return false, err
	}
	for _, row := range rows {
		if row.NodeID != node {
			continue
		}
		// The row keeps microseconds, so the same eviction is a little older there.
		if row.Back && !at.IsZero() && (at.Before(row.At) || SameRecord(at, row.At)) {
			return false, nil
		}
		if !onLog {
			return !row.Back && !s.unplaced, nil
		}
	}
	return evicted, nil
}
