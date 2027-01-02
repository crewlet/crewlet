package statelog

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
)

// PeerStands is where a node's row on the position register stands on one log: what an
// eviction says of the node it evicts, and what is held against it later ([Standings.Gone]).
// The zero value is a node with no row, which is a standing like any other.
type PeerStands struct {
	StreamCreatedAt time.Time `json:"stream_created_at,omitzero"`
	Generation      uint32    `json:"generation,omitempty"`

	// Seq and StoredAt name the newest record its rows consumed, and OpenerSeq and
	// OpenerStoredAt the generation record they have yet to ([Checkpoint.Opener]).
	Seq            uint64    `json:"seq,omitempty"`
	StoredAt       time.Time `json:"stored_at,omitzero"`
	OpenerSeq      uint64    `json:"opener_seq,omitempty"`
	OpenerStoredAt time.Time `json:"opener_stored_at,omitzero"`

	// LastRead is that the node can't say where its rows are ([coord.DomainPosition.LastPlace]), so that Seq is the last record they
	// consumed: a read's barrier moves a checkpoint past that. No record says it.
	LastRead bool `json:"-"`

	// SaidAt is when the node wrote the row this is read off, where that row could no longer be read: ITS LAST WORD AND NOT WHERE
	// IT STANDS, since it may have gone further. Zero for a row that read.
	SaidAt time.Time `json:"said_at,omitzero"`

	// Row is what else the row said as a readmission was written, FOR A NODE THAT DOESN'T KNOW THE ROW and can't read it. Nil is
	// not said, never that the row said nothing of it: a row nobody could read then, an older build's record, or an eviction's.
	Row *RowSaid `json:"row,omitempty"`
}

// RowSaid is what a node's row says of one log beside its place there ([coord.DomainPosition]): how far the node ever read, whether
// it asks what becomes of that, nil where the row doesn't say, and whether the log diverged from its rows.
type RowSaid struct {
	Stood       RowStood `json:"stood,omitzero"`
	Asks        *bool    `json:"asks,omitempty"`
	LogDiverged bool     `json:"log_diverged,omitempty"`
}

// RowStood is [coord.StoodIn] as a record holds it: that one names no keys.
type RowStood struct {
	StreamCreatedAt time.Time `json:"stream_created_at,omitzero"`
	Generation      uint32    `json:"generation,omitempty"`
	Seq             uint64    `json:"seq,omitempty"`
	StoredAt        time.Time `json:"stored_at,omitzero"`
}

// Same is whether both are one place, whatever else either row said, by the sequences and the broker's instants, whichever way
// each was read.
func (p PeerStands) Same(other PeerStands) bool {
	return p.Generation == other.Generation && p.Seq == other.Seq && p.OpenerSeq == other.OpenerSeq &&
		sameInstant(p.StreamCreatedAt, other.StreamCreatedAt) && sameInstant(p.StoredAt, other.StoredAt) &&
		sameInstant(p.OpenerStoredAt, other.OpenerStoredAt)
}

func sameInstant(a, b time.Time) bool {
	return a.IsZero() == b.IsZero() && a.Truncate(identityResolution).Equal(b.Truncate(identityResolution))
}

// PeerReader reads a node's standing off the register as it is now, for the eviction that
// names it and for whoever judges one. An error is a register that couldn't be read, never a
// node without a row.
type PeerReader func(ctx context.Context, node string) (PeerStands, error)

// Register is what [Standings.Gone] asks beside the log: where a peer stands now, what was
// already read of the log for it, nil to read it afresh, and which evictions its row spoke
// against, nil to remember none. ONLY REMEMBERED HERE: whoever asks may end on an older row than
// the one that showed it, so taking it back is the heartbeat's ([SpokeAgainst]).
type Register struct {
	Stands  PeerReader
	Walks   *GoneWalks
	Against *SpokeAgainst

	// Passing is whether a reanchor of these rows asks. It makes the generations past them
	// void, so an eviction written in one of those lets it past nobody: the peer would count
	// again beside this node.
	//
	// Over is the open one it goes on over ([Followed]), 0 where that is these rows' own. What
	// was said up to there stays in force, a readmission of this node too: with it left out, the
	// evictions this node made since would count for nothing.
	Passing bool
	Over    uint32
}

