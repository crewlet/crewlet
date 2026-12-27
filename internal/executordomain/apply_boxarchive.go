package executordomain

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/store"
)

// A TURN'S SEALED BOX (ADR-0204): one row per turn in executor_box_archives,
// beside the turn's executor_sessions row, released with its session
// ([releaseSessionObjects]) and by its own records ([BoxArchive]).

const (
	// archiveKey is the index executor_box_archives' primary key builds: one
	// turn's archive.
	archiveKey = "sqlite_autoindex_executor_box_archives_1"
	// archiveMadeIdx is a seat's archives in the order they were named: the
	// seat's budget, oldest first.
	archiveMadeIdx = "executor_box_archives_made_idx"
	// archiveAgedIdx is every archive by when the log named it: the age
	// sweep ([Reader.AgedBoxArchives]).
	archiveAgedIdx = "executor_box_archives_aged_idx"
)

const (
	// insertArchiveStatement names one turn's sealed box, keeping the first
	// a turn was given, its made_at included: a turn's box is sealed once, and
	// the age sweep judges the first naming's broker instant.
	insertArchiveStatement = `
		INSERT INTO executor_box_archives (agent_handle, turn_id, conversation_key, object, object_hash,
			object_size, base_kind, base_key, image_id, harness, cell, setup, box_since, made_at, left_out,
			left_out_more, memory_launch, taken_by, version)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '', ?)
		ON CONFLICT (agent_handle, turn_id) DO NOTHING`

	// seatArchivesOldestStatement is a seat's archives, oldest first: what
	// its budget releases.
	seatArchivesOldestStatement = `
		SELECT turn_id, object_size FROM executor_box_archives INDEXED BY ` + archiveMadeIdx + `
		WHERE agent_handle = ? ORDER BY made_at, turn_id`

	// takeArchiveStatement records the turn restoring one archive, "" for none any
	// more, and the restores counted, where the row still names the object the act read.
	takeArchiveStatement = `
		UPDATE executor_box_archives INDEXED BY ` + archiveKey + ` SET taken_by = ?, tries = ?, version = ?
		WHERE agent_handle = ? AND turn_id = ? AND object = ?`

	// releaseArchiveStatement takes one archive's row off, where it still
	// names the object the release read and is held as it read it.
	releaseArchiveStatement = `
		DELETE FROM executor_box_archives INDEXED BY ` + archiveKey + `
		WHERE agent_handle = ? AND turn_id = ? AND object = ? AND taken_by = ?`
)

// readArchive is one turn's archive, and false where it has none.
func readArchive(ctx context.Context, tx *sql.Tx, handle, turn string) (executorkeep.BoxArchiveRow, bool, error) {
	row, err := scanArchive(tx.QueryRowContext(ctx, boxArchiveStatement, handle, turn))
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return executorkeep.BoxArchiveRow{}, false, nil
	case err != nil:
		return executorkeep.BoxArchiveRow{}, false, fmt.Errorf("executordomain: read %s's box archive of "+
			"turn %s: %w", handle, turn, err)
	}
	return row, true, nil
}

// applyBoxArchive is one [BoxArchive] record, each act writing nothing where
// the rows no longer admit it (the package's rule 2).
func applyBoxArchive(ctx context.Context, tx *sql.Tx, c applyContext, p BoxArchive) (int, error) {
	if !present(p.Object) {
		return c.refused(p.Handle, p.Turn, "the box archive names no object")
	}
	switch p.Act {
	case BoxArchiveName:
		return nameArchive(ctx, tx, c, p)
	case BoxArchiveTake:
		return takeArchive(ctx, tx, c, p)
	case BoxArchiveReturn:
		return returnArchive(ctx, tx, c, p)
	case BoxArchiveRelease:
		res, err := tx.ExecContext(ctx, releaseArchiveStatement, p.Handle, p.Turn, p.Object, p.holder())
		if err != nil {
			return 0, fmt.Errorf("executordomain: release %s's box archive of turn %s at %s: %w",
				p.Handle, p.Turn, c.position, err)
		}
		return affected(res), nil
	}
	// AN ACT THIS BUILD DOES NOT NAME on a record it reads: a writer's
	// mistake, which writes nothing on every node alike.
	return c.refused(p.Handle, p.Turn, "the box archive's act is none this build knows")
}

