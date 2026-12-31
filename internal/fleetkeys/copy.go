package fleetkeys

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"

	"github.com/crewlet/crewlet/internal/coord"
)

// Database is a node's own one ([store.DB]).
type Database interface {
	Read(ctx context.Context, fn func(*sql.Tx) error) error
	Tx(ctx context.Context, fn func(*sql.Tx) error) error
}

// Copy is what a node keeps of the fleet's keys in its own database, sealed as they are stored.
type Copy struct{ db Database }

// NewCopy is the copy in db.
func NewCopy(db Database) *Copy { return &Copy{db: db} }

// FleetKeys reads each entry that the node keeps, by its name.
func (c *Copy) FleetKeys(ctx context.Context) ([]coord.FleetKey, error) {
	var out []coord.FleetKey
	err := c.db.Read(ctx, func(tx *sql.Tx) error {
		out = nil // A read may be run again.
		rows, err := tx.QueryContext(ctx, `SELECT record FROM fleet_keys ORDER BY name`)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var record string
			if err := rows.Scan(&record); err != nil {
				return err
			}
			var is coord.FleetKey
			if err := json.Unmarshal([]byte(record), &is); err != nil {
				return err
			}
			out = append(out, is)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("fleetkeys: read the table fleet_keys: %w", err)
	}
	return out, nil
}

// KeepFleetKeys keeps keys in the place of all that the node kept before: a use that the store no longer knows of isn't one.
func (c *Copy) KeepFleetKeys(ctx context.Context, keys []coord.FleetKey) error {
	return c.db.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM fleet_keys`); err != nil {
			return fmt.Errorf("fleetkeys: empty the table fleet_keys: %w", err)
		}
		for _, is := range keys {
			record, err := json.Marshal(is)
			if err != nil {
				return fmt.Errorf("fleetkeys: encode the fleet's key %s: %w", is.Name(), err)
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO fleet_keys (name, record) VALUES (?, ?)`, is.Name(), string(record)); err != nil {
				return fmt.Errorf("fleetkeys: write the fleet's key %s into the table fleet_keys: %w", is.Name(), err)
			}
		}
		return nil
	})
}