// PeerGone is [Standings.Gone] of one node, as a reanchor over an open generation asks it
// ([Register.Over]); nil for a domain with no eviction gate.
type PeerGone func(ctx context.Context, node string, over uint32, below uint64) (bool, error)

// NodeGate is an eviction or a readmission as [EvictionProbe.Evicts] reads it.
type NodeGate struct {
	By     string
	Evicts bool

	// Stands is where the register had the node when the record was written, nil where the
	// record doesn't say: an older build's, or one written while the register was unread.
	Stands *PeerStands
}

// Gone is whether an eviction lets this node go on without node: re-anchor past it, count its
// generation as nobody's, do without the rows only it holds. below bounds its records weighed
// to those under this node's own generation record, once that is on the log; 0 bounds nothing.
//
// NOT WHETHER THE EVICTION HOLDS, which every applier decides by the log's order alone
// ([Standings.Evicted]). A peer that stands past this node may never have applied it, and go on
// answering writes `applied`. So there it counts only while BOTH hold: by the log, nothing above
// the eviction was written by the peer or readmits it; by the register, [standingRecord.unchanged].
// ANYTHING ELSE SAYS NO: evicting it again is the way on, one eviction too many at worst, never a
// write given up unasked. A ROW THAT CAN'T BE READ says nothing either way, and a reanchor names its
// node for the operator to accept what it may hide ([ReanchorInputs.UnreadRows]).
func (s *Standings) Gone(ctx context.Context, node string, reg Register, below uint64) (bool, error) {
	if !s.gated {
		return false, nil
	}
	if s.gates.evicting(node) {
		return true, nil
	}
	word, found, err := s.word(ctx, node)
	if err != nil {
		return false, err
	}
	eviction, read := word.at, EvictionRow{}
	if !found || word.names == nil {
		held, evicts, rowsErr := s.rowsEvict(ctx, node)
		if rowsErr != nil {
			return false, rowsErr
		}
		if evicts {
			read = held
		}
		if !found {
			word.evicts, eviction = evicts, held.At
		}
	}
	if !word.evicts {
		return false, nil
	}
	row, err := reg.Stands(ctx, node)
	unread := errors.Is(err, coord.ErrPositionsUnreadable)
	if err != nil && !unread {
		return false, fmt.Errorf("statelog: read where %s stands on %s: %w", node, s.gates.stream, err)
	}
	if unread && sameEviction(reg.Against.Eviction(s.gates.stream, node), eviction) {
		return false, nil // It showed that the node went on, and can't take that back.
	}
	stood := word
	if !found {
		last, _, lastErr := s.gates.last(ctx, node)
		if lastErr != nil {
			return false, lastErr
		}
		stood = last
	}
	past, err := s.past(ctx, node, row, stood, read, reg.Passing)
	if err != nil || !past {
		return err == nil, err
	}
	if !found {
		// ONE THE ROWS READ is still the record that has to name where the peer stood.
		gates, readErr := s.about(ctx, node)
		if readErr != nil {
			return false, readErr
		}
		word = gates.standing[s.gates.subject(node)]
	}
	// THE CHEAP HALF FIRST: the row differs in nearly every case that is refused.
	if !word.evicts || !unread && !word.unchanged(row) {
		if !unread && !row.Same(PeerStands{}) { // A row that is gone says nothing.
			reg.Against.Remember(s.gates.stream, node, eviction)
		}
		return false, nil
	}
	gates, err := s.about(ctx, node)
	if err != nil || gates.cameBack(node, word.seq) {
		return false, err
	}
	if reg.Passing {
		if !gates.keepsOut(node, max(s.own(), reg.Over)) {
			return false, nil
		}
	}
	wrote, err := s.gates.wroteAfter(ctx, node, word, below, reg.Walks)
	return !wrote && err == nil, err
}

