package emaildomain

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
)

// The publisher's three seams: what it reads, what refuses a write it must not make, and
// what tells a dropped record from a lost race.

// NewRows builds the publisher's read seam over the log spec names. Nothing here is
// created once: every decision is made on the rows the one before it left, on one subject.
func NewRows(db store.ReplicatedReader, spec statelog.StreamSpec) (statelog.Rows, error) {
	return statelog.NewRows(db, Domain{}, spec,
		func(context.Context, *sql.Tx, statelog.Subject) (deleted, guard bool, err error) {
			return false, false, nil
		})
}

// Fence refuses a write this node must not make: Evicted on every append, from rows this
// node already has, and ClearForZero before an expectation of zero, which pays a
// coordination round trip because being wrong there is a lost update.
type Fence struct {
	db     store.ReplicatedReader
	nodeID string

	// Floor is the fleet's published trim floor at a generation, Ends the log's two ends
	// read live, and Committed this node's applier's live checkpoint: the reads
	// [statelog.ZeroFence] takes.
	Floor     func(ctx context.Context, generation uint32) (uint64, error)
	Ends      func(ctx context.Context) (statelog.LogEnds, error)
	Committed func() statelog.Position
}

// NewFence builds it.
func NewFence(db store.ReplicatedReader, nodeID string) *Fence {
	return &Fence{db: db, nodeID: nodeID}
}

// Evicted reports this node's own eviction, FROM ITS OWN APPLIED ROWS, which are the one
// source still fresh when coordination is wedged. UNREADABLE IS NOT "not evicted": a fence
// that failed open would collect acknowledgements for writes every other node drops.
func (f *Fence) Evicted(ctx context.Context) (bool, error) {
	if f == nil || f.db.IsZero() || f.nodeID == "" {
		return false, nil
	}
	var row statelog.EvictionRow
	var found bool
	err := f.db.Read(ctx, func(tx *sql.Tx) error {
		var err error
		row, found, err = evictionOf(ctx, tx, f.nodeID)
		return err
	})
	return found && !row.Back, err
}

// ClearForZero verifies, freshly, that publishing at an expectation of zero is safe from
// this node ([statelog.ZeroFence], the check every strict domain's fence runs).
func (f *Fence) ClearForZero(ctx context.Context, cursor statelog.Position) error {
	return statelog.ZeroFence{
		Evicted: f.Evicted, Floor: f.Floor, Ends: f.Ends, Committed: f.Committed,
	}.ClearForZero(ctx, cursor)
}

// Gates answers whether a durable record produced rows on NO node: the one gate
// [Applier.Gated] installs, a writer's eviction window, read from the publisher's side by
// the rule [statelog.Gates] states.
type Gates struct{ db store.ReplicatedReader }

// NewGates builds it.
func NewGates(db store.ReplicatedReader) *Gates { return &Gates{db: db} }

// GatedAt reports whether a record at p applies nowhere: a record its writer published
// inside that writer's eviction window, whatever its kind: the window is a fact about the
// WRITER.
func (g *Gates) GatedAt(ctx context.Context, _ statelog.Subject,
	writer, _ string, p statelog.Position, _ []byte) (statelog.Reason, bool, error) {

	if g == nil || g.db.IsZero() || writer == "" {
		return "", false, nil
	}
	var evicted bool
	if err := g.db.Read(ctx, func(tx *sql.Tx) error {
		var err error
		evicted, err = evictedAt(ctx, tx, writer, p.Packed())
		return err
	}); err != nil {
		return "", false, err
	}
	if evicted {
		return statelog.ReasonEvicted, true, nil
	}
	return "", false, nil
}

// evictedAt reports whether a record at packed, written by writer, falls in writer's
// eviction window. THE WINDOW IS HALF-OPEN AT BOTH ENDS: a record at or below the
// eviction's own position was written while the node was counted, and one at or above a
// readmission by a node the fleet took back.
func evictedAt(ctx context.Context, tx *sql.Tx, writer string, packed int64) (bool, error) {
	row, found, err := evictionOf(ctx, tx, writer)
	if err != nil || !found {
		return false, err
	}
	at := uint64(packed)
	return at > row.From && !(row.Back && at >= row.Readmitted), nil
}

const evictionRow = `SELECT from_position, readmitted_position FROM email_evictions WHERE node_id = ?`

// evictionOf is node's eviction row on this log, read in the transaction the caller holds.
func evictionOf(ctx context.Context, tx *sql.Tx, node string) (statelog.EvictionRow, bool, error) {
	var from int64
	var readmitted sql.NullInt64
	err := tx.QueryRowContext(ctx, evictionRow, node).Scan(&from, &readmitted)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return statelog.EvictionRow{}, false, nil
	case err != nil:
		return statelog.EvictionRow{}, false, fmt.Errorf("emaildomain: read %s's eviction row: %w", node, err)
	}
	return statelog.EvictionRow{
		NodeID: node, From: uint64(from), Readmitted: uint64(readmitted.Int64),
		Back: readmitted.Valid && readmitted.Int64 > from,
	}, true, nil
}
