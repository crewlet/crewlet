package statelog

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/store"
)

// WHICH RECORDS THESE ROWS HOLD, one by one: `statelog_consumed`, on a log that claims
// identity. A node that would replace its rows with a peer's asks whether they hold its
// own newest record. A position cannot say, since a restored log gives it to another
// record, and neither can the operation ledger, which forgets. The rows hold a history
// from its start, so the newest one answers for all before it.
//
// WHO IS EVICTED IS ASKED RECORD BY RECORD ([Standings.settled]), of any age: a broker comes
// back from a copy older than the last trim too. So those records are named for good.

// ConsumedRecord names one record of one history: where these rows consumed it, and
// the broker's instant for it.
type ConsumedRecord struct {
	Generation uint32    `json:"generation"`
	Seq        uint64    `json:"seq"`
	StoredAt   time.Time `json:"stored_at"`
}

// AskedRecord is a node's newest record, as it asks a donor whether its rows hold it.
type AskedRecord struct {
	ConsumedRecord

	// Through is the later generation whose reanchor says its rows went through this
	// record's ([SaidThrough]), zero for none: how far up the donor may find it.
	Through uint32 `json:"through,omitempty"`
}

const (
	newestConsumedSQL = `SELECT position, stored_at FROM statelog_consumed
		WHERE stream = ? ORDER BY position DESC LIMIT 1`
	consumedAtSQL    = `SELECT stored_at FROM statelog_consumed WHERE stream = ? AND position = ?`
	consumedBelowSQL = `SELECT position FROM statelog_consumed
		WHERE stream = ? AND position < ? ORDER BY position DESC LIMIT 1`
	consumedInSQL = `SELECT 1 FROM statelog_consumed WHERE stream = ? AND position >= ? AND position < ? LIMIT 1`

	// purgeConsumedSQL keeps the newest row at or below the bound, since a log can end in
	// barriers alone, and a node the trim waited for may hold nothing newer. And every
	// gate's ([consumedName]).
	purgeConsumedSQL = `DELETE FROM statelog_consumed WHERE rowid IN (
		SELECT rowid FROM statelog_consumed
		WHERE stream = ? AND position < (
			SELECT position FROM statelog_consumed
			WHERE stream = ? AND position <= ? ORDER BY position DESC LIMIT 1)
			AND gate = 0
		ORDER BY position LIMIT ?)`
)

// holdsRecord is whether consuming rec leaves the rows holding it: not a record of the
// framework's own, nor one a reanchor made void ([Runner.applyOne]).
func (r *Runner) holdsRecord(rec Record) bool {
	_, void := r.reanchors.voids(rec.Gen, rec.Position.Seq, r.domain.NodeGate(rec.Envelope))
	return r.domain.ClaimsIdentity() && !frameworkRecord(rec.Subject.Kind) && !void
}

// consumedName is one record the rows are to name. A GATE'S IS KEPT FOR GOOD: an eviction, a
// readmission or a generation record, which operators write one at a time.
type consumedName struct {
	Record
	gate bool
}

// nameOf is rec as the rows name it.
func (r *Runner) nameOf(rec Record) consumedName {
	name := consumedName{Record: rec, gate: r.domain.NodeGate(rec.Envelope)}
	if probe, gated := r.domain.(EvictionProbe); gated && !name.gate {
		opens, keeps := probe.Generations().GenerationSubject(rec.Gen)
		name.gate = keeps && rec.Subject == opens
	}
	return name
}

// writeConsumed names the records of one transaction, in it.
func (t tables) writeConsumed(ctx context.Context, tx *sql.Tx, held []consumedName, maxVariables int) error {
	if len(held) == 0 {
		return nil
	}
	if _, err := store.InsertRows(ctx, tx, maxVariables,
		`INSERT INTO statelog_consumed (stream, position, stored_at, gate) VALUES`, `(?, ?, ?, ?)`,
		`ON CONFLICT (stream, position) DO UPDATE SET stored_at = excluded.stored_at, gate = excluded.gate`,
		len(held), func(i int) []any {
			gate := 0
			if held[i].gate {
				gate = 1
			}
			return []any{t.stream, held[i].Position.Packed(), encodeInstant(held[i].StoredAt), gate}
		}); err != nil {
		return fmt.Errorf("statelog: name the %d records consumed on %s: %w", len(held), t.stream, err)
	}
	return nil
}

