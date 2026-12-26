package jetstream

import (
	"slices"
	"time"
)

// A HAND-BACK THE BROKER NEVER TOOK IS FOUND BY AN EMPTY READ. It can be lost on its
// way, or confirmed by a new leader that did not know the delivery yet (#3492), and the
// message then stays this node's at the broker for the rest of its ack window. But what
// is due again goes out ahead of anything new, so a read sent after a message was due
// that comes back empty says the broker does not hold it as due: it is handed back again.
//
// ONLY WHERE THIS ATTACHMENT IS THE MAILBOX'S ONE READER, a seat's inbox and its lane
// under the seat's lease: with another, an empty read may be the message running there.
// Between a lease's end and its old holder's notice there are two: one that slept through
// the end may take the message back from its successor and be handed it itself, which
// costs it two deliveries.

// returnedMail is one message a handed back and has not been given again, or one that
// never arrived (lostdelivery.go).
type returnedMail struct {
	msg      mail
	seq      uint64
	consumer string
	due      time.Time
	// until is when the broker gives the message out again by itself.
	until time.Time
	// patience is how long after due a read has to be sent to tell: doubled with each
	// repeat, for a message the broker holds no more.
	patience time.Duration
	repeated bool
	// wait is the one it was handed back on with its failed batch, zero for its own.
	wait sharedWait
	// never is one the broker gave out and this node was never handed.
	never bool
}

// returnLate is how long past its due moment a message handed back may still be on its
// way at a broker that took it: the hand-back's own way there, and the broker's timer.
const returnLate = 2 * time.Second

// awaitLocked remembers msg, handed back now to be due after delay, on wait where that
// is its batch's; under spacedMu.
func (a *attachment) awaitLocked(msg mail, delay time.Duration, wait sharedWait) {
	md, err := msg.Metadata()
	if a.lane == nil || err != nil {
		return
	}
	now := time.Now()
	a.returned = slices.DeleteFunc(a.returned, func(r returnedMail) bool { return r.seq == md.Sequence.Stream })
	a.returned = append(a.returned, returnedMail{msg: msg, seq: md.Sequence.Stream, consumer: md.Consumer,
		due: now.Add(delay), until: now.Add(a.q.ackWait()), patience: returnLate, wait: wait})
}

// awaitsLocked reports whether the message at seq is remembered; under spacedMu.
func (a *attachment) awaitsLocked(seq uint64) bool {
	return slices.ContainsFunc(a.returned, func(r returnedMail) bool { return r.seq == seq })
}

// holds reports whether the message at seq waits in box for the next read.
func holds(box mailbox, seq uint64) bool {
	return slices.ContainsFunc(box.held(), func(m mail) bool {
		md, err := m.Metadata()
		return err == nil && md.Sequence.Stream == seq
	})
}

// repeatLost hands back again what box should have handed out by its last empty read. NOT
// ONCE THE NODE LET GO OF THE SEAT, or was told to stop reading: the read may have ended
// with the seat's next node running the message.
//
// CONFIRMED BEFORE THE NEXT READ ([Queue.awaitReturned]), or a first hand-back that was
// only late could fall due in between: the leader takes answers and pulls from two
// queues, in no order, and would hand the message out and then have it back from under
// its turn. With no read standing it hands out nothing. What is left is a repeat no
// leader confirms within that wait, whose message may run twice.
func (a *attachment) repeatLost(box mailbox) {
	a.spacedMu.Lock()
	defer a.spacedMu.Unlock()
	if len(a.returned) == 0 || a.detached.Load() || a.quiesced.Load() {
		return
	}
	now, empty := time.Now(), box.emptySince()
	a.returned = slices.DeleteFunc(a.returned, func(r returnedMail) bool { return !now.Before(r.until) })
	for i := range a.returned {
		r := &a.returned[i]
		if r.consumer != box.consumer() || !empty.After(r.due.Add(r.patience)) || holds(box, r.seq) {
			continue
		}
		switch {
		case r.repeated:
		case r.never:
			a.log.Info("delivery_lost", "consumer", r.consumer, "seq", r.seq, "detail", "the broker counts a "+
				"message as given to this node that never arrived, as where a link breaks, so it is handed back "+
				"to be given out again")
		default:
			a.log.Info("return_sent_again", "consumer", r.consumer, "seq", r.seq, "missing", now.Sub(r.due).String(),
				"detail", "a read found no mail though a message this node handed back was due, "+
					"so it is handed back again")
		}
		if err := r.msg.NakAgain(); err != nil {
			a.log.Warn("nak_failed", "error", err.Error())
		}
		r.due, r.patience, r.repeated = now, 2*r.patience, true
	}
}
