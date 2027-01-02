package engine

import (
	"context"
	"time"
)

// A NODE THAT STANDS AT A RECORD IT CAN'T GET PAST SEES TO THE REMOVALS WHERE NOBODY ELSE DOES. Its rows end there, so a node whose
// rows are whole comes first; but where every data node stands there, nobody would end the removal of one that is gone. Who another
// one is that could take them no node says anywhere ([Engine.declinesRemovals] is each one's own word), so THE LEASE SAYS IT: whoever could
// takes the free duty at its next look.
const (
	// lastResortHolds is for how long such a node has the duty before it leaves it free again: what waits for a whole node
	// meanwhile is a removal that goes on all the same.
	lastResortHolds = 5 * time.Minute

	// lastResortLeaves is for how long it then does. LONGER THAN A LOOK, so that each node that could take it looks once, and
	// shorter than such a node waits for before it takes it ([seenFree.longEnough]), so that a second one never takes it from the first.
	lastResortLeaves = nodeRemovalsLook + 10*time.Second
)

// lastResort is how such a node has the duty. IT KEEPS WHAT IT KNOWS WHILE IT LEAVES IT FREE, or it would tell the node that goes again after
// each gap, and count anew how long a copy has come no nearer ([seenStream.onItsWay]).
type lastResort struct {
	since time.Time // when it took the duty last, zero where it doesn't have it
	left  time.Time // since when it has it free, zero while it holds it
}

// holds reports whether this node sees to the removals at this look, and for how long it only leaves them free, zero where it doesn't.
func (d *nodeRemovalsDuty) holds(ctx context.Context) (held bool, free time.Duration, err error) {
	var why declineReason
	if d.declines != nil {
		why = d.declines(ctx)
	}
	if !why.lastResort {
		if !d.alone.left.IsZero() { // another one may have had it since
			d.forget()
		}
		d.alone = lastResort{}
		held, err = d.holdsUnless(ctx, why)
		return held, 0, err
	}
	d.declined.record(ctx, d.of, why)
	now := time.Now()
	switch {
	case d.alone.since.IsZero():
		d.declined.giveBack(ctx, d.of, d.giveBack) // from before it stood there
		d.claimed = time.Time{}
		by, unread := d.heldBy(ctx)
		if unread != nil || !d.free.longEnough(by) {
			return false, 0, unread
		}
	case !d.alone.left.IsZero():
		if rest := lastResortLeaves - now.Sub(d.alone.left); rest > 0 {
			return false, rest, nil
		}
	case now.Sub(d.alone.since) >= lastResortHolds:
		d.claimed = time.Time{} // also where the answer is lost: it may be free then
		if d.giveBack != nil {
			if _, err = d.giveBack(ctx); err != nil { // it may have it still, and tries again at its next look
				return false, nodeRemovalsLook, err
			}
		}
		d.alone.left = now
		return false, lastResortLeaves, nil
	}
	switch held, err = d.claims(ctx); {
	case err != nil: // whether it has it isn't known, so it does nothing, and forgets nothing
		return false, nodeRemovalsLook, err
	case !held:
		d.alone, d.free = lastResort{}, seenFree{}
		return false, 0, nil
	}
	if d.alone.since.IsZero() {
		log.InfoContext(ctx, "node_removals_taken_on", "reason", why.since, "detail", "no other node took the removals on, so this one sees to "+
			"them. It leaves them free now and then, for one that could")
	}
	if d.alone.since.IsZero() || !d.alone.left.IsZero() {
		d.alone = lastResort{since: now}
	}
	d.free = seenFree{}
	return true, 0, nil
}

// heldBy names the node that holds the duty now, "" for nobody. A look that couldn't read it counts for nothing ([seenFree]).
func (d *nodeRemovalsDuty) heldBy(ctx context.Context) (string, error) {
	if d.holder == nil {
		return "", nil
	}
	by, err := d.holder(ctx)
	if err != nil {
		d.free.last = time.Time{}
	}
	return by, err
}

// forget has this node know nothing any more of how the removals come along, as another one may have seen to them.
func (d *nodeRemovalsDuty) forget() { d.seen, d.told, d.quiet = nil, nil, 0 }
