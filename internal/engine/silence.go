package engine

import (
	"context"
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// HOW LONG A NODE HAS RUN NO ENGINE, for what is given up with it. One that was killed writes
// nothing of it, so from its lease's lapse to its next start no record names it: for the minutes
// its machine takes to boot, mostly, with every box still on its disk. IT IS GONE ONLY ONCE THAT
// HAS LASTED THE HOST GRACE ([sandbox.Manager.HostGrace]), by one count whoever asks: from the last
// row it wrote in the fleet's store, which every node does each [statelog.PositionHeartbeat].

// silentFor is how long node has run no engine as far as can be told, at being where it is: zero
// for one that runs. An error is a register that couldn't be read, which says nothing of the node.
func (e *Engine) silentFor(ctx context.Context, node string, at whereabouts) (time.Duration, error) {
	if _, runs := at.engine(); runs || e.backends.Fleet == nil {
		return 0, nil
	}
	rows, err := e.backends.Fleet.Positions(ctx)
	if err != nil {
		return 0, fmt.Errorf("engine: read when node %s was last heard from: %w", node, err)
	}
	clocks, err := e.backends.Fleet.Clocks(ctx)
	if err != nil {
		return 0, fmt.Errorf("engine: read when node %s last wrote its clock: %w", node, err)
	}
	return heardBefore(rows, clocks, node), nil
}

// heardBefore is how long before the newest of rows node was last heard: by its row among them, or,
// without `data`, among clocks. THE LATER OF THE TWO, since neither ever leaves the store and a node
// may have given up `data` or taken it on. NOBODY IS SILENT FOR LONGER THAN ANOTHER WAS HEARD
// ([registerKept]): after the whole company was down every other node's row is as old as that
// lasted. One with neither row has been silent for as long as that. Stamp against stamp, all of
// them the store's.
func heardBefore(rows []coord.NodePositions, clocks []coord.NodeClock, node string) time.Duration {
	newest, listened := registerKept(rows)
	var last coord.Stored[coord.InPositions]
	for _, row := range rows {
		if row.NodeID == node {
			last = row.StoredAt
		}
	}
	for _, clock := range clocks {
		if clock.NodeID == node && last.Before(clock.StoredAt) {
			last = clock.StoredAt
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
	silent, err := e.silentFor(ctx, node, at)
	if err != nil {
		return awaitedNode{}, err
	}
	grace := sandbox.DefaultHostGrace
	if m := e.sandboxManager(); m != nil {
		grace = m.HostGrace()
	}
	left := grace - silent
	if left <= 0 {
		return awaitedNode{}, nil
	}
	return awaitedNode{left: left, why: fmt.Sprintf("runs no engine and has not said why, for %s so far, and is "+
		"given up in %s", silent.Round(time.Second), left.Round(time.Second))}, nil
}
