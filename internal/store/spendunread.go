package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/events/types"
)

// SpendUnread is what [DB.SpendUnread] counts: the launch records this node's
// event log keeps whose spend Crewlet could not read whole, but those short by
// their run's own stop or a message to it ([types.SpendGapWhy.Expected]), how many
// of them read none (`unknown`; the rest are `cut`), and the newest of them: its seat,
// harness and release, and why ([types.SpendGapWhy]), each "" where its record
// names none.
type SpendUnread struct {
	Launches int
	Unknown  int
	Seat     string
	Harness  string
	Release  string
	Why      string
	Newest   time.Time
}

// spendUnreadSQL is [DB.SpendUnread]'s statement: the window's kept launch
// records holding a `spend_gap` (node/0083) nobody expects (node/0087), sought by type and time
// (crewlet_events_type_time_idx), newest first, so the first row names the
// seat. THE PAYLOAD IS THE NEWEST'S ALONE, read by its key once the window is
// counted, never every row's.
const spendUnreadSQL = `
	SELECT g.launches, g.unknown, g.seat, g.event_time,
	       COALESCE(json_extract(p.payload, '$.harness'), ''),
	       COALESCE(json_extract(p.payload, '$.harness_version'), ''),
	       COALESCE(json_extract(p.payload, '$.spend_gap_why'), '')
	  FROM (
	SELECT COUNT(*) OVER () AS launches, SUM(CASE WHEN e.spend_gap = ? THEN 1 ELSE 0 END) OVER () AS unknown,
	       e.agent_role AS seat, e.event_time AS event_time, e.event_id AS event_id
	  FROM crewlet_events AS e
	 WHERE e.event_type = ? AND e.event_time >= ? AND e.event_time < ?
	   AND e.spend_gap <> '' AND e.spend_gap_expected = 0 AND ` + keptRowSQL + `
	 ORDER BY e.event_time DESC
	 LIMIT 1) AS g
	  JOIN crewlet_events AS p ON p.event_time = g.event_time AND p.event_id = g.event_id`

// SpendUnread counts the launch records in [since, until) whose spend Crewlet
// could not read whole, of either kind, the `spend_unread` alarm's reading: a
// cut figure counts against its seat's cap short too. An expected gap is not
// counted, since it asks nothing of anybody. A handle that is not open
// answers ErrNoEstate, never none: an alarm read as clear would hide the runs.
func (d *DB) SpendUnread(ctx context.Context, since, until time.Time) (SpendUnread, error) {
	if d == nil || d.sql == nil {
		return SpendUnread{}, ErrNoEstate
	}
	var (
		out SpendUnread
		at  int64
	)
	err := d.sql.QueryRowContext(ctx, spendUnreadSQL, string(types.SpendUnknown), launchSpendType,
		EncodeTime(since), EncodeTime(until)).Scan(&out.Launches, &out.Unknown, &out.Seat, &at, &out.Harness, &out.Release, &out.Why)
	switch {
	case err == sql.ErrNoRows:
		return SpendUnread{}, nil
	case err != nil:
		return SpendUnread{}, fmt.Errorf("store: count the launches whose spend went unread: %w", err)
	}
	out.Newest = DecodeTime(at)
	return out, nil
}
