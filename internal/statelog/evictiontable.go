package statelog

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/store"
)

// CarriedEviction is an eviction a node's rows brought to a log built again, from the one
// that was deleted ([DecidedGates.Evicted]).
type CarriedEviction struct {
	// Node is who was evicted, By the operator who did it and At the broker's instant of
	// the eviction record on the deleted log, which is how a node whose own rows hold the
	// readmission from that very eviction knows it again.
	Node string    `json:"node"`
	By   string    `json:"by,omitempty"`
	At   time.Time `json:"at"`
}

// EvictionTable is the table a domain keeps the nodes evicted from its log in: node_id, at,
// by, from_position, readmitted_position, version. A node is evicted between the two
// positions, half-open at both ends.
//
// ONE SET OF STATEMENTS for the domains that keep that shape: a log built again is read in
// order by nodes that hold no rows of it ([gateReader.fold]), and a table that applied one
// gate otherwise would leave two of them disagreeing about who counts.
type EvictionTable struct {
	Name string

	// Instant encodes the at column, nil for the store's own ([store.EncodeTime]).
	Instant func(time.Time) int64
}

// Evict applies node's eviction at p, stored at at. A second one clears the readmission, so
// evicted, readmitted, evicted reads as three facts.
func (t EvictionTable) Evict(ctx context.Context, tx *sql.Tx, p Position, node, by string, at time.Time) (int, error) {
	return t.exec(ctx, tx, "evict node "+node, `
		INSERT INTO `+t.Name+`
			(node_id, at, by, from_position, readmitted_position, version)
		VALUES (?, ?, ?, ?, NULL, ?)
		ON CONFLICT (node_id) DO UPDATE SET
			at = excluded.at, by = excluded.by,
			from_position = excluded.from_position,
			readmitted_position = NULL, version = excluded.version
		WHERE excluded.version > `+t.Name+`.version`,
		node, t.instant(at), by, p.Packed(), p.Packed())
}

// Readmit applies node's readmission at p, stored at at: an inverse commit rather than a
// delete, so an eviction's history survives a replay.
//
// ONE OF A NODE THESE ROWS HOLD NO EVICTION OF IS KEPT, over a window that holds nothing:
// the generation record of a log built again may carry the eviction it lifts, and applies
// only where nothing on that log has said otherwise ([EvictionTable.Carry]).
func (t EvictionTable) Readmit(ctx context.Context, tx *sql.Tx, p Position, node string, at time.Time) (int, error) {
	return t.exec(ctx, tx, "readmit node "+node, `
		INSERT INTO `+t.Name+`
			(node_id, at, by, from_position, readmitted_position, version)
		VALUES (?, ?, '', ?, ?, ?)
		ON CONFLICT (node_id) DO UPDATE SET
			readmitted_position = excluded.readmitted_position, version = excluded.version
		WHERE excluded.version > `+t.Name+`.version`,
		node, t.instant(at), p.Packed()-1, p.Packed(), p.Packed())
}

// Carry applies the evictions a generation record at p carries, each from p on, but for a
// node something on this log has evicted or readmitted already: that came later.
func (t EvictionTable) Carry(ctx context.Context, tx *sql.Tx, p Position, carried []CarriedEviction) (int, error) {
	rows := 0
	for _, c := range carried {
		n, err := t.exec(ctx, tx, "carry the eviction of node "+c.Node, `
			INSERT INTO `+t.Name+`
				(node_id, at, by, from_position, readmitted_position, version)
			VALUES (?, ?, ?, ?, NULL, ?)
			ON CONFLICT (node_id) DO NOTHING`,
			c.Node, t.instant(c.At), c.By, p.Packed(), p.Packed())
		if err != nil {
			return 0, err
		}
		rows += n
	}
	return rows, nil
}

// Clear drops every row: the evictions of a log deleted since, which count on the one built
// in its place from the record that carries them there ([EvictionProbe.ClearEvictions]).
func (t EvictionTable) Clear(ctx context.Context, tx *sql.Tx) error {
	_, err := t.exec(ctx, tx, "drop the evictions of a deleted log", `DELETE FROM `+t.Name)
	return err
}

// exec runs one statement on the table and counts the rows it wrote. The table's name is
// interpolated, since a driver cannot bind one, and checked for that ([validIdentifier]).
func (t EvictionTable) exec(ctx context.Context, tx *sql.Tx, what, statement string, args ...any) (int, error) {
	if !validIdentifier(t.Name) {
		return 0, fmt.Errorf("statelog: %q is not a table name", t.Name)
	}
	res, err := tx.ExecContext(ctx, statement, args...)
	if err != nil {
		return 0, fmt.Errorf("statelog: %s in %s: %w", what, t.Name, err)
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

func (t EvictionTable) instant(at time.Time) int64 {
	if t.Instant != nil {
		return t.Instant(at)
	}
	return store.EncodeTime(at)
}
