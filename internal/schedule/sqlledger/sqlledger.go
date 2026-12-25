// Package sqlledger is the durable [schedule.Ledger] over the `scheduled_runs`
// table: this node's audit record of what its scheduler dispatched.
//
// The fleet's at-most-once claim is the coordination store's (see
// [schedule.SharedClaimer]); what this table is for is the record. The usage
// domain derives every schedule's history from it (store.DB.UsageForDay), so a
// fire this node sent reaches every data node, joined with what became of it.
// Nothing reads the table's history through this package: a claim, a purge
// and the one yes or no the catchup pass asks are the whole of what it does.
//
// It sits beside the scheduler rather than in internal/store because the SQL
// is what the LEDGER means, not what the store does — and because keeping it
// here leaves internal/schedule itself free of a database driver. Package
// schedule declares the interface, this package satisfies it, and both answer
// to internal/schedule/scheduletest.
package sqlledger

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/schedule"
	"github.com/crewlet/crewlet/internal/store"
)

// DB is the database surface this ledger needs: statements and reads, no
// transaction management, no schema.
//
// Narrow and consumer-defined so the ledger can be handed a *sql.DB, a
// *sql.Tx or a *sql.Conn without any of them having to know about it, and so
// nothing here can reach past the one table it owns.
type DB interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// Ledger is the `scheduled_runs` dispatch ledger.
type Ledger struct{ db DB }

// New returns a ledger over db. The schema is the store's (0004_runtime.sql);
// this package neither creates nor migrates it, so a caller that has not
// opened a migrated store gets an error from the first statement rather than a
// table quietly conjured with the wrong shape.
func New(db DB) *Ledger { return &Ledger{db: db} }

var _ schedule.Ledger = (*Ledger)(nil)

// ErrNoDB reports a ledger constructed without a database. It exists so the
// failure names itself rather than arriving as a nil dereference three frames
// into a tick.
var ErrNoDB = errors.New("sqlledger: no database")

const claimSQL = `
INSERT INTO scheduled_runs (
	scope_type, scope_id, schedule_name, fire_label, target_handle,
	scheduled_at, fired_at, outcome, trace_id, usage_id
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ` + store.UsageStartNow + `)
ON CONFLICT (scope_type, scope_id, schedule_name, fire_label, target_handle) DO NOTHING`

// Claim atomically records a fire, reporting whether this call wrote the row.
//
// The at-most-once guarantee is a composite PRIMARY KEY over the identity and
// DO NOTHING on conflict. The conflict target is named so the statement says
// WHICH constraint it expects to lose to: a bare DO NOTHING would also swallow
// a future constraint, and a row would silently stop being written.
//
// Reporting rests on RowsAffected, not RETURNING: database/sql gives it
// whatever the driver does, so the tri-state does not depend on a newer SQLite
// feature reaching the pinned one.
func (l *Ledger) Claim(ctx context.Context, run schedule.Run) (bool, error) {
	if l == nil || l.db == nil {
		return false, ErrNoDB
	}
	if err := schedule.Unstamped(run); err != nil {
		return false, err
	}
	res, err := l.db.ExecContext(ctx, claimSQL,
		string(run.Scope), run.ScopeID, run.ScheduleName, run.FireLabel, run.TargetHandle,
		store.EncodeTime(run.ScheduledAt), store.EncodeTime(run.FiredAt.Shown()),
		string(run.Outcome), run.TraceID,
	)
	if err != nil {
		// Unknown, never a refusal. A caller reading this as "already
		// claimed" would drop the fire for good; reading it as unknown
		// costs one tick.
		return false, fmt.Errorf("sqlledger: claim %s/%s/%s: %w",
			run.ScopeID, run.ScheduleName, run.FireLabel, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("sqlledger: claim %s/%s/%s: rows affected: %w",
			run.ScopeID, run.ScheduleName, run.FireLabel, err)
	}
	return n > 0, nil
}

// Record writes run where its identity has no row.
func (l *Ledger) Record(ctx context.Context, run schedule.Run) error {
	_, err := l.Claim(ctx, run)
	return err
}

// minuteRunnersSQL is the runner of every row of one minute.
//
// The four columns are the leading columns of the table's primary key, so the
// read is one probe of that index rather than a scan of the ledger.
const minuteRunnersSQL = `
SELECT target_handle FROM scheduled_runs
 WHERE scope_type = ? AND scope_id = ? AND schedule_name = ? AND fire_label = ?`

// Finish does nothing: the claim is the row.
func (l *Ledger) Finish(context.Context, schedule.Run) error { return nil }

// MinuteClaims answers who holds a row of the minute, one of no runner for a
// skip.
func (l *Ledger) MinuteClaims(ctx context.Context, minute schedule.FireMinute) ([]schedule.Run, error) {
	if l == nil || l.db == nil {
		return nil, ErrNoDB
	}
	unread := func(err error) error {
		return fmt.Errorf("sqlledger: read %s/%s/%s: %w", minute.ScopeID, minute.ScheduleName, minute.FireLabel, err)
	}
	rows, err := l.db.QueryContext(ctx, minuteRunnersSQL,
		string(minute.Scope), minute.ScopeID, minute.ScheduleName, minute.FireLabel)
	if err != nil {
		return nil, unread(err)
	}
	defer func() { _ = rows.Close() }()
	var held []schedule.Run
	for rows.Next() {
		run := schedule.Run{FireKey: schedule.FireKey{FireMinute: minute}}
		if err := rows.Scan(&run.TargetHandle); err != nil {
			return nil, unread(err)
		}
		held = append(held, run)
	}
	if err := rows.Err(); err != nil {
		return nil, unread(err)
	}
	return held, nil
}

const purgeSQL = `DELETE FROM scheduled_runs WHERE fired_at < ?`

// Purge drops rows fired strictly before the cutoff, returning how many went.
//
// Deleting the row deletes the claim, because in this backend they are the
// same row — which is the property a twin has to reproduce by hand, and the
// one a twin most easily gets wrong.
func (l *Ledger) Purge(ctx context.Context, before time.Time) (int, error) {
	if l == nil || l.db == nil {
		return 0, ErrNoDB
	}
	res, err := l.db.ExecContext(ctx, purgeSQL, store.EncodeTime(before))
	if err != nil {
		return 0, fmt.Errorf("sqlledger: purge: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("sqlledger: purge: rows affected: %w", err)
	}
	return int(n), nil
}
