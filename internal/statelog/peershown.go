package statelog

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
)

// PeerShown is what a peer's row in the positions register showed of one log that this node refuses over it. Kept in the
// node's own database, it stands in for that row at a start that can't read it, and for nothing else.
type PeerShown struct {
	Stream, Peer string

	// At is where the peer stood by its row ([coord.DomainPosition.Judged]), by its log, generation, sequence and stored
	// instant and whether the log diverged from its rows, and Said an instant at which the row said so: the newest this node
	// read where it ran as the row went bad.
	At   coord.DomainPosition
	Said time.Time

	// Evicted is the broker's instant of the peer's eviction that the row spoke against ([SpokeAgainst]), zero for none.
	Evicted time.Time
}

// ShownBy is what at, a row's position on stream, shows of peer as of said.
func ShownBy(stream, peer string, at coord.DomainPosition, said time.Time) PeerShown {
	at = at.Judged()
	return PeerShown{Stream: stream, Peer: peer, Said: said.UTC(), At: coord.DomainPosition{StreamCreatedAt: at.StreamCreatedAt.UTC(),
		Generation: at.Generation, Seq: at.Seq, CheckpointStoredAt: at.CheckpointStoredAt.UTC(), LogDiverged: at.LogDiverged}}
}

// Same is whether both show the same, whenever either said it.
func (p PeerShown) Same(other PeerShown) bool {
	a, b := p.At, other.At
	return p.Stream == other.Stream && p.Peer == other.Peer && a.Generation == b.Generation && a.Seq == b.Seq &&
		a.LogDiverged == b.LogDiverged && a.StreamCreatedAt.Equal(b.StreamCreatedAt) && a.CheckpointStoredAt.Equal(b.CheckpointStoredAt) &&
		(p.Evicted.IsZero() && other.Evicted.IsZero() || sameEviction(p.Evicted, other.Evicted))
}

// PeersShown is everything this node's own database keeps of its peers' rows.
func PeersShown(ctx context.Context, db NodeEstate) ([]PeerShown, error) {
	var out []PeerShown
	err := db.Read(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT stream, peer, said_at, stream_created_at, generation, seq, stored_at, diverged, evicted_at
			FROM statelog_peer_shown ORDER BY stream, peer`)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var p PeerShown
			var said, created, generation, seq, stored, diverged, evicted int64
			if err := rows.Scan(&p.Stream, &p.Peer, &said, &created, &generation, &seq, &stored, &diverged, &evicted); err != nil {
				return err
			}
			p.Said, p.Evicted = decodeInstant(said), decodeInstant(evicted)
			p.At = coord.DomainPosition{StreamCreatedAt: decodeInstant(created), Generation: uint32(generation), Seq: uint64(seq),
				CheckpointStoredAt: decodeInstant(stored), LogDiverged: diverged != 0}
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
					evicted_at)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
				ON CONFLICT (stream, peer) DO UPDATE SET
					said_at           = excluded.said_at,
					stream_created_at = excluded.stream_created_at,
					generation        = excluded.generation,
					seq               = excluded.seq,
					stored_at         = excluded.stored_at,
					diverged          = excluded.diverged,
					evicted_at        = excluded.evicted_at`,
				p.Stream, p.Peer, encodeInstant(p.Said), encodeInstant(p.At.StreamCreatedAt), int64(p.At.Generation), int64(p.At.Seq),
				encodeInstant(p.At.CheckpointStoredAt), diverged, encodeInstant(p.Evicted)); err != nil {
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
