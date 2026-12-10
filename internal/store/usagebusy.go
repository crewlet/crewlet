package store

import (
	"context"
	"fmt"
	"math"
	"time"
)

// # Busy time is counted a segment at a time, on the days its seconds fall on
//
// A turn holds a seat for one span per segment: from its start to its park or
// its end. The time it is parked on its executor or a person holds none. Each
// segment's own completion record (`turn_completed`, parked or ending) states
// its start and its span, and is kept by exactly one data node, so a day's busy
// time is the part of every kept segment's span that falls inside it, and a
// segment that crossed midnight counts on both days. The turn's tally states the
// sum of the same spans, so once a turn ends its days hold exactly its duration.

// A SEGMENT STILL RUNNING has no completion yet. The node running it hands its
// start in ([UsageWindow.Live]), the instant its `agent_turn_started` record
// states, and it counts up to [UsageLive.Now]; its completion then states a
// span at least as long, so no day it touched is derived smaller. ADR-0202.

// RunningSegment is one turn segment this node is running now, named as its
// `agent_turn_started` record names it.
type RunningSegment struct {
	TurnID, AgentID, Handle, Role string
	StartedAt                     time.Time
}

// busyIn is the part of a segment of spanMS that started at start falling in
// [from, to): its milliseconds since start, cut at each bound and held to the
// span, so the parts of one segment over abutting days sum to exactly spanMS.
func busyIn(start time.Time, spanMS int64, from, to time.Time) time.Duration {
	at := func(t time.Time) int64 { return min(max(t.Sub(start).Milliseconds(), 0), spanMS) }
	return time.Duration(at(to)-at(from)) * time.Millisecond
}

// usageSecondPrefix is how many leading bytes of a record's RFC 3339 UTC
// instant name its second: compared as text, they order instants a second
// apart and never cut one finer, which a fraction's varying length would.
const usageSecondPrefix = 19

// usageLogEnd bounds a read that runs to the newest row the log holds: a
// segment overlapping a day can end on any later one.
var usageLogEnd = int64(math.MaxInt64)

// usageSegmentsSQL is the statement [DB.usageBusy] reads the segments
// overlapping a window with: every kept `turn_completed` from the window's
// start on, parked or ending, whose start is before the window's end, read to
// its second ([usageSecondPrefix]) and cut exactly by the caller. One row per
// (turn, start), so a segment recorded twice counts once.
func usageSegmentsSQL(w UsageWindow) (string, []any) {
	return `
		SELECT e.turn_id, MAX(e.agent_id),
		       MAX(COALESCE(json_extract(e.payload, '$.agent_handle'), '')), MAX(e.agent_role),
		       json_extract(e.payload, '$.started_at') AS started,
		       MAX(COALESCE(json_extract(e.payload, '$.duration_ms'), 0))
		  FROM crewlet_events AS e
		 WHERE e.event_type = ? AND e.event_time >= ? AND e.event_time < ?
		   AND e.turn_id != '' AND e.agent_id != ''
		   AND substr(json_extract(e.payload, '$.started_at'), 1, ?) <= ?
		   AND ` + keptRowSQL + `
		 GROUP BY e.turn_id, started`,
		[]any{turnCompleted, EncodeTime(w.Start), usageLogEnd, usageSecondPrefix, usageSecond(w.End)}
}

// usageSpillSQL is the fingerprint's branch for the segments a window's busy
// time reads from rows after it ([usageSegmentsSQL]): a segment that ends past
// midnight changes the day before, which its own rows never move.
func usageSpillSQL(w UsageWindow) (string, []any) {
	return `SELECT e.event_time FROM crewlet_events AS e
		 WHERE e.event_type = ? AND e.event_time >= ? AND e.event_time < ?
		   AND e.turn_id != '' AND e.agent_id != ''
		   AND substr(json_extract(e.payload, '$.started_at'), 1, ?) <= ?
		   AND ` + keptRowSQL,
		[]any{turnCompleted, EncodeTime(w.End), usageLogEnd, usageSecondPrefix, usageSecond(w.End)}
}

// usageSecond is t as the leading bytes of a record's instant name it
// ([usageSecondPrefix]).
func usageSecond(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05") }

// usageBusy adds each seat's busy time in the window: the part of every kept
// segment's span and of every segment running on this node that falls inside it.
func (d *DB) usageBusy(ctx context.Context, w UsageWindow,
	seat func(string) *UsageSeat, name func(*UsageSeat, string, string)) error {

	type key struct {
		turn  string
		start time.Time
	}
	ended := map[key]bool{}
	query, args := usageSegmentsSQL(w)
	rows, err := d.sql.QueryContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("store: read the usage day's turn segments: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var (
			turn, agent, handle, role, started string
			spanMS                             int64
		)
		if err := rows.Scan(&turn, &agent, &handle, &role, &started, &spanMS); err != nil {
			return fmt.Errorf("store: scan the usage day's turn segments: %w", err)
		}
		start, err := time.Parse(time.RFC3339Nano, started)
		if err != nil {
			return fmt.Errorf("store: read turn %s's segment start %q: %w", turn, started, err)
		}
		ended[key{turn, start.UTC()}] = true
		if busy := busyIn(start, max(spanMS, 0), w.Start, w.End); busy > 0 {
			s := seat(agent)
			name(s, handle, role)
			s.Turns.Busy += busy
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("store: read the usage day's turn segments: %w", err)
	}
	if w.Live == nil {
		return nil
	}
	for _, r := range w.Live.Running {
		if r.AgentID == "" || ended[key{r.TurnID, r.StartedAt.UTC()}] {
			continue
		}
		span := max(w.Live.Now.Sub(r.StartedAt).Milliseconds(), 0)
		if busy := busyIn(r.StartedAt, span, w.Start, w.End); busy > 0 {
			s := seat(r.AgentID)
			name(s, r.Handle, r.Role)
			s.Turns.Busy += busy
		}
	}
	return nil
}
