package executordomain

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
)

// The reads of the sealed boxes turns left ([BoxArchive]).

const (
	// archiveColumns are an archive's columns as [scanArchive] reads them.
	archiveColumns = `agent_handle, turn_id, conversation_key, object, object_hash, object_size, base_kind,
		base_key, image_id, harness, cell, setup, box_since, made_at, left_out, left_out_more, memory_launch, taken_by,
		tries, version`

	// boxArchiveStatement is one turn's archive.
	boxArchiveStatement = `SELECT ` + archiveColumns + `
		FROM executor_box_archives INDEXED BY ` + archiveKey + ` WHERE agent_handle = ? AND turn_id = ?`

	// agedBoxArchivesStatement is every archive the log named strictly
	// before an instant on its clock, the oldest first.
	agedBoxArchivesStatement = `SELECT ` + archiveColumns + `
		FROM executor_box_archives INDEXED BY ` + archiveAgedIdx + `
		WHERE made_at < ? ORDER BY made_at LIMIT ?`
)

// scanArchive reads one row of [archiveColumns].
func scanArchive(rows interface{ Scan(...any) error }) (executorkeep.BoxArchiveRow, error) {
	var (
		row                 executorkeep.BoxArchiveRow
		key, hash, base     string
		leftOut             string
		size, since, madeAt int64
	)
	if err := rows.Scan(&row.Handle, &row.Turn, &row.ConversationKey, &key, &hash, &size, &base,
		&row.BaseKey, &row.ImageID, &row.Harness, &row.Cell, &row.Setup, &since, &madeAt, &leftOut,
		&row.LeftOutMore, &row.MemoryLaunch, &row.TakenBy, &row.Tries, &row.Version); err != nil {
		return executorkeep.BoxArchiveRow{}, err
	}
	if err := json.Unmarshal([]byte(leftOut), &row.LeftOut); err != nil {
		return executorkeep.BoxArchiveRow{}, fmt.Errorf("executordomain: %s's box archive of turn %s holds "+
			"no list of what it left out: %w", row.Handle, row.Turn, err)
	}
	if len(row.LeftOut) == 0 {
		row.LeftOut = nil
	}
	object, err := parsedObject(key, hash, size)
	if err != nil {
		return executorkeep.BoxArchiveRow{}, fmt.Errorf("executordomain: %s's box archive of turn %s names "+
			"no object this build reads: %w", row.Handle, row.Turn, err)
	}
	row.Object, row.Base = object, executorkeep.BoxBase(base)
	row.BoxSince, row.MadeAt = store.DecodeTime(since), store.DecodeTime(madeAt)
	return row, nil
}

