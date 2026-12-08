package coord

import "context"

// WatchRuns holds each running watch's instants as internal/watch's Run JSON.
// Only the watch duty writes them, as its lease holder, so a write is a plain
// set; in the positions register, which no clock ages, until the duty drops it.
type WatchRuns interface {
	// WatchRun is one watch's record, false where none.
	WatchRun(ctx context.Context, watch string) ([]byte, bool, error)
	// WatchRuns is every record, by watch id.
	WatchRuns(ctx context.Context) (map[string][]byte, error)
	// PutWatchRun writes one watch's record, replacing any it holds.
	PutWatchRun(ctx context.Context, watch string, value []byte) error
	// DeleteWatchRun drops one watch's record; none kept is no error.
	DeleteWatchRun(ctx context.Context, watch string) error
}

// WatchRunClass is the key class a record is filed under in the positions
// register.
const WatchRunClass = "watch_run"

// WatchRunKey is one watch's record's key.
func WatchRunKey(watch string) string { return DocumentKey(WatchRunClass, watch) }

// WatchRunFilter selects every record.
func WatchRunFilter() string { return DocumentFilter(WatchRunClass) }

// WatchRunOf recovers the watch's id from a key, false for another class.
func WatchRunOf(key string) (string, bool) { return serverOf(WatchRunClass, key) }
