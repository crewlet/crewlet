package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/events/types"
)

// SpendUnread is what [DB.SpendUnread] counts: the launch records this node's
// event log keeps whose spend Crewlet could not read whole, how many of them
// read none (`unknown`; the rest are `cut`), and the newest of them.
type SpendUnread struct {
	Launches int
	Unknown  int
	Seat     string
	Newest   time.Time
}

// spendUnreadSQL is [DB.SpendUnread]'s statement: the window's kept launch
// records holding a `spend_gap` (node/0083), sought by type and time
// (crewlet_events_type_time_idx), newest first, so the first row names the seat.
const spendUnreadSQL = `
	SELECT COUNT(*) OVER (), SUM(CASE WHEN e.spend_gap = ? THEN 1 ELSE 0 END) OVER (),
	       e.agent_role, e.event_time
	  FROM crewlet_events AS e
	 WHERE e.event_type = ? AND e.event_time >= ? AND e.event_time < ?
	   AND e.spend_gap <> '' AND ` + keptRowSQL + `
	 ORDER BY e.event_time DESC
	 LIMIT 1`

// SpendUnread counts the launch records in [since, until) whose spend Crewlet
// could not read whole, of either kind, the `spend_unread` alarm's reading: a
// cut figure counts against its seat's cap short too. A handle that is not open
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
		EncodeTime(since), EncodeTime(until)).Scan(&out.Launches, &out.Unknown, &out.Seat, &at)
	switch {
	case err == sql.ErrNoRows:
		return SpendUnread{}, nil
	case err != nil:
		return SpendUnread{}, fmt.Errorf("store: count the launches whose spend went unread: %w", err)
	}
	out.Newest = DecodeTime(at)
	return out, nil
}