// nameArchive writes a turn's archive while its row names a session of the
// same conversation, then releases the seat's oldest archives, never this one,
// while they pass the budget the record carries.
func nameArchive(ctx context.Context, tx *sql.Tx, c applyContext, p BoxArchive) (int, error) {
	session, found, err := readSession(ctx, tx, p.Handle, p.Turn)
	switch {
	case err != nil:
		return 0, err
	case !p.Base.Valid():
		return c.refused(p.Handle, p.Turn, "the box archive's base is none a restore knows")
	case !found || !session.hasObject:
		return 0, nil
	case session.conversationKey != p.ConversationKey:
		return c.refused(p.Handle, p.Turn, otherThanItsRow)
	}
	leftOut, err := json.Marshal(slices.Clip(p.LeftOut[:min(len(p.LeftOut), executorkeep.BoxLeftOutMax)]))
	if err != nil {
		return 0, fmt.Errorf("executordomain: encode %s's box archive of turn %s: %w", p.Handle, p.Turn, err)
	}
	res, err := tx.ExecContext(ctx, insertArchiveStatement, p.Handle, p.Turn, p.ConversationKey,
		p.Object, p.ObjectHash, p.ObjectSize, string(p.Base), p.BaseKey, p.ImageID, p.Harness, p.Cell,
		p.Setup, store.EncodeTime(p.BoxSince), c.at(), string(leftOut), max(p.LeftOutMore, 0), p.MemoryLaunch, c.packed)
	if err != nil {
		return 0, fmt.Errorf("executordomain: name %s's box archive of turn %s at %s: %w",
			p.Handle, p.Turn, c.position, err)
	}
	n := affected(res)
	if n == 0 {
		return 0, nil
	}
	released, err := archiveBudget(ctx, tx, c, p.Handle, p.Turn, p.Budget)
	return n + released, err
}

// archiveBudget releases handle's oldest archives but keep's while they hold
// more than budget together ([executorkeep.BoxReleaseOverBudget]). A budget of
// zero or less is a record that named none, which releases nothing.
func archiveBudget(ctx context.Context, tx *sql.Tx, c applyContext, handle, keep string, budget int64) (int, error) {
	if budget <= 0 {
		return 0, nil
	}
	type held struct {
		turn string
		size int64
	}
	var (
		rows  []held
		total int64
	)
	err := func() error {
		cur, err := tx.QueryContext(ctx, seatArchivesOldestStatement, handle)
		if err != nil {
			return err
		}
		defer func() { _ = cur.Close() }()
		for cur.Next() {
			var h held
			if err := cur.Scan(&h.turn, &h.size); err != nil {
				return err
			}
			rows, total = append(rows, h), total+h.size
		}
		return cur.Err()
	}()
	if err != nil {
		return 0, fmt.Errorf("executordomain: read %s's box archives at %s: %w", handle, c.position, err)
	}
	released := 0
	for _, h := range rows {
		if total <= budget {
			break
		}
		if h.turn == keep {
			continue
		}
		res, err := tx.ExecContext(ctx, turnArchiveStatement, handle, h.turn)
		if err != nil {
			return released, fmt.Errorf("executordomain: release %s's box archive of turn %s at %s: %w",
				handle, h.turn, c.position, err)
		}
		released += affected(res)
		total -= h.size
	}
	return released, nil
}

// takeArchive records p.By as the turn restoring the archive, where the row
// names p.Object; p.By's row is live and holds this turn as its base, both read
// here at this position; and the row is held as p.Held says its taker read it,
// which judged that holder over. A turn takes again what it holds only for one
// restore more, counted: a launch of its own died in the last.
func takeArchive(ctx context.Context, tx *sql.Tx, c applyContext, p BoxArchive) (int, error) {
	row, found, err := readArchive(ctx, tx, p.Handle, p.Turn)
	if err != nil || !found || row.Object.Key.String() != p.Object ||
		row.TakenBy != p.By && row.TakenBy != p.holder() || row.TakenBy == p.By && p.counted() <= row.Tries {
		return 0, err
	}
	taker, live, err := readSession(ctx, tx, p.Handle, p.By)
	if err != nil || !live || taker.ended || taker.baseTurn != p.Turn {
		return 0, err
	}
	return writeTaker(ctx, tx, c, p, p.By)
}

// returnArchive gives the archive back from p.By, whose restore came to no job, to the
// conversation's next turn, counted as p says: where the row names p.Object and is p.By's,
// or nobody's, whose count alone moves (a new box made beside it failed as well).
func returnArchive(ctx context.Context, tx *sql.Tx, c applyContext, p BoxArchive) (int, error) {
	row, found, err := readArchive(ctx, tx, p.Handle, p.Turn)
	if err != nil || !found || row.Object.Key.String() != p.Object || row.TakenBy != "" && row.TakenBy != p.By {
		return 0, err
	}
	return writeTaker(ctx, tx, c, p, "")
}

// writeTaker records taker, "" for none, and p's count on p's archive.
func writeTaker(ctx context.Context, tx *sql.Tx, c applyContext, p BoxArchive, taker string) (int, error) {
	res, err := tx.ExecContext(ctx, takeArchiveStatement, taker, p.counted(), c.packed, p.Handle, p.Turn, p.Object)
	if err != nil {
		return 0, fmt.Errorf("executordomain: %s %s's box archive of turn %s at %s: %w",
			p.Act, p.Handle, p.Turn, c.position, err)
	}
	return affected(res), nil
}
