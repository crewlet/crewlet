package gitlet

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/crewlet/crewlet/internal/statelog"
)

// THE EVICTION GATE ON THIS LOG: the record that installs or lifts it, and
// the rows the trim reads ([Domain.Evictions]) to stop counting an evicted
// node. A gate is keyed on ONE log's own positions, so the code log carries
// its own; the engine's node gate writes every identity-claiming log's from
// one judgement and reports each log's outcome separately.

// EvictNode installs the gate that drops a node's records on this log, at this
// log's own position, so every node reaches the same verdict from the shared
// order, with no clock and no coordination read. Whether the node may be
// evicted is the engine's node gate's question, asked once before any log is
// written.
func (s *Store) EvictNode(ctx context.Context, actor Actor, opID, nodeID string, past ...statelog.Position) (statelog.Result, error) {
	return s.gateNode(ctx, actor, opID, nodeID, false, past)
}

// ReadmitNode is the INVERSE COMMIT rather than a delete, so an eviction's
// whole history survives a replay.
func (s *Store) ReadmitNode(ctx context.Context, actor Actor, opID, nodeID string, past ...statelog.Position) (statelog.Result, error) {
	return s.gateNode(ctx, actor, opID, nodeID, true, past)
}

// gateNode publishes one eviction record, arbitrated on the node's own subject
// so an eviction and its readmission contend only with each other. The
// framework answers a retry from the ledger; this adds whether the record its
// operation landed is still in force ([statelog.GateStanding]).
func (s *Store) gateNode(ctx context.Context, actor Actor, opID, nodeID string,
	readmit bool, past []statelog.Position) (statelog.Result, error) {

	switch {
	case nodeID == "":
		return statelog.Result{}, errors.New("gitlet: an eviction names no node")
	case opID == "":
		return statelog.Result{}, fmt.Errorf("gitlet: the eviction of %s has no operation "+
			"id — a retry under a fresh one would write the gate twice", nodeID)
	}
	if err := actor.validate(); err != nil {
		return statelog.Result{}, err
	}
	subject := EvictionSubject(nodeID)
	scope := []string{DomainPath()}
	at := s.now()
	return s.publisher.Publish(ctx, statelog.Request{
		Subject:  subject.statelog(),
		Scope:    statelog.ScopeSet{Paths: scope},
		OpID:     opID,
		Pattern:  statelog.PatternArbitrated,
		NodeGate: true, Past: past,
		Standing: func(tx *sql.Tx, held statelog.Position) error {
			row, found, err := standingIn(ctx, tx, nodeID)
			if err != nil {
				return err
			}
			return statelog.GateStanding(opID, nodeID, readmit, held, row, found)
		},
		Decide: func(_ *sql.Tx, stamp statelog.Stamp) (statelog.Decision, error) {
			return recordFor(stamp, subject, OpEviction, scope, opID, actor, Eviction{
				NodeID: nodeID, EvictedBy: actor.ID,
				EvictedAt: at, Readmitted: readmit, Stands: stamp.Stands(readmit), Past: stamp.Past(),
			}, at)
		},
	})
}

// standingIn is nodeID's eviction row on this log, read in the caller's
// transaction.
func standingIn(ctx context.Context, tx *sql.Tx, nodeID string) (statelog.EvictionRow, bool, error) {
	var from sql.NullInt64
	var readmitted sql.NullInt64
	err := tx.QueryRowContext(ctx, evictionSQL, nodeID).Scan(&from, &readmitted)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return statelog.EvictionRow{}, false, nil
	case err != nil:
		return statelog.EvictionRow{}, false, fmt.Errorf("gitlet: read %s's eviction row: %w", nodeID, err)
	}
	return statelog.EvictionRow{
		NodeID: nodeID, From: uint64(from.Int64), Readmitted: uint64(readmitted.Int64),
		// The comparison [Fence.Evicted] makes, so a retry and the node's
		// own fence agree on whether it is back.
		Back: readmitted.Valid && readmitted.Int64 > from.Int64,
	}, true, nil
}