// consumedAt is the broker's instant of the record consumed at p, and zero for none.
func (t tables) consumedAt(ctx context.Context, tx *sql.Tx, p Position) (time.Time, error) {
	var stored int64
	err := tx.QueryRowContext(ctx, consumedAtSQL, t.stream, p.Packed()).Scan(&stored)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return time.Time{}, nil
	case err != nil:
		return time.Time{}, fmt.Errorf("statelog: read the record consumed at %s: %w", p, err)
	}
	return decodeInstant(stored), nil
}

// consumedRecord is whether the rows consumed the record at seq that the broker stored at the
// instant, at whichever generation up to upTo they then stood.
func (t tables) consumedRecord(ctx context.Context, tx *sql.Tx, upTo uint32, seq uint64, at time.Time) (bool, error) {
	for gen := int64(upTo); gen >= 0; gen-- {
		stored, err := t.consumedAt(ctx, tx, Position{Stream: t.stream, Generation: uint32(gen), Seq: seq})
		if err != nil {
			return false, err
		}
		if !stored.IsZero() && SameRecord(stored, at) {
			return true, nil
		}
	}
	return false, nil
}

// consumedIn is whether the rows name a record consumed at generation gen.
func (t tables) consumedIn(ctx context.Context, tx *sql.Tx, gen uint32) (bool, error) {
	var one int
	err := tx.QueryRowContext(ctx, consumedInSQL, t.stream, Position{Stream: t.stream, Generation: gen}.Packed(),
		Position{Stream: t.stream, Generation: gen + 1}.Packed()).Scan(&one)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("statelog: read whether %s was consumed at generation %d: %w", t.stream, gen, err)
	}
	return true, nil
}

// consumedBelow is the newest generation below gen the rows name a record of, 0 for none.
func (t tables) consumedBelow(ctx context.Context, tx *sql.Tx, gen uint32) (uint32, error) {
	var packed int64
	err := tx.QueryRowContext(ctx, consumedBelowSQL, t.stream,
		Position{Stream: t.stream, Generation: gen}.Packed()).Scan(&packed)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return 0, nil
	case err != nil:
		return 0, fmt.Errorf("statelog: read which generation of %s below %d was consumed: %w", t.stream, gen, err)
	}
	return Unpack(t.stream, packed).Generation, nil
}

// newestConsumed is the newest record the rows hold, false where they hold none.
func (t tables) newestConsumed(ctx context.Context, tx *sql.Tx) (ConsumedRecord, bool, error) {
	var packed, stored int64
	err := tx.QueryRowContext(ctx, newestConsumedSQL, t.stream).Scan(&packed, &stored)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return ConsumedRecord{}, false, nil
	case err != nil:
		return ConsumedRecord{}, false, fmt.Errorf("statelog: read the newest record consumed on %s: %w",
			t.stream, err)
	}
	at := Unpack(t.stream, packed)
	return ConsumedRecord{Generation: at.Generation, Seq: at.Seq, StoredAt: decodeInstant(stored)}, true, nil
}

