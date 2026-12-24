package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/advisor"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/statelog"
)

// GoneNodes is every node a state log or the broker still counts that is not there (it
// holds no presence lease), by id, however short a while: the reader says how long is
// long. Its silence is since it last wrote its row of the positions register, on the
// REGISTER's clock: the instant in the row is that node's own, shown and never judged. A
// node that is live without the estate is there, and what still counts it is the broker
// listing's and the trim's to say.
//
// ANYTHING UNREAD IS AN ERROR, never a node left out or put in: a caller that took a
// failed read for "nobody is gone" would close what it said of one that is.
func (e *Engine) GoneNodes(ctx context.Context) ([]advisor.GoneNode, error) {
	if e.backends == nil || e.backends.Fleet == nil {
		return nil, errors.New("engine: this node has no coordination store to tell which nodes are gone")
	}
	rows, err := e.backends.Fleet.Positions(ctx)
	if err != nil {
		return nil, fmt.Errorf("engine: read the positions register: %w", err)
	}
	now, err := coord.ReadStoreNow[coord.InPositions](ctx, e.backends.Fleet)
	if err != nil {
		return nil, fmt.Errorf("engine: read the positions register's clock: %w", err)
	}
	broker, err := e.FleetBroker().List(ctx)
	if err != nil {
		return nil, err
	}
	if broker.GroupError != "" {
		return nil, fmt.Errorf("engine: whom the broker still counts is unread: %s", broker.GroupError)
	}
	waiting, err := e.waitingLogs(ctx, rows)
	if err != nil {
		return nil, err
	}
	return stillCounted(rows, now, waiting, broker), nil
}

// stillCounted is the nodes of rows that broker lists no live node for and that a log
// (waiting, by node) or its metadata group still counts.
func stillCounted(rows []coord.NodePositions, now coord.StoreNow[coord.InPositions], waiting map[string]int,
	broker BrokerView) []advisor.GoneNode {

	live := map[string]bool{}
	for _, n := range broker.Nodes {
		live[n.Node] = true
	}
	var out []advisor.GoneNode
	for _, row := range rows {
		n := advisor.GoneNode{Node: row.NodeID, Silent: row.StoredAt.Age(now), Logs: waiting[row.NodeID],
			Member: broker.Group != nil && broker.Group.Counts(jetstream.PeerIDOf(row.NodeID))}
		if !live[row.NodeID] && (n.Logs > 0 || n.Member) {
			out = append(out, n)
		}
	}
	slices.SortFunc(out, func(a, b advisor.GoneNode) int { return strings.Compare(a.Node, b.Node) })
	return out
}

// waitingLogs is how many state logs still count each node of rows, an eviction taken as
// it lands: the trim lets go a fence window later ([statelog.EvictionFenceWindow]), and by
// then there is nothing left for a person to do.
//
// AN EVICTION THIS NODE CAN'T READ IS AN ERROR, where [Engine.countedOn] counts the node:
// holding a deletion back costs nothing, but a node somebody already evicted must not be
// put to them again.
func (e *Engine) waitingLogs(ctx context.Context, rows []coord.NodePositions) (map[string]int, error) {
	waiting, evictedOn, carry := map[string]int{}, map[string]int{}, 0
	var carriesNone []string
	for _, domain := range registeredDomains() {
		if !domain.ClaimsIdentity() {
			carriesNone = append(carriesNone, domain.Name())
			continue
		}
		carry++
		tombs, read := logTombstones(ctx, e.backends.Store, domain, e.runningOf(domain), 0)
		if !read {
			return nil, fmt.Errorf("engine: this node can't read whom the %s log has evicted", domain.Name())
		}
		evicted := map[string]bool{}
		for _, tomb := range tombs {
			evicted[tomb.NodeID] = true
		}
		for id := range evicted {
			evictedOn[id]++
		}
		for _, n := range statelog.CountedLess(reportedPositions(rows, domain.Name()), nil, evicted) {
			waiting[n.NodeID]++
		}
	}
	// A LOG THAT CARRIES NO EVICTIONS lets go of a node once every log that does has
	// ([statelog.EvictedFromAll]).
	for _, name := range carriesNone {
		for _, n := range reportedPositions(rows, name) {
			if evictedOn[n.NodeID] < carry {
				waiting[n.NodeID]++
			}
		}
	}
	return waiting, nil
}
