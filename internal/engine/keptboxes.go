package engine

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
	"github.com/crewlet/crewlet/internal/store"
)

// keptBoxes is this node's record of the boxes it keeps after their turn for
// their conversation's next turn ([sandbox.KeptBoxes]), in the node's own file
// (`kept_boxes`): only the node that ran a box reaches it (ADR-0204).
type keptBoxes struct {
	db *store.DB
}

// Keep implements [sandbox.KeptBoxes].
func (k keptBoxes) Keep(ctx context.Context, box sandbox.KeptBox) error {
	removed, err := json.Marshal(box.Removed)
	if err != nil {
		return fmt.Errorf("engine: encoding kept box %s's removed paths: %w", box.Box, err)
	}
	return k.db.Tx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO kept_boxes (box, seat, handle, turn, harness, placement,
			image_id, setup_key, bytes, kept_at, box_since, removed, removed_more, taken_by, gone, memory_launch)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (box) DO UPDATE SET seat = excluded.seat, handle = excluded.handle,
			turn = excluded.turn, harness = excluded.harness, placement = excluded.placement,
			image_id = excluded.image_id, setup_key = excluded.setup_key, bytes = excluded.bytes,
			kept_at = excluded.kept_at, box_since = excluded.box_since, removed = excluded.removed,
			removed_more = excluded.removed_more, taken_by = excluded.taken_by, gone = excluded.gone,
			memory_launch = excluded.memory_launch`,
			box.Box, box.Seat, box.Handle, box.Turn, box.Harness, string(box.Placement), box.ImageID,
			box.SetupKey, box.Bytes, store.EncodeTime(box.KeptAt), store.EncodeTime(box.BoxSince.Shown()),
			string(removed), box.RemovedMore, box.TakenBy, string(box.Gone), box.MemoryLaunch)
		return err
	})
}

// Take implements [sandbox.KeptBoxes]: one conditional update, which one
// taker's write alone changes, and where it changes nothing the record says
// why: its own reason, else another turn's take, or not kept where a release
// removed it.
func (k keptBoxes) Take(ctx context.Context, box, turn, by string) (executorkeep.BoxLoss, error) {
	var lost executorkeep.BoxLoss
	err := k.db.Tx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE kept_boxes SET taken_by = ?
			WHERE box = ? AND turn = ? AND taken_by = '' AND gone = ''`, by, box, turn)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n == 1 {
			return err
		}
		var gone string
		switch err := tx.QueryRowContext(ctx, `SELECT gone FROM kept_boxes WHERE box = ?`, box).Scan(&gone); {
		case errors.Is(err, sql.ErrNoRows):
			lost = executorkeep.BoxUnkept
		case err != nil:
			return err
		default:
			lost = cmp.Or(executorkeep.BoxLoss(gone), executorkeep.BoxTaken)
		}
		return nil
	})
	return lost, err
}

// List implements [sandbox.KeptBoxes].
func (k keptBoxes) List(ctx context.Context) ([]sandbox.KeptBox, error) {
	var out []sandbox.KeptBox
	err := k.db.Read(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT box, seat, handle, turn, harness, placement, image_id,
			setup_key, bytes, kept_at, box_since, removed, removed_more, taken_by, gone, memory_launch
			FROM kept_boxes`)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var (
				r                sandbox.KeptBox
				placement, gone  string
				removed          string
				keptAt, boxSince int64
			)
			if err := rows.Scan(&r.Box, &r.Seat, &r.Handle, &r.Turn, &r.Harness, &placement, &r.ImageID,
				&r.SetupKey, &r.Bytes, &keptAt, &boxSince, &removed, &r.RemovedMore, &r.TakenBy,
				&gone, &r.MemoryLaunch); err != nil {
				return err
			}
			if err := json.Unmarshal([]byte(removed), &r.Removed); err != nil {
				return fmt.Errorf("kept box %s's removed paths: %w", r.Box, err)
			}
			r.Placement, r.Gone = sandbox.Placement(placement), executorkeep.BoxLoss(gone)
			r.KeptAt, r.BoxSince = store.DecodeTime(keptAt), keptBoxSince(boxSince)
			out = append(out, r)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("engine: reading this node's kept boxes: %w", err)
	}
	return out, nil
}

// Forget implements [sandbox.KeptBoxes].
func (k keptBoxes) Forget(ctx context.Context, box sandbox.KeptBox) error {
	return k.db.Tx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM kept_boxes WHERE box = ?`, box.Box)
		return err
	})
}

// keptHeads answers [sandbox.ConversationHeads] from the conversation's head
// on the executor log, read at the level a turn's dispatch reads it.
type keptHeads struct {
	heads headReader
}

// ReadAfter implements [sandbox.ConversationHeads]: the head, which a turn
// keeping its box has not joined yet (its end is recorded after its box is
// kept), read the conversation after readThrough. Where either read names no
// position the keeping turn, ending last, is the later one ([readAfter]).
func (k keptHeads) ReadAfter(ctx context.Context, handle, conversation string, readThrough int64) (bool, error) {
	head, err := k.heads.Head(ctx, handle, conversation, statelog.Freshness{Level: statelog.ReadLinearizable})
	if err != nil {
		return false, err
	}
	if head.Session == nil || readThrough == 0 {
		return false, nil
	}
	return head.Session.ReadThrough.Packed() > readThrough, nil
}

// keptMeter records the node's kept boxes into its recorder
// ([sandbox.KeptMeter]). A nil recorder records nothing.
type keptMeter struct {
	metrics *metrics.Recorder
}

func (m keptMeter) NextTurnBox(outcome executorkeep.BoxOutcome, reason executorkeep.BoxLoss) {
	m.metrics.Add(metrics.ExecutorNextTurnBox, 1,
		metrics.Attrs{"outcome": string(outcome), "reason": string(reason)})
}

func (m keptMeter) KeptBytes(bytes int64) {
	m.metrics.Set(metrics.ExecutorKeptBoxesBytes, float64(bytes), nil)
}

func (m keptMeter) BoxSealed(base executorkeep.BoxBase, bytes int64) {
	m.metrics.ObserveValue(metrics.ExecutorBoxArchiveBytes, float64(bytes), metrics.Attrs{"base": string(base)})
}

func (m keptMeter) BoxRestored(base executorkeep.BoxBase, took time.Duration) {
	m.metrics.Observe(metrics.ExecutorBoxArchiveRestore, took, metrics.Attrs{"base": string(base)})
}

// keptBoxSince is a kept box's date as this node's file stores it: the runs
// bucket's stamp ([sandbox.PendingRun.BoxSince]), copied here when it was kept.
//
//coord:storeclock
func keptBoxSince(stored int64) coord.Stored[coord.InRuns] {
	return coord.StoredOn[coord.InRuns](store.DecodeTime(stored))
}