// own is the generation of the log that these rows stand in, 0 where theirs is of a log before it.
func (s *Standings) own() uint32 {
	if s.rebuilt {
		return 0
	}
	return s.cp.At.Generation
}

// unchanged is whether row is exactly the one that w, an eviction, names, which shows what a restore
// took off the log. A ROW THAT IS GONE ISN'T, and one that is there and can't be read is taken for it:
// the missing one shows that the register itself came from a copy, the other shows nothing, and then a
// person's eviction stands while nothing speaks against it: the log, or that row as it last read
// ([SpokeAgainst]).
//
// A DAMAGED NODE'S says only what it last read, so it is asked whether that is nothing past the place
// named, which was its checkpoint, whatever generation record it had yet to consume. BY THE INSTANT TOO,
// the eviction's own where it names none: a restored log gives the same sequences out again. A row that
// names none shows nothing, and an eviction beside it names that very row. What the node wrote since,
// a generation included, the log says ([foldedGates.cameBack]).
func (w standingRecord) unchanged(row PeerStands) bool {
	switch {
	case w.names == nil:
		return false
	case w.names.Same(row):
		return true
	case !row.LastRead || row.Seq == 0 || row.StoredAt.IsZero() || !sameInstant(w.names.StreamCreatedAt, row.StreamCreatedAt):
		return false
	}
	until := w.names.StoredAt
	if until.IsZero() {
		until = w.at
	}
	return (row.Generation < w.names.Generation || row.Generation == w.names.Generation && row.Seq <= w.names.Seq) &&
		!row.StoredAt.Truncate(identityResolution).After(until.Truncate(identityResolution))
}

// past is whether node stands past these rows: by its row, by where its eviction had it, since
// a register that lost the row can't take that back, or by a generation record of its that
// they haven't settled. For a reanchor also one that has READ WHAT THE LOG LOST since
// ([Standings.readLost]): its eviction was no consent to lose what came after it, and was one to lose
// what the node held by then ([standingRecord.unchanged], or [readNothingSince] of read, the eviction that these rows
// hold where the log names no place). A DAMAGED NODE'S ROW HIDES THE GENERATION IT OPENED and read nothing in, so of one
// any such record counts, also one that opened nothing: its rows may stand there all the same.
func (s *Standings) past(ctx context.Context, node string, row PeerStands, stood standingRecord, read EvictionRow, passing bool) (bool, error) {
	own := s.cp.At.Generation
	created, first, _, err := s.gates.log.Span(ctx)
	if err != nil {
		return false, fmt.Errorf("statelog: read which stream %s is: %w", s.gates.stream, err)
	}
	above := s.own()
	further := func(p PeerStands) bool {
		switch at := p.StreamCreatedAt; {
		case at.IsZero():
			return false
		case IdentityOf(at, created, true) == StreamSame:
			return p.Generation > above
		case IdentityOf(at, s.cp.KeyedTo, true) == StreamSame:
			return p.Generation > own
		default:
			return p.Generation > 0 && at.UnixNano() > s.cp.KeyedTo.UnixNano()
		}
	}
	if further(row) || stood.names != nil && further(*stood.names) {
		return true, nil
	}
	if passing && s.held && !stood.unchanged(row) && !readNothingSince(s.gates.stream, read, row) &&
		IdentityOf(row.StreamCreatedAt, s.cp.KeyedTo, true) == StreamSame {
		if lost, lostErr := s.readLost(ctx, node, row, first); lost || lostErr != nil {
			return lost, lostErr
		}
	}
	gates, err := s.folded(ctx)
	if err == nil && gates == nil && row.LastRead {
		gates, err = s.known(ctx)
	}
	if err != nil || gates == nil {
		return false, err
	}
	for _, e := range gates.events {
		if e.opens && e.writer == node && e.gen > above {
			return true, nil
		}
	}
	return false, nil
}

