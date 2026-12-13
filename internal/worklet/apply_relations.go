package worklet

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/crewlet/crewlet/internal/store"
)

// The applier's statements over a task's relation rows and the dependency
// mirror, outside the query grammar, named so the plan gate plans the
// statement that runs rather than a copy. They live in an apply file because
// the store's exclusivity gate admits a tracker write from the applier's files
// alone.

// The statements a task's relations and their mirror are written with, named
// for the plan test: each relation row one-sided unless its blocker's mirror
// row already lists the task (a probe of that one row by its key), and the
// mirror rows the blocker's own commit writes.
const (
	relationsInsertPrefix = `
				INSERT INTO tracker_relations
					(task_id, other_id, kind, derived, one_sided,
					 one_sided_final, note, created_at, broker_at)
				VALUES`
	relationsInsertRow = `(?,?,?,0,
					CASE WHEN ? = 'waiting_on' AND NOT EXISTS (
						SELECT 1 FROM tracker_task_dependents d
						WHERE d.task_id = ? AND d.dependent_id = ?)
					THEN 1 ELSE 0 END, ?, ?, ?, ?)`
	relationsInsertConflict = `ON CONFLICT (task_id, other_id, kind) DO UPDATE SET
					one_sided = excluded.one_sided,
					one_sided_final = excluded.one_sided_final,
					note = excluded.note`
	mirrorInsertPrefix   = `INSERT INTO tracker_task_dependents (task_id, dependent_id) VALUES`
	mirrorInsertRow      = `(?,?)`
	mirrorInsertConflict = `ON CONFLICT (task_id, dependent_id) DO NOTHING`
)

// relationStampsStatement reads a task's edges' broker instants before
// [Applier.explodeTask] clears them, named for the plan test: each edge keeps
// the instant of the first record that carried it ([relationStamps]).
const relationStampsStatement = `
		SELECT other_id, kind, broker_at FROM tracker_relations WHERE task_id = ?`

// rejudgeEdgesStatement is [Applier.maintainDeps]' re-judgement of every
// edge waiting on a blocker, named for the plan test: the edges found by
// their other end through the reverse edge's index, each against the
// blocker's mirror row for it, by that row's key.
const rejudgeEdgesStatement = `
		UPDATE tracker_relations SET one_sided =
			CASE WHEN EXISTS (SELECT 1 FROM tracker_task_dependents d
			                  WHERE d.task_id = ? AND d.dependent_id = tracker_relations.task_id)
			THEN 0 ELSE 1 END
		WHERE other_id = ? AND kind = 'waiting_on'`

// The statements [othersNaming] reads with, named for the plan test: the tasks
// whose relations name the purged task, through the reverse edge's index, and
// the blockers whose mirror lists it, through the mirror's reverse index.
const (
	relatingStatement = `
		SELECT DISTINCT task_id FROM tracker_relations
		WHERE other_id = ? AND task_id <> ?`
	mirroringStatement = `
		SELECT task_id FROM tracker_task_dependents
		WHERE dependent_id = ? AND task_id <> ?`
)

// relationEdge is one relation row's identity under its task: the edge's
// (Kind, Other), as [RelationIntent.resolve] matches it.
type relationEdge struct{ other, kind string }

// relationStamps reads the broker instant each of a task's edges already
// holds, for [Applier.explodeTask] to keep across its clear-and-rewrite.
//
// THE FIRST CARRYING RECORD'S INSTANT, never this one's: the one-sided repair
// ages an edge from when the log took it ([OneSidedRepairAge]), and a touch
// re-stamping it would postpone that repair for as long as the task is busy.
// A pure function of the log prefix, as [effectiveAt] is, so every node keeps
// the same value: an edge removed and added again is a new row, stamped anew.
func relationStamps(ctx context.Context, tx *sql.Tx, taskID string) (map[relationEdge]int64, error) {
	rows, err := tx.QueryContext(ctx, relationStampsStatement, taskID)
	if err != nil {
		return nil, fmt.Errorf("worklet: read task %s's edge instants: %w", taskID, err)
	}
	defer func() { _ = rows.Close() }()
	stamps := map[relationEdge]int64{}
	for rows.Next() {
		var edge relationEdge
		var at int64
		if err := rows.Scan(&edge.other, &edge.kind, &at); err != nil {
			return nil, fmt.Errorf("worklet: read one of task %s's edge instants: %w", taskID, err)
		}
		stamps[edge] = at
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("worklet: read task %s's edge instants: %w", taskID, err)
	}
	return stamps, nil
}

// edgeInstants answers the broker instant each of task's edges is written
// with: the one its row already holds ([relationStamps]), else this record's.
func edgeInstants(ctx context.Context, tx *sql.Tx, task Task, c applyContext) (func(Relation) int64, error) {
	broker, err := effectiveOf(c)
	if err != nil {
		return nil, err
	}
	var stamps map[relationEdge]int64
	if len(task.Relations) > 0 {
		if stamps, err = relationStamps(ctx, tx, task.ID); err != nil {
			return nil, err
		}
	}
	return func(r Relation) int64 {
		if at, kept := stamps[relationEdge{other: r.Other, kind: string(r.Kind)}]; kept {
			return at
		}
		return store.EncodeTime(broker)
	}, nil
}
