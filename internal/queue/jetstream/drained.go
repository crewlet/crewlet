package jetstream

import (
	"errors"
	"slices"
	"sync/atomic"
	"time"

	"github.com/crewlet/crewlet/internal/queue"
)

// A DRAIN'S READS CARRY ITS BYTES ([queue.Filling]), so what does not fit stays at
// the broker, unspent and in its place: a rule applied to what a read had brought
// would bound the turn and not the read, and one of many large messages is more than
// the broker keeps unsent for a connection.

// BUT NEVER A READ THAT MAY MEET A REDELIVERY: the broker puts one that does not fit
// behind every other it owes again (TestARedeliveryIsNeverTurnedAwayForItsSize). It
// hands out what it owes again before anything new, so a mailbox is read a message at
// a time, with no byte bound, until one is new; one that does not fit is put off, in
// hand, for the next drain. A redelivery falling due between two bounded reads can
// still be turned away: a failed batch is waited for by name ([attachment.gather]),
// and anything else that failed has no place to lose.

// deliveryFraming is more than the broker counts beside an event's encoding against a
// pull's byte bound: its subject, its acknowledgement subject and its headers, a few
// hundred bytes. Allowed for each message a read asks for, so that none is turned
// away which fits; what comes past the room is put off as a redelivery is.
const deliveryFraming = 1 << 10

// size is what d's event encodes to on the wire.
func (d delivery) size() int { return len(d.msg.Data()) }

// failedWith names the wait that d's failed batch was sent back on, "" for none.
func (d delivery) failedWith() string {
	if d.wait == (sharedWait{}) {
		return ""
	}
	return d.wait.key + " " + d.wait.due.Format(time.RFC3339Nano)
}

// drained is what one drain of a, or one read of its lane between partitions, has
// taken and put off. Its loop's alone.
type drained struct {
	a        *attachment
	room     *queue.Filling
	maxBatch int
	// batch is what it dispatches, and kept what it was handed and has no room for.
	batch, kept []delivery
	// replace puts a newer delivery in the place of one waiting elsewhere, where
	// there is one ([queue.Dispatch.Replace]); nil for none.
	replace func(delivery) bool
	// holds reports mail of a conversation the drain under way holds, which what a keeps
	// of joins by [queue.Dispatch.Gather] and not by a read; nil for none.
	holds func(delivery) bool
	// inHand is how many that a had kept the drain under way holds, beside batch.
	inHand int
	// windowed, where not nil, counts batch for [Queue.InWindow].
	windowed *atomic.Int64
	// fresh is each mailbox whose newest message read was on its first delivery.
	fresh map[string]bool
}

func (a *attachment) newDrained(room *queue.Filling, maxBatch int) *drained {
	return &drained{a: a, room: room, maxBatch: maxBatch, fresh: map[string]bool{}}
}

// limit is the drain's cap as read once its first message is in hand.
func (g *drained) limit(maxBatch int) {
	g.maxBatch = maxBatch
	g.room.Limit(maxBatch)
}

// open reports whether the drain takes more.
func (g *drained) open() bool {
	events, _ := g.room.Room()
	return events > 0
}

// collect takes what a read handed over, or puts it off; one it holds already takes
// that one's place, for a readmitted delivery's window may lapse before the drain that
// takes it, whose fetch then brings the message again.
func (g *drained) collect(msg mail) {
	d, ok := g.a.toDelivery(msg)
	if !ok || g.replace != nil && g.replace(d) {
		return
	}
	for _, held := range [][]delivery{g.batch, g.kept} {
		if i := slices.IndexFunc(held, d.sameMessage); i >= 0 {
			d.readmitted = held[i].readmitted
			held[i] = d
			return
		}
	}
	if !g.take(d) {
		g.kept = append(g.kept, d)
	}
}

