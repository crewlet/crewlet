package engine

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/crewlet/crewlet/internal/advisor"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/raftpeer"
	"github.com/crewlet/crewlet/internal/statelog"
)

// GoneNodes is every data node that is not there (it holds no presence lease), by id,
// however short a while, with what still counts it: the state logs, the broker, or neither,
// once it was evicted from both. The reader says how long is long. Its silence is since it
// last wrote its row of the positions register, on the REGISTER's clock: the instant in the
// row is that node's own, shown and never judged. A node that is live without the estate is
// there, and what still counts it is the broker listing's and the trim's to say. ONE THAT
// SOMEBODY REMOVED IS NONE OF THESE until they have it back: its removal sees to what counts
// it ([NodeRemovals]). One whose row can't be read is told like any other. ANYTHING ELSE
// UNREAD IS AN ERROR, never a node left out or put in: a caller that took a failed read for
// "nobody is gone" would close what it said of one that is.
func (e *Engine) GoneNodes(ctx context.Context) ([]advisor.GoneNode, error) {
	if e.backends == nil || e.backends.Fleet == nil {
		return nil, errors.New("engine: this node has no coordination store to tell which nodes are gone")
	}
	rows, unread, err := readRegister(ctx, e.backends.Fleet)
	if err != nil {
		return nil, fmt.Errorf("engine: read the positions register: %w", err)
	}
	rows = withUnread(rows, unread)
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
	removals, err := e.backends.Fleet.NodeRemovals(ctx)
	if err != nil {
		return nil, fmt.Errorf("engine: read which nodes were removed: %w", err)
	}
	return goneNodesOf(rows, now, waiting, broker, removals), nil
}

// goneNodesOf is the nodes of rows that broker lists no live node for and that no removal is for, each with how
// many logs (waiting, by node) and whether the broker's metadata group still counts it.
func goneNodesOf(rows []coord.NodePositions, now coord.StoreNow[coord.InPositions], waiting map[string]int,
	broker BrokerView, removals []coord.NodeRemoval) []advisor.GoneNode {

	passed := map[string]bool{}
	for _, n := range broker.Nodes {
		passed[n.Node] = true
	}
	for _, r := range removals {
		if r.Step != coord.RemovalReturns {
			passed[r.Node] = true
		}
	}
	var out []advisor.GoneNode
	for _, row := range rows {
		if !passed[row.NodeID] {
			out = append(out, advisor.GoneNode{Node: row.NodeID, Silent: row.StoredAt.Age(now), Logs: waiting[row.NodeID],
				Member: broker.Group != nil && broker.Group.Counts(raftpeer.IDOf(row.NodeID))})
		}
	}
	slices.SortFunc(out, func(a, b advisor.GoneNode) int { return strings.Compare(a.Node, b.Node) })
	return out
}

// waitingLogs is how many state logs still count each node of rows
// ([logEvictions.waitingFor]). An eviction this node can't read is an error.
func (e *Engine) waitingLogs(ctx context.Context, rows []coord.NodePositions) (map[string]int, error) {
	waiting, _, err := e.readEvictions(ctx).waitingFor(rows)
	return waiting, err
}

// readEvictions is whom each state log has evicted, as this node has it now.
func (e *Engine) readEvictions(ctx context.Context) logEvictions {
	var held []heldLog
	for _, domain := range registeredDomains() {
		held = append(held, heldLog{domain: domain, running: e.runningOf(domain)})
	}
	evicted := logEvictions{}
	for i, on := range evictionsOn(ctx, e.backends.Store, held, nil) {
		evicted.landed(held[i].domain.Name(), on)
	}
	return evicted
}

// evictedAnywhere is every node id that a state log has evicted, in order, with an error for the logs that this node can't read it of, of
// every node or of one.
func (e *Engine) evictedAnywhere(ctx context.Context) ([]string, error) {
	ids, unread := map[string]bool{}, []string(nil)
	on := e.readEvictions(ctx)
	for _, domain := range registeredDomains() {
		log := on[domain.Name()]
		switch {
		case !log.read:
			unread = append(unread, domain.Name())
		case len(log.hides) > 0:
			unread = append(unread, fmt.Sprintf("%s (of %s)", domain.Name(), strings.Join(slices.Sorted(maps.Keys(log.hides)), ", ")))
		}
		maps.Copy(ids, log.evicted)
	}
	var err error
	if len(unread) > 0 {
		err = fmt.Errorf("engine: this node can't read whom these state logs have evicted: %s", strings.Join(unread, ", "))
	}
	return slices.Sorted(maps.Keys(ids)), err
}

