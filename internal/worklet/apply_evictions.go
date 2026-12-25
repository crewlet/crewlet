package worklet

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
)

// carryEvictions applies the evictions a generation record carries onto a log built again,
// as [statelog.EvictionTable.Carry] does: this table is keyed by the log too, and keeps no
// version beside its positions.
func carryEvictions(ctx context.Context, tx *sql.Tx, c applyContext, gates statelog.DecidedGates) (int, error) {
	if gates.Since > 0 {
		return 0, nil
	}
	rows := 0
	for _, e := range gates.Evicted {
		res, err := tx.ExecContext(ctx, `
			INSERT INTO tracker_evictions
				(node_id, log_stream, from_position, at, by, readmitted_position,
				 readmitted_at)
			VALUES (?,?,?,?,?,NULL,NULL)
			ON CONFLICT (node_id, log_stream) DO NOTHING`,
			e.Node, c.position.Stream, c.packed, store.EncodeTime(e.At), e.By)
		if err != nil {
			return 0, fmt.Errorf("worklet: carry the eviction of node %s at %s: %w", e.Node, c.position, err)
		}
		n, err := affected(res)
		if err != nil {
			return 0, err
		}
		rows += n
	}
	return rows, nil
}

// SetEvictions leaves exactly evicted, for a reanchor ([statelog.EvictionProbe]).
func (Domain) SetEvictions(ctx context.Context, tx *sql.Tx, stream string, evicted []statelog.EvictionRow) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM tracker_evictions WHERE log_stream = ?`, stream); err != nil {
		return fmt.Errorf("worklet: drop the evictions %s's rows hold: %w", stream, err)
	}
	for _, e := range evicted {
		back := sql.NullInt64{Int64: int64(e.Readmitted), Valid: e.Back}
		backAt := sql.NullInt64{Int64: store.EncodeTime(e.At), Valid: e.Back}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO tracker_evictions
				(node_id, log_stream, from_position, at, by, readmitted_position,
				 readmitted_at)
			VALUES (?,?,?,?,?,?,?)`,
			e.NodeID, stream, int64(e.From), store.EncodeTime(e.At), e.By, back, backAt); err != nil {
			return fmt.Errorf("worklet: set the eviction of node %s: %w", e.NodeID, err)
		}
	}
	return nil
}
