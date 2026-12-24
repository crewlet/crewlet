package usage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
)

// ScheduleHistoryQuery is the newest rows of the schedules' history: one
// schedule's, named by all three parts of its identity, or the company's.
type ScheduleHistoryQuery struct {
	ScopeType, ScopeID, Name string

	// Limit is how many rows, a fold counting as one.
	Limit int
}

// ScheduleHistoryRow is one row of a schedule's history: a fire, or the fires
// it skipped in a row for one reason.
type ScheduleHistoryRow struct {
	// ScheduleRun is the fire, and in a fold the one due last.
	ScheduleRun

	// Count is how many fires the row stands for, one for a fire of its own,
	// and Since when the first of them was due.
	Count int
	Since time.Time
}

// skippedOutcomesSQL is the dispatch ledger's words for a fire it did not send
// (schedule.OutcomeSkippedCatchup, OutcomeSkippedPaused, OutcomeSkippedHeld),
// spelled here for [scheduleOutcomeFired]'s reason; TestEverySkipOfTheLedgerFolds
// holds them together. They are what folds: a superseded fire was sent, and has a
// trace of its own to follow.
const skippedOutcomesSQL = `('skipped_catchup', 'skipped_paused', 'skipped_held')`

// foldedSQL holds of a row that is not the first of its fold: the schedule's next
// newer fire that is its runner's, or has another outcome, is a skip like it. It
// is one seek a row, through `usage_schedule_runs_schedule_due_idx`.
const foldedSQL = `r.outcome IN ` + skippedOutcomesSQL + ` AND r.outcome = COALESCE((
		SELECT n.outcome FROM usage_schedule_runs AS n
		 WHERE n.scope_type = r.scope_type AND n.scope_id = r.scope_id AND n.name = r.name
		   AND n.scheduled_at >= r.scheduled_at
		   AND (n.scheduled_at > r.scheduled_at OR n.fired_at > r.fired_at OR n.fired_at = r.fired_at
		        AND (n.node > r.node OR n.node = r.node AND n.target > r.target))
		   AND (n.target = r.target OR n.outcome <> r.outcome)
		 ORDER BY n.scheduled_at, n.fired_at, n.node, n.target LIMIT 1), '')`

// ScheduleHistory reads the newest rows of the schedules' history, by when each
// fire was due, and whether older ones lie past them.
//
// FIRES SKIPPED IN A ROW ARE ONE ROW: ONE SCHEDULE's, to one runner under one
// outcome, whatever other schedules' rows lie between them, until any other
// outcome of the schedule. As rows of their own, a weekend's misses of a schedule
// due every five minutes are the whole page.
//
// FOLDED BY THE QUERY ([foldedSQL]), so its limit counts folds, and each fold on
// the page is counted to its own end there too. Handed to Go to be folded, a
// hundred thousand skips took more than twice as long, on every poll of the page.
func ScheduleHistory(ctx context.Context, estate Estate, q ScheduleHistoryQuery) (
	[]ScheduleHistoryRow, bool, error) {

	query, args, invalid := scheduleHistorySQL(q)
	if invalid != nil {
		return nil, false, invalid
	}
	var out []ScheduleHistoryRow
	var more bool
	err := estate.Read(ctx, func(tx *sql.Tx) error {
		out, more = nil, false
		var newest []ScheduleRun
		if err := eachRun(ctx, tx, query, args, func(r ScheduleRun) bool {
			newest = append(newest, r)
			return true
		}); err != nil {
			return err
		}
		held := statelog.RowsOf(ctx)
		for _, run := range newest {
			if len(out) == q.Limit {
				more = true
				return nil
			}
			row, err := foldOf(ctx, tx, run)
			if err != nil {
				return err
			}
			if !held.TakeEncoded(row) {
				more = true
				return nil
			}
			out = append(out, row)
		}
		return nil
	})
	if err != nil {
		return nil, false, fmt.Errorf("usage: read the schedules' history: %w", err)
	}
	return out, more, nil
}

