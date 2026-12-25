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

// KeepUsageOwed keeps records in one transaction, each merged with the one already
// kept for its object.
func (d *DB) KeepUsageOwed(ctx context.Context, records []UsageOwed,
	merge func(kept, more UsageOwed) ([]byte, error)) error {

	if d == nil || d.sql == nil {
		return ErrNoEstate
	}
	if err := d.Tx(ctx, func(tx *sql.Tx) error {
		for _, rec := range records {
			kept, body := UsageOwed{Object: rec.Object, Framed: rec.Framed}, rec.Body
			err := tx.QueryRowContext(ctx,
				`SELECT body FROM usage_owed WHERE object = ? AND framed = ?`,
				rec.Object, rec.Framed).Scan(&kept.Body)
			if err == nil {
				body, err = merge(kept, rec)
			}
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO usage_owed (object, framed, body) VALUES (?, ?, ?)
				ON CONFLICT (object, framed) DO UPDATE SET body = excluded.body`,
				rec.Object, rec.Framed, body); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return fmt.Errorf("store: keep the usage records owed to the log: %w", err)
	}
	return nil
}

// UsageOwed reads up to limit kept records past after, in key order; the zero
// UsageOwed is before every one.
func (d *DB) UsageOwed(ctx context.Context, after UsageOwed, limit int) ([]UsageOwed, error) {
	if d == nil || d.sql == nil {
		return nil, ErrNoEstate
	}
	rows, err := d.sql.QueryContext(ctx, `
		SELECT object, framed, body FROM usage_owed
		 WHERE (object, framed) > (?, ?) ORDER BY object, framed LIMIT ?`,
		after.Object, after.Framed, limit)
	if err != nil {
		return nil, fmt.Errorf("store: read the usage records owed to the log: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []UsageOwed
	for rows.Next() {
		var rec UsageOwed
		if err := rows.Scan(&rec.Object, &rec.Framed, &rec.Body); err != nil {
			return nil, fmt.Errorf("store: scan a usage record owed to the log: %w", err)
		}
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: read the usage records owed to the log: %w", err)
	}
	return out, nil
}

// SettleUsageOwed forgets one kept record, unless its object is owed more by now than
// rec: a save merges into the row a pass is still putting back.
func (d *DB) SettleUsageOwed(ctx context.Context, rec UsageOwed) error {
	if d == nil || d.sql == nil {
		return ErrNoEstate
	}
	if _, err := d.sql.ExecContext(ctx,
		`DELETE FROM usage_owed WHERE object = ? AND framed = ? AND body = ?`,
		rec.Object, rec.Framed, rec.Body); err != nil {
		return fmt.Errorf("store: settle a usage record owed to the log: %w", err)
	}
	return nil
}
