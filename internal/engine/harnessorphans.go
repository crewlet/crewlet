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

// lostNow answers, for one drain or one take, whether a capture is LOST: past
// [harnessPendingOrphan], opened by no live node, and found so by this node's turns
// for [harnessPendingOrphanStood]. The nodes are read for the first that all else
// holds of ([harnessPending.unopened]).
func (p harnessPending) lostNow(ctx context.Context) func(coord.HarnessPendingHead) (bool, error) {
	unopened := p.unopened(ctx)
	return func(h coord.HarnessPendingHead) (bool, error) {
		now := p.writes.now()
		if now.Sub(h.ID.TakenAt) <= harnessPendingOrphan ||
			p.orphans.stood(h.ID.OpID, now) < harnessPendingOrphanStood {
			return false, nil
		}
		return unopened(h)
	}
}

// unopened answers whether no live node opens a capture as they are now, this one
// among them. The others are read once, for the first that does not open here; an
// error is that they could not be.
func (p harnessPending) unopened(ctx context.Context) func(coord.HarnessPendingHead) (bool, error) {
	nodes := sync.OnceValues(func() (map[string]*coord.HarnessReads, error) { return p.nodes(ctx) })
	return func(h coord.HarnessPendingHead) (bool, error) {
		if opensHere(p.cipher(), h) == nil {
			return false, nil
		}
		live, err := nodes()
		return err == nil && orphaned(h, live), err
	}
}

// turn is this node's own at what waits, whoever holds the maintenance duty: it
// keeps which captures no live node opens, then drains each set whose oldest, less
// the lost, has waited [harnessPendingTurnAge] and opens here, the one its turns
// have left longest first ([harnessPending.drainSets]). Bounded as the duty's sweep
// is.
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
	failed, lost := []error{p.findOrphans(ctx, old, now)}, p.lostNow(ctx)
	heads := slices.DeleteFunc(listing.Heads, func(h coord.HarnessPendingHead) bool {
		gone, err := lost(h)
		return err == nil && gone
	})
	return errors.Join(append(failed, p.drainSets(ctx, p.turned, heads,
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

// errNoRoomToMake is that ending all that may end of what waits would not let the
// new one in.
var errNoRoomToMake = errors.New("engine: what may end of the seat's waiting harness memory makes no room for it")

// makeRoom ends as many of c's own seat and harness as let c wait, where file
// refused c as full says ([harnessPending.mayEnd]). EACH IS ASKED ABOUT AGAIN BEFORE
// IT ENDS, and the rest left where one no longer may: a node holding its key may
// have come back since. None ends for a c that changes nothing. Asked only where a
// drain has found that every node reads what an end writes.
func (p harnessPending) makeRoom(ctx context.Context, c sandbox.MemoryCapture, full *pendingFull) error {
	if len(c.Changes) == 0 {
		return errNoRoomToMake
	}
	ctx, cancel := context.WithTimeout(ctx, harnessPendingWait)
	defer cancel()
	heads, err := p.waiting(ctx, c.Handle, c.Harness)
	if err != nil {
		return err
	}
	ends, err := p.mayEnd(ctx, heads, full)
	if err != nil {
		return err
	}
	for _, h := range ends {
		if gone, err := p.lostNow(ctx)(h); err != nil || !gone {
			return cmp.Or(err, errNoRoomToMake)
		}
		ended, err := p.drop(ctx, h, nil, fmt.Sprintf("a bound on what waits is reached and no live node opens it: %v",
			opensHere(p.cipher(), h)))
		if err == nil {
			err = p.settle(ctx, h, ended)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// mayEnd is which of heads, a seat's captures of one harness oldest first, end so
// that the capture full refused may wait: from the oldest, as few of the lost as
// make its room at both bounds, and NONE WHERE ALL OF THEM WOULD NOT. A lost one
// holds up nothing ([harnessPending.drain]), so it ends for its room alone, and
// where its take has not marked its run it has none to give: ended, it stays filed
// until that has ([harnessPending.settle]).
func (p harnessPending) mayEnd(ctx context.Context, heads []coord.HarnessPendingHead, full *pendingFull) (
	[]coord.HarnessPendingHead, error) {

	lost := p.lostNow(ctx)
	var ends []coord.HarnessPendingHead
	for _, h := range heads {
		gone, err := lost(h)
		if err != nil {
			return nil, err
		}
		if !gone {
			continue
		}
		_, marked, err := p.row(ctx, h)
		if err != nil {
			return nil, err
		}
		if !marked {
			continue
		}
		if ends = append(ends, h); full.freed(ends) {
			return ends, nil
		}
	}
	return nil, errNoRoomToMake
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