// readNothingSince is whether row stands no further than read, an eviction that these rows hold, zero for none: they went through all
// that comes before it. FOR ONE WHOSE PLACE THE LOG DOESN'T NAME ([standingRecord.unchanged]): the log was built again, or a reanchor
// brought it along.
func readNothingSince(stream string, read EvictionRow, row PeerStands) bool {
	at := Position{Stream: stream, Generation: row.Generation, Seq: row.Seq}
	return read.From > 0 && at.Packed() <= int64(read.From) && !row.StoredAt.After(read.At)
}

// readLost is whether row stands on a record that the log lost and that these rows aren't shown to hold ([RowsHold]), in their own
// generation or in one before it, whose tail was lost to everybody else when the next one was opened. NOT ONE THAT THE LOG HOLDS, which
// is a healthy evicted node's, nor one that a trim may have taken, which shows no loss. A log built again lost them all.
func (s *Standings) readLost(ctx context.Context, node string, row PeerStands, first uint64) (bool, error) {
	if row.Generation > s.cp.At.Generation || !s.rebuilt && row.Seq < first {
		return false, nil
	}
	if !s.rebuilt {
		if on, err := HoldsRecord(ctx, s.gates.log, row.Seq, row.StoredAt); on || err != nil {
			return false, err
		}
	}
	held, err := s.holds(ctx, GivenUp{Node: node, Generation: row.Generation, Seq: row.Seq, StoredAt: row.StoredAt})
	return held != HeldThere && err == nil, err
}

// rowsEvict is the eviction of node that this node's own rows hold, and whether it's in force there.
func (s *Standings) rowsEvict(ctx context.Context, node string) (EvictionRow, bool, error) {
	if s.rows == nil || s.unplaced {
		return EvictionRow{}, false, nil
	}
	rows, err := s.rows(ctx)
	if err != nil {
		return EvictionRow{}, false, err
	}
	for _, row := range rows {
		if row.NodeID == node {
			return row, !row.Back, nil
		}
	}
	return EvictionRow{}, false, nil
}

// SpokeAgainst remembers which eviction of a peer that peer's row spoke against as it last read:
// the peer had gone on since. ONE THAT CAN'T BE READ TAKES NOTHING BACK THAT IT SHOWED, so that
// eviction lets nobody past the peer until the row reads again. A new one does. Whoever judges by
// the listing of all rows takes it back, once one that reads refuses nothing. Safe for concurrent
// use; a nil one remembers nothing.
type SpokeAgainst struct {
	mu sync.Mutex
	at map[peerOn]time.Time
}

// peerOn is a peer on a log, by its stream.
type peerOn struct{ stream, node string }

// evictionResolution is the coarsest a log's own rows keep an eviction's instant at
// ([EvictionTable.Instant]).
const evictionResolution = time.Millisecond

// sameEviction is whether both are the broker's instant of one eviction of a node. NOT BY ITS
// SEQUENCE: a generation record carries an eviction on under its own ([CarriedEviction]).
func sameEviction(a, b time.Time) bool {
	return !a.IsZero() && a.Truncate(evictionResolution).Equal(b.Truncate(evictionResolution))
}

