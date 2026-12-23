package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/maintenance"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/secrets"
)

// WHAT THE DUTY'S HOLDER CANNOT OPEN IS NOT WHAT NO NODE CAN. A capture sealed
// under a key some nodes lack, or filed by a newer build, is applied by a node
// that reads it: every node takes a turn at what has waited [harnessPendingTurnAge]
// ([harnessPending.turn]). One that no live node opens would hold up all its seat
// learns next, so where a take of its own seat would be refused behind it, at
// either bound, it ends, and what it held up is applied ([harnessPending.makeRoom]).
// NEVER ANOTHER SEAT'S: one with nothing ahead of it applies at once and asks for no
// room.

const (
	// harnessPendingTurnAge is how long a set's oldest waits before nodes that do
	// not hold the maintenance duty try it: past an hour that duty has come to it
	// four times.
	harnessPendingTurnAge = 4 * maintenance.Interval

	// harnessPendingOrphan is the least age at which a capture no node opens
	// ends: the day its alarm has to be seen in, and a key returned.
	harnessPendingOrphan = harnessPendingUnread

	// harnessPendingOrphanStood is how long a node's turns must have found, one
	// after another, that no live node opens a capture. A DAY'S AGE IS NOT A DAY IN
	// WHICH IT COULD BE APPLIED: an upgrade or an outage may have held everything,
	// and the one node with its key be restarting as it ends. One that drains is
	// live no more though its turns go on, and applies it within one of them.
	harnessPendingOrphanStood = 4 * maintenance.Interval
)

// harnessOrphans is which captures this node has found that no live node opens,
// by their operation: written by its turns, read by its takes.
type harnessOrphans struct {
	mu    sync.Mutex
	since map[string]harnessFound
}

// harnessFound is when a run of findings began and when the last one was. THE TIME
// BETWEEN THEM IS WHAT COUNTS, never the time since: what no turn looked at, it
// did not find.
type harnessFound struct{ first, last time.Time }

// found is a turn's finding, at now: it keeps ids and forgets every other, so a
// turn that could not tell finds none and each begins again. So does one whose
// last finding is two turns back.
func (o *harnessOrphans) found(ids []string, now time.Time) {
	o.mu.Lock()
	defer o.mu.Unlock()
	since := make(map[string]harnessFound, len(ids))
	for _, id := range ids {
		was, ok := o.since[id]
		if !ok || now.Sub(was.last) > 2*maintenance.Interval {
			was.first = now
		}
		since[id] = harnessFound{first: was.first, last: now}
	}
	o.since = since
}

// stood is how long turn after turn has found id so, as of now: zero for one the
// last did not, or whose last finding is two turns back.
func (o *harnessOrphans) stood(id string, now time.Time) time.Duration {
	o.mu.Lock()
	defer o.mu.Unlock()
	at, ok := o.since[id]
	if !ok || now.Sub(at.last) > 2*maintenance.Interval {
		return 0
	}
	return at.last.Sub(at.first)
}

// harnessReads is what this node's status record says it can open, nil where it
// has no bootstrap to tell from.
func (e *Engine) harnessReads() *coord.HarnessReads {
	if e.boot == nil {
		return nil
	}
	reads := &coord.HarnessReads{Version: coord.HarnessPendingVersion, Keys: []string{}}
	for _, key := range e.boot.Secrets.Keys {
		reads.Keys = append(reads.Keys, key.ID)
	}
	return reads
}

// liveHarnessReads is what every other live node says it can open, by node id,
// nil for one that does not say.
func (e *Engine) liveHarnessReads(ctx context.Context) (map[string]*coord.HarnessReads, error) {
	leases, records, err := e.statusListings(ctx, coord.NodeStatusRead{})
	if err != nil {
		return nil, fmt.Errorf("engine: read which keys the live nodes hold: %w", err)
	}
	counted, out := coord.LiveNodeStatuses(records, leases), map[string]*coord.HarnessReads{}
	for _, lease := range leases {
		if node, ok := coord.NodeID(lease.Resource); ok && node != e.selfNode() {
			out[node] = counted[node].HarnessReads
		}
	}
	return out, nil
}

// orphaned reports whether h, which this node does not open, is opened by none
// of the live nodes either.
func orphaned(h coord.HarnessPendingHead, nodes map[string]*coord.HarnessReads) bool {
	return !slices.ContainsFunc(slices.Collect(maps.Values(nodes)),
		func(r *coord.HarnessReads) bool { return r.MayOpen(h) })
}

