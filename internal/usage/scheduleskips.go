package usage

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
)

// ScheduleSkipsQuery is the fires recorded skipped from From to To, both
// inclusive, under one of the dispatch ledger's words for a skip.
type ScheduleSkipsQuery struct {
	From, To time.Time
	Outcome  string
}

// ScheduleSkips is how many fires of one schedule one runner skipped, none
// naming a runner where nobody held the minute.
type ScheduleSkips struct {
	ScopeType, ScopeID, Name, Target string
	Count                            int
}

// scheduleSkipsSQL is [CountScheduleSkips]' statement, through
// `usage_schedule_runs_newest_idx`. A skip two nodes recorded is one due time,
// and counts once.
const scheduleSkipsSQL = `
	SELECT scope_type, scope_id, name, target, COUNT(DISTINCT scheduled_at)
	  FROM usage_schedule_runs
	 WHERE fired_at >= ? AND fired_at <= ? AND outcome = ?
	 GROUP BY scope_type, scope_id, name, target
	 ORDER BY scope_type, scope_id, name, target`

// CountScheduleSkips counts the schedules' skipped fires, every data node's.
//
// COUNTED BY THE QUERY: one night a schedule due every minute was not run is five
// hundred rows and one line of this answer, which grows with the schedules a
// company declares and never with how long its engine was down.
func CountScheduleSkips(ctx context.Context, estate Estate, q ScheduleSkipsQuery) ([]ScheduleSkips, error) {
	var out []ScheduleSkips
	err := estate.Read(ctx, func(tx *sql.Tx) error {
		out = nil
		rows, err := tx.QueryContext(ctx, scheduleSkipsSQL, store.EncodeTime(q.From), store.EncodeTime(q.To), q.Outcome)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		held := statelog.RowsOf(ctx)
		for rows.Next() {
			var s ScheduleSkips
			if err := rows.Scan(&s.ScopeType, &s.ScopeID, &s.Name, &s.Target, &s.Count); err != nil {
				return err
			}
			if !held.TakeEncoded(s) {
				return pastAnswer("the schedules that skipped fires")
			}
			out = append(out, s)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("usage: count the fires the schedules skipped (%s): %w", q.Outcome, err)
	}
	return out, nil
}
