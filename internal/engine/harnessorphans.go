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
// learns next, so where a take would be refused behind it, it ends
// ([harnessPending.makeRoom]).

const (
	// harnessPendingTurnAge is how long a set's oldest waits before nodes that do
	// not hold the maintenance duty try it: past an hour that duty has come to it
	// four times.
	harnessPendingTurnAge = 4 * maintenance.Interval

	// harnessPendingOrphan is the least age at which a capture no node opens
	// ends: the day its alarm has to be seen in, and a key returned.
	harnessPendingOrphan = harnessPendingUnread

	// harnessPendingOrphanStood is how long a node must have found, turn after
	// turn, that no live node opens a capture. A DAY'S AGE IS NOT A DAY IN WHICH
	// IT COULD BE APPLIED: an upgrade or an outage may have held everything, and
	// the one node with its key be restarting as it ends.
	harnessPendingOrphanStood = 4 * maintenance.Interval
)

// harnessOrphans is since when this node has found that no live node opens each
// capture, by its operation: written by its turns, read by its takes.
type harnessOrphans struct {
	mu    sync.Mutex
	since map[string]time.Time
}

// found keeps ids, each since it was first found, and forgets every other.
func (o *harnessOrphans) found(ids []string, now time.Time) {
	o.mu.Lock()
	defer o.mu.Unlock()
	since := make(map[string]time.Time, len(ids))
	for _, id := range ids {
		since[id] = now
		if at, ok := o.since[id]; ok {
			since[id] = at
		}
	}
	o.since = since
}

// stood is how long id has been found so, zero for one that is not.
func (o *harnessOrphans) stood(id string, now time.Time) time.Duration {
	o.mu.Lock()
	defer o.mu.Unlock()
	at, ok := o.since[id]
	if !ok {
		return 0
	}
	return max(now.Sub(at), 0)
}

// harnessReads is what this node's status record says it can open.
func (e *Engine) harnessReads() *coord.HarnessReads {
	reads := &coord.HarnessReads{Version: coord.HarnessPendingVersion, Keys: []string{}}
	if e.boot == nil {
		return reads
	}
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
// waited [harnessPendingTurnAge] and opens here. Bounded as the duty's sweep is.
func (p harnessPending) turn(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, harnessPendingSweep)
	defer cancel()
	now := p.writes.now()
	if readers := p.writes.readers(ctx, true); !readers.reads {
		// NOTHING CAN BE APPLIED, by any node, so nothing is an orphan yet.
		p.orphans.found(nil, now)
		return nil
	}
	listing, err := p.store.ListHarnessPending(ctx, "")
	if err != nil {
		return fmt.Errorf("engine: list the harness memory that waits: %w", err)
	}
	heads := listing.Heads
	coord.SortHarnessPending(heads)
	cipher := p.cipher()
	var old []coord.HarnessPendingHead
	for _, h := range heads {
		if now.Sub(h.ID.TakenAt) > harnessPendingOrphan && opensHere(cipher, h) != nil {
			old = append(old, h)
		}
	}
	failed := []error{p.findOrphans(ctx, old, now)}
	came := map[pendingSet]bool{}
	for _, h := range heads {
		of := pendingSet{h.ID.Handle, h.ID.Harness}
		if came[of] {
			continue
		}
		came[of] = true // its oldest, the first of it a sorted listing holds
		if now.Sub(h.ID.TakenAt) <= harnessPendingTurnAge || opensHere(cipher, h) != nil {
			continue
		}
		if ctx.Err() != nil {
			break
		}
		one, stop := context.WithTimeout(ctx, harnessPendingSweep/2)
		drainErr := p.drain(one, of.handle, of.harness)
		stop()
		if drainErr != nil {
			stillWaits(ctx, of.handle, of.harness, drainErr)
			failed = append(failed, drainErr)
		}
	}
	return errors.Join(failed...)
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

// makeRoom ends the oldest that wait ahead of c while c could not wait behind
// them and no live node opens the oldest, then drains what they held up. It
// answers why something still waits: behind where it ended nothing.
func (p harnessPending) makeRoom(ctx context.Context, c sandbox.MemoryCapture, behind error) error {
	heads, err := p.waiting(ctx, c.Handle, c.Harness)
	if err != nil {
		return behind
	}
	own := p.writes.OpID(c)
	if slices.ContainsFunc(heads, func(h coord.HarnessPendingHead) bool { return h.ID.OpID == own }) {
		return behind // it waits already, and asks for no room
	}
	ended := false
	for ; len(heads) > 0 && !roomFor(heads, c); heads = heads[1:] {
		h, now := heads[0], p.writes.now()
		if now.Sub(h.ID.TakenAt) <= harnessPendingOrphan ||
			p.orphans.stood(h.ID.OpID, now) < harnessPendingOrphanStood || opensHere(p.cipher(), h) == nil {
			break
		}
		// ASKED AGAIN AS IT ENDS: a node holding its key may have come back since.
		nodes, err := p.nodes(ctx)
		if err != nil {
			return errors.Join(behind, err)
		}
		if !orphaned(h, nodes) {
			break
		}
		end, err := p.drop(ctx, h, nil, fmt.Sprintf("the seat's bound is reached and no live node opens it: %v",
			opensHere(p.cipher(), h)))
		if err == nil {
			err = p.settle(ctx, h, end)
		}
		if err != nil {
			return errors.Join(behind, err)
		}
		ended = true
	}
	if !ended {
		return behind
	}
	return p.drain(ctx, c.Handle, c.Harness)
}

// roomFor reports whether c may wait behind heads, at its seat's bound
// ([harnessPending.file] holds it to what it stores).
func roomFor(heads []coord.HarnessPendingHead, c sandbox.MemoryCapture) bool {
	stored := harnessPendingSize(c)
	for _, h := range heads {
		stored += int64(h.Bytes)
	}
	return len(heads) < coord.MaxHarnessPendingCaptures && stored <= coord.MaxHarnessPendingSeatBytes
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
		// THE FIRST AT A RANDOM INSTANT of the interval, and each an interval
		// after the last: nodes started together never list the queue together.
		takeTurns(loop, rand.N(maintenance.Interval), func(ctx context.Context) {
			if err := writes.pending.turn(ctx); err != nil && ctx.Err() == nil {
				log.WarnContext(ctx, "harness_memory_turn_failed", "error", err.Error())
			}
		})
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

// takeTurns runs turn after first, then every [maintenance.Interval], until ctx
// ends.
func takeTurns(ctx context.Context, first time.Duration, turn func(context.Context)) {
	timer := time.NewTimer(first)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			timer.Reset(maintenance.Interval)
			turn(ctx)
		}
	}
}
