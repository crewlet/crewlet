package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/events/types"
)

// SpendUnread is what [DB.SpendUnread] counts: the launch records this node's
// event log keeps whose spend Crewlet could not read, and the newest of them.
type SpendUnread struct {
	Launches int
	Seat     string
	Newest   time.Time
}

// spendUnreadSQL is [DB.SpendUnread]'s statement: the window's kept launch
// records whose `spend_gap` is unknown (node/0082), sought by type and time
// (crewlet_events_type_time_idx), newest first, so the first row names the seat.
const spendUnreadSQL = `
	SELECT COUNT(*) OVER (), e.agent_role, e.event_time
	  FROM crewlet_events AS e
	 WHERE e.event_type = ? AND e.event_time >= ? AND e.event_time < ?
	   AND e.spend_gap = ? AND ` + keptRowSQL + `
	 ORDER BY e.event_time DESC
	 LIMIT 1`

// SpendUnread counts the launch records in [since, until) whose spend Crewlet
// could not read, the `spend_unread` alarm's reading. A cut figure is not
// counted: it still counts against its seat's cap. A handle that is not open
// answers ErrNoEstate, never none: an alarm read as clear would hide the runs.
func (d *DB) SpendUnread(ctx context.Context, since, until time.Time) (SpendUnread, error) {
	if d == nil || d.sql == nil {
		return SpendUnread{}, ErrNoEstate
	}
	var (
		out SpendUnread
		at  int64
	)
	err := d.sql.QueryRowContext(ctx, spendUnreadSQL, launchSpendType, EncodeTime(since), EncodeTime(until),
		string(types.SpendUnknown)).Scan(&out.Launches, &out.Seat, &at)
	switch {
	case err == sql.ErrNoRows:
		return SpendUnread{}, nil
	case err != nil:
		return SpendUnread{}, fmt.Errorf("store: count the launches whose spend went unread: %w", err)
	}
	out.Newest = DecodeTime(at)
	return out, nil
}