// archivesOf reads every row statement answers for args.
func archivesOf(ctx context.Context, tx *sql.Tx, statement string, args ...any) ([]executorkeep.BoxArchiveRow, error) {
	rows, err := tx.QueryContext(ctx, statement, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []executorkeep.BoxArchiveRow
	for rows.Next() {
		row, err := scanArchive(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// BoxArchive is the sealed box handle's turn left, at the level fresh asks
// for; [ErrNotFound] where it left none (or it was released). A launch reads
// it `linearizable`, as it reads its conversation's head.
func (r *Reader) BoxArchive(ctx context.Context, handle, turn string,
	fresh statelog.Freshness) (executorkeep.BoxArchiveRow, error) {

	if err := checkSeat(handle, ""); err != nil {
		return executorkeep.BoxArchiveRow{}, err
	}
	if !canonicalTurn(turn) {
		return executorkeep.BoxArchiveRow{}, invalid("the turn id %q is not a run id in its canonical spelling",
			turn)
	}
	var (
		out   executorkeep.BoxArchiveRow
		found bool
	)
	answer, err := r.log.Read(ctx, fresh.Query(SeatScope(handle), false), func(tx *sql.Tx) error {
		found = false
		row, readErr := scanArchive(tx.QueryRowContext(ctx, boxArchiveStatement, handle, turn))
		switch {
		case errors.Is(readErr, sql.ErrNoRows):
			return nil
		case readErr != nil:
			return readErr
		}
		out, found = row, true
		return nil
	})
	switch {
	case err != nil:
		return executorkeep.BoxArchiveRow{}, fmt.Errorf("executordomain: read %s's box archive of turn %s: %w",
			handle, turn, err)
	case !found && !answer.Complete:
		return executorkeep.BoxArchiveRow{}, fmt.Errorf("%w: %s's box archive of turn %s", ErrIncomplete,
			handle, turn)
	case !found:
		return executorkeep.BoxArchiveRow{}, fmt.Errorf("%w: %s's box archive of turn %s", ErrNotFound,
			handle, turn)
	}
	return out, nil
}

// BoxNaming answers what came of naming row's box, `linearizable`. THE OPERATION IS ASKED,
// never the row alone: no row is also what a box restored and released since leaves, and
// taking that for a name that never landed would open the box a second time. Ledger and
// rows are read in one transaction, so any node may answer.
func (r *Reader) BoxNaming(ctx context.Context, row executorkeep.BoxArchiveRow) (executorkeep.BoxNaming, error) {
	if err := checkTurn(row.Handle, row.Turn, row.ConversationKey, ""); err != nil {
		return "", err
	}
	if row.ConversationKey == "" || row.Object.Key.IsZero() {
		return "", invalid("a sealed box's name is asked of by its conversation and its object")
	}
	op := BoxArchiveOpID(row.Handle, row.Turn, BoxArchiveName, row.Object.Key, "")
	var out executorkeep.BoxNaming
	fresh := statelog.Freshness{Level: statelog.ReadLinearizable}
	answer, err := r.log.Read(ctx, fresh.Query(SeatScope(row.Handle), false), func(tx *sql.Tx) error {
		named, found, err := readArchive(ctx, tx, row.Handle, row.Turn)
		switch {
		case err != nil:
			return err
		case found && named.Object.Key == row.Object.Key:
			out = executorkeep.BoxNamingNamed
			return nil
		}
		standing, err := statelog.OperationIn(ctx, tx, Domain{}, string(KindConversation), op)
		switch {
		case err != nil:
			return err
		case standing == statelog.OpApplied:
			out = executorkeep.BoxNamingPassed
			return nil
		case found:
			out = executorkeep.BoxNamingMoot
			return nil
		}
		session, kept, err := readSession(ctx, tx, row.Handle, row.Turn)
		switch {
		case err != nil:
			return err
		case !kept || !session.hasObject || session.conversationKey != row.ConversationKey:
			out = executorkeep.BoxNamingMoot
		case standing == statelog.OpAbsent:
			out = executorkeep.BoxNamingOpen
		default:
			out = executorkeep.BoxNamingUnknown
		}
		return nil
	})
	switch {
	case err != nil:
		return "", fmt.Errorf("executordomain: read what came of naming %s's box of turn %s: %w",
			row.Handle, row.Turn, err)
	case out != executorkeep.BoxNamingNamed && out != executorkeep.BoxNamingPassed && !answer.Complete:
		return "", fmt.Errorf("%w: what came of naming %s's box of turn %s", ErrIncomplete, row.Handle, row.Turn)
	}
	return out, nil
}

// AgedBoxArchives is at most limit archives the log named strictly before
// cutoff, an instant on the log's clock, the oldest first: the retention
// duty's nomination, read stale as its others are.
//
// JUDGED ON THE LOG'S STAMP, never the box's date: BoxSince is the runs
// bucket's stamp, on a clock this log's need not share (ADR-0210). The naming
// follows the launch that dated the box, so an archive is never deleted early:
// it outlives the last restore it can serve by at most its seal's delay (seal
// − launch), an overhang nothing restores, bounded by sandbox.KeptBoxMaxAge. STRICTLY BEFORE, in the store's microseconds:
// floor(s) < floor(cutoff) holds only when s < cutoff, so none is taken early.
func (r *Reader) AgedBoxArchives(ctx context.Context, cutoff time.Time,
	limit int) ([]executorkeep.BoxArchiveRow, error) {

	if limit <= 0 {
		return nil, nil
	}
	var out []executorkeep.BoxArchiveRow
	_, err := r.log.Read(ctx, stale.Query(DomainScope(), true), func(tx *sql.Tx) (readErr error) {
		out, readErr = archivesOf(ctx, tx, agedBoxArchivesStatement, store.EncodeTime(cutoff), limit)
		return readErr
	})
	if err != nil {
		return nil, fmt.Errorf("executordomain: read the box archives past their age: %w", err)
	}
	return out, nil
}
