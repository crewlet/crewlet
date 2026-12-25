package store

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/events/types"
)

// A day's busy time is the part of every kept turn segment's span inside it,
// each segment's own `turn_completed` stating its start and span, and a live
// one's counted until the store holds that record (ADR-0202).

// A day's WORKING time, which the totals' `busy_seconds` counts, is the part of
// every kept completion's working stretch inside it (ADR-0207): from the park
// the segment resumed from (types.TurnPark), or its own start on a turn's
// first, to its end, less what its run waited on a person. A live segment
// counts its stretch the same way, and a turn parked on a run whose seat this
// node holds counts its park to its listing's instant ([RunningPark]).

// RunningSegment is one turn segment this node runs, named as its
// `agent_turn_started` names it; EndedAt is its measured end, zero while it runs.
type RunningSegment struct {
	TurnID, AgentID, Handle, Role string
	StartedAt, EndedAt            time.Time

	// Park is the park the segment resumed from, as its record will state
	// it; nil on a turn's first segment.
	Park *types.TurnPark
}

// RunningPark is a turn parked on its run, whose seat this node holds, as the
// newest listing of the fleet's runs read it: working from its park to Until,
// that listing's instant, less what its run waited on a person.
type RunningPark struct {
	TurnID, AgentID, Handle, Role string
	Park                          types.TurnPark
	Until                         time.Time
}

// segmentSpan is what a completion's segment columns hold (node/0076, 0077):
// its start in the store's microseconds and its span, and its working stretch
// with the wait on a person inside it ([workStretch]); zero for every other row.
type segmentSpan struct {
	start, ms int64
	work      workStretch
}

// workStretch is a working stretch: its start in microseconds and length, and
// the part waited on a person, as milliseconds from its start.
type workStretch struct{ start, ms, waitFrom, waitMS int64 }

// stretchOf is the working stretch from a park (nil: the segment's own start)
// to a segment's end, both in the store's microseconds.
func stretchOf(park *types.TurnPark, started time.Time, end int64) workStretch {
	from := EncodeTime(started)
	if park != nil && !park.Since.IsZero() {
		from = min(EncodeTime(park.Since), from)
	}
	w := workStretch{start: from, ms: max(floorDiv(end-from, 1000), 0)}
	if park == nil || !park.PersonTo.After(park.PersonFrom) {
		return w
	}
	at := func(t time.Time) int64 { return min(max(floorDiv(EncodeTime(t)-from, 1000), 0), w.ms) }
	w.waitFrom = at(park.PersonFrom)
	w.waitMS = at(park.PersonTo) - w.waitFrom
	return w
}

// in is the stretch's working time in [from, to) in microseconds: its
// milliseconds there less the wait's, cut on one grid, so its parts over
// abutting days sum to exactly its length less its wait.
func (w workStretch) in(from, to int64) time.Duration {
	at := func(t int64) int64 { return min(max(floorDiv(t-w.start, 1000), 0), w.ms) }
	waited := func(t int64) int64 { return min(max(at(t), w.waitFrom), w.waitFrom+w.waitMS) }
	return time.Duration((at(to)-at(from))-(waited(to)-waited(from))) * time.Millisecond
}

// segmentSpanFor is a row's segment: a `turn_completed`'s start and span and
// its working stretch, read from its payload's keys as [repoReadFor] reads its.
func segmentSpanFor(eventType string, payload []byte) segmentSpan {
	if eventType != turnCompleted {
		return segmentSpan{}
	}
	var body struct {
		StartedAt  time.Time       `json:"started_at"`
		DurationMS int64           `json:"duration_ms"`
		Park       *types.TurnPark `json:"park"`
	}
	if err := json.Unmarshal(payload, &body); err != nil || body.StartedAt.IsZero() || body.DurationMS < 0 {
		return segmentSpan{}
	}
	var out segmentSpan
	if body.DurationMS > 0 {
		out.start, out.ms = EncodeTime(body.StartedAt), body.DurationMS
	}
	if work := stretchOf(body.Park, body.StartedAt, EncodeTime(body.StartedAt)+body.DurationMS*1000); work.ms > 0 {
		out.work = work
	}
	return out
}

// busyIn is the part of a segment of spanMS starting at start (microseconds)
// in [from, to): its milliseconds since start, cut at each bound and held to
// the span, so its parts over abutting days sum to exactly spanMS.
func busyIn(start, spanMS, from, to int64) time.Duration {
	at := func(t int64) int64 { return min(max(floorDiv(t-start, 1000), 0), spanMS) }
	return time.Duration(at(to)-at(from)) * time.Millisecond
}

// segmentBranches are the predicates on a row `e` that find every segment
// overlapping w, each a seek of a node/0076 index: one starting in the day's
// length before w or inside it, or one longer than that day which began before.
func segmentBranches(w UsageWindow) []usageBranch { return spanBranches(w, "segment") }

// workBranches are [segmentBranches] over the working stretches (node/0077).
func workBranches(w UsageWindow) []usageBranch { return spanBranches(w, "work") }

