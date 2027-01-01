package statelog

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
)

// PeerShown is what a peer's row in the positions register showed of one log: one that this node refuses over it, or each once
// that row can't be read. Kept in the node's own database, it stands in for that row at a start that can't read it, and for
// nothing else.
type PeerShown struct {
	Stream, Peer string

	// At is where the peer stood by its row ([coord.DomainPosition.Judged]): its log, generation, sequence and stored instant,
	// whether the log diverged from its rows, the furthest that it ever read ([coord.StoodIn]), and whether it asks what becomes
	// of that, nil where the row doesn't say. Said is an instant at which the row said so: the newest this node read where it ran
	// as the row went bad.
	At   coord.DomainPosition
	Said time.Time

	// Evicted is the broker's instant of the peer's eviction that the row spoke against ([SpokeAgainst]), zero for none.
	Evicted time.Time
}

// ShownBy is what at, a row's position on stream, shows of peer as of said. A PEER THAT CAN'T SAY WHERE ITS ROWS ARE STAYS ONE
// HERE, for whoever asks where it last stood, and for nobody a node whose rows have read that far.
func ShownBy(stream, peer string, at coord.DomainPosition, said time.Time) PeerShown {
	at = at.Judged()
	return PeerShown{Stream: stream, Peer: peer, Said: said.UTC(), At: coord.DomainPosition{StreamCreatedAt: at.StreamCreatedAt.UTC(),
		Generation: at.Generation, Seq: at.Seq, CheckpointStoredAt: at.CheckpointStoredAt.UTC(), LogDiverged: at.LogDiverged, Unplaced: at.Unplaced,
		Stood: coord.StoodIn{StreamCreatedAt: at.Stood.StreamCreatedAt.UTC(), Generation: at.Stood.Generation, Seq: at.Stood.Seq,
			StoredAt: at.Stood.StoredAt.UTC()}, Asks: at.Asks}}
}

// Same is whether both show the same, whenever either said it.
func (p PeerShown) Same(other PeerShown) bool {
	a, b := p.At, other.At
	return p.Stream == other.Stream && p.Peer == other.Peer && a.Generation == b.Generation && a.Seq == b.Seq &&
		a.LogDiverged == b.LogDiverged && a.Unplaced == b.Unplaced && asksOf(a) == asksOf(b) && a.StreamCreatedAt.Equal(b.StreamCreatedAt) && a.CheckpointStoredAt.Equal(b.CheckpointStoredAt) &&
		a.Stood.Generation == b.Stood.Generation && a.Stood.Seq == b.Stood.Seq &&
		a.Stood.StreamCreatedAt.Equal(b.Stood.StreamCreatedAt) && a.Stood.StoredAt.Equal(b.Stood.StoredAt) &&
		(p.Evicted.IsZero() && other.Evicted.IsZero() || sameEviction(p.Evicted, other.Evicted))
}

// asksOf is at's Asks as the node's own database keeps it, null where the row doesn't say.
func asksOf(at coord.DomainPosition) sql.NullBool {
	if at.Asks == nil {
		return sql.NullBool{}
	}
	return sql.NullBool{Bool: *at.Asks, Valid: true}
}

// Readmission is the last word of a log on a node, where that readmits it.
type Readmission struct {
	// Seq and When name the record, by the broker's instant. At is where the node's row had it as the record was written, nil
	// where that row couldn't be read then, whatever it had last said, and zero where the register held none. Whole is that At also
	// says what that row did beside its place ([RowSaid]), which it otherwise doesn't know.
	Seq   uint64
	When  time.Time
	At    *coord.DomainPosition
	Whole bool
}

// ReadmittedOn is node's readmission on domain d's log, nil where the log's last word on it is another, or the log holds none.
// By the log's order alone: whether that readmission is in force is [Standings.Evicted]'s to say.
func ReadmittedOn(ctx context.Context, d Domain, spec StreamSpec, log StandingLog, node string) (*Readmission, error) {
	gates, gated := gateReaderOf(d, spec, log)
	if !gated {
		return nil, nil
	}
	last, held, err := gates.last(ctx, node)
	if err != nil || !held || last.evicts {
		return nil, err
	}
	out := &Readmission{Seq: last.seq, When: last.at.UTC()}
	if p := last.names; p != nil && p.SaidAt.IsZero() {
		out.At = &coord.DomainPosition{StreamCreatedAt: p.StreamCreatedAt, Generation: p.Generation, Seq: p.Seq,
			CheckpointStoredAt: p.StoredAt, OpenerSeq: p.OpenerSeq, OpenerStoredAt: p.OpenerStoredAt}
		if out.Whole = p.Row != nil; out.Whole {
			out.At.Stood, out.At.Asks, out.At.LogDiverged = coord.StoodIn(p.Row.Stood), p.Row.Asks, p.Row.LogDiverged
		}
	}
	return out, nil
}