// turn is this node's own at what waits, whoever holds the maintenance duty: it
// keeps which captures no live node opens, then drains each set whose oldest has
// waited [harnessPendingTurnAge] and opens here, the one its turns have left
// longest first ([harnessPending.drainSets]). Bounded as the duty's sweep is.
func (p harnessPending) turn(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, harnessPendingSweep)
	defer cancel()
	now := p.writes.now()
	listing, err := p.store.ListHarnessPending(ctx, "")
	if err != nil {
		p.orphans.found(nil, now)
		return fmt.Errorf("engine: list the harness memory that waits: %w", err)
	}
	// NOTHING CAN BE APPLIED, by any node, until each reads what waited: nothing is
	// an orphan yet.
	if len(listing.Heads) == 0 || !p.writes.readers(ctx, true).reads {
		p.orphans.found(nil, now)
		return nil
	}
	cipher := p.cipher()
	var old []coord.HarnessPendingHead
	for _, h := range listing.Heads {
		if now.Sub(h.ID.TakenAt) > harnessPendingOrphan && opensHere(cipher, h) != nil {
			old = append(old, h)
		}
	}
	failed := []error{p.findOrphans(ctx, old, now)}
	return errors.Join(append(failed, p.drainSets(ctx, p.turned, listing.Heads,
		func(oldest coord.HarnessPendingHead) bool {
			return now.Sub(oldest.ID.TakenAt) > harnessPendingTurnAge && opensHere(cipher, oldest) == nil
		})...)...)
}

// findOrphans keeps which of old, none of which this node opens, no live node
// does. Where the nodes cannot be read none is.
func (p harnessPending) findOrphans(ctx context.Context, old []coord.HarnessPendingHead, now time.Time) error {
	var nodes map[string]*coord.HarnessReads
	var err error
	if len(old) > 0 {
		nodes, err = p.nodes(ctx)
	}
	var ids []string
	for _, h := range old {
		if err == nil && orphaned(h, nodes) {
			ids = append(ids, h.ID.OpID)
		}
	}
	p.orphans.found(ids, now)
	return err
}

// errNoRoomToMake is that none of what waits may end, or that ending it would let
// nothing in.
var errNoRoomToMake = errors.New("engine: no more of the seat's waiting harness memory may end for it")

// makeRoom ends what holds up c's own seat and harness ([harnessPending.inTheWay]),
// where file refused c as full says, and answers how many it ended: its caller then
// drains again. EACH IS ASKED ABOUT AGAIN BEFORE IT ENDS, and the rest left where
// one no longer may: a node holding its key may have come back since. None ends for
// a c that changes nothing. Asked only where a drain has found that every node reads
// what an end writes.
func (p harnessPending) makeRoom(ctx context.Context, c sandbox.MemoryCapture, full *pendingFull) (int, error) {
	if len(c.Changes) == 0 {
		return 0, errNoRoomToMake
	}
	ctx, cancel := context.WithTimeout(ctx, harnessPendingWait)
	defer cancel()
	heads, err := p.waiting(ctx, c.Handle, c.Harness)
	if err != nil {
		return 0, err
	}
	nodes, err := p.nodes(ctx)
	if err != nil {
		return 0, err
	}
	lost, err := p.inTheWay(ctx, heads, nodes, full)
	if err != nil || len(lost) == 0 {
		return 0, cmp.Or(err, errNoRoomToMake)
	}
	for i, h := range lost {
		if i > 0 {
			if nodes, err = p.nodes(ctx); err != nil || !orphaned(h, nodes) {
				return i, cmp.Or(err, errNoRoomToMake)
			}
		}
		ended, err := p.drop(ctx, h, nil, fmt.Sprintf("a bound on what waits is reached and no live node opens it: %v",
			opensHere(p.cipher(), h)))
		if err == nil {
			err = p.settle(ctx, h, ended)
		}
		if err != nil {
			return i, err
		}
	}
	return len(lost), nil
}