// holds is whether these rows hold asked and all its node held before it.
//
// AT ITS OWN GENERATION, since a reanchor keeps rows no log holds: the same record
// consumed here at another one says nothing of those. A LATER ONE ANSWERS TOO, up to the one
// whose reanchor went through the asked one ([AskedRecord.Through]), where these rows name a
// record of it as well, and so hold what its opener kept. Generation 0 is the log's alone,
// and every node's went through it: one that starts empty on a rebuilt log follows it at 0,
// and the one that re-anchored at 1.
//
// STRICTER THAN [logRecord.heldBy] ON PURPOSE: that asks for one record a log holds now,
// this for a whole history, of which a reanchor can have kept rows that no log holds.
func (t tables) holds(ctx context.Context, tx *sql.Tx, asked AskedRecord) (bool, error) {
	if asked.StoredAt.IsZero() {
		return false, nil
	}
	if asked.Generation > 0 {
		if through, err := t.consumedIn(ctx, tx, asked.Generation); err != nil || !through {
			return false, err
		}
	}
	newest, found, err := t.newestConsumed(ctx, tx)
	if err != nil || !found {
		return false, err
	}
	last := newest.Generation
	if asked.Generation > 0 {
		last = max(asked.Generation, min(last, asked.Through))
	}
	for gen := asked.Generation; gen <= last; gen++ {
		at, err := t.consumedAt(ctx, tx, Position{Stream: t.stream, Generation: gen, Seq: asked.Seq})
		if err != nil {
			return false, err
		}
		if !at.IsZero() && SameRecord(at, asked.StoredAt) {
			return true, nil
		}
	}
	return false, nil
}

// NewestConsumed is the newest record db's rows hold of domain d's log, false where they
// hold none.
func NewestConsumed(ctx context.Context, db ReadEstate, d Domain) (newest ConsumedRecord, found bool, err error) {
	t, err := newTables(d, d.Stream())
	if err != nil {
		return ConsumedRecord{}, false, err
	}
	err = db.Read(ctx, func(tx *sql.Tx) error {
		var readErr error
		newest, found, readErr = t.newestConsumed(ctx, tx)
		return readErr
	})
	return newest, found, err
}

// HoldsConsumed is which of the asked records, one a domain, db's rows hold. A domain it
// does not know is not among them.
func HoldsConsumed(ctx context.Context, db ReadEstate, domains map[string]Registered,
	asked map[string]AskedRecord) (map[string]bool, error) {

	held := make(map[string]bool, len(asked))
	err := db.Read(ctx, func(tx *sql.Tx) error {
		clear(held)
		for name, record := range asked {
			reg, known := domains[name]
			if !known {
				continue
			}
			t, err := newTables(reg.Domain, reg.Spec)
			if err != nil {
				return err
			}
			if held[name], err = t.holds(ctx, tx, record); err != nil {
				return err
			}
		}
		return nil
	})
	return held, err
}

// holdsInFile is [HoldsConsumed] over a copy of the estate, opened as [CursorsInFile] does.
func holdsInFile(ctx context.Context, path string, domains map[string]Registered,
	asked map[string]AskedRecord) (map[string]bool, error) {

	db, err := store.OpenEstate(ctx, store.EstateReplicated, path, store.Options{})
	if err != nil {
		return nil, fmt.Errorf("statelog: open %s: %w", path, err)
	}
	defer func() { _ = db.Close() }()
	return HoldsConsumed(ctx, db, domains, asked)
}

// PurgeConsumed removes the names of the records before the newest one at or below
// trimmed, the gates' excepted, and reports how many went. trimmed is the last record a trim
// was licensed to remove: every node it counted had consumed the log up to there, so the
// newest record any of them holds is that one or a later one. A node it did not count can be
// told no.
func (r *Runner) PurgeConsumed(ctx context.Context, trimmed Position) (int64, error) {
	if !r.domain.ClaimsIdentity() {
		return 0, nil
	}
	var total int64
	for {
		var deleted int64
		if err := r.db.Tx(ctx, func(tx *sql.Tx) error {
			res, err := tx.ExecContext(ctx, purgeConsumedSQL, r.tables.stream, r.tables.stream,
				trimmed.Packed(), OpsPurgeBatch)
			if err != nil {
				return err
			}
			deleted, err = res.RowsAffected()
			return err
		}); err != nil {
			return total, fmt.Errorf("statelog: remove the names of %s's records up to %s: %w",
				r.tables.stream, trimmed, err)
		}
		total += deleted
		if deleted < OpsPurgeBatch {
			return total, nil
		}
	}
}
