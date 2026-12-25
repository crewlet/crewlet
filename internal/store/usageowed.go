package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// UsageOwed is one usage record this node keeps until it is on the usage log again
// (usage_owed).
type UsageOwed struct {
	// Object is the record's subject.
	Object string

	// Framed marks the signed bytes of a record this build could not read, where a
	// readable one is its plain body.
	Framed bool

	// Copy tells apart the records of one object that could not be merged into one.
	Copy int

	Body []byte
}

// UsageSaved is which rows this node last looked through for usage records their log
// lost: the log's generation, and the copy of the estate.
type UsageSaved struct {
	Generation     uint32
	EstateInstance string
}

// UsageSaved reads what the usage rows were last looked through under, and false when
// they never were.
func (d *DB) UsageSaved(ctx context.Context) (UsageSaved, bool, error) {
	if d == nil || d.sql == nil {
		return UsageSaved{}, false, ErrNoEstate
	}
	var saved UsageSaved
	err := d.sql.QueryRowContext(ctx,
		`SELECT generation, estate_instance FROM usage_saved WHERE id = 1`).
		Scan(&saved.Generation, &saved.EstateInstance)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return UsageSaved{}, false, nil
	case err != nil:
		return UsageSaved{}, false, fmt.Errorf("store: read which usage rows were last looked through: %w", err)
	}
	return saved, true, nil
}

// SetUsageSaved records that every usage record the log lost under saved is in
// usage_owed.
func (d *DB) SetUsageSaved(ctx context.Context, saved UsageSaved) error {
	if d == nil || d.sql == nil {
		return ErrNoEstate
	}
	if _, err := d.sql.ExecContext(ctx, `
		INSERT INTO usage_saved (id, generation, estate_instance) VALUES (1, ?, ?)
		ON CONFLICT (id) DO UPDATE SET generation = excluded.generation,
			estate_instance = excluded.estate_instance`,
		saved.Generation, saved.EstateInstance); err != nil {
		return fmt.Errorf("store: write which usage rows were looked through: %w", err)
	}
	return nil
}

// KeepUsageOwed keeps records in one transaction, each merged into the first one already
// kept for its object that merge can join it with, else beside them all.
func (d *DB) KeepUsageOwed(ctx context.Context, records []UsageOwed,
	merge func(kept, more UsageOwed) ([]byte, bool)) error {

	if d == nil || d.sql == nil {
		return ErrNoEstate
	}
	if err := d.Tx(ctx, func(tx *sql.Tx) error {
		for _, rec := range records {
			kept, err := usageOwedOf(ctx, tx, rec)
			if err != nil {
				return err
			}
			rec.Copy = 0
			for _, was := range kept {
				if body, ok := merge(was, rec); ok {
					rec.Copy, rec.Body = was.Copy, body
					break
				}
				rec.Copy = was.Copy + 1
			}
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO usage_owed (object, framed, copy, body) VALUES (?, ?, ?, ?)
				ON CONFLICT (object, framed, copy) DO UPDATE SET body = excluded.body`,
				rec.Object, rec.Framed, rec.Copy, rec.Body); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return fmt.Errorf("store: keep the usage records owed to the log: %w", err)
	}
	return nil
}

// usageOwedOf reads every record kept of rec's object, framed as rec is, in copy order.
func usageOwedOf(ctx context.Context, tx *sql.Tx, rec UsageOwed) ([]UsageOwed, error) {
	rows, err := tx.QueryContext(ctx,
		`SELECT copy, body FROM usage_owed WHERE object = ? AND framed = ? ORDER BY copy`,
		rec.Object, rec.Framed)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []UsageOwed
	for rows.Next() {
		was := UsageOwed{Object: rec.Object, Framed: rec.Framed}
		if err := rows.Scan(&was.Copy, &was.Body); err != nil {
			return nil, err
		}
		out = append(out, was)
	}
	return out, rows.Err()
}

// UsageOwed reads up to limit kept records past after, in key order; the zero
// UsageOwed is before every one.
func (d *DB) UsageOwed(ctx context.Context, after UsageOwed, limit int) ([]UsageOwed, error) {
	if d == nil || d.sql == nil {
		return nil, ErrNoEstate
	}
	rows, err := d.sql.QueryContext(ctx, `
		SELECT object, framed, copy, body FROM usage_owed
		 WHERE (object, framed, copy) > (?, ?, ?) ORDER BY object, framed, copy LIMIT ?`,
		after.Object, after.Framed, after.Copy, limit)
	if err != nil {
		return nil, fmt.Errorf("store: read the usage records owed to the log: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []UsageOwed
	for rows.Next() {
		var rec UsageOwed
		if err := rows.Scan(&rec.Object, &rec.Framed, &rec.Copy, &rec.Body); err != nil {
			return nil, fmt.Errorf("store: scan a usage record owed to the log: %w", err)
		}
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: read the usage records owed to the log: %w", err)
	}
	return out, nil
}

// SettleUsageOwed forgets kept records in one transaction, but for one whose object is
// owed more by now: a save merges into the row a pass is still putting back.
func (d *DB) SettleUsageOwed(ctx context.Context, records []UsageOwed) error {
	if d == nil || d.sql == nil {
		return ErrNoEstate
	}
	if len(records) == 0 {
		return nil
	}
	if err := d.Tx(ctx, func(tx *sql.Tx) error {
		for _, rec := range records {
			if _, err := tx.ExecContext(ctx,
				`DELETE FROM usage_owed WHERE object = ? AND framed = ? AND copy = ? AND body = ?`,
				rec.Object, rec.Framed, rec.Copy, rec.Body); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return fmt.Errorf("store: settle the usage records owed to the log: %w", err)
	}
	return nil
}
