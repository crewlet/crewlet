package jetstream

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/queue"
)

// MAIL LOST ON ITS FIRST WAY HERE IS FOUND BY THE BROKER'S OWN COUNT. The broker counts a
// delivery as this node's before it writes it to a link, so one that breaks then leaves
// the message this node's for its whole ack window, and the node knows nothing of it.
//
// ONLY A SIGN OF A LOSS HAS THE NODE ASK ([tally.doubted]), once a later read shows that
// the mailbox's leader answers. What is missing then joins what this node handed back
// (lostreturn.go), to be handed back once a further read says the broker holds none due.
//
// WHERE IT LIES IS THE STREAM'S ORDER: new mail goes out in it, so what was lost lies
// behind the newest message given out before the sign, and nothing this node runs, holds
// aside, owes or handed back does. A REDELIVERY that is lost lies in front, and is found
// only where this node handed it back.

const (
	// mostLooks is how many mailboxes of one client ask at once what they lost. A link
	// that breaks leaves a sign on every seat that read over it, and one that finds no
	// room asks at its next empty read, about a second on: eight at a round trip of
	// 100 ms is eighty mailboxes a second.
	mostLooks = 8
	// lookedFor is the most messages one look finds, several reads' worth; the next one
	// goes on behind them.
	lookedFor = 64
	// emptyLooks is how many looks may find nothing while something is missing: it is a
	// redelivery, which no look finds, and may only be late, since the broker's count comes
	// over another of its connections than the mail does.
	emptyLooks = 3
)

// tally is what a seat's pull knows of the broker's count of its consumer. Under the
// puller's mu. A consumer deleted and made again under it counts from one, so no loss
// shows until that count has passed the old one.
type tally struct {
	kept bool
	// count is the newest delivery, by the consumer's own count, and top the furthest
	// place in the stream given out: at the attachment's start, what the broker said.
	count, top uint64
	// missing is how many deliveries before count never arrived.
	missing uint64
	// doubt is when the newest sign of a loss showed, zero for none; from is top as
	// the first one did, known the messages behind it that arrived since or a look
	// found, listed how many those are, looked the place up to which looks have read the
	// mailbox, and looks how many of them read to its end and found nothing.
	doubt  time.Time
	from   uint64
	known  map[uint64]struct{}
	listed uint64
	looked uint64
	looks  int
}

// start counts from what info says was given out before this node read: what a former
// holder of the seat may still have. An arrival counted since info was read stands.
func (t *tally) start(info *jetstream.ConsumerInfo) {
	*t = tally{kept: true, count: max(t.count, info.Delivered.Consumer), top: max(t.top, info.Delivered.Stream)}
}

// arrived takes one delivery: the count-th, the nth of the message at seq.
func (t *tally) arrived(count, seq, nth uint64) {
	switch {
	case !t.kept:
		return
	case count > t.count+1:
		// BEFORE seq RAISES top, which is behind what is missing.
		t.doubted()
		t.missing += count - t.count - 1
	case count <= t.count && t.missing > 0:
		t.missing-- // late, not lost
	}
	if !t.doubt.IsZero() && seq > t.from {
		if _, listed := t.known[seq]; listed && nth == 1 {
			// Only late: counted as listed on, it would hide another that is lost. One
			// that was handed back leaves its first delivery missing.
			t.listed -= min(t.listed, 1)
		}
		t.known[seq] = struct{}{}
	}
	t.count, t.top = max(t.count, count), max(t.top, seq)
}

// list notes that a look found the message at seq.
func (t *tally) list(seq uint64) {
	t.known[seq] = struct{}{}
	t.listed++
}

// doubted notes a sign that a delivery was lost: a gap in the consumer's count, or a read
// that ended without the broker's word, whose answer was lost with whatever it carried.
func (t *tally) doubted() {
	if !t.kept {
		return
	}
	if t.doubt.IsZero() {
		t.from, t.known = t.top, map[uint64]struct{}{}
	}
	t.doubt = time.Now()
}

