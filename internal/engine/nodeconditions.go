package engine

import (
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/statelog"
)

// THE NODES THAT SHOULD RUN AND DON'T, for the alarms about them (statelog's `node_gone` and
// `node_failing`), and those whose removal waits for somebody (`node_removal_waits`). NO NODE
// REMEMBERS WHAT IT SAW OF ANOTHER: how long nothing has come from one is told by the stamps the
// stores put on what it wrote, and how its starts went by what each of them left on the record of
// the nodes away ([awayKept.takeOver]). So every data node judges alike, and one that has only
// just started as well as any other.

// nodesRead is one reading of everything the nodes are judged by.
type nodesRead struct {
	// self is the node that reads, which is never judged.
	self string
	// rows is the positions register with the rows that can't be read ([withUnread]), and where is where every node is, nil where it
	// couldn't be read. rowsRead is whether the register could.
	rows     []coord.NodePositions
	rowsRead bool
	where    *fleetWhere
	// evicted is whom each log has evicted.
	evicted logEvictions
	// removals is every node's removal there is, in the order they were asked for, and
	// removalsRead whether they could be read.
	removals     []coord.NodeRemoval
	removalsRead bool
	now          fleettime.Clock
	// ttl is how long a node's word on the record of the nodes away stands.
	ttl time.Duration
	// startWithin is how long a node's start may take, the rejoin window.
	startWithin time.Duration
}

// errNodesUnread is a reading a part of which failed.
var errNodesUnread = errors.New("engine: the fleet's nodes can't be judged by a part of what is kept of them")

// reading fills the nodes' half of a reading at now. NOBODY IS JUDGED BY A PART: a node that a
// failed read left out would clear its alarm, so without every one nobody is judged at all, and
// what stood stands ([statelog.Unjudged]).
func (n nodesRead) reading(now time.Time, out *statelog.Reading) {
	switch nodes, err := n.conditions(); {
	case err == nil:
		out.Nodes, out.NodesAt = nodes, now
	case errors.Is(err, errNodesUnread):
		out.Misses(statelog.SourceNodes, false)
	default: // whom a log has evicted, which is this node's own copy of it and not the coordination store
		out.Misses(statelog.SourceEvictions, false)
	}
	if n.removalsRead {
		out.NodeRemovals, out.NodeRemovalsAt = n.removalConditions(), now
	} else {
		out.Misses(statelog.SourceRemovals, false)
	}
}

// removalConditions is each removal that isn't over. One that only comes after another waits for nothing itself
// ([coord.NodeRemoval.Behind]).
func (n nodesRead) removalConditions() (out []statelog.NodeRemovalCondition) {
	for _, is := range n.removals {
		if is.Step != coord.RemovalOut {
			out = append(out, statelog.NodeRemovalCondition{Node: is.Node, Returns: is.Step == coord.RemovalReturns, Waits: is.Waits,
				For: is.Since.Age(n.now), Since: is.Since.Shown()})
		}
	}
	return out
}

// conditions is every other node that should run and whose engine doesn't, by id: each that a log
// still counts, and each that owes its return ([coord.NodesAway.Now]), unless every log has let
// go of it, or somebody stopped or removed it. A node that starts for the first time owes none:
// somebody is adding it.
func (n nodesRead) conditions() ([]statelog.NodeCondition, error) {
	if !n.rowsRead || n.where == nil || !n.removalsRead {
		return nil, errNodesUnread
	}
	waiting, removed, err := n.evicted.waitingFor(n.rows)
	if err != nil {
		return nil, err
	}
	should := map[string]statelog.NodeCondition{}
	newest, listened := registerKept(n.rows)
	for _, row := range n.rows {
		if logs := waiting[row.NodeID]; logs > 0 {
			should[row.NodeID] = statelog.NodeCondition{Node: row.NodeID, Logs: logs,
				Heard: row.StoredAt.Shown(), Silent: newest.Since(row.StoredAt)}
		}
	}
	for _, away := range n.where.away.Now(n.now) {
		c, counted := should[away.Node]
		if !counted && away.Reason == coord.AwayStart {
			continue
		}
		if last := n.lastWord(away); !counted || last.Past(n.now) < c.Silent {
			c.Heard, c.Silent = last.Shown(), last.Past(n.now)
		}
		c.Node, c.Since, c.Told, c.Trying = away.Node, away.Since, away.By != "", away.Trying
		if away.Failed != nil {
			c.Tries, c.FailedSince = away.Failed.Tries, away.Failed.Since
		}
		should[away.Node] = c
	}
	maps.DeleteFunc(should, func(node string, _ statelog.NodeCondition) bool {
		_, runs := n.where.nodes[node].engine()
		_, stopped := n.where.stopped[node]
		return runs || stopped || removed[node] || node == n.self || slices.ContainsFunc(n.removals,
			func(is coord.NodeRemoval) bool { return is.Node == node && is.Step != coord.RemovalReturns })
	})
	out := slices.SortedFunc(maps.Values(should), func(a, b statelog.NodeCondition) int {
		return strings.Compare(a.Node, b.Node)
	})
	for i := range out {
		out[i].StartWithin, out[i].Listened = n.startWithin, listened
	}
	return out, nil
}

// keptRowGap is how far apart a node's rows may be stored and still be one run of them
// ([coord.NodePositions.Kept]): four heartbeats, for [donorRowFresh]'s reason.
const keptRowGap = 4 * statelog.PositionHeartbeat

// registerKept is when the register was last written to, by whichever node, and for how long
// up to then one of them kept its row in it.
//
// SILENCE IS MEASURED TO THE NEWEST ROW and not to now, since where the register takes no writes
// every row in it stands still. AND NOBODY IS SILENT FOR LONGER THAN ANOTHER WAS HEARD: after
// the whole company was down, or its store was, every row is as old as that lasted, and the
// first node back would call each gone that isn't back yet.
func registerKept(rows []coord.NodePositions) (newest coord.Stored[coord.InPositions], listened time.Duration) {
	for _, row := range rows {
		if newest.Before(row.StoredAt) {
			newest = row.StoredAt
		}
	}
	for _, row := range rows {
		if newest.Since(row.StoredAt) <= keptRowGap {
			listened = max(listened, row.StoredAt.Since(row.Kept(keptRowGap)))
		}
	}
	return newest, listened
}

// lastWord is when away was written: its node gives itself returnWithin from there as it goes, and
// a term of its lease otherwise ([awayKept.renewed]).
func (n nodesRead) lastWord(away coord.NodeAway) fleettime.Deadline {
	if away.State == coord.AwayGone {
		return away.Until.Plus(-returnWithin)
	}
	return away.Until.Plus(-n.ttl)
}