// Outdates is where the node stands for whoever last read its row at at: where the readmission had it, once every record that
// row names was written before the readmission, and at itself otherwise. NEVER BY WHEN THE ROW WAS SAID, which is that node's
// clock. A readmission that doesn't say where the node stood outdates nothing.
//
// WHERE BOTH NAME ONE PLACE THE MORE CAREFUL WORD COUNTS of each ([moreCareful]): the log can diverge, and a node can come to ask,
// with its rows where they were, and nothing says which of the two is later. A readmission that doesn't say what else the row
// said leaves the furthest that the node ever read, and whether it asks what becomes of that, as the row had them: what was
// read stays read, also once the log lost it ([coord.StoodIn]).
func (r Readmission) Outdates(at coord.DomainPosition) (coord.DomainPosition, bool) {
	if r.At == nil || r.At.StreamCreatedAt.IsZero() || !r.follows(at.StreamCreatedAt, at.Seq, at.CheckpointStoredAt) ||
		!r.follows(at.StreamCreatedAt, at.OpenerSeq, at.OpenerStoredAt) ||
		!r.follows(at.Stood.StreamCreatedAt, at.Stood.Seq, at.Stood.StoredAt) {
		return at, false
	}
	now, was, is := *r.At, at.Judged(), r.At.Judged()
	if was.Generation == is.Generation && was.Seq == is.Seq && SameRecord(was.StreamCreatedAt, is.StreamCreatedAt) &&
		SameRecord(was.CheckpointStoredAt, is.CheckpointStoredAt) {
		if r.Whole {
			now = moreCareful(at, *r.At)
			return now, !ShownBy("", "", now, time.Time{}).Same(ShownBy("", "", at, time.Time{}))
		}
		return at, false
	}
	if !r.Whole {
		now.Stood, now.Asks = at.Stood, at.Asks
	}
	return now, true
}

// moreCareful is at with what refuses more of it and other, two words on one place: that the log diverged, the furthest that the node
// ever read, and that it asks. A question that was answered already can come back by it, for as long as the row can't be read and
// its node isn't evicted. The other way round a loss would go unnoticed.
func moreCareful(at, other coord.DomainPosition) coord.DomainPosition {
	at.LogDiverged = at.LogDiverged || other.LogDiverged
	at.Stood = furthestStood(at.Stood, other.Stood, at.StreamCreatedAt)
	switch asks := func(p coord.DomainPosition) bool { return p.Asks != nil && *p.Asks }; {
	case asks(at) || asks(other):
		at.Asks = new(true)
	case at.Asks == nil || other.Asks == nil:
		at.Asks = nil // which nobody takes for a node that serves the log, and what it had read tells whether it may ask ([mayAsk])
	}
	return at
}

// follows is whether the readmission was written after the record at seq of the log created at created, 0 for none. BY THE LOG'S
// ORDER where that settles it. A higher sequence is either news or a record the log lost before, and the broker's instants
// tell them apart: by more than its clock may go back ([EvictionRoom]). A DOUBT IS NEWS, so that the row's own word stays.
func (r Readmission) follows(created time.Time, seq uint64, stored time.Time) bool {
	if seq == 0 || seq < r.Seq && SameRecord(created, r.At.StreamCreatedAt) {
		return true
	}
	return !stored.IsZero() && r.When.After(stored.Add(EvictionRoom))
}