// lost is how many deliveries never arrived and are not listed, by a count of given at
// the leader.
func (t *tally) lost(given uint64) uint64 {
	lost := t.missing + given - min(given, t.count)
	return lost - min(lost, t.listed)
}

// accounted takes n of the missing deliveries for those of a message that came since.
func (t *tally) accounted(n uint64) { t.missing -= min(t.missing, n) }

// settle ends a doubt: everything up to info is accounted for.
func (t *tally) settle(info *jetstream.ConsumerInfo) {
	count, top := max(t.count, info.Delivered.Consumer), max(t.top, info.Delivered.Stream)
	*t = tally{kept: true, count: count, top: top}
}

func (b standingMailbox) countFrom(info *jetstream.ConsumerInfo) {
	b.p.mu.Lock()
	defer b.p.mu.Unlock()
	b.p.tally.start(info)
}

func (b standingMailbox) accounted(n uint64) {
	b.p.mu.Lock()
	defer b.p.mu.Unlock()
	b.p.tally.accounted(n)
}

// neverArrived asks the consumer's leader, where a sign of a loss stands and a read sent
// since was answered with nothing, and lists the messages given out to this pull that did
// not reach it. Of what no look finds, owed deliveries are of messages this node hands back.
func (b standingMailbox) neverArrived(ctx context.Context, owed uint64) ([]returnedMail, error) {
	p := b.p
	p.mu.Lock()
	asks := !p.tally.doubt.IsZero() && p.empty.After(p.tally.doubt)
	p.mu.Unlock()
	if !asks {
		return nil, nil
	}
	defer b.q.looking.Add(-1)
	if b.q.looking.Add(1) > mostLooks {
		return nil, nil
	}
	found, err := b.look(ctx, owed)
	if err != nil {
		// Asked again after a read that is answered from here on.
		p.mu.Lock()
		p.tally.doubt = time.Now()
		p.mu.Unlock()
		return nil, fmt.Errorf("jetstream: look for mail of %s that never arrived: %w", p.key.consumer, err)
	}
	return found, nil
}

// look asks once, and lists only where the leader's count says something is missing. The
// question holds up the seat's reads, so it is given no longer than an answer is; the
// list, which mail is owed on, a request's whole term ([Queue.placesOf]).
func (b standingMailbox) look(ctx context.Context, owed uint64) ([]returnedMail, error) {
	p := b.p
	asking, asked := context.WithTimeout(ctx, answersTerm)
	info, err := b.q.consumerInfo(asking, p.key.stream, p.key.consumer)
	asked()
	if err != nil {
		return nil, err
	}
	p.mu.Lock()
	from, lost := max(p.tally.from, p.tally.looked), p.tally.lost(info.Delivered.Consumer)
	if lost == 0 {
		p.tally.settle(info)
	}
	p.mu.Unlock()
	if lost == 0 {
		return nil, nil
	}
	places, whole, err := b.q.placesOf(ctx, p.key.stream, info.Config.FilterSubject, from+1, info.Delivered.Stream)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	p.mu.Lock()
	defer p.mu.Unlock()
	var found []returnedMail
	for _, seq := range places {
		p.tally.looked = max(p.tally.looked, seq)
		if _, known := p.tally.known[seq]; known {
			continue
		}
		p.tally.list(seq)
		// NAMED BY ITS PLACE, which is what the broker finds a hand-back by; the count
		// only has to be one it has reached.
		reply := fmt.Sprintf("$JS.ACK.%s.%s.1.%d.%d.%d.0", p.key.stream, p.key.consumer, seq,
			info.Delivered.Consumer, now.UnixNano())
		found = append(found, returnedMail{seq: seq, consumer: p.key.consumer, due: now, until: now.Add(p.window),
			patience: returnLate, never: true,
			msg: b.mail(&record{Msg: &nats.Msg{Reply: reply}, answered: deliveredFor(p.window)})})
	}
	left := lost - min(lost, uint64(len(found)))
	switch {
	case left > 0 && (len(found) > 0 || !whole):
		p.tally.doubt = now
	case left > 0 && p.tally.looks+1 < emptyLooks:
		p.tally.doubt = now
		p.tally.looks++
	case left > owed:
		p.log.Warn("delivery_not_found", "consumer", p.key.consumer, "missing", left-owed, "detail", "the broker "+
			"counts messages as given to this node that never arrived, and no message new to it is among them: "+
			"each was given out before, and comes back once its ack window ends")
		p.tally.settle(info)
	default:
		p.tally.settle(info)
	}
	return found, nil
}

