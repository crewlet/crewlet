package usage

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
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

// ScheduleHistory reads the newest rows of the schedules' history, by when each
// fire was due, and whether older ones lie past them.
//
// FIRES SKIPPED IN A ROW ARE ONE ROW: ONE SCHEDULE's, to one runner under one
// outcome, whatever other schedules' rows lie between them, until any other
// outcome of the schedule. As rows of their own, a weekend's misses of a schedule
// due every five minutes are the whole page.
//
// STEPPED FROM FOLD TO FOLD, never through one: the history is as many [line]s as
// there are schedules, runners and outcomes, each in due order in the index, and
// a page merges them from their newest ends. So the limit counts folds, and a
// seat paused for the whole horizon costs a few seeks and the count of its fold:
// 40 ms for one due every five minutes, and half a ms for a schedule that ran.
func ScheduleHistory(ctx context.Context, estate Estate, q ScheduleHistoryQuery) (
	[]ScheduleHistoryRow, bool, error) {

	named := []any{q.ScopeType, q.ScopeID, q.Name}
	switch parts := len(slices.DeleteFunc(slices.Clone(named), func(p any) bool { return p == "" })); {
	case q.Limit < 1:
		return nil, false, fmt.Errorf("usage: a page of history is at least one row, not %d", q.Limit)
	case parts == 0:
		named = nil
	case parts < len(named):
		return nil, false, fmt.Errorf("usage: a schedule is named by its scope type, "+
			"scope id and name together, and this read names %q/%q/%q", q.ScopeType, q.ScopeID, q.Name)
	}
	var out []ScheduleHistoryRow
	var more bool
	err := estate.Read(ctx, func(tx *sql.Tx) error {
		out, more = nil, false
		held := statelog.RowsOf(ctx)
		h := history{tx: tx, seeks: map[string]*sql.Stmt{}}
		defer h.close()
		lines, err := h.lines(ctx, named)
		if err != nil {
			return err
		}
		for len(lines) > 0 {
			i := newestLine(lines)
			if len(out) == q.Limit {
				more = true
				return nil
			}
			row, next, err := h.foldAt(ctx, lines, i)
			if err != nil {
				return err
			}
			if !held.TakeEncoded(row) {
				more = true
				return nil
			}
			out = append(out, row)
			if next == nil {
				lines = slices.Delete(lines, i, i+1)
			} else {
				lines[i] = *next
			}
		}
		return nil
	})
	if err != nil {
		return nil, false, fmt.Errorf("usage: read the schedules' history: %w", err)
	}
	return out, more, nil
}

// line is one schedule's fires to one runner under one recorded outcome, read
// from its newest end: where the reading stands. Its columns are
// `usage_schedule_runs_line_idx`'s, in the index's order.
type line struct {
	scopeType, scopeID, name string
	outcome, target          string
	due, fired               int64
	node                     string
}

// identity is what names the line, in the index's order.
func (l line) identity() []any { return []any{l.scopeType, l.scopeID, l.name, l.outcome, l.target} }

// older compares where two lines stand by when their fires were due, then by when
// they were recorded, and then by the rest of a row's identity.
func (l line) older(m line) int {
	return cmp.Or(cmp.Compare(l.due, m.due), cmp.Compare(l.fired, m.fired), cmp.Compare(l.node, m.node),
		cmp.Compare(l.scopeType, m.scopeType), cmp.Compare(l.scopeID, m.scopeID),
		cmp.Compare(l.name, m.name), cmp.Compare(l.target, m.target))
}

func newestLine(lines []line) int {
	newest := 0
	for i := range lines {
		if lines[i].older(lines[newest]) > 0 {
			newest = i
		}
	}
	return newest
}

// foldAt is the row at the newest line's place, the fire itself or the fold it is
// the last of, and where the line goes on after it, nil where it ends.
//
// A FOLD ENDS AT THE SCHEDULE'S NEWEST FIRE UNDER ANOTHER OUTCOME, and that is
// where another of its lines stands: every one of theirs newer than this fire is
// on the page already.
func (h history) foldAt(ctx context.Context, lines []line, i int) (ScheduleHistoryRow, *line, error) {
	at := lines[i]
	row := ScheduleHistoryRow{Count: 1}
	if err := eachRun(ctx, h.tx, lineFireSQL, append(append(fireOutcomeArgs(), at.identity()...), at.due, at.fired, at.node),
		func(r ScheduleRun) bool { row.ScheduleRun, row.Since = r, r.ScheduledAt; return false }); err != nil {
		return row, nil, err
	}
	if !strings.Contains(skippedOutcomesSQL, "'"+at.outcome+"'") {
		next, err := h.seek(ctx, lineOlderSQL, append(at.identity(), at.before(at)...))
		return row, next, err
	}
	var end *line
	for j := range lines {
		if l := &lines[j]; l.scopeType == at.scopeType && l.scopeID == at.scopeID && l.name == at.name &&
			l.outcome != at.outcome && (end == nil || l.older(*end) > 0) {
			end = l
		}
	}
	count, args := lineCountSQL, append(at.identity(), at.due)
	if end != nil {
		count, args = count+lineNewerSQL, append(args, at.before(*end)...)
	}
	// Two nodes that each recorded one skip hold it under one due time, and it
	// counts once.
	var since int64
	if err := h.tx.QueryRowContext(ctx, count, args...).Scan(&row.Count, &since); err != nil {
		return row, nil, err
	}
	row.Since = store.DecodeTime(since)
	if end == nil {
		return row, nil, nil
	}
	next, err := h.seek(ctx, lineOlderSQL, append(at.identity(), at.before(*end)...))
	return row, next, err
}

