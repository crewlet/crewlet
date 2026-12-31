package worklet

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"

	"github.com/crewlet/crewlet/internal/store"
)

// applyWatch records a watch's definition, a change of its result, or its end
// into `tracker_watches`, never into the item's row.
//
// IDEMPOTENT AND MONOTONIC: a definition lands once by its id, a result
// lands only on a running watch and only past the result it holds, and an
// end lands once; a record published twice, or a result that lost a race to
// a stop, writes nothing.
func (a *Applier) applyWatch(ctx context.Context, tx *sql.Tx, c applyContext) (int, error) {
	var rec WatchRecord
	if err := decodePayload(c.record.Mutation, &rec); err != nil {
		return 0, fmt.Errorf("worklet: decode the watch record at %s: %w", c.position, err)
	}
	if err := rec.check(); err != nil || rec.Task != c.subject().ID {
		return 0, fmt.Errorf("worklet: the watch record at %s names item %q on subject %s (%v): a "+
			"writer's bug, since the writer refuses both", c.position, rec.Task, c.subject(), err)
	}
	var res sql.Result
	var err error
	switch rec.Event {
	case WatchRegistered:
		spec := rec.Check
		res, err = tx.ExecContext(ctx, `
			INSERT INTO tracker_watches
				(id, task_id, seat, spec, every_seconds, until, wake_on, said, created_by,
				 created_at, log_seq, log_stream, log_generation, working_for)
			VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?)
			ON CONFLICT (id) DO NOTHING`,
			rec.Watch, rec.Task, rec.Seat, string(spec), rec.Every, store.EncodeTime(rec.Until.Shown()),
			string(rec.WakeOn), rec.Said, c.record.Actor, store.EncodeTime(c.authored()),
			c.packed, c.position.Stream, c.position.Generation, workingForColumn(c.record))
	case WatchChanged:
		result, encErr := json.Marshal(rec.Result)
		if encErr != nil {
			return 0, fmt.Errorf("worklet: encode watch %s's result: %w", rec.Watch, encErr)
		}
		// AN ERRORED RUN IS NO BASELINE: the first reading after it is.
		var first any = string(result)
		if rec.Result.Outcome == WatchRunErrored {
			first = nil
		}
		res, err = tx.ExecContext(ctx, `
			UPDATE tracker_watches
			SET first_result = COALESCE(first_result, ?), last_result = ?, last_at = ?,
			    log_seq = ?, log_stream = ?, log_generation = ?
			WHERE id = ? AND task_id = ? AND ended_at IS NULL AND (last_at IS NULL OR last_at < ?)`,
			first, string(result), store.EncodeTime(rec.Result.At),
			c.packed, c.position.Stream, c.position.Generation,
			rec.Watch, rec.Task, store.EncodeTime(rec.Result.At))
	case WatchEnded:
		var last any
		if rec.Result != nil {
			b, encErr := json.Marshal(rec.Result)
			if encErr != nil {
				return 0, fmt.Errorf("worklet: encode watch %s's result: %w", rec.Watch, encErr)
			}
			last = string(b)
		}
		res, err = tx.ExecContext(ctx, `
			UPDATE tracker_watches
			SET ended_at = ?, end_reason = ?, ended_by = ?, last_result = COALESCE(?, last_result),
			    log_seq = ?, log_stream = ?, log_generation = ?
			WHERE id = ? AND task_id = ? AND ended_at IS NULL`,
			store.EncodeTime(c.authored()), string(rec.End), rec.By, last,
			c.packed, c.position.Stream, c.position.Generation, rec.Watch, rec.Task)
	}
	if err != nil {
		return 0, fmt.Errorf("worklet: record watch %s at %s: %w", rec.Watch, c.position, err)
	}
	return affected(res)
}
