package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// ErrCheckpointIncomplete is an explicit checkpoint that left part of a file's
// log out of it with no error from the driver: the package doc's "An explicit
// checkpoint is read by its row". It is not ENOSPC: the row cannot say why.
var ErrCheckpointIncomplete = errors.New("store: a checkpoint left the file's log unfolded")

// rowQuerier is what [Checkpoint] asks its checkpoint of: a pool, a
// connection or a transaction.
type rowQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Checkpoint folds the whole log of the file at path, open as db, into the
// file and truncates it, and reads the row the checkpoint answers: no row, a
// busy one, a NULL count, or fewer frames folded than the log held is
// [ErrCheckpointIncomplete]. A failure of the driver's keeps its own chain, so
// a full disk it names is ENOSPC ([volumeMark]).
func Checkpoint(ctx context.Context, db rowQuerier, path string) error {
	var busy, logged, folded sql.NullInt64
	err := db.QueryRowContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`).Scan(&busy, &logged, &folded)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return fmt.Errorf("%w: %s answered no row, as on a full disk; free room under it, or end what "+
			"reads its log, and retry", ErrCheckpointIncomplete, path)
	case err != nil:
		return fmt.Errorf("store: checkpoint %s: %w", path, err)
	case !busy.Valid || !logged.Valid || !folded.Valid || busy.Int64 != 0 || logged.Int64 != folded.Int64:
		return fmt.Errorf("%w: %s answered busy %s, log %s, checkpointed %s, as on a full disk; free room "+
			"under it, or end what reads its log, and retry", ErrCheckpointIncomplete, path,
			nullCount(busy), nullCount(logged), nullCount(folded))
	}
	return nil
}

// nullCount is a checkpoint's count as its row gave it, NULL included.
func nullCount(n sql.NullInt64) string {
	if !n.Valid {
		return "NULL"
	}
	return fmt.Sprint(n.Int64)
}