// Eviction is the instant of the one node's row on stream spoke against, zero for none.
func (s *SpokeAgainst) Eviction(stream, node string) time.Time {
	if s == nil {
		return time.Time{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.at[peerOn{stream, node}]
}

// Remember notes that node's row on stream speaks against the eviction stored at at, or none where that is zero.
func (s *SpokeAgainst) Remember(stream, node string, at time.Time) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if at.IsZero() {
		delete(s.at, peerOn{stream, node})
		return
	}
	if s.at == nil {
		s.at = map[peerOn]time.Time{}
	}
	s.at[peerOn{stream, node}] = at
}

// Forget is that node's row on stream speaks against none.
func (s *SpokeAgainst) Forget(stream, node string) { s.Remember(stream, node, time.Time{}) }

// cameBack is whether a gate or generation record above sequence after says that node went on:
// one it wrote, or a readmission of it, whoever wrote that and whatever became of it.
func (f foldedGates) cameBack(node string, after uint64) bool {
	for _, e := range f.events {
		if e.seq > after && (e.writer == node || !e.opens && !e.evicts && e.node == node) {
			return true
		}
	}
	return false
}

// GoneWalks remembers how far each log was read for records of an evicted peer, so that a
// question asked on every heartbeat reads what came since. Safe for concurrent use; a nil one
// remembers nothing.
type GoneWalks struct {
	mu sync.Mutex
	at map[string]goneWalk
}

// goneWalk is one walk: from the eviction at seq from, stored at the instant, to the record
// at to, and what it found.
type goneWalk struct {
	from, to         uint64
	fromAt, storedAt time.Time
	wrote            bool
}

// wroteAfter is whether node wrote any record above gate, its eviction, and below sequence
// below ([Standings.Gone]).
//
// THE WORST CASE is one read of a record for each on the log above the eviction, once: nodes
// that go on with the peer's rows write there while this one is left behind. It is reached only
// where the peer's row still is what the eviction names, and walks carries the end of it on.
func (g gateReader) wroteAfter(ctx context.Context, node string, gate standingRecord, below uint64,
	walks *GoneWalks) (bool, error) {

	_, first, last, err := g.log.Span(ctx)
	if err != nil {
		return false, fmt.Errorf("statelog: read where %s ends: %w", g.stream, err)
	}
	key := g.stream + "/" + node
	walk, err := g.resume(ctx, walks.get(key), gate)
	if err != nil || walk.wrote {
		return walk.wrote, err
	}
	for seq := max(walk.to+1, first); seq <= last && (below == 0 || seq < below); seq++ {
		_, payload, stored, held, err := g.log.At(ctx, seq)
		if err != nil {
			return false, fmt.Errorf("statelog: read the record at sequence %d of %s: %w", seq, g.stream, err)
		}
		if !held {
			continue
		}
		env, err := g.domain.Envelope(payload)
		if err != nil {
			return false, fmt.Errorf("statelog: decode the envelope at sequence %d of %s: %w", seq, g.stream, err)
		}
		walk.to, walk.storedAt, walk.wrote = seq, stored, env.Writer == node
		if walk.wrote {
			break
		}
	}
	walks.put(key, walk)
	return walk.wrote, nil
}

// resume is where to go on from: known, where it is of this eviction and the log still holds
// the record it ended on, or the eviction itself. A restore gives its sequences to others.
func (g gateReader) resume(ctx context.Context, known goneWalk, gate standingRecord) (goneWalk, error) {
	fresh := goneWalk{from: gate.seq, to: gate.seq, fromAt: gate.at, storedAt: gate.at}
	if known.from != gate.seq || !known.fromAt.Equal(gate.at) {
		return fresh, nil
	}
	_, _, stored, held, err := g.log.At(ctx, known.to)
	if err != nil {
		return fresh, fmt.Errorf("statelog: read the record at sequence %d of %s: %w", known.to, g.stream, err)
	}
	if !held || !stored.Equal(known.storedAt) {
		return fresh, nil
	}
	return known, nil
}

func (w *GoneWalks) get(key string) goneWalk {
	if w == nil {
		return goneWalk{}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.at[key]
}

func (w *GoneWalks) put(key string, walk goneWalk) {
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.at == nil {
		w.at = map[string]goneWalk{}
	}
	w.at[key] = walk
}