// inTheWay is which of heads, a seat's captures of one harness oldest first, end so
// that something gets in: the capture full refused, or what waits behind them. From
// the oldest, one that opens here is out of the way without an end, the next drain's
// to apply; one that is lost ends; any other stops the count. AS FEW AS LET THE NEW
// ONE IN, which it is with all of them out of the way, whatever its size: nothing is
// ahead of it then. Where the count stops short of that, those end that one a node
// opens waits behind, here or elsewhere, and none for the sake of one nobody opens.
//
// LOST is past [harnessPendingOrphan], opened by none of nodes, found so by this
// node's turns for [harnessPendingOrphanStood], and its run marked by its take: one
// that is not stays filed once ended ([harnessPending.settle]), and so does one that
// opens here, whose bytes then free nothing yet.
func (p harnessPending) inTheWay(ctx context.Context, heads []coord.HarnessPendingHead,
	nodes map[string]*coord.HarnessReads, full *pendingFull) ([]coord.HarnessPendingHead, error) {

	now, cipher := p.writes.now(), p.cipher()
	var lost, gone []coord.HarnessPendingHead
	release := 0 // how many of lost hold up one that a node opens
	for _, h := range heads {
		here := opensHere(cipher, h) == nil
		if !here && !orphaned(h, nodes) {
			return lost, nil
		}
		_, marked, err := p.row(ctx, h)
		switch {
		case err != nil:
			return nil, err
		case here:
			if release = len(lost); !marked {
				continue
			}
		case !marked || now.Sub(h.ID.TakenAt) <= harnessPendingOrphan ||
			p.orphans.stood(h.ID.OpID, now) < harnessPendingOrphanStood:
			return lost[:release], nil
		default:
			lost = append(lost, h)
		}
		if gone = append(gone, h); full.freed(gone) {
			return lost, nil
		}
	}
	return lost, nil
}

// missingKey is the first key, the oldest capture's first, that a waiting
// capture is sealed under and no node that says which keys it holds has: "" where
// there is none.
func missingKey(heads []coord.HarnessPendingHead, cipher secrets.Cipher,
	nodes map[string]*coord.HarnessReads) string {

	held := func(id string) bool {
		return cipher != nil && cipher.Holds(id) || slices.ContainsFunc(slices.Collect(maps.Values(nodes)),
			func(r *coord.HarnessReads) bool { return r != nil && slices.Contains(r.Keys, id) })
	}
	oldest := slices.SortedStableFunc(slices.Values(heads), func(a, b coord.HarnessPendingHead) int {
		return cmp.Or(a.ID.TakenAt.Compare(b.ID.TakenAt), cmp.Compare(a.ID.OpID, b.ID.OpID))
	})
	for _, h := range oldest {
		for _, id := range h.Keys {
			if !held(id) {
				return id
			}
		}
	}
	return ""
}

// harnessTurns is this node's loop of turns, while it runs.
type harnessTurns struct {
	mu     sync.Mutex
	cancel context.CancelFunc
	done   chan struct{}
}

// startHarnessTurns runs this node's turns until [Engine.stopHarnessTurns].
func (e *Engine) startHarnessTurns(ctx context.Context) {
	writes, ok := harnessMemoryOf(e).(harnessMemoryWrites)
	if !ok || writes.pending == nil {
		return
	}
	loop, cancel := context.WithCancel(context.WithoutCancel(ctx))
	done := make(chan struct{})
	e.harnessTurns.mu.Lock()
	e.harnessTurns.cancel, e.harnessTurns.done = cancel, done
	e.harnessTurns.mu.Unlock()
	go func() {
		defer close(done)
		// THE FIRST AT A RANDOM INSTANT of the interval: nodes started together
		// never list the queue together.
		writes.pending.takeTurns(loop, rand.N(maintenance.Interval))
	}()
}

// stopHarnessTurns ends the loop and waits out its turn in flight.
func (e *Engine) stopHarnessTurns() {
	e.harnessTurns.mu.Lock()
	cancel, done := e.harnessTurns.cancel, e.harnessTurns.done
	e.harnessTurns.cancel, e.harnessTurns.done = nil, nil
	e.harnessTurns.mu.Unlock()
	if cancel == nil {
		return
	}
	cancel()
	<-done
}

// takeTurns takes this node's turns, one after first and then one every
// [maintenance.Interval], until ctx ends.
func (p harnessPending) takeTurns(ctx context.Context, first time.Duration) {
	timer := time.NewTimer(first)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			timer.Reset(maintenance.Interval)
			if err := p.turn(ctx); err != nil && ctx.Err() == nil {
				log.WarnContext(ctx, "harness_memory_turn_failed", "error", err.Error())
			}
		}
	}
}
