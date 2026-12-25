package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Which usage days a row of this file counts in: the row names the start that wrote it,
// and a start belongs to one life of the file (node/0102; internal/usage, life.go).

// UsageStartNow is the value an INSERT gives `usage_id`: the start this process is.
const UsageStartNow = `COALESCE((SELECT start FROM usage_start WHERE id = 1), 0)`

// UsageStray is how long after a life ended a day may still start and hold a row of it: a
// row's time is its writer's clock, for which a day is a wide margin. A later day is the
// next life's whole.
const UsageStray = 24 * time.Hour

// lifeMark sets a life's random part off from its node id, which can't hold it
// (config's node id pattern).
const lifeMark = "~"

// UsageLife is one life of this node's file: the starts from From until the next life's,
// whose rows count in Key's usage days.
type UsageLife struct {
	From int64
	Key  string

	// Since is when its first start began, zero for the file's first life.
	Since time.Time
}

// Node is the node id the life is of.
func (l UsageLife) Node() string {
	node, _, _ := strings.Cut(l.Key, lifeMark)
	return node
}

// NewUsageLife is a name no life of node's has had.
func NewUsageLife(node string) string {
	var b [6]byte
	_, _ = rand.Read(b[:]) // never fails (crypto/rand)
	return node + lifeMark + hex.EncodeToString(b[:])
}

// UsageFile is what this node's file says of itself to the usage publisher.
type UsageFile struct {
	// Lives are the file's, oldest first; none where no start was taken.
	Lives []UsageLife

	// Edition is the highest a record of the file's days can carry.
	Edition int64
}

// TakeUsageStart numbers this start, whose rows count in a life of node's days. Before
// anything writes a row: one written earlier counts as the start before's.
//
// UNDER ANOTHER NODE ID THAN THE LAST START'S a new life begins here, with every start no
// check decided ([DB.DecideUsageStarts]): those published nothing.
func (d *DB) TakeUsageStart(ctx context.Context, node string, at time.Time) error {
	if d == nil || d.sql == nil {
		return ErrNoEstate
	}
	if err := d.Tx(ctx, func(tx *sql.Tx) error {
		since := EncodeTime(at)
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO usage_start (id, start, open_from, open_since, edition) VALUES (1, 1, 1, ?1, 0)
			ON CONFLICT (id) DO UPDATE SET start = start + 1,
				open_since = CASE WHEN open_from = 0 THEN ?1 ELSE open_since END,
				open_from  = CASE WHEN open_from = 0 THEN start + 1 ELSE open_from END`, since); err != nil {
			return err
		}
		lives, err := usageLives(ctx, tx)
		if err != nil {
			return err
		}
		if len(lives) == 0 {
			_, err = tx.ExecContext(ctx, `INSERT INTO usage_lives (first_start, life, since) VALUES (0, ?, 0)`, node)
			return err
		}
		if lives[len(lives)-1].Node() != node {
			if err := beginUsageLife(ctx, tx, NewUsageLife(node)); err != nil {
				return err
			}
		}
		// A LIFE GOES once the one after it is older than any day the publisher still
		// derives, with a day to spare for its clock; the next one has its rows then.
		over := at.Add(-EventHistory - 2*UsageStray)
		for _, next := range lives[1:] {
			if next.Since.Before(over) {
				if _, err := tx.ExecContext(ctx, `DELETE FROM usage_lives WHERE first_start < ?`, next.From); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		return fmt.Errorf("store: number this start for its usage rows: %w", err)
	}
	return nil
}

// UsageFile reads the file's lives and its edition.
func (d *DB) UsageFile(ctx context.Context) (UsageFile, error) {
	if d == nil || d.sql == nil {
		return UsageFile{}, ErrNoEstate
	}
	var f UsageFile
	err := d.sql.QueryRowContext(ctx, `SELECT edition FROM usage_start WHERE id = 1`).Scan(&f.Edition)
	if err == nil || errors.Is(err, sql.ErrNoRows) {
		f.Lives, err = usageLives(ctx, d.sql)
	}
	if err != nil {
		return UsageFile{}, fmt.Errorf("store: read which usage days this file's rows count in: %w", err)
	}
	return f, nil
}

// DecideUsageStarts has every start not decided yet belong to life, or, "", to the life
// the file was in.
func (d *DB) DecideUsageStarts(ctx context.Context, life string) error {
	if d == nil || d.sql == nil {
		return ErrNoEstate
	}
	if err := d.Tx(ctx, func(tx *sql.Tx) error {
		if life != "" {
			if err := beginUsageLife(ctx, tx, life); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, `UPDATE usage_start SET open_from = 0, open_since = 0 WHERE id = 1`)
		return err
	}); err != nil {
		return fmt.Errorf("store: record which usage days this start's rows count in: %w", err)
	}
	return nil
}

// beginUsageLife begins life at the first start not decided. One already there has
// published nothing, so it is replaced.
func beginUsageLife(ctx context.Context, tx *sql.Tx, life string) error {
	var from, since int64
	err := tx.QueryRowContext(ctx, `SELECT open_from, open_since FROM usage_start WHERE id = 1`).Scan(&from, &since)
	switch {
	case err != nil && !errors.Is(err, sql.ErrNoRows):
		return err
	case from == 0:
		return fmt.Errorf("no start of this file is undecided, so none can begin %s "+
			"(DB.TakeUsageStart comes first)", life)
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO usage_lives (first_start, life, since) VALUES (?, ?, ?)
		ON CONFLICT (first_start) DO UPDATE SET life = excluded.life, since = excluded.since`, from, life, since)
	return err
}

// RaiseUsageEdition raises the file's edition and answers it, on disk when it returns.
//
// THE LARGER OF ONE MORE AND THE CLOCK, in microseconds, so it never goes down, the clock
// set back included. One more would do but for a file restored twice, the second time from
// the newer backup: what it published in between must be of a higher edition than that
// backup's. THE CLOCK ONLY RAISES IT: nothing may read a time out of it.
func (d *DB) RaiseUsageEdition(ctx context.Context, at time.Time) (int64, error) {
	if d == nil || d.sql == nil {
		return 0, ErrNoEstate
	}
	var edition int64
	if err := d.Tx(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `
			INSERT INTO usage_start (id, start, open_from, open_since, edition) VALUES (1, 0, 0, 0, ?1)
			ON CONFLICT (id) DO UPDATE SET edition = MAX(edition + 1, ?1)
			RETURNING edition`, EncodeTime(at)).Scan(&edition)
	}); err != nil {
		return 0, fmt.Errorf("store: raise the edition this file's usage days go out under: %w", err)
	}
	return edition, nil
}

