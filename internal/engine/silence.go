package engine

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// HOW LONG A NODE HAS RUN NO ENGINE, for what is given up with it. One that was killed writes
// nothing of it, so from its lease's lapse to its next start no record names it: for the minutes
// its machine takes to boot, mostly, with every box still on its disk. IT IS GONE ONLY ONCE THAT
// HAS LASTED THE HOST GRACE ([sandbox.Manager.HostGrace]), by one count whoever asks: from when its
// row in the fleet's store, which every node writes each [statelog.PositionHeartbeat], says that an
// engine last ran there. NOT FROM THE ROW: a node that fails its start tries again, and writes one
// each time.

// silentFor is how long node has run no engine as far as can be told, at being where it is: zero
// for one that runs. An error is a register that couldn't be read, which says nothing of the node.
func (e *Engine) silentFor(ctx context.Context, node string, at whereabouts) (time.Duration, error) {
	if _, runs := at.engine(); runs || e.backends.Fleet == nil {
		return 0, nil
	}
	nodes, err := e.backends.Fleet.NodeRecords(ctx, coord.NodeRecordsRead{Positions: true, Unread: true, Clocks: true})
	if err != nil {
		return 0, fmt.Errorf("engine: read when an engine last ran on node %s: %w", node, err)
	}
	rows := slices.Concat(nodes.Positions, nodes.Unread)
	silent := ranBefore(rows, nodes.Clocks, node)
	if at.away != nil && slices.ContainsFunc(nodes.Unread, func(r coord.NodePositions) bool { return r.NodeID == node }) {
		// ITS ROW COUNTS FROM ITS LAST START where it can't be read, and its own word of the record of the
		// nodes away from the first: how long its engine has been starting since it last ran. No longer than
		// another was heard, as [ranBefore] has it.
		_, listened := registerKept(rows)
		silent = max(silent, min(at.away.Trying, listened))
	}
	return silent, nil
}

// ranBefore is how long before the newest of rows an engine last ran on node: by its row among them,
// or, without `data`, among clocks. THE LATER OF THE TWO, since neither ever leaves the store and a node
// may have given up `data` or taken it on. NOBODY IS SILENT FOR LONGER THAN ANOTHER WAS HEARD
// ([registerKept]): after the whole company was down every other node's row is as old as that
// lasted. One with neither row has been silent for as long as that, and one that never got its first
// engine started since its first row. Stamp against stamp, all of them the store's.
//
// A STORE'S CLOCK SET BACK BY NEARLY THE GRACE may count a node too long that died since, where the
// newest row is another's that died before: accepted, as it takes both.
//
// A ROW THAT CAN'T BE READ COUNTS FROM WHEN IT WAS STORED ([coord.NodeRecords.Unread]), late and never early: no engine ran
// there later. A newer build writes one at each start that fails, which [Engine.silentFor] sees to.
func ranBefore(rows []coord.NodePositions, clocks []coord.NodeClock, node string) time.Duration {
	newest, listened := registerKept(rows)
	var last coord.Stored[coord.InPositions]
	for _, row := range rows {
		if row.NodeID == node {
			last = row.Ran()
		}
	}
	for _, clock := range clocks {
		if clock.NodeID == node && last.Before(clock.Ran()) {
			last = clock.Ran()
		}
	}
	if last.IsZero() {
		return listened
	}
	return max(min(newest.Since(last), listened), 0)
}

// awaitedNode is why what is on the disk of a node that runs no engine is waited for, as said
// after its name, "" where it is gone; left is when a silent one is given up, zero for one that
// is started again.
type awaitedNode struct {
	why  string
	left time.Duration
}

// awaited is that of node, at being where it is, no engine running there: it is started again, for
// as long as the record of the nodes away holds it, or it has been silent for less than the host
// grace. ONE THAT WAS STOPPED IS GONE AT ONCE: somebody said so.
func (e *Engine) awaited(ctx context.Context, node string, at whereabouts) (awaitedNode, error) {
	switch {
	case at.startsAgain():
		if failed := at.away.Failed; failed != nil {
			return awaitedNode{why: fmt.Sprintf("has yet to get its engine started (failed starts in a row: %d)",
				failed.Tries)}, nil
		}
		return awaitedNode{why: "is starting again"}, nil
	case at.stopped != nil || at.entry() != nil:
		return awaitedNode{}, nil
	}
	silent, left, err := e.graceLeft(ctx, node, at)
	if err != nil || left <= 0 {
		return awaitedNode{}, err
	}
	return awaitedNode{left: left, why: fmt.Sprintf("runs no engine and has not said why, for %s so far, and is "+
		"given up in %s", silent.Round(time.Second), left.Round(time.Second))}, nil
}

// graceLeft is how long node, at being where it is, has run no engine, and what that leaves of the
// host grace, nothing or less once it is over.
func (e *Engine) graceLeft(ctx context.Context, node string, at whereabouts) (silent, left time.Duration, err error) {
	if silent, err = e.silentFor(ctx, node, at); err != nil {
		return 0, 0, err
	}
	grace := sandbox.DefaultHostGrace
	if m := e.sandboxManager(); m != nil {
		grace = m.HostGrace()
	}
	return silent, grace - silent, nil
}
