package worklet

import (
	"context"
	"database/sql"
	"fmt"
	"maps"
	"slices"

	"github.com/crewlet/crewlet/internal/statelog"
)

// TreeTask is one task of a tree, as a list of the work under one top-level task names it.
type TreeTask struct {
	Title string `json:"title" untrusted:"name"`
}

// SameTreeQuery asks which of the tasks Among names, by id, are under the same top-level task
// as the task Of.
type SameTreeQuery struct {
	Of    string
	Among []string
	Fresh statelog.Freshness
}

// MaxSameTree is how many tasks one [Reader.SameTree] is asked about: two hundred, the bound
// of [Reader.TurnPlaces], which is asked by run as this is.
const MaxSameTree = 200

// SameTree is which of q's tasks are under the same top-level task as [SameTreeQuery.Of], at
// any depth and that top-level task among them, by id. The task itself is not one of them,
// and neither is a removed one.
//
// ASKED ABOUT TASKS THE CALLER NAMES, never "every task of the tree": a tree holds the work
// of months, and what is asked of it is which of the few being worked on now are in it.
func (r *Reader) SameTree(ctx context.Context, q SameTreeQuery) (map[string]TreeTask, error) {
	if q.Fresh.Level == "" {
		return nil, fmt.Errorf("worklet: this read of a task's tree names no level; a surface resolves an " +
			"absent read_level to its own default before it reads")
	}
	var ids []string
	for _, id := range q.Among {
		if id != "" && id != q.Of && !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	if len(ids) > MaxSameTree {
		return nil, invalid("name at most %d tasks, not %d", MaxSameTree, len(ids))
	}
	out := map[string]TreeTask{}
	if q.Of == "" || len(ids) == 0 {
		return out, nil
	}
	_, err := r.log.Read(ctx, q.Fresh.Query(
		statelog.ScopeSet{Paths: []string{pathDomain}}.Normalised(), true), func(tx *sql.Tx) error {
		return readSameTree(ctx, tx, q.Of, ids, out)
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// sameTreeStatement is [readSameTree]'s read of n tasks, each by its key, named for the plan
// test.
//
// THE TREES ARE COMPARED IN GO: asked for one top-level task's in SQL, the planner seeks no
// id of the list and walks every task the company has.
func sameTreeStatement(n int) string {
	return `SELECT id, root_id, title, removed_at IS NOT NULL FROM tracker_tasks WHERE id IN (` +
		placeholders(n) + `)`
}

func readSameTree(ctx context.Context, tx *sql.Tx, of string, ids []string, out map[string]TreeTask) error {
	args := []any{of}
	for _, id := range ids {
		args = append(args, id)
	}
	rows, err := tx.QueryContext(ctx, sameTreeStatement(len(args)), args...)
	if err != nil {
		return fmt.Errorf("worklet: read which of %d tasks are in the tree of %s: %w", len(ids), of, err)
	}
	defer func() { _ = rows.Close() }()
	roots, tree := map[string]string{}, ""
	for rows.Next() {
		var (
			id, root string
			task     TreeTask
			removed  bool
		)
		if err := rows.Scan(&id, &root, &task.Title, &removed); err != nil {
			return fmt.Errorf("worklet: scan a task in the tree of %s: %w", of, err)
		}
		switch {
		case id == of:
			tree = root
		case !removed:
			roots[id], out[id] = root, task
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("worklet: read which of %d tasks are in the tree of %s: %w", len(ids), of, err)
	}
	maps.DeleteFunc(out, func(id string, _ TreeTask) bool { return tree == "" || roots[id] != tree })
	return nil
}