func usageLives(ctx context.Context, q querier) ([]UsageLife, error) {
	rows, err := q.QueryContext(ctx, `SELECT first_start, life, since FROM usage_lives ORDER BY first_start`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var lives []UsageLife
	for rows.Next() {
		var (
			l     UsageLife
			since int64
		)
		if err := rows.Scan(&l.From, &l.Key, &since); err != nil {
			return nil, err
		}
		if since != 0 {
			l.Since = DecodeTime(since)
		}
		lives = append(lives, l)
	}
	return lives, rows.Err()
}

// UsageRows is the rows of one life: of the starts from From to before Until, 0 for no end.
type UsageRows struct {
	From, Until int64

	// Since is when the life began, zero for the file's first.
	Since time.Time
}

// counted is the predicate over the event log under the alias `e` that every count of w
// reads through: a row this node keeps ([keptRowSQL]), of w's life.
func (w UsageWindow) counted() string { return keptRowSQL + w.written("e") }

// written holds the rows under alias to w's life: "" where w counts every row, so the
// ordinary day reads no column for it.
func (w UsageWindow) written(alias string) string {
	if w.Rows == nil {
		return ""
	}
	said := " AND " + alias + ".usage_id >= " + strconv.FormatInt(w.Rows.From, 10)
	if w.Rows.Until > 0 {
		said += " AND " + alias + ".usage_id < " + strconv.FormatInt(w.Rows.Until, 10)
	}
	return said
}

// lived is w from where its life began, false where that is past its end.
//
// FOR WHAT IS COUNTED BY ITS LENGTH: a turn parked in one life and carried on in the next
// states its whole stretch in the later one's record, and the earlier one's days have the
// part up to there already.
func (w UsageWindow) lived() (UsageWindow, bool) {
	if w.Rows != nil && w.Rows.Since.After(w.Start) {
		w.Start = w.Rows.Since
	}
	return w, w.Start.Before(w.End)
}