// before is where end stands, as [lineOlderSQL] and [lineNewerSQL] bind it to a
// fire of l: by the targets too, which each line has one of.
func (l line) before(end line) []any {
	return []any{end.due, end.due, end.fired, end.fired, end.node, end.node, l.target, end.target}
}

// lines is every line of the named schedule, or of the company, each at its
// newest fire: one seek a line, and one more wherever a schedule, a scope or a
// kind of scope has no further one.
func (h history) lines(ctx context.Context, named []any) ([]line, error) {
	last, err := h.seek(ctx, lineHeadSQL(len(named), false), named)
	var out []line
	for err == nil && last != nil {
		out = append(out, *last)
		is := last.identity()
		last = nil
		for same := len(is) - 1; err == nil && last == nil && same >= len(named); same-- {
			last, err = h.seek(ctx, lineHeadSQL(same, true), is[:same+1])
		}
	}
	return out, err
}

// history is one read of the schedules' history: its transaction, and its seeks
// prepared, since a page makes a few for every line.
type history struct {
	tx    *sql.Tx
	seeks map[string]*sql.Stmt
}

func (h history) close() {
	for _, seek := range h.seeks {
		_ = seek.Close()
	}
}

// seek is the one line query answers, nil where it answers none.
func (h history) seek(ctx context.Context, query string, args []any) (*line, error) {
	prepared, ok := h.seeks[query]
	if !ok {
		var err error
		if prepared, err = h.tx.PrepareContext(ctx, query); err != nil {
			return nil, err
		}
		h.seeks[query] = prepared
	}
	var l line
	err := prepared.QueryRowContext(ctx, args...).Scan(&l.scopeType, &l.scopeID, &l.name, &l.outcome, &l.target,
		&l.due, &l.fired, &l.node)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, nil
	case err != nil:
		return nil, err
	}
	return &l, nil
}

const (
	lineIndex   = ` INDEXED BY usage_schedule_runs_line_idx `
	lineColumns = `
	SELECT scope_type, scope_id, name, outcome, target, scheduled_at, fired_at, node
	  FROM usage_schedule_runs` + lineIndex
	ofLine = `WHERE scope_type = ? AND scope_id = ? AND name = ? AND outcome = ? AND target = ?`

	// lineOlderSQL is a line's newest fire before a place in its schedule's
	// history, and lineNewerSQL holds of its fires after one ([line.before]).
	lineOlderSQL = lineColumns + ofLine + ` AND scheduled_at <= ? AND (scheduled_at < ? OR fired_at < ?
		OR fired_at = ? AND (node < ? OR node = ? AND ? < ?))
	 ORDER BY scheduled_at DESC, fired_at DESC, node DESC LIMIT 1`
	lineNewerSQL = ` AND scheduled_at >= ? AND (scheduled_at > ? OR fired_at > ?
		OR fired_at = ? AND (node > ? OR node = ? AND ? > ?))`

	// lineCountSQL counts a line's fires from one due time back, to the end of
	// their fold where [lineNewerSQL] is joined to it.
	lineCountSQL = `
	SELECT COUNT(DISTINCT scheduled_at), MIN(scheduled_at) FROM usage_schedule_runs` + lineIndex +
		ofLine + ` AND scheduled_at <= ?`

	// lineFireSQL is the fire a line stands at.
	lineFireSQL = scheduleRunColumns + lineIndex + `WHERE r.scope_type = ? AND r.scope_id = ? AND r.name = ?
	   AND r.outcome = ? AND r.target = ? AND r.scheduled_at = ? AND r.fired_at = ? AND r.node = ?`
)

// lineHeadSQL is the last line, in the index's order, of those that share its
// first same columns, at its newest fire; with below, the last whose next column
// is under a value.
func lineHeadSQL(same int, below bool) string {
	columns := []string{"scope_type", "scope_id", "name", "outcome", "target", "scheduled_at", "fired_at", "node"}
	where := ""
	for i, c := range columns[:same] {
		where += []string{"WHERE ", " AND "}[min(i, 1)] + c + " = ?"
	}
	if below {
		where += []string{"WHERE ", " AND "}[min(same, 1)] + columns[same] + " < ?"
	}
	return lineColumns + where + "\n\t ORDER BY " + strings.Join(columns[same:], " DESC, ") + " DESC LIMIT 1"
}