// take takes d where it fits.
func (g *drained) take(d delivery) bool {
	returns := d.wait != (sharedWait{}) &&
		slices.ContainsFunc(g.batch, func(held delivery) bool { return held.wait == d.wait })
	if returns && !g.room.Returns(d.size()) || !returns && !g.room.Takes(d.size(), g.a.owed(g.batch, d)) {
		return false
	}
	g.batch = append(g.batch, d)
	if g.windowed != nil {
		g.windowed.Store(int64(len(g.batch)))
	}
	return true
}

// next is what the next read of box asks for: nothing once the drain is full, one
// message and no byte bound while box may owe a redelivery, and all there is room
// for otherwise.
func (g *drained) next(box mailbox) (n, maxBytes int) {
	events, bytes := g.room.Room()
	switch {
	case events == 0:
		return 0, 0
	case !g.fresh[box.consumer()]:
		return 1, 0
	}
	return events, bytes + events*deliveryFraming
}

// heard is take, told of each message box handed over whether it was new.
func (g *drained) heard(box mailbox, take func(mail)) func(mail) {
	return func(msg mail) {
		g.fresh[box.consumer()] = nthDelivery(msg) == 1
		take(msg)
	}
}

// fetch is one read of the topic as [drained.next] has it, waiting up to wait.
func (g *drained) fetch(wait time.Duration) (pullEnd, error) {
	n, maxBytes := g.next(g.a.cons)
	end, err := g.a.fetch(n, maxBytes, wait, g.heard(g.a.cons, g.collect))
	if end == pullFull {
		g.room.Close()
	}
	return end, err
}

// readNow takes what box holds now and the drain has room for.
func (g *drained) readNow(read drainRead, box mailbox) error {
	for came := true; came; {
		n, maxBytes := g.next(box)
		if n == 0 {
			return nil
		}
		came = false
		end, err := g.a.readNow(read, box, n, maxBytes, g.heard(box, func(msg mail) {
			came = true
			g.collect(msg)
		}))
		if err != nil {
			return err
		}
		if end == pullFull {
			g.room.Close()
		}
		if maxBytes > 0 {
			return nil
		}
	}
	return nil
}

// readLane takes what the priority lane holds now, what of it was put off first,
// and reports a read that failed. Nothing on a topic with no lane.
//
// WHERE WHAT IS KEPT OF THE LANE IS A DRAIN'S WORTH THE BROKER KEEPS THE REST: people
// writing into one conversation faster than its turns take it would else fill this node.
// The next drain begins with what is kept, so some of it has run when the lane is asked
// again. One read past the bound is another drain's worth at most. And a full aside list
// keeps the lane on the broker as it keeps the topic ([drained.asideFull]).
func (g *drained) readLane(read drainRead) error {
	if g.a.lane == nil {
		return nil
	}
	g.a.takeReadmitted(func(d delivery) bool {
		return queue.Prioritized(d.ev) && (g.holds == nil || !g.holds(d))
	}, g.take)
	kept := slices.DeleteFunc(g.a.keeps(), func(d delivery) bool { return !queue.Prioritized(d.ev) })
	if drainsWorth(kept, g.maxBatch) || g.asideFull() {
		return nil
	}
	return g.readNow(read, g.a.lane)
}

// asideFull is [attachment.asideFull], what the drain holds of a's counted.
func (g *drained) asideFull() bool { return g.a.asideFull(g.inHand + keptOf(g.batch)) }

// overrun reports that what the drain put off is itself a drain's worth, past which
// it is handed no more.
func (g *drained) overrun() bool { return drainsWorth(g.kept, g.maxBatch) }

// drainsWorth reports whether items are as much as one drain takes.
func drainsWorth(items []delivery, maxBatch int) bool {
	total := 0
	for _, d := range items {
		total += d.size()
	}
	return len(items) >= maxBatch || total >= queue.MaxDrainBytes
}

// unanswered reports whether err is a read the broker did not answer, having kept
// all the drain held for the next one ([attachment.keepPastFailedRead]).
func (g *drained) unanswered(err error) bool {
	if !errors.Is(err, errUnanswered) {
		return false
	}
	g.a.keepPastFailedRead(slices.Concat(g.batch, g.kept))
	g.batch, g.kept = nil, nil
	return true
}