// foldOf is the row that stands for newest and every fire skipped in a row with
// it before it. Two nodes that each recorded one skip hold it under one due time,
// and it counts once.
func foldOf(ctx context.Context, tx *sql.Tx, newest ScheduleRun) (ScheduleHistoryRow, error) {
	row := ScheduleHistoryRow{ScheduleRun: newest, Count: 1, Since: newest.ScheduledAt}
	if !strings.Contains(skippedOutcomesSQL, "'"+newest.Outcome+"'") {
		return row, nil
	}
	last := dueKeyOf(newest)
	var end dueKey
	err := tx.QueryRowContext(ctx, foldEndSQL, append(append(last.schedule(), newest.Outcome), last.bound()...)...).
		Scan(&end.due, &end.fired, &end.node, &end.target)
	ended := err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return row, err
	}
	query, args := foldSQL, append(append(last.schedule(), newest.Target, newest.Outcome), last.due)
	if ended {
		query, args = query+` AND `+newerSQL, append(args, end.bound()...)
	}
	var since int64
	if err := tx.QueryRowContext(ctx, query, args...).Scan(&row.Count, &since); err != nil {
		return row, err
	}
	row.Since = store.DecodeTime(since)
	return row, nil
}

// dueKey is where a fire stands in its schedule's history, newest due last: the
// columns `usage_schedule_runs_schedule_due_idx` orders one schedule by.
type dueKey struct {
	of           ScheduleRun
	due, fired   int64
	node, target string
}

func dueKeyOf(r ScheduleRun) dueKey {
	return dueKey{of: r, due: store.EncodeTime(r.ScheduledAt), fired: store.EncodeTime(r.FiredAt.Shown()),
		node: r.Node, target: r.Target}
}

func (k dueKey) schedule() []any { return []any{k.of.ScopeType, k.of.ScopeID, k.of.Name} }

// bound is k as [olderSQL] and [newerSQL] take it.
func (k dueKey) bound() []any {
	return []any{k.due, k.due, k.fired, k.fired, k.node, k.node, k.target}
}

const (
	olderSQL = `scheduled_at <= ? AND (scheduled_at < ? OR fired_at < ? OR fired_at = ?
		AND (node < ? OR node = ? AND target < ?))`
	newerSQL = `scheduled_at >= ? AND (scheduled_at > ? OR fired_at > ? OR fired_at = ?
		AND (node > ? OR node = ? AND target > ?))`

	// foldEndSQL is the fire that ends a fold: the schedule's newest one older
	// than the fold's last whose outcome is another.
	foldEndSQL = `
	SELECT scheduled_at, fired_at, node, target FROM usage_schedule_runs
	 WHERE scope_type = ? AND scope_id = ? AND name = ? AND outcome <> ? AND ` + olderSQL + `
	 ORDER BY scheduled_at DESC, fired_at DESC, node DESC, target DESC LIMIT 1`

	// foldSQL counts a fold from its last fire back, to the fire that ended it
	// where [newerSQL] is joined to it.
	foldSQL = `
	SELECT COUNT(DISTINCT scheduled_at), MIN(scheduled_at) FROM usage_schedule_runs
	 WHERE scope_type = ? AND scope_id = ? AND name = ? AND target = ? AND outcome = ?
	   AND scheduled_at <= ?`
)

// scheduleHistorySQL is the statement [ScheduleHistory] pages with, and its
// arguments: each fold's newest fire and every other one, newest due first, and
// one more than the page, to say whether there are more.
func scheduleHistorySQL(q ScheduleHistoryQuery) (string, []any, error) {
	if q.Limit < 1 {
		return "", nil, fmt.Errorf("usage: a page of history is at least one row, not %d", q.Limit)
	}
	args := fireOutcomeArgs()
	where, order := "", "scheduled_at DESC, fired_at DESC, node DESC, scope_type DESC, "+
		"scope_id DESC, name DESC, target DESC"
	switch named := q.ScopeType != "" || q.ScopeID != "" || q.Name != ""; {
	case named && (q.ScopeType == "" || q.ScopeID == "" || q.Name == ""):
		return "", nil, fmt.Errorf("usage: a schedule is named by its scope type, "+
			"scope id and name together, and this read names %q/%q/%q",
			q.ScopeType, q.ScopeID, q.Name)
	case named:
		// The columns one schedule fixes order nothing in its page, and named
		// in the order they made the planner sort it.
		where, order = "scope_type = ? AND scope_id = ? AND name = ? AND ",
			"scheduled_at DESC, fired_at DESC, node DESC, target DESC"
		args = append(args, q.ScopeType, q.ScopeID, q.Name)
	}
	return scheduleRunColumns + " WHERE " + where + "NOT (" + foldedSQL + ") ORDER BY " + order + " LIMIT ?",
		append(args, q.Limit+1), nil
}