// PeersShown is everything this node's own database keeps of its peers' rows.
func PeersShown(ctx context.Context, db NodeEstate) ([]PeerShown, error) {
	var out []PeerShown
	err := db.Read(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT stream, peer, said_at, stream_created_at, generation, seq, stored_at, diverged, evicted_at,
				stood_stream_created_at, stood_generation, stood_seq, stood_stored_at, asks
			FROM statelog_peer_shown ORDER BY stream, peer`)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var p PeerShown
			var said, created, generation, seq, stored, diverged, evicted int64
			var stoodCreated, stoodGeneration, stoodSeq, stoodStored int64
			var asks sql.NullBool
			if err := rows.Scan(&p.Stream, &p.Peer, &said, &created, &generation, &seq, &stored, &diverged, &evicted,
				&stoodCreated, &stoodGeneration, &stoodSeq, &stoodStored, &asks); err != nil {
				return err
			}
			p.Said, p.Evicted = decodeInstant(said), decodeInstant(evicted)
			p.At = coord.DomainPosition{StreamCreatedAt: decodeInstant(created), Generation: uint32(generation), Seq: uint64(seq),
				CheckpointStoredAt: decodeInstant(stored), LogDiverged: diverged != 0, Stood: coord.StoodIn{StreamCreatedAt: decodeInstant(stoodCreated),
					Generation: uint32(stoodGeneration), Seq: uint64(stoodSeq), StoredAt: decodeInstant(stoodStored)}}
			if asks.Valid {
				p.At.Asks = &asks.Bool
			}
			// Every row that has a place names its stream ([Runner.KeyedTo]), and one without names none.
			p.At.Unplaced = p.At.StreamCreatedAt.IsZero()
			out = append(out, p)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("statelog: read what this node keeps of its peers' rows: %w", err)
	}
	return out, nil
}

// KeepPeersShown writes each of shown over what was kept of that peer on that log.
func KeepPeersShown(ctx context.Context, db NodeEstate, shown []PeerShown) error {
	err := db.Tx(ctx, func(tx *sql.Tx) error {
		for _, p := range shown {
			diverged := 0
			if p.At.LogDiverged {
				diverged = 1
			}
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO statelog_peer_shown (stream, peer, said_at, stream_created_at, generation, seq, stored_at, diverged,
					evicted_at, stood_stream_created_at, stood_generation, stood_seq, stood_stored_at, asks)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
				ON CONFLICT (stream, peer) DO UPDATE SET
					said_at           = excluded.said_at,
					stream_created_at = excluded.stream_created_at,
					generation        = excluded.generation,
					seq               = excluded.seq,
					stored_at         = excluded.stored_at,
					diverged          = excluded.diverged,
					evicted_at        = excluded.evicted_at,
					stood_stream_created_at = excluded.stood_stream_created_at,
					stood_generation        = excluded.stood_generation,
					stood_seq               = excluded.stood_seq,
					stood_stored_at         = excluded.stood_stored_at,
					asks                    = excluded.asks`,
				p.Stream, p.Peer, encodeInstant(p.Said), encodeInstant(p.At.StreamCreatedAt), int64(p.At.Generation), int64(p.At.Seq),
				encodeInstant(p.At.CheckpointStoredAt), diverged, encodeInstant(p.Evicted), encodeInstant(p.At.Stood.StreamCreatedAt),
				int64(p.At.Stood.Generation), int64(p.At.Stood.Seq), encodeInstant(p.At.Stood.StoredAt), asksOf(p.At)); err != nil {
				return fmt.Errorf("%s on %s: %w", p.Peer, p.Stream, err)
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("statelog: keep what a peer's row showed: %w", err)
	}
	return nil
}

// ForgetPeersShown removes what was kept of each of shown.
func ForgetPeersShown(ctx context.Context, db NodeEstate, shown []PeerShown) error {
	err := db.Tx(ctx, func(tx *sql.Tx) error {
		for _, p := range shown {
			if _, err := tx.ExecContext(ctx, `DELETE FROM statelog_peer_shown WHERE stream = ? AND peer = ?`, p.Stream, p.Peer); err != nil {
				return fmt.Errorf("%s on %s: %w", p.Peer, p.Stream, err)
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("statelog: forget what a peer's row showed: %w", err)
	}
	return nil
}

// PeerSaid names a peer whose row can't be read now, and when it said what this node goes by. Zero where a row that
// reads, or the log, says it.
type PeerSaid struct {
	Peer string
	At   time.Time

	// WentOn is the generation that row showed the peer in after its eviction, 0 where it is none's.
	WentOn uint32
}

// goesBy is the clause a refusal that rests on it carries, "" where none does.
func (s PeerSaid) goesBy() string {
	if s.Peer == "" {
		return ""
	}
	wentOn := ""
	if s.WentOn > 0 {
		wentOn = fmt.Sprintf(". By that row %s had gone on into generation %d after it was evicted, so evicting it again gives up "+
			"what it wrote there", s.Peer, s.WentOn)
	}
	return fmt.Sprintf(" (this goes by what %s's row in the positions register said at %s; that row can't be read now%s)",
		s.Peer, s.At.UTC().Format(time.RFC3339), wentOn)
}
