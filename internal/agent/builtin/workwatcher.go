package builtin

import (
	"context"
	"time"

	"github.com/crewlet/crewlet/internal/check"
	"github.com/crewlet/crewlet/internal/worklet"
)

// WorkWatcher is what watch_work_item needs of the engine for one actor: the
// bounds a check is validated against, whether a wake can reach the item, the
// running watches a cap counts, and the tracker writes a watch makes.
type WorkWatcher interface {
	// WatchBounds are the company's values and the probes the actor's
	// credentials hold, which a watch's check is validated against.
	WatchBounds(ctx context.Context) (check.Bounds, error)
	// WatchPickup reports whether work pickup runs, which hands a woken item
	// to its assignee; a watch is refused without it.
	WatchPickup() bool
	// WatchCounts are the running watches of seat, and of the company.
	WatchCounts(ctx context.Context, seat string) (bySeat, all int, err error)
	// Watch is one watch, false where none has that id.
	Watch(ctx context.Context, id string) (worklet.Watch, bool, error)
	// RecordWatch publishes a watch record.
	RecordWatch(ctx context.Context, opID string, rec worklet.WatchRecord) (worklet.WriteResult, error)
	// Now is the engine's clock.
	Now() time.Time
}
