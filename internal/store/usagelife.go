package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"time"
)

// Which usage days a row of this file counts in: the row names the start that wrote it,
// and a start belongs to one life of the file (node/0102; internal/usage, life.go).

// UsageStartNow is the value an INSERT gives `usage_id`: the start this process is.
const UsageStartNow = `COALESCE((SELECT start FROM usage_start WHERE id = 1), 0)`

// lifeMark sets a life's random part off from its node id, which can't hold it
// (config's node id pattern).
const lifeMark = "~"

// UsageLife is one life of this node's file: the starts from From until the next life's,
// whose rows count in Key's usage days.
type UsageLife struct {
	From int64
	Key  string

	// Since is when its first start began, by a clock that may have been wrong: it only
	// cuts what is counted by its length ([UsageWindow.lived]).
	Since time.Time
}

// Node is the node id the life is of.
func (l UsageLife) Node() string {
	node, _, _ := strings.Cut(l.Key, lifeMark)
	return node
}

// NewUsageLife is a name no life of node's has had.
func NewUsageLife(node string) string { return node + lifeMark + randomHex(6) }

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b) // never fails (crypto/rand)
	return hex.EncodeToString(b)
}

// UsageFile is what this node's file says of itself to the usage publisher.
type UsageFile struct {
	// Lives are the file's, oldest first; none where no start was taken.
	Lives []UsageLife

	// Edition is the highest a record of the file's days can carry.
	Edition int64
}

// startSuffix names the file beside a node's database that holds its start's proof.
const startSuffix = ".start"

// usageStart is the row of usage_start.
type usageStart struct {
	number              int64
	openFrom, openSince int64
	proof               string
}

// TakeUsageStart numbers this start, whose rows count in a life of node's days. Before
// anything writes a row: one written earlier counts as the start before's.
//
// A LIFE GOES ON ONLY WHERE THE FILE PROVES IT IS THE ONE THAT RAN LAST: the proof in it is
// the one beside it. A file from anywhere else, a backup, a copy or none at all, begins a
// life at this very start, as another node id does. A doubt goes that way too: a life too
// many splits a day in two, one too few hides what the node does.
func (d *DB) TakeUsageStart(ctx context.Context, node string, at time.Time) error {
	if d == nil || d.sql == nil {
		return ErrNoEstate
	}
	var life, why string
	if err := d.Tx(ctx, func(tx *sql.Tx) error {
		life, why = "", ""
		s, err := readUsageStart(ctx, tx)
		if err != nil {
			return err
		}
		lives, err := usageLives(ctx, tx)
		if err != nil {
			return err
		}
		s.number++
		switch {
		case len(lives) == 0:
			why = "this node's file is new"
		case lives[len(lives)-1].Node() != node:
			why = "this node's file ran under another node id"
		case !d.ranLast(s.proof):
			why = "this node's file is not the one that ran here last"
		}
		if why != "" {
			life, s.openFrom, s.openSince = NewUsageLife(node), s.number, EncodeTime(at)
			if _, err = tx.ExecContext(ctx, `INSERT INTO usage_lives (first_start, life, since) VALUES (?, ?, ?)`,
				s.number, life, s.openSince); err != nil {
				return err
			}
		} else if s.openFrom == 0 {
			s.openFrom, s.openSince = s.number, EncodeTime(at)
		}
		if err = dropUsageLives(ctx, tx, s.number); err != nil {
			return err
		}
		return d.putUsageStart(ctx, tx, s)
	}); err != nil {
		return fmt.Errorf("store: number this start for its usage rows: %w", err)
	}
	if life != "" {
		LogUsageLife(ctx, log, life, why)
	}
	return nil
}

// LogUsageLife says that a life of this node's file began, and why.
func LogUsageLife(ctx context.Context, to *slog.Logger, life, why string) {
	to.InfoContext(ctx, "usage_life_began", "life", life, "reason", why,
		"detail", "what this node does from now on counts in usage days of their own, beside "+
			"those it published before, so nothing it does is hidden behind figures its file "+
			"no longer holds the rows of; totals sum both")
}

// startAfterCopy takes a start of its own once this file was copied, so the copy holds the
// proof of one that is over and can never pass for the file that ran last.
//
// THE STARTS UP TO THE COPY'S ARE DECIDED BY IT, for the life the file is in: the copy holds
// some of their rows, so the file and a node brought up from the copy have to count them in
// one place, and neither can ask the other.
//
// life is the newest one as the copy began. FALSE, and nothing taken, where another began
// since: the file counts this start's rows in that one, and the copy in the life before.
func (d *DB) startAfterCopy(ctx context.Context, life string) (taken bool, err error) {
	if d.estate != EstateNode {
		return true, nil
	}
	if err := d.Tx(ctx, func(tx *sql.Tx) error {
		newest, err := newestUsageLife(ctx, tx)
		if taken = newest == life; err != nil || !taken {
			return err
		}
		s, err := readUsageStart(ctx, tx)
		if err != nil || s.number == 0 {
			return err // no start: no row of the file names one
		}
		s.number++
		if s.openFrom != 0 {
			s.openFrom, s.openSince = s.number, EncodeTime(now())
		}
		return d.putUsageStart(ctx, tx, s)
	}); err != nil {
		return false, fmt.Errorf("store: take a start of its own after the copy, for the usage days "+
			"it counts in: %w", err)
	}
	return taken, nil
}

