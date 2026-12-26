package engine

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// HOW LONG A NODE HAS RUN NO ENGINE, for what is given up with it. One that was killed writes
// nothing of it, so from its lease's lapse to its next start no record names it: for the minutes
// its machine takes to boot, mostly, with every box still on its disk. IT IS GONE ONLY ONCE THAT
// HAS LASTED THE HOST GRACE ([sandbox.Manager.HostGrace]), by one count whoever asks.
//
// THE LONGER OF TWO TIMES: since the stores last heard of it ([heardBefore]), which a process that
// has only just started knows too, and since this process first found it so ([silences]), all there
// is of a node without `data`, which keeps no row. NEVER LONGER THAN SINCE THIS PROCESS SAW IT RUN:
// a node that gave up `data` ran on after its last row. Only a process that never saw it run takes
// such a row for its last word.

const (
	// silenceLook is how often a node that somebody asked about is looked for, the waiter's own
	// interval, and silenceGap the age of the last answered look at which its count starts over:
	// four of them. In a longer gap a node may have been back unseen, and after an outage of the
	// store every node is missing until each has claimed its lease again.
	silenceLook = sandbox.DefaultPollInterval
	silenceGap  = 4 * silenceLook
	// silenceAsked is how long a node nobody asks about any more is looked for: two of the longest
	// waits between two asks of one message ([sealedWaitMost]).
	silenceAsked = 2 * sealedWaitMost
	// silencesMost bounds the nodes counted at once, far past any fleet: what names one is a run's
	// record. Past it the one asked about longest ago makes room.
	silencesMost = 1024
)

// silences is the nodes this process has found without an engine, each looked for while somebody
// asks: a waiting message asks every few minutes, and a node may be back and gone between two.
type silences struct {
	mu      sync.Mutex
	nodes   map[string]*silence
	looks   *loop
	stopped bool
}

// silence is one node's: since when it was found so, and when last, zero for one that runs or is no
// longer looked for; and when it was last asked about, and last seen to run.
type silence struct{ since, found, asked, ran time.Time }

// lasted is how long it was found so by its last look.
func (n silence) lasted() time.Duration { return n.found.Sub(n.since) }

// silentFor is how long node has run no engine as far as can be told, at being where it is: zero
// for one that runs. An error is a register that couldn't be read, which says nothing of the node.
func (e *Engine) silentFor(ctx context.Context, node string, at whereabouts) (time.Duration, error) {
	_, runs := at.engine()
	n := e.noteSilence(ctx, node, runs)
	if runs || e.backends.Fleet == nil {
		return n.lasted(), nil
	}
	rows, err := e.backends.Fleet.Positions(ctx)
	if err != nil {
		return 0, fmt.Errorf("engine: read when node %s was last heard from: %w", node, err)
	}
	silent := max(n.lasted(), heardBefore(rows, node))
	if !n.ran.IsZero() {
		silent = min(silent, n.found.Sub(n.ran))
	}
	return silent, nil
}

// heardBefore is how long before the newest row of rows, the positions register, node's was
// written, and zero where it has none. NOBODY IS SILENT FOR LONGER THAN ANOTHER WAS HEARD
// ([registerKept]): after the whole company was down every other node's row is as old as that
// lasted. Stamp against stamp, all of them the store's.
func heardBefore(rows []coord.NodePositions, node string) time.Duration {
	at := slices.IndexFunc(rows, func(row coord.NodePositions) bool { return row.NodeID == node })
	if at < 0 {
		return 0
	}
	newest, listened := registerKept(rows)
	return max(min(newest.Since(rows[at].StoredAt), listened), 0)
}

// noteSilence is what this process has seen of node, somebody asking now, who just found whether it
// runs an engine. From the first that runs none on they are looked for beside the asks, until none
// is left or the engine stops.
func (e *Engine) noteSilence(ctx context.Context, node string, runs bool) silence {
	s, now := &e.silences, time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	n := s.nodes[node]
	if n == nil {
		s.roomLocked()
		n = &silence{}
		s.nodes[node] = n
	}
	n.asked = now
	n.look(runs, now)
	if !runs && s.looks == nil && !s.stopped {
		s.looks = startRetry(ctx, silenceLook, e.lookForSilent)
	}
	return *n
}

// look is one answered look at it.
func (n *silence) look(runs bool, now time.Time) {
	switch {
	case runs:
		n.ran, n.since, n.found = now, time.Time{}, time.Time{}
		return
	case now.Sub(n.found) > silenceGap:
		n.since = now
	}
	n.found = now
}

// roomLocked makes room for one more node. Caller holds mu.
func (s *silences) roomLocked() {
	if s.nodes == nil {
		s.nodes = map[string]*silence{}
	}
	if len(s.nodes) < silencesMost {
		return
	}
	oldest := ""
	for node, n := range s.nodes {
		if oldest == "" || n.asked.Before(s.nodes[oldest].asked) {
			oldest = node
		}
	}
	delete(s.nodes, oldest)
}

// lookForSilent is one look at every silent node, and reports whether any is left. ONE READING OF
// THE FLEET answers for them all; one that failed says nothing of any.
func (e *Engine) lookForSilent(ctx context.Context) bool {
	reading, done := context.WithTimeout(ctx, silenceLook)
	defer done()
	fleet, err := e.whereAll(reading)
	s, now := &e.silences, time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	left := false
	for node, n := range s.nodes {
		switch {
		case n.found.IsZero():
			continue
		case now.Sub(n.asked) > silenceAsked:
			n.since, n.found = time.Time{}, time.Time{}
		case err == nil:
			_, runs := fleet.nodes[node].engine()
			n.look(runs, now)
		}
		left = left || !n.found.IsZero()
	}
	if !left {
		s.looks = nil
	}
	return left
}

// stopSilences ends the looks, waiting out one in flight.
func (e *Engine) stopSilences() {
	s := &e.silences
	s.mu.Lock()
	looks := s.looks
	s.looks, s.stopped = nil, true
	s.mu.Unlock()
	if looks != nil {
		looks.stop()
	}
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
