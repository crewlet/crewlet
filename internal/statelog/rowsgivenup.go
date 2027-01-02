package statelog

import (
	"context"
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/words"
)

// RowsGivenUp is what gave a node's rows up as they are, so that it takes a snapshot which may lack their last records and asks no donor
// for them. The zero value is that nobody did, and those records keep the node out until a donor shows them.
type RowsGivenUp struct {
	// Evicted is that an eviction of the node gave them up, and Since that one is in force which isn't shown to cover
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
// stood, or by the broker's instants, and one that was brought along by neither ([Standings.stoodPast]).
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
		// Some logs' rows keep milliseconds, so the same eviction can be a little older there.
		same := onLog && sameEviction(word.at, row.At)
		// WHATEVER THE INSTANTS: a broker put back elsewhere can stamp it earlier than what its node had read by then.
		before := word.at.Before(row.At) && !s.namesPast(word, row)
		if !onLog && s.unplaced {
			return false, false, nil // nothing says that it is of this log
		}
		if !onLog || same || before { // the last of these is one that a restore took off the log
			return !row.Back && int64(row.From) >= last.Packed(), !row.Back, nil
		}
	}
	return onLog && s.stoodPast(word, newest), onLog, nil
}

// EvictedPast is [Standings.EvictedForGood] of rows that can't say how far they go ([RowsPlace.Unread]). latest is the latest instant of
// a record that anything names as read by node, zero where nothing does, which every eviction came after. named is that of the newest
// record the rows themselves name, and where that is the eviction they read nothing since.
//
// BY THE INSTANTS, AND NEVER BY THE PLACE IT NAMES: that is the node's own last word, which can be a heartbeat behind what its rows
// name. They read nothing on, so each later eviction would name the same place again, and none would ever give them up.
func (s *Standings) EvictedPast(ctx context.Context, node string, named, latest time.Time) (gave, stands bool, err error) {
	if _, stands, err = s.EvictedForGood(ctx, node, Position{}, ConsumedRecord{}); err != nil || !stands {
		return false, false, err
	}
	if s.gated && s.gates.evicting(node) {
		return true, true, nil // it comes after everything
	}
	at, err := s.EvictedAt(ctx, node)
	if err != nil {
		return false, false, err
	}
	var rows []EvictionRow
	if s.rows != nil {
		if rows, err = s.rows(ctx); err != nil {
			return false, false, err
		}
	}
	for _, row := range rows {
		if row.NodeID == node && !row.Back && row.At.After(at) {
			at = row.At // the log lost that one, or a trim took it
		}
	}
	// TO THE MICROSECOND, also where the row keeps less and the log lost the eviction: another record can share its millisecond.
	return SameRecord(at, named) && !latest.After(named) || EvictedAfterAll(at, latest), true, nil
}

// UnplacedRoom is how much later an eviction is than the latest record that anything names as read by a node whose rows can't say how
// far they go, to have come after all it read. EVERY NAME MAY BE TOO LOW: a node that crashes read on since its last word, for the beat
// it waits and up to two that the next one asks before it says where it stands. It says so in its own database behind its row, and only
// [EvictionRoom], which is there for a clock that went back, covers that write too. One within the room asks, and another one ends it.
// ONE MEASURE FOR READABLE ROWS TOO, where the eviction names an earlier place than theirs ([Standings.stoodPast]).
//
// WHAT STAYS SILENT is a record that nothing names any more, read after the last word: where the eviction came later than the room
// after the last that is named, as after a long pause or beats that left the old place standing, a log or the register not answering;
// or where the eviction is itself the last one the rows name. Asking there too would have every evicted node with a damaged row ask.
const UnplacedRoom = 3*PositionHeartbeat + EvictionRoom

// EvictedAfterAll is whether an eviction written at evicted came after all that such a node had read, by latest ([UnplacedRoom]).
func EvictedAfterAll(evicted, latest time.Time) bool { return evicted.After(latest.Add(UnplacedRoom)) }

// namesPast is whether word, a gate on the log, says that its node had read row by then, the last gate on it that these rows hold: it
// names a place at or past that one, so it came later. ONLY IN THIS LOG, AND THE GENERATION BEFORE THE NUMBER, since a number that a
// restore took is given out again. Whether the record there is the same one is for [Standings.stoodPast], which alone gives rows up.
// What a node last said before it lost its rows is no such place, and an eviction that a reanchor brought along names none.
func (s *Standings) namesPast(word standingRecord, row EvictionRow) bool {
	at, gate := word.names, row.From
	if row.Back {
		gate = row.Readmitted
	}
	return at != nil && at.SaidAt.IsZero() && !at.StreamCreatedAt.IsZero() && SameRecord(at.StreamCreatedAt, s.cp.KeyedTo) &&
		Position{Generation: at.Generation, Seq: at.Seq}.Packed() >= int64(gate)
}

// stoodPast is whether word, an eviction these rows never read, was written once its node held newest, the newest record of its rows.
//
// BY THE PLACE IT NAMES, whatever the clock says: that and newest are both places in the node's own log, whichever log the eviction is
// on. AN EARLIER ONE IS NO SIGN THAT THE NODE READ ON, since the register may have said no more: it is a heartbeat behind, and older
// still where the broker was restored. The eviction then came later all the same where it is [UnplacedRoom] later by the broker's
// instants. THOSE SAY WHEN A RECORD WAS WRITTEN, NOT READ: one read only after the eviction goes unasked, on a second broker, or where
// the node stopped halfway to it and the log then lost that record alone. Rows that a reanchor of their own moved on stand past all
// they held before it.
//
// ONE THAT A REANCHOR BROUGHT ALONG isn't: a generation record doesn't say where that node stood. ONE THAT NAMES NO PLACE, or only a
// last word ([PeerStands.SaidAt]), needs no room, since nothing it says speaks against the instants. A clock that ran ahead passes for later.
func (s *Standings) stoodPast(word standingRecord, newest ConsumedRecord) bool {
	at := word.names
	if at == nil && (word.carried || word.listed) {
		return false
	}
	if at == nil || at.StreamCreatedAt.IsZero() || !at.SaidAt.IsZero() {
		return !newest.StoredAt.After(word.at)
	}
	if EvictedAfterAll(word.at, newest.StoredAt) {
		return true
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
