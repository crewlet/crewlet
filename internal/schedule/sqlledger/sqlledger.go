// Package sqlledger is the durable [schedule.Ledger] over the `scheduled_runs`
// table: this node's audit record of what its scheduler dispatched.
//
// The fleet's at-most-once claim is the coordination store's (see
// [schedule.SharedClaimer]); what this table is for is the record. The usage
// domain derives every schedule's history from it (store.DB.UsageForDay), so a
// fire this node sent reaches every data node, joined with what became of it.
// Nothing reads the table's history through this package: a claim, a purge
// and the one yes or no the catchup pass asks are the whole of what it does
// there. Beside it, `schedule_claims_open` holds the claims this node has asked
// the fleet for and not recorded an answer to.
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

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/schedule"
	"github.com/crewlet/crewlet/internal/store"
)

// DB is the database surface this ledger needs: statements and reads, no
// transaction management, no schema.
//
// Narrow and consumer-defined so the ledger can be handed a *sql.DB, a
// *sql.Tx or a *sql.Conn without any of them having to know about it, and so
// nothing here can reach past the two tables it owns.
type DB interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Ledger is the `scheduled_runs` dispatch ledger.
type Ledger struct{ db DB }

// New returns a ledger over db. The schema is the store's (0004_runtime.sql and
// 0094_a_claim_nobody_answered_is_accounted_for.sql);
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
	scheduled_at, fired_at, outcome, trace_id
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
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

// minuteClaimedSQL asks for any row of one minute, whatever its runner.
//
// The four columns are the leading columns of the table's primary key, so the
// read is one probe of that index rather than a scan of the ledger.
const minuteClaimedSQL = `
SELECT EXISTS (
	SELECT 1 FROM scheduled_runs
	WHERE scope_type = ? AND scope_id = ? AND schedule_name = ? AND fire_label = ?
)`

// MinuteClaimed reports whether any row holds the minute, for any runner or
// for none.
func (l *Ledger) MinuteClaimed(ctx context.Context, minute schedule.FireMinute) (bool, error) {
	if l == nil || l.db == nil {
		return false, ErrNoDB
	}
	var held bool
	if err := l.db.QueryRowContext(ctx, minuteClaimedSQL,
		string(minute.Scope), minute.ScopeID, minute.ScheduleName, minute.FireLabel,
	).Scan(&held); err != nil {
		return false, fmt.Errorf("sqlledger: read %s/%s/%s: %w",
			minute.ScopeID, minute.ScheduleName, minute.FireLabel, err)
	}
	return held, nil
}

const openClaimSQL = `
INSERT INTO schedule_claims_open (
	claim_id, scope_type, scope_id, schedule_name, fire_label, target_handle, scheduled_at, outcome
) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (claim_id) DO UPDATE SET outcome = excluded.outcome WHERE outcome != excluded.outcome`

// OpenClaim keeps a claim that is about to be asked for.
func (l *Ledger) OpenClaim(ctx context.Context, run schedule.Run) error {
	if l == nil || l.db == nil {
		return ErrNoDB
	}
	if err := schedule.Unopenable(run); err != nil {
		return err
	}
	if _, err := l.db.ExecContext(ctx, openClaimSQL, run.ClaimID.String(),
		string(run.Scope), run.ScopeID, run.ScheduleName, run.FireLabel, run.TargetHandle,
		store.EncodeTime(run.ScheduledAt), string(run.LeftAs)); err != nil {
		return fmt.Errorf("sqlledger: keep the open claim on %s/%s/%s: %w",
			run.ScopeID, run.ScheduleName, run.FireLabel, err)
	}
	return nil
}

const openClaimsSQL = `
SELECT claim_id, scope_type, scope_id, schedule_name, fire_label, target_handle, scheduled_at, outcome
  FROM schedule_claims_open ORDER BY scheduled_at, claim_id`

// OpenClaims is every open claim, oldest fire first.
func (l *Ledger) OpenClaims(ctx context.Context) ([]schedule.Run, error) {
	if l == nil || l.db == nil {
		return nil, ErrNoDB
	}
	rows, err := l.db.QueryContext(ctx, openClaimsSQL)
	if err != nil {
		return nil, fmt.Errorf("sqlledger: read the open claims: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var open []schedule.Run
	for rows.Next() {
		var (
			run            schedule.Run
			claim          string
			scope, outcome string
			due            int64
		)
		if err = rows.Scan(&claim, &scope, &run.ScopeID, &run.ScheduleName, &run.FireLabel,
			&run.TargetHandle, &due, &outcome); err != nil {
			return nil, fmt.Errorf("sqlledger: read an open claim: %w", err)
		}
		if run.ClaimID, err = uuid.Parse(claim); err != nil {
			return nil, fmt.Errorf("sqlledger: read the open claim %q: %w", claim, err)
		}
		run.Scope, run.LeftAs = types.ScheduleScope(scope), schedule.Outcome(outcome)
		run.ScheduledAt = store.DecodeTime(due)
		open = append(open, run)
	}
	if err = rows.Err(); err != nil {
		return nil, fmt.Errorf("sqlledger: read the open claims: %w", err)
	}
	return open, nil
}

// CloseClaim forgets an open claim.
func (l *Ledger) CloseClaim(ctx context.Context, claim uuid.UUID) error {
	if l == nil || l.db == nil {
		return ErrNoDB
	}
	if _, err := l.db.ExecContext(ctx,
		`DELETE FROM schedule_claims_open WHERE claim_id = ?`, claim.String()); err != nil {
		return fmt.Errorf("sqlledger: close the open claim %s: %w", claim, err)
	}
	return nil
}

// purgeSQL is the two sweeps: a row by when it fired, an open claim by when its
// fire was due.
var purgeSQL = []string{
	`DELETE FROM scheduled_runs WHERE fired_at < ?`,
	`DELETE FROM schedule_claims_open WHERE scheduled_at < ?`,
}

// Purge drops rows fired strictly before the cutoff, and open claims on fires due
// before it, returning how many went.
//
// Deleting the row deletes the claim, because in this backend they are the
// same row — which is the property a twin has to reproduce by hand, and the
// one a twin most easily gets wrong.
func (l *Ledger) Purge(ctx context.Context, before time.Time) (int, error) {
	if l == nil || l.db == nil {
		return 0, ErrNoDB
	}
	dropped := 0
	for _, statement := range purgeSQL {
		res, err := l.db.ExecContext(ctx, statement, store.EncodeTime(before))
		if err != nil {
			return dropped, fmt.Errorf("sqlledger: purge: %w", err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return dropped, fmt.Errorf("sqlledger: purge: rows affected: %w", err)
		}
		dropped += int(n)
	}
	return dropped, nil
}