// spanBranches are the two seeks of one span's columns, `<col>_start` and
// `<col>_ms`, finding every span overlapping w.
func spanBranches(w UsageWindow, col string) []usageBranch {
	start, end := EncodeTime(w.Start), EncodeTime(w.End)
	length := end - start
	st, ms := "e."+col+"_start", "e."+col+"_ms"
	overlaps := st + ` + ` + ms + ` * 1000 > ? AND e.turn_id != '' AND e.agent_id != '' AND ` + w.counted()
	return []usageBranch{
		{where: ms + ` > 0 AND ` + st + ` >= ? AND ` + st + ` < ? AND ` + overlaps,
			args: []any{start - length, end, start}},
		{where: ms + ` > 0 AND ` + ms + ` > ? AND +` + st + ` < ? AND ` + overlaps,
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

// usageWorkSQL is the statement [DB.usageBusy] reads w's working stretches
// with: one row per (turn, stretch start), so a record stated twice counts once.
func usageWorkSQL(w UsageWindow) (string, []any) {
	var selects []string
	var args []any
	for _, b := range workBranches(w) {
		selects = append(selects, `SELECT e.turn_id, e.agent_id, e.agent_role, e.work_start, e.work_ms,
		       e.wait_from_ms, e.wait_ms, COALESCE(json_extract(e.payload, '$.agent_handle'), '') AS handle
		  FROM crewlet_events AS e WHERE `+b.where)
		args = append(args, b.args...)
	}
	return `SELECT turn_id, MAX(agent_id), MAX(handle), MAX(agent_role), work_start, MAX(work_ms),
		       MAX(wait_from_ms), MAX(wait_ms)
		  FROM (` + selects[0] + ` UNION ALL ` + selects[1] + `)
		 GROUP BY turn_id, work_start`, args
}

// segmentKey is one segment: its run and its start in the store's microseconds.
type segmentKey struct {
	turn  string
	start int64
}

// usageBusy adds each seat's busy time in w: the part of every kept segment's
// span and of every live one's inside it. A live segment whose record the
// store holds counts by its record, and is named in held. Each counts from where w's
// life began ([UsageWindow.lived]).
func (d *DB) usageBusy(ctx context.Context, w UsageWindow,
	seat func(string) *UsageSeat, name func(*UsageSeat, string, string)) (held []RunningSegment, err error) {

	w, some := w.lived()
	if !some {
		return nil, nil
	}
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
		if err = rows.Scan(&turn, &agent, &handle, &role, &start, &spanMS); err != nil {
			return nil, fmt.Errorf("store: scan the usage day's turn segments: %w", err)
		}
		recorded[segmentKey{turn, start}] = true
		if busy := busyIn(start, spanMS, from, to); busy > 0 {
			s := seat(agent)
			name(s, handle, role)
			s.Turns.Busy += busy
		}
	}
	if err = rows.Err(); err != nil {
		return nil, fmt.Errorf("store: read the usage day's turn segments: %w", err)
	}
	worked, err := d.usageWork(ctx, w, seat, name)
	if err != nil {
		return nil, err
	}
	if w.Live == nil {
		return nil, nil
	}
	parkedOn := map[string]bool{}
	for _, r := range w.Live.Running {
		parkedOn[r.TurnID] = true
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
		busy := busyIn(EncodeTime(r.StartedAt), spanMS, from, to)
		working := stretchOf(r.Park, r.StartedAt, EncodeTime(r.StartedAt)+spanMS*1000).in(from, to)
		if busy > 0 || working > 0 {
			s := seat(r.AgentID)
			name(s, r.Handle, r.Role)
			s.Turns.Busy += busy
			s.Turns.Working += working
		}
	}
	for _, p := range w.Live.Parked {
		// A PARK ITS RECORD OR A LIVE SEGMENT ALREADY STATES counts by that.
		if p.AgentID == "" || parkedOn[p.TurnID] || worked[segmentKey{p.TurnID, EncodeTime(p.Park.Since)}] {
			continue
		}
		park := p.Park
		if park.PersonTo.IsZero() && !park.PersonFrom.IsZero() {
			park.PersonTo = p.Until
		}
		if working := stretchOf(&park, p.Until, EncodeTime(p.Until)).in(from, to); working > 0 {
			s := seat(p.AgentID)
			name(s, p.Handle, p.Role)
			s.Turns.Working += working
		}
	}
	return held, nil
}

// usageWork adds each seat's working time in w from the kept completions'
// stretches, and answers the stretches it read, by (turn, start).
func (d *DB) usageWork(ctx context.Context, w UsageWindow,
	seat func(string) *UsageSeat, name func(*UsageSeat, string, string)) (map[segmentKey]bool, error) {

	from, to := EncodeTime(w.Start), EncodeTime(w.End)
	worked := map[segmentKey]bool{}
	query, args := usageWorkSQL(w)
	rows, err := d.sql.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: read the usage day's working stretches: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var (
			turn, agent, handle, role string
			work                      workStretch
		)
		if err := rows.Scan(&turn, &agent, &handle, &role, &work.start, &work.ms, &work.waitFrom,
			&work.waitMS); err != nil {
			return nil, fmt.Errorf("store: scan the usage day's working stretches: %w", err)
		}
		worked[segmentKey{turn, work.start}] = true
		if working := work.in(from, to); working > 0 {
			s := seat(agent)
			name(s, handle, role)
			s.Turns.Working += working
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: read the usage day's working stretches: %w", err)
	}
	return worked, nil
}