// standingEvictions is that of the nodes called one of ids, but only where the eviction gives up what its node had: nobody was
// told of what one read that went on after it ([statelog.Standings.Gone]). ASKED OF THE NODE'S ROW AS IT IS NOW, never by what a
// beat found alone, since a removal may be asked for before this node's first. One that nobody can say it of isn't among them, so
// what its node had read is held to the log and named.
func (e *Engine) standingEvictions(ctx context.Context, s *stateLog, ids []string) logEvictions {
	evicted, running := e.readEvictions(ctx), s.running()
	gone, failed, asked := make([]map[string]bool, len(running)), make([]error, len(running)), false
	var asks sync.WaitGroup
	for i, on := range running {
		nodes := slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return !evicted[on.domain.Name()].evicted[id] })
		if len(nodes) == 0 {
			continue
		}
		asked = true
		asks.Go(func() {
			out, err := s.goneOn(ctx, on.domain, on.spec, on.standing(), nodes, false)
			if err != nil {
				failed[i] = fmt.Errorf("%s: %w", on.domain.Name(), err)
				return
			}
			gone[i] = out
		})
	}
	asks.Wait()
	if err := errors.Join(failed...); asked && !errors.Is(err, context.Canceled) { // or whoever asked went away
		s.evictionsRead.Lock()
		s.evictionsSaid = sayFailing(ctx, s.evictionsSaid, err, "node_removal_eviction_unread", "node_removal_eviction_read_again",
			"whether a node went on after these logs evicted it couldn't be read, so what it had read of them counts as lost with it "+
				"where they don't hold it")
		s.evictionsRead.Unlock()
	}
	stand := make(logEvictions, len(running))
	for i, on := range running {
		stand[on.domain.Name()] = logEvicted{evicted: gone[i]}
	}
	return stand
}

// on is how many of the logs have evicted the node.
func (l logEvictions) on(node string) (logs int) {
	for _, log := range l {
		if log.evicted[node] {
			logs++
		}
	}
	return logs
}

// untold is of how many of the logs nobody can tell whether they have evicted the node, of those that say it of any. NEITHER OF on's TWO
// ANSWERS: whoever waits for the node to be back waits for these too.
func (l logEvictions) untold(node string) (logs int) {
	for _, log := range l {
		if _, hidden := log.hides[node]; hidden {
			logs++
		}
	}
	return logs
}

// logEvictions is whom each state log has evicted, by the log's domain.
type logEvictions map[string]logEvicted

// logEvicted is that of one log: whom it has evicted, of whom nobody can tell it ([statelog.LogEvictions.Hides]), and whether this node
// could read it at all, with what hides everybody where that is why it couldn't.
type logEvicted struct {
	evicted map[string]bool
	hides   map[string]statelog.Hides
	read    bool
	hidden  statelog.Hides
}

// landed has domain's log say what on is.
func (l logEvictions) landed(domain string, on statelog.LogEvictions) {
	log := logEvicted{evicted: map[string]bool{}, hides: on.Hides, read: on.Read, hidden: on.Hidden}
	for _, tomb := range on.Tombstones {
		log.evicted[tomb.NodeID] = true
	}
	l[domain] = log
}

// evictionsUntoldError is a log of which this node can't read whom it has evicted, with what hides everybody where that is why.
type evictionsUntoldError struct {
	domain string
	hidden statelog.Hides
}

func (e *evictionsUntoldError) Error() string {
	said := fmt.Sprintf("engine: this node can't read whom the %s log has evicted", e.domain)
	if len(e.hidden.By) > 0 {
		said += ": " + e.hidden.Said()
	}
	return said
}

// Remedy is what ends that, as far as anything does.
func (e *evictionsUntoldError) Remedy() (out statelog.GateRemedy) {
	if len(e.hidden.By) > 0 {
		out.Detail = e.hidden.Ends()
	}
	return out
}

// waitingFor is how many state logs still count each node of rows, and which nodes every log
// that carries evictions has let go of. AN EVICTION COUNTS AS IT LANDS: the trim lets go a
// fence window later ([statelog.EvictionFenceWindow]), and by then there is nothing left for a
// person to do. ONE THAT CAN'T TELL IT OF A NODE counts that one, as the trim does.
//
// ONE THAT THIS NODE COULDN'T READ IS AN ERROR, where [Engine.countedOn] counts the node:
// holding a deletion back costs nothing, but a node somebody already evicted must not be
// put to them again.
func (l logEvictions) waitingFor(rows []coord.NodePositions) (waiting map[string]int, removed map[string]bool, err error) {
	waiting, removed = map[string]int{}, map[string]bool{}
	evictedOn, carry := map[string]int{}, 0
	var carriesNone []string
	for _, domain := range registeredDomains() {
		if !domain.ClaimsIdentity() {
			carriesNone = append(carriesNone, domain.Name())
			continue
		}
		carry++
		log := l[domain.Name()]
		if !log.read {
			return nil, nil, &evictionsUntoldError{domain: domain.Name(), hidden: log.hidden}
		}
		for id := range log.evicted {
			evictedOn[id]++
		}
		for _, n := range statelog.CountedLess(reportedPositions(rows, domain.Name()), nil, log.evicted) {
			waiting[n.NodeID]++
		}
	}
	for id, on := range evictedOn {
		removed[id] = on == carry
	}
	// A LOG THAT CARRIES NO EVICTIONS lets go of a node once every log that does has
	// ([statelog.EvictedFromAll]).
	for _, name := range carriesNone {
		for _, n := range reportedPositions(rows, name) {
			if !removed[n.NodeID] {
				waiting[n.NodeID]++
			}
		}
	}
	return waiting, removed, nil
}