// placesOf is where the letters of a mailbox's subject lie in stream between from and to,
// both included, and whether these are all of them: [lookedFor] at most, and what a
// request's term has room for. Read one after the other from the leader, as the mail is
// ([Queue.mailFrom]). NO READ IS CUT SHORT for the term, or a letter that takes longer
// than it to cross would hide every one behind it.
func (q *Queue) placesOf(ctx context.Context, stream, subject string, from, to uint64) (
	places []uint64, whole bool, err error) {

	leader, err := q.mailLeader(stream, queue.LargestMessage(subject))
	if err != nil {
		return nil, false, err
	}
	for began := time.Now(); len(places) < lookedFor && time.Since(began) < jsapi.RequestTerm; {
		if from > to {
			return places, true, nil
		}
		msg, readErr := leader.Next(ctx, subject, from)
		switch {
		case errors.Is(readErr, jsapi.ErrNoMessage), readErr == nil && msg.Sequence > to:
			return places, true, nil
		case readErr != nil && len(places) > 0:
			return places, false, nil // What was found counts; the next look goes on behind it.
		case readErr != nil:
			return nil, false, readErr
		}
		places, from = append(places, msg.Sequence), msg.Sequence+1
	}
	return places, from > to, nil
}

// overdue is how many messages a handed back to box and misses: each may be a delivery
// that was lost, and is asked for again by itself ([attachment.repeatLost]).
func (a *attachment) overdue(box mailbox) (n uint64) {
	a.spacedMu.Lock()
	defer a.spacedMu.Unlock()
	now := time.Now()
	for _, r := range a.returned {
		if r.consumer == box.consumer() && now.After(r.due) && (r.repeated || !r.never) {
			n++
		}
	}
	return n
}

// cameLate has the mailbox of r, which the message msg delivers again, know how many
// deliveries of it were lost between the two.
func (a *attachment) cameLate(r returnedMail, msg mail) {
	was, err := r.msg.Metadata()
	if err != nil || msg == nil {
		return
	}
	is, err := msg.Metadata()
	if err != nil || is.NumDelivered <= was.NumDelivered+1 {
		return
	}
	for _, box := range []mailbox{a.cons, a.lane} {
		if box.consumer() == r.consumer {
			box.accounted(is.NumDelivered - was.NumDelivered - 1)
		}
	}
}

// awaitLost remembers the mail of box that never arrived, as if handed back now: what was
// only late comes meanwhile, and is forgotten ([attachment.supersede]).
func (a *attachment) awaitLost(box mailbox) {
	if a.lane == nil || a.detached.Load() || a.quiesced.Load() {
		return
	}
	found, err := box.neverArrived(a.fetching, a.overdue(box))
	if err != nil && a.fetching.Err() == nil {
		a.log.Warn("lost_delivery_lookup_failed", "error", err.Error(), "detail", "a link may have broken with mail "+
			"on its way to this node; it is looked for again after the next read")
	}
	a.spacedMu.Lock()
	defer a.spacedMu.Unlock()
	for _, r := range found {
		if !a.awaitsLocked(r.seq) {
			a.returned = append(a.returned, r)
		}
	}
}
