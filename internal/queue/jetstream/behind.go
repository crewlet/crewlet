package jetstream

import (
	"cmp"
	"slices"

	"github.com/crewlet/crewlet/internal/queue"
)

// A deferral returns at the head ([queue.OutcomeDefer]) because the broker
// serves a Nak'd message before any it has not delivered. Mail a stall handed
// out late, waiting in a mailbox as the deferral lands, HAS been delivered:
// handed back too, it would join the broker's redelivery queue, first in first
// out, and the next deferral of the head would queue the head behind it. So it
// is held here, kept in progress ([attachment.keepHeld]) and unspent, until the
// deferred message comes back and settles here (retired at its budget counts),
// or a read of the topic answers with other mail or none, the head having gone
// to a peer; then it is readmitted in the stream's order. A release or a stop
// hands it back, behind the head's own Nak ([attachment.handBackAside]).

// owesHead reports whether a deferred message is still owed its place ahead of
// what a holds behind it.
func (a *attachment) owesHead() bool {
	a.asideMu.Lock()
	defer a.asideMu.Unlock()
	return len(a.heads) > 0
}

// deferAtHead is the rest of a deferral of items, handed back: each not
// retired is a head the attachment owes its place, and the attachment
// quiesces, since fetching on would take more work it has equally lost the
// right to do.
func (a *attachment) deferAtHead(items []delivery, retired []bool) {
	var settled []delivery
	a.asideMu.Lock()
	for i, d := range items {
		if retired[i] {
			settled = append(settled, d)
			continue
		}
		if a.heads == nil {
			a.heads = map[uint64]struct{}{}
		}
		a.heads[d.seq] = struct{}{}
	}
	a.asideMu.Unlock()
	a.settleHeads(settled...)
	a.setQuiesced(true)
}

// settleHeads records that items settled other than by a deferral: once no
// head is owed, what waited behind them is readmitted.
func (a *attachment) settleHeads(items ...delivery) {
	a.asideMu.Lock()
	defer a.asideMu.Unlock()
	if len(a.heads) == 0 {
		return
	}
	for _, d := range items {
		delete(a.heads, d.seq)
	}
	if len(a.heads) == 0 {
		a.readmitBehindLocked()
	}
}

// keepBehind holds late, what late answers left in a's mailboxes: a head among
// it is readmitted, taken first, and the rest waits behind the heads.
func (a *attachment) keepBehind(late []delivery) {
	if len(late) == 0 {
		return
	}
	a.asideMu.Lock()
	defer a.asideMu.Unlock()
	var heads []delivery
	for _, d := range late {
		if _, head := a.heads[d.seq]; head {
			heads = append(heads, d)
			continue
		}
		a.behind = append(a.behind, d)
	}
	slices.SortStableFunc(a.behind, func(x, y delivery) int { return cmp.Compare(x.seq, y.seq) })
	if len(heads) > 0 {
		a.readmitted = bySeq(a.readmitted, heads)
	}
}

// behindFor reports whether d, fetched to be dispatched one at a time, is
// readmitted with what a holds behind the heads instead. d is not a head, so
// the broker, which serves a Nak'd message first, gave the heads elsewhere:
// none is owed any longer, and what was held comes first, in the stream's
// order. A readmitted delivery, and a priority lane's, go ahead as they always
// do.
func (a *attachment) behindFor(d delivery) bool {
	if d.readmitted || (a.lane != nil && d.ev != nil && queue.Prioritized(d.ev)) {
		return false
	}
	a.asideMu.Lock()
	defer a.asideMu.Unlock()
	if _, head := a.heads[d.seq]; head || len(a.heads)+len(a.behind) == 0 {
		return false
	}
	held := len(a.behind) > 0
	if held {
		a.readmitted = bySeq(a.readmitted, append(a.behind, d))
	}
	a.behind, a.heads = nil, nil
	return held
}

// behindUnlessHead is up to n of what a holds behind the heads, taken out for
// a drain holding batch, the rest readmitted for the next, unless batch holds a
// head, which settles first.
func (a *attachment) behindUnlessHead(batch []delivery, n int) []delivery {
	a.asideMu.Lock()
	defer a.asideMu.Unlock()
	for _, d := range batch {
		if _, head := a.heads[d.seq]; head {
			return nil
		}
	}
	n = max(0, min(n, len(a.behind)))
	out := slices.Clone(a.behind[:n])
	for i := range out {
		out[i].readmitted = true
	}
	a.behind = a.behind[n:]
	a.readmitBehindLocked()
	return out
}

// readmitBehind readmits what a holds behind the heads: a read of the topic
// answered with nothing, so no head is coming back here.
func (a *attachment) readmitBehind() {
	a.asideMu.Lock()
	defer a.asideMu.Unlock()
	a.readmitBehindLocked()
}

func (a *attachment) readmitBehindLocked() {
	if len(a.behind) > 0 {
		a.readmitted = bySeq(a.readmitted, a.behind)
	}
	a.behind, a.heads = nil, nil
}