// newestUsageLife names the life the file is in, "" where no start was taken.
func (d *DB) newestUsageLife(ctx context.Context) (string, error) {
	if d.estate != EstateNode {
		return "", nil
	}
	life, err := newestUsageLife(ctx, d.sql)
	if err != nil {
		return "", fmt.Errorf("store: read which usage days this file's rows count in: %w", err)
	}
	return life, nil
}

func newestUsageLife(ctx context.Context, q querier) (string, error) {
	lives, err := usageLives(ctx, q)
	if err != nil || len(lives) == 0 {
		return "", err
	}
	return lives[len(lives)-1].Key, nil
}

func readUsageStart(ctx context.Context, tx *sql.Tx) (usageStart, error) {
	var s usageStart
	err := tx.QueryRowContext(ctx, `SELECT start, open_from, open_since, proof FROM usage_start WHERE id = 1`).
		Scan(&s.number, &s.openFrom, &s.openSince, &s.proof)
	if errors.Is(err, sql.ErrNoRows) {
		return usageStart{}, nil
	}
	return s, err
}

// putUsageStart records s under a new proof.
//
// BESIDE THE FILE FIRST, and synced: from then on no copy made so far matches, whatever
// becomes of the commit. Killed in between, or the write torn, the two differ, which costs
// one life too many. Inside the transaction, so that two callers can't cross.
func (d *DB) putUsageStart(ctx context.Context, tx *sql.Tx, s usageStart) error {
	s.proof = randomHex(16)
	if d.onDisk() {
		if err := writeSynced(d.path+startSuffix, s.proof); err != nil {
			return fmt.Errorf("write which start of this file runs, beside it: %w", err)
		}
	}
	_, err := tx.ExecContext(ctx, `
		INSERT INTO usage_start (id, start, open_from, open_since, proof, edition) VALUES (1, ?, ?, ?, ?, 0)
		ON CONFLICT (id) DO UPDATE SET start = excluded.start, open_from = excluded.open_from,
			open_since = excluded.open_since, proof = excluded.proof`,
		s.number, s.openFrom, s.openSince, s.proof)
	return err
}

// ranLast reports whether proof, this file's, is the one beside it. One that can't be read
// is none: the start goes on, in a life of its own.
func (d *DB) ranLast(proof string) bool {
	if !d.onDisk() {
		return true // nothing outlives the process, or was copied from it
	}
	beside, err := os.ReadFile(d.path + startSuffix)
	return err == nil && proof != "" && string(beside) == proof
}

func (d *DB) onDisk() bool { return d.path != "" && !strings.HasPrefix(d.path, ":memory:") }

func writeSynced(path, text string) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = f.WriteString(text)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// dropUsageLives removes each life no row of whose starts is left.
//
// BY THE ROWS, never their time: rows are written in the order of the starts, and a table
// keeps that order, a copy of it too, so its first row is of the oldest start it holds.
func dropUsageLives(ctx context.Context, tx *sql.Tx, oldest int64) error {
	for _, table := range usageRowTables {
		var start int64
		err := tx.QueryRowContext(ctx, `SELECT usage_id FROM `+table+` ORDER BY rowid LIMIT 1`).Scan(&start)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		oldest = min(oldest, start)
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM usage_lives WHERE first_start <
		(SELECT MAX(first_start) FROM usage_lives WHERE first_start <= ?)`, oldest)
	return err
}

// usageRowTables are the tables whose rows say which start wrote them.
var usageRowTables = []string{"crewlet_events", "scheduled_runs"}

// LowerUsageSince has the life the file is in begin no later than at: the clock it began by
// was ahead.
func (d *DB) LowerUsageSince(ctx context.Context, at time.Time) error {
	if d == nil || d.sql == nil {
		return ErrNoEstate
	}
	if err := d.Tx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE usage_lives SET since = ?1
			WHERE since > ?1 AND first_start = (SELECT MAX(first_start) FROM usage_lives)`, EncodeTime(at))
		return err
	}); err != nil {
		return fmt.Errorf("store: set back when this file's usage rows began: %w", err)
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
	s, err := readUsageStart(ctx, tx)
	switch {
	case err != nil:
		return err
	case s.openFrom == 0:
		return fmt.Errorf("no start of this file is undecided, so none can begin %s "+
			"(DB.TakeUsageStart comes first)", life)
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO usage_lives (first_start, life, since) VALUES (?, ?, ?)
		ON CONFLICT (first_start) DO UPDATE SET life = excluded.life, since = excluded.since`,
		s.openFrom, life, s.openSince)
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
		return tx.QueryRowContext(ctx, `UPDATE usage_start SET edition = MAX(edition + 1, ?1)
			WHERE id = 1 RETURNING edition`, EncodeTime(at)).Scan(&edition)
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
		l.Since = DecodeTime(since)
		lives = append(lives, l)
	}
	return lives, rows.Err()
}

// UsageRows is the rows of one life: of the starts from From to before Until, 0 for no end.
type UsageRows struct {
	From, Until int64

	// Since is when the life began, zero where that is not asked.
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
	said := ""
	if w.Rows.From > 0 {
		said = " AND " + alias + ".usage_id >= " + strconv.FormatInt(w.Rows.From, 10)
	}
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
