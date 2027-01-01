package statelog

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/store"
)

// CarriedEviction is an eviction a node's rows brought to the log it re-anchored
// ([DecidedGates.Evicted]).
type CarriedEviction struct {
	// Node is who was evicted, By the operator who did it and At the broker's instant of
	// the eviction record on the log it was written to, which is how a node whose own rows
	// hold the readmission from that very eviction knows it again.
	Node string    `json:"node"`
	By   string    `json:"by,omitempty"`
	At   time.Time `json:"at"`

	// Lost is whether a restored log no longer holds it. What Node wrote there meanwhile was
	// taken by everybody on that log, so it counts from the generation record on alone.
	Lost bool `json:"lost,omitempty"`

	// Older is whether it is of a log deleted before the one restored, which no later
	// reanchor makes void.
	Older bool `json:"older,omitempty"`

	// Unread is whether the rows that a RESTORED log's reanchor goes on with never read it. The copy held only what they had read, so
	// it was written once the log had lost their last record ([Standings.evictedAfter]). Of any other reanchor that says nothing of when,
	// so none sets it. NOT SHOWN where a longer copy of the log was restored after a shorter one: that can bring back one from before
	// the loss.
	Unread bool `json:"unread,omitempty"`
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
//
// ONE THAT SAYS WHO STOOD EVICTED BEFORE IT ([DecidedGates.Since]) adds nothing: only rows
// that went through that reanchor apply it, and it set them ([EvictionTable.Set]).
func (t EvictionTable) Carry(ctx context.Context, tx *sql.Tx, p Position, gates DecidedGates) (int, error) {
	if gates.Since > 0 {
		return 0, nil
	}
	rows := 0
	for _, c := range gates.Evicted {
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

// Set leaves the table holding exactly evicted ([EvictionProbe.SetEvictions]). A gate below
// where a row of it ends then changes nothing.
func (t EvictionTable) Set(ctx context.Context, tx *sql.Tx, evicted []EvictionRow) error {
	if _, err := t.exec(ctx, tx, "drop the evictions", `DELETE FROM `+t.Name); err != nil {
		return err
	}
	for _, row := range evicted {
		back, version := sql.NullInt64{Int64: int64(row.Readmitted), Valid: row.Back}, row.From
		if row.Back {
			version = row.Readmitted
		}
		if _, err := t.exec(ctx, tx, "set the eviction of node "+row.NodeID, `
			INSERT INTO `+t.Name+`
				(node_id, at, by, from_position, readmitted_position, version)
			VALUES (?, ?, ?, ?, ?, ?)`,
			row.NodeID, t.instant(row.At), row.By, int64(row.From), back, int64(version)); err != nil {
			return err
		}
	}
	return nil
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
