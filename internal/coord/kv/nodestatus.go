package kv

import (
	"bytes"
	"context"
	"errors"
	"fmt"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/coord"
)

// ---- the nodes' status records ------------------------------------------ //

// A node's status record is rows of the node status bucket, each under a key
// of its class ([coord.NodeStatusRowKey]): `node_status.<node>`,
// `mcp_status.<node>.<server>`, `model_status.<node>.<entry>`,
// `machine_status.<node>`, `box_pods_status.<node>`,
// `error_status.<node>`, `alarm_status.<node>`, `mail_status.<node>`,
// `files_status.<node>`, `clock_status.<node>` and `ending_status.<node>`, each class declared at
// [coord.MaxNodeStatusRowBytes] and read at the term ([nodeStatusHolding]). A node writes only under its own name, and the node is
// stamped from the key. The bucket's age, the apply status's, removes a dead node's rows
// (coord's nodestatusrecord.go).

// PutNodeStatusRow writes one row of this node's status, replacing it unless
// it holds a later epoch's.
//
// CONDITIONAL ON THE REVISION READ, as a removal is: the key's writers are
// its node's incarnations, and an earlier one's write still in flight never
// lands over a later one's row ([coord.NodeStatusRecords]). A round repeats
// only when the key moved between the read and the write, so rounds stay far
// below the shared bound ([fleetCASAttempts]). Every write refreshes the key's
// age, keeping a live node's row from ageing out.
func (f *FleetStore) PutNodeStatusRow(ctx context.Context, row coord.NodeStatusRow) error {
	if err := row.Check(); err != nil {
		return err
	}
	if b, ok := f.nodeStatus.(settledBucket); ok {
		if err := b.carriedBack(row.Key.Key(), len(row.Value)); err != nil {
			return err
		}
	}
	epoch, _ := coord.NodeStatusRowEpoch(row.Value)
	key, what := row.Key.Key(), fmt.Sprintf("write %s's status row %s", row.Key.Node, row.Key.Key())
	settled, err := casRetry(ctx, &f.nodeStatusTrips, what, func() (bool, error) {
		kve, err := f.get(ctx, f.nodeStatus, key)
		switch {
		case errors.Is(err, jetstream.ErrKeyNotFound):
			_, err = f.create(ctx, f.nodeStatus, key, row.Value)
			if errors.Is(err, jetstream.ErrKeyExists) {
				return false, nil
			}
		case err != nil:
			return false, unavailable(what, err)
		default:
			if was, ok := coord.NodeStatusRowEpoch(kve.Value()); ok && was > epoch {
				// A LATER INCARNATION'S ROW stands: this writer's
				// presence has moved on, and it is no error.
				return true, nil
			}
			_, err = f.nodeStatus.Update(ctx, key, row.Value, kve.Revision())
			if errors.Is(err, jetstream.ErrKeyRevisionMismatch) {
				return false, nil
			}
		}
		if err != nil {
			return false, unavailable(what, err)
		}
		return true, nil
	})
	switch {
	case err != nil:
		return err
	case !settled:
		return contended("PutNodeStatusRow", key)
	}
	return nil
}

// NodeStatusRecords returns every node's record, ordered by node, from ONE
// pass over the classes read names, filtered at the broker: never the whole
// bucket, and never a pass per class, which were four listings in sequence
// for the atlas's read where this is one. One pass is one read of every row
// it returns ([coord.AssembleNodeStatusRecords]).
func (f *FleetStore) NodeStatusRecords(ctx context.Context, read coord.NodeStatusRead) ([]coord.NodeStatusRecord, error) {
	classes := read.Classes()
	filters := make([]string, len(classes))
	for i, class := range classes {
		filters[i] = coord.DocumentFilter(string(class))
	}
	var rows []coord.NodeStatusRow
	err := eachEntryUnderAny(ctx, f.js, f.nodeStatus, filters, "the nodes' status rows",
		func(kve jetstream.KeyValueEntry) error {
			key, ok := coord.ParseNodeStatusKey(kve.Key())
			if !ok {
				// A key this backend did not write names no row.
				return nil
			}
			// COPIED: the entry's buffer belongs to the client.
			rows = append(rows, coord.NodeStatusRow{Key: key, Value: bytes.Clone(kve.Value()),
				Stored: stampOf[coord.InNodeStatus](kve)})
			return nil
		})
	if err != nil {
		return nil, err
	}
	return coord.AssembleNodeStatusRecords(rows), nil
}

// RemoveNodeStatusRow removes one row where it was written at an epoch no
// later than through; one that is not there, or is a later epoch's, is no
// error.
func (f *FleetStore) RemoveNodeStatusRow(ctx context.Context, key coord.NodeStatusRowKey, through int64) error {
	if err := key.Check(); err != nil {
		return err
	}
	kve, err := f.get(ctx, f.nodeStatus, key.Key())
	switch {
	case errors.Is(err, jetstream.ErrKeyNotFound):
		return nil
	case err != nil:
		return unavailable(fmt.Sprintf("read %s to remove it", key.Key()), err)
	}
	return f.removeNodeStatusEntry(ctx, kve, through)
}

// removeNodeStatusEntry purges a row as read unless it was written at an
// epoch past through.
//
// A PURGE AT THE REVISION READ: a key that moved since was written by a
// later incarnation, or by this node's writer again, and that row stays. A
// purge's marker ages out with the bucket. An undecodable row is removed
// too: no reader counts it.
func (f *FleetStore) removeNodeStatusEntry(ctx context.Context, kve jetstream.KeyValueEntry, through int64) error {
	if epoch, ok := coord.NodeStatusRowEpoch(kve.Value()); ok && epoch > through {
		return nil
	}
	err := f.nodeStatus.Purge(ctx, kve.Key(), lastRevision(kve.Revision()))
	switch {
	case err == nil:
		return nil
	case lostUpdateRace(err):
		return nil
	default:
		return unavailable(fmt.Sprintf("remove %s", kve.Key()), err)
	}
}

// DeleteNodeStatus removes every row of a node written at an epoch no later
// than through: its own row FIRST, so a listing whose pass meets the removal
// reads the own row gone before any other, and counts none of the node rather
// than part of it ([coord.AssembleNodeStatusRecords]); then its row of every other
// class that names nothing under it, then one pass over the named ones. One that is not
// there, or is a later epoch's, is no error.
func (f *FleetStore) DeleteNodeStatus(ctx context.Context, node string, through int64) error {
	if node == "" {
		return fmt.Errorf("%w (removing one)", coord.ErrNoNodeStatus)
	}
	for _, class := range coord.NodeStatusClasses {
		if class.Named() {
			continue
		}
		if err := f.RemoveNodeStatusRow(ctx, coord.NodeStatusRowKey{Class: class, Node: node}, through); err != nil {
			return err
		}
	}
	var found []jetstream.KeyValueEntry
	err := eachEntryUnderAny(ctx, f.js, f.nodeStatus, []string{
		coord.DocumentFilter(string(coord.NodeStatusMCP), node),
		coord.DocumentFilter(string(coord.NodeStatusModel), node),
	}, "the named rows of "+node+" to remove them", func(kve jetstream.KeyValueEntry) error {
		found = append(found, kve)
		return nil
	})
	if err != nil {
		return err
	}
	for _, kve := range found {
		if err := f.removeNodeStatusEntry(ctx, kve, through); err != nil {
			return err
		}
	}
	return nil
}
