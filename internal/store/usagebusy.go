package store

import (
	"context"
	"encoding/json"
	"fmt"
	"time"
)

// A day's busy time is the part of every kept turn segment's span inside it,
// each segment's own `turn_completed` stating its start and span, and a live
// one's counted until the store holds that record (ADR-0202).

// RunningSegment is one turn segment this node runs, named as its
// `agent_turn_started` names it; EndedAt is its measured end, zero while it runs.
type RunningSegment struct {
	TurnID, AgentID, Handle, Role string
	StartedAt, EndedAt            time.Time
}

// segmentSpan is what a completion's segment columns hold (node/0074): its
// start in the store's microseconds and its span; zero for every other row.
type segmentSpan struct{ start, ms int64 }

// segmentSpanFor is a row's segment: a `turn_completed`'s start and span, read
// from its payload's keys as [repoReadFor] reads its.
func segmentSpanFor(eventType string, payload []byte) segmentSpan {
	if eventType != turnCompleted {
		return segmentSpan{}
	}
	var body struct {
		StartedAt  time.Time `json:"started_at"`
		DurationMS int64     `json:"duration_ms"`
	}
	if err := json.Unmarshal(payload, &body); err != nil || body.StartedAt.IsZero() || body.DurationMS <= 0 {
		return segmentSpan{}
	}
	return segmentSpan{start: EncodeTime(body.StartedAt), ms: body.DurationMS}
}

// busyIn is the part of a segment of spanMS starting at start (microseconds)
// in [from, to): its milliseconds since start, cut at each bound and held to
// the span, so its parts over abutting days sum to exactly spanMS.
func busyIn(start, spanMS, from, to int64) time.Duration {
	at := func(t int64) int64 { return min(max(floorDiv(t-start, 1000), 0), spanMS) }
	return time.Duration(at(to)-at(from)) * time.Millisecond
}

// segmentBranches are the predicates on a row `e` that find every segment
// overlapping w, each a seek of a node/0074 index: one starting in the day's
// length before w or inside it, or one longer than that day which began before.
func segmentBranches(w UsageWindow) []usageBranch {
	start, end := EncodeTime(w.Start), EncodeTime(w.End)
	length := end - start
	overlaps := `e.segment_start + e.segment_ms * 1000 > ? AND e.turn_id != '' AND e.agent_id != '' AND ` +
		keptRowSQL
	return []usageBranch{
		{where: `e.segment_ms > 0 AND e.segment_start >= ? AND e.segment_start < ? AND ` + overlaps,
			args: []any{start - length, end, start}},
		{where: `e.segment_ms > 0 AND e.segment_ms > ? AND +e.segment_start < ? AND ` + overlaps,
			args: []any{floorDiv(length, 1000), start - length, start}},
	}
}

// usageBranch is one SELECT's predicate on a row `e` and its arguments.
type usageBranch struct {
	where string
	args  []any
}

// usageSegmentsSQL is the statement [DB.usageBusy] reads w's segments with:
// one row per (turn, start), so a segment recorded twice counts once.
func usageSegmentsSQL(w UsageWindow) (string, []any) {
	var selects []string
	var args []any
	for _, b := range segmentBranches(w) {
		selects = append(selects, `SELECT e.turn_id, e.agent_id, e.agent_role, e.segment_start, e.segment_ms,
		       COALESCE(json_extract(e.payload, '$.agent_handle'), '') AS handle
		  FROM crewlet_events AS e WHERE `+b.where)
		args = append(args, b.args...)
	}
	return `SELECT turn_id, MAX(agent_id), MAX(handle), MAX(agent_role), segment_start, MAX(segment_ms)
		  FROM (` + selects[0] + ` UNION ALL ` + selects[1] + `)
		 GROUP BY turn_id, segment_start`, args
}

// segmentKey is one segment: its run and its start in the store's microseconds.
type segmentKey struct {
	turn  string
	start int64
}

// usageBusy adds each seat's busy time in w: the part of every kept segment's
// span and of every live one's inside it. A live segment whose record the
// store holds counts by its record, and is named in held.
func (d *DB) usageBusy(ctx context.Context, w UsageWindow,
	seat func(string) *UsageSeat, name func(*UsageSeat, string, string)) (held []RunningSegment, err error) {

	from, to := EncodeTime(w.Start), EncodeTime(w.End)
	recorded := map[segmentKey]bool{}
	query, args := usageSegmentsSQL(w)
	rows, err := d.sql.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: read the usage day's turn segments: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var (
			turn, agent, handle, role string
			start, spanMS             int64
		)
		if err := rows.Scan(&turn, &agent, &handle, &role, &start, &spanMS); err != nil {
			return nil, fmt.Errorf("store: scan the usage day's turn segments: %w", err)
		}
		recorded[segmentKey{turn, start}] = true
		if busy := busyIn(start, spanMS, from, to); busy > 0 {
			s := seat(agent)
			name(s, handle, role)
			s.Turns.Busy += busy
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: read the usage day's turn segments: %w", err)
	}
	if w.Live == nil {
		return nil, nil
	}
	for _, r := range w.Live.Running {
		if recorded[segmentKey{r.TurnID, EncodeTime(r.StartedAt)}] {
			held = append(held, r)
			continue
		}
		if r.AgentID == "" {
			continue
		}
		// TO ITS MEASURED END ONCE DECIDED, as its record's duration_ms is
		// computed, so the record never states less than was counted.
		end := w.Live.Now
		if !r.EndedAt.IsZero() && r.EndedAt.Before(end) {
			end = r.EndedAt
		}
		spanMS := max(int64(end.Sub(r.StartedAt)/time.Millisecond), 0)
		if busy := busyIn(EncodeTime(r.StartedAt), spanMS, from, to); busy > 0 {
			s := seat(r.AgentID)
			name(s, r.Handle, r.Role)
			s.Turns.Busy += busy
		}
	}
	return held, nil
}
