package jetstream

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/jsapi"
)

// A CONSUMER'S STANDING PULL, made by hand, bounded by a count and a byte total
// and answered on one inbox for the reader's life (package doc, "A pull is
// answered on an inbox that outlives it"); an attachment's by [puller.ask].
//
// Not the library's Consume / Messages: its prefetch keeps requests standing
// ahead of the reader, holding records in flight whether or not an applier
// runs, and needs a Stop nothing on the applier's side calls. Here only a fetch
// sends a request, one at a time, and the buffer is the handle's: what one fetch
// leaves is the next one's. A handle given up for good is
// released ([puller.release]); a failed pull drops its buffer with the
// failure ([puller.fetch]); a status ends the request whose own reply subject
// (`<inbox>.<n>`) it arrived on, never the oldest ([puller.deliver]).

// pullGrace is how long past its own expiry a request is still counted as one
// the server may be serving.
//
// The server's `408` is timed from when IT received the request, so the
// client's view runs late by a round trip; one second covers a leaf link with
// room to spare. A server later than this costs a second request, never a
// record: what it still delivers lands in the buffer like any other. An
// attachment's read of what a consumer holds now is not presumed gone at all
// ([puller.ask]).
const pullGrace = time.Second

// lateEnd is how long past a request's own wait [puller.ended] still listens for the
// status that ends it, which the server times from when it got the request. The status is
// the proof; without one the request is taken for ended, as after a dropped connection.
//
// A HUNDRED MILLISECONDS, far above a round trip on a loaded fleet: the log's rows stand
// still for it. A server later than this serves the old request first, which the new
// pull's count shows ([puller.outOfStep]).
const lateEnd = 100 * time.Millisecond

// waitsInVain is how many pulls the broker ends with nothing, none answered between
// them, before the next carries no expiry ([puller.standFor]). It looks at an expiry only
// once it has loaded the message (nats-server v2.15.4, consumer.go's nextWaiting), so one
// that loads slower than a poll was never handed out, and nothing said so: the next poll
// may load it anew, as the broker's copy lasts until its garbage is collected.
//
// TEN: an idle reader asks a tenth more often, and one behind such a broker waits ten
// polls for a batch, not for each message, since what is behind the first is read with no
// expiry too ([drained.readNow]). At once where the broker's word came a whole wait late
// ([puller.late]): never by lateness alone, as a load just over a poll is hardly late.
const waitsInVain = 10

// puller is one consumer's standing pull.
type puller struct {
	// send publishes a request on subject, answered on reply: the queue's
	// connection's PublishRequest, and a scripted broker's in this package's
	// tests, so a read can be held unanswered on a bubble's clock.
	send func(subject, reply string, data []byte) error
	// loss answers, for the pull about to be sent, how to find out that the broker
	// lost it ([Queue.pullLoss]); nil where there is no broker to ask.
	loss    func() lossOf
	log     *slog.Logger
	subject string // the consumer's MSG.NEXT subject, in the connection's API
	// inbox is the standing inbox's prefix: [puller.sub] holds every subject
	// beneath it, and each request replies on one of its own.
	inbox string
	sub   *nats.Subscription

	// fetching serialises fetches: the buffer's order is the log's, and two
	// readers would each take part of it.
	fetching sync.Mutex

	// wake is signalled on every delivery and status, capacity one, so a
	// fetch is never behind by more than one wake and the callback never
	// blocks.
	wake chan struct{}
	// woken, when a test sets it before a take, runs as ask is woken and
	// before it takes mu: the seam that orders a delivery behind a waking take.
	woken func()

	mu sync.Mutex
	// buffered is what has been delivered and no fetch has taken, in
	// delivery order.
	buffered []*record
	// settled is the newest delivery having reported nothing pending
	// behind it: the burst it belonged to is complete.
	settled bool
	// behind is what the newest delivery's own metadata counted the
	// consumer still holding past it, and counted whether that delivery's
	// metadata could be read — see [puller.undelivered].
	behind  uint64
	counted bool
	// requests are the requests the server may still be serving, oldest
	// first — the order the server fills them in.
	requests []*standingRequest
	// sent numbers the requests, naming each one's reply subject.
	sent uint64
	// emptied is the newest request, by its number, the broker answered
	// with its word that no mail was due ([jsapi.NoneWaited]), on time or after
	// a fetch presumed it gone ([puller.emptiedAfter]).
	emptied uint64
	// empty is when the newest request was sent the broker answered as
	// [jsapi.HeldNothing] has it ([puller.emptySince]).
	empty time.Time
	// vain is how many pulls the broker let run out since it last handed over a
	// record or said it held none ([waitsInVain]).
	vain int
	// failure is a status that ended a request as a failure, for the next
	// fetch to report, dropping what the buffer held.
	failure error
	// released is the handle having been given up ([puller.release]): no
	// fetch will run again, and a record the inbox still hands over is
	// handed back rather than buffered.
	released bool
	// counting is a domain consumer's pull, whose every delivery is checked against
	// the consumer's own count: arrived is that count at the newest one, or at the
	// open. A step past it is a delivery that never reached this client
	// ([jsapi.ErrDeliveryLost]), as a reconnect loses what was on the wire, which the
	// broker sends again only once its ack window ends, behind everything newer. A
	// step back is a consumer made anew, or an older copy of it, standing elsewhere.
	// begun is one having arrived, or been in flight at the open ([puller.outOfStep]).
	counting, begun bool
	arrived         uint64
	// owner hands back the records of an attachment's pull (mailbox.go): those
	// past room while lent, every one once given back. Nil for a domain
	// consumer's, whose buffer is bounded by its own fetches.
	owner func(*record)
	lent  bool
	// room is the most one take has asked for ([puller.ask]): what the next
	// take hands over, and so all a late answer may wait in the buffer for.
	// standing is what the take waiting in ask still hands over: records it
	// is woken to take are not waiting for a later one (#2486).
	room     int
	standing int
	// key is the consumer this pull reads, and gen how many times its queue
	// had deleted it when the pull was made ([pullPool]).
	key pullKey
	gen uint64
	// tally is a seat's pull's count of its deliveries (lostdelivery.go).
	tally tally
	// window is how long the broker leaves an attachment's delivery to this client.
	window time.Duration
	// lastSent is when the newest request was sent; idle ends the pull an ack
	// window past it while no attachment holds it ([Queue.expirePulls]).
	lastSent time.Time
	idle     *time.Timer
}

// standingRequest is one request as the client counts it: what the server
// still owes it, and when the client stops expecting its end.
type standingRequest struct {
	// reply is the subject the server answers this request on, and so the
	// subject of the status that ends it. Empty for none the server holds.
	reply string
	batch int
	// bytesLeft is what is left of a byte bound, and bounded whether the
	// request carried one.
	bytesLeft int
	bounded   bool
	// pastBytes is the server having ended it because its next record would pass
	// what was left of the bound.
	pastBytes bool
	// none is the server having ended it with its word that no mail was due.
	none  bool
	until time.Time
	sent  time.Time
	wait  time.Duration
}

// newPuller subscribes the standing inbox of one consumer.
func (q *Queue) newPuller(stream, consumer string) (*puller, error) {
	//metaterm:bound a pull, which the server holds for its own expiry
	subject, err := q.API().Subject(fmt.Sprintf(server.JSApiRequestNextT, stream, consumer))
	if err != nil {
		return nil, fmt.Errorf("jetstream: address the pulls on %s: %w", consumer, err)
	}
	if err = q.hearAnswers(); err != nil {
		return nil, err
	}
	p := &puller{send: q.nc.PublishRequest, log: q.log, subject: subject, inbox: q.nc.NewInbox(),
		wake: make(chan struct{}, 1), key: pullKey{stream, consumer}, window: q.ackWait()}
	p.loss = q.pullLoss(p.key)
	// A CALLBACK SUBSCRIPTION: a channel one drops what finds it full, leaving
	// a record in flight until the ack window, so it would have to be sized by
	// the largest batch, the allocation this file removes. ONE WILDCARD, so
	// every reply subject is covered before its request is sent: a per-request
	// subscription that has not yet reached the server (and across a leaf link,
	// the hub) leaves no interest in the reply, and the request is dropped.
	if p.sub, err = q.nc.Subscribe(p.inbox+".*", p.deliver); err != nil {
		return nil, fmt.Errorf("jetstream: subscribe the pulls on %s: %w", consumer, err)
	}
	return p, nil
}

// countFrom has every delivery checked against the consumer's own count, from what info
// says it had delivered: read before the pull's first request, so no delivery races it.
// Once: a pull already counting goes on from its newest delivery.
func (p *puller) countFrom(info *jetstream.ConsumerInfo) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.counting || info == nil || p.sent > 0 {
		return
	}
	p.counting, p.arrived = true, info.Delivered.Consumer
	// A record in flight already was delivered before the count, so its earlier
	// deliveries would explain a gap they are not in.
	p.begun = info.NumAckPending > 0
}

// countsWith reports whether the consumer info describes has delivered exactly what
// reached this pull, by its own count. A pull not counting yet takes its count from the
// info ([puller.countFrom]).
func (p *puller) countsWith(info *jetstream.ConsumerInfo) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return !p.counting || info.Delivered.Consumer == p.arrived
}

// outOfStep is a delivery the consumer did not count next: what lies between never
// arrived. NOT where all it missed is this record's own, on the first to arrive: the
// handle closed before this one was handed it and gave it back, and nothing else is
// missing. A count gone back is never that. Held under p.mu.
func (p *puller) outOfStep(meta *nats.MsgMetadata) bool {
	handedOver := !p.begun && meta.Sequence.Consumer == p.arrived+meta.NumDelivered
	return meta.Sequence.Consumer != p.arrived+1 && !handedOver
}

// ended waits until the server serves no request of p's any more, and reports whether that
// was within the given time: each has filled, had its status, or outstood its wait by
// [lateEnd]. The inbox stays, since that is where a status arrives; what else does is
// buffered, for a caller about to drop it with the pull.
//
// NOTHING ENDS A REQUEST EARLIER: there is no message for it, and dropping the inbox does
// not do it on a server with a leaf listener, which serves a request under two seconds old
// without asking whether anybody listens.
func (p *puller) ended(ctx context.Context, within time.Duration) bool {
	deadline := time.Now().Add(within)
	timer := time.NewTimer(within)
	defer timer.Stop()
	for {
		now := time.Now()
		wakeAt := deadline
		p.mu.Lock()
		p.requests = slices.DeleteFunc(p.requests, func(r *standingRequest) bool {
			gone := r.until.Add(lateEnd - pullGrace)
			if gone.After(now) && gone.Before(wakeAt) {
				wakeAt = gone
			}
			return !gone.After(now)
		})
		standing := len(p.requests) > 0
		p.mu.Unlock()
		if !standing || !now.Before(deadline) || ctx.Err() != nil {
			return !standing
		}
		timer.Reset(time.Until(wakeAt))
		select {
		case <-p.wake:
		case <-timer.C:
		case <-ctx.Done():
		}
	}
}

// close ends the standing inbox. What it had buffered is dropped with it,
// which is right only where the consumer those records were delivered for is
// going too — see [DomainConsumer.Reset]. A handle whose consumer stays is
// [puller.release]d instead.
func (p *puller) close() { _ = p.sub.Unsubscribe() }

// closed ends an attachment's pull whose consumer will hand it nothing more, or has
// redelivered whatever it did: its inbox and its owner dropped with what it held.
func (p *puller) closed() {
	p.close()
	p.mu.Lock()
	defer p.mu.Unlock()
	p.buffered, p.owner, p.lent = nil, nil, false
}

// givenUp takes an attachment's pull off its reader: what it held is returned, and
// what still arrives goes to owner.
func (p *puller) givenUp(owner func(*record)) []*record {
	p.mu.Lock()
	defer p.mu.Unlock()
	held := p.buffered
	p.buffered, p.failure, p.owner, p.lent = nil, nil, owner, false
	return held
}

// release gives the pull up for good, for a consumer that stays (an engine
// stopping while the process and a new engine's handle go on). The server
// serves a consumer's requests oldest first, so this handle's buffer and
// standing request would otherwise take the next records, stranded until the
// ack window. What the buffer holds is handed back, and the inbox is DRAINED
// rather than dropped: what had already reached this client still passes to
// [puller.deliver], which hands it back too, and a request still standing has a
// reply nobody is interested in, so the server skips to the consumer's next.
// Called once no fetch will run again.
func (p *puller) release() {
	p.mu.Lock()
	p.released = true
	held := p.buffered
	p.buffered = nil
	p.mu.Unlock()
	p.handBack(held)
	if err := p.sub.Drain(); err != nil {
		p.log.Warn("jetstream_pull_release_failed", "subject", p.subject,
			"error", err.Error(),
			"detail", "the released state-log pull's inbox could not be drained; "+
				"it stays subscribed and hands back what it is still delivered")
	}
}

// handBack negatively acknowledges records no reader will take, which the
// broker redelivers at once to whichever request of the consumer is waiting. A
// bare Nak, which a restarted broker forgets ([inboxMail.Nak]), is enough: a
// state log's reader is moved back to its checkpoint whenever its applier starts.
//
// A failed hand-back leaves the record in flight until the ack window, so it is
// logged: ONCE FOR THE CALL, naming how many and the first, since a handle closed
// as its connection fails hands everything back over that connection.
func (p *puller) handBack(msgs []*record) {
	failed, seq := 0, uint64(0)
	var first error
	for _, msg := range msgs {
		err := msg.Nak()
		if err == nil {
			continue
		}
		if failed++; first == nil {
			first = err
			if meta, unreadable := msg.Metadata(); unreadable == nil {
				seq = meta.Sequence.Stream
			}
		}
	}
	if first != nil {
		p.log.Warn("jetstream_pull_handback_failed", "subject", p.subject,
			"records", failed, "seq", seq, "error", first.Error(),
			"detail", "records delivered to a state-log pull nobody will read "+
				"them from could not be handed back, so the broker redelivers "+
				"them only once their acknowledgement window passes; seq is the "+
				"first of them")
	}
}

// request sends one pull for up to batch records and maxBytes of them (zero is
// no byte bound), standing for wait; a wait of zero or less asks for what is
// there now and waits for nothing. Held under p.mu.
func (p *puller) request(batch, maxBytes int, wait time.Duration) (*standingRequest, error) {
	request := server.JSApiConsumerGetNextRequest{Batch: batch, MaxBytes: maxBytes}
	if wait > 0 {
		request.Expires = wait
	} else {
		request.NoWait = true
	}
	body, err := json.Marshal(request)
	if err != nil {
		return nil, fmt.Errorf("jetstream: encode a pull: %w", err)
	}
	p.sent++
	reply := p.inbox + "." + strconv.FormatUint(p.sent, 10)
	if err := p.send(p.subject, reply, body); err != nil {
		return nil, fmt.Errorf("jetstream: send a pull: %w", err)
	}
	p.lastSent = time.Now()
	r := &standingRequest{
		reply: reply, batch: batch, bytesLeft: maxBytes, bounded: maxBytes > 0,
		until: p.lastSent.Add(max(wait, 0) + pullGrace), sent: p.lastSent, wait: wait,
	}
	p.requests = append(p.requests, r)
	return r, nil
}

// standFor is what the next pull stands for in place of wait: nothing, which the broker
// answers however long it loads, once [waitsInVain] ran out. ONE SHORT OF THEM AGAIN
// until that answer: one lost or refused is asked for again behind one more wait, neither
// forgotten nor at once. Held under p.mu.
func (p *puller) standFor(wait time.Duration) time.Duration {
	if wait <= 0 || p.vain < waitsInVain {
		return wait
	}
	p.vain--
	return 0
}

// late reports whether the request answered on reply has stood twice the wait it stated or
// more, or is counted no longer: its reader gave it up. Held under p.mu.
func (p *puller) late(reply string) bool {
	i := slices.IndexFunc(p.requests, func(r *standingRequest) bool { return r.reply == reply })
	if i < 0 {
		return true
	}
	stood := p.requests[i]
	return stood.wait > 0 && time.Since(stood.sent) >= 2*stood.wait
}

// deliver is the inbox's callback: one delivery, or one status about the
// request whose reply subject it arrived on.
func (p *puller) deliver(delivered *nats.Msg) {
	status, failure := jsapi.PullStatus(delivered)
	msg := &record{Msg: delivered, answered: deliveredFor(p.window)}
	p.mu.Lock()
	if p.released {
		p.mu.Unlock()
		if status == "" {
			p.handBack([]*record{msg})
		}
		return
	}
	switch {
	case status == "":
		// THE BURST IS COMPLETE when the consumer had nothing left to
		// deliver behind this record. A delivery whose metadata cannot
		// be read says nothing either way, and is treated as complete
		// so the fetch hands over what it has rather than waiting on
		// an answer that will not come.
		meta, unreadable := msg.Metadata()
		p.settled = unreadable != nil || meta.NumPending == 0
		p.behind, p.counted = 0, unreadable == nil
		if p.counted {
			p.behind = meta.NumPending
			if p.counting {
				if p.outOfStep(meta) && p.failure == nil {
					p.failure = fmt.Errorf("%w: %s counted delivery %d after %d",
						jsapi.ErrDeliveryLost, p.key.consumer, meta.Sequence.Consumer, p.arrived)
				}
				p.begun, p.arrived = true, meta.Sequence.Consumer
			}
			p.tally.arrived(meta.Sequence.Consumer, meta.Sequence.Stream, meta.NumDelivered)
		}
		p.vain = 0
		if len(p.requests) > 0 {
			// A record names no request, and the server fills the
			// requests it holds in turn, so it is counted against
			// the oldest. One that fills — its batch met, or a byte
			// bound met exactly — the server has ended: with no
			// word, or, for a batch met under a byte bound with
			// bytes to spare, with a `409 Batch Completed` naming a
			// request no longer counted here.
			r := p.requests[0]
			r.batch--
			r.bytesLeft -= msg.Size()
			if r.batch <= 0 || (r.bounded && r.bytesLeft <= 0) {
				p.requests = p.requests[1:]
			}
		}
		if owner := p.owner; owner != nil && (!p.lent || len(p.buffered) >= p.standing+max(p.room, 1)) {
			p.mu.Unlock()
			owner(msg)
			return
		}
		p.buffered = append(p.buffered, msg)
	case status == jsapi.StatusHeartbeat:
		// Not asked for, and no answer about any request.
		p.mu.Unlock()
		return
	default:
		if n, ours := p.requestNumber(msg.Subject); ours && jsapi.NothingWaited(status) {
			if jsapi.NoneWaited(delivered) {
				p.emptied = max(p.emptied, n)
			}
			switch {
			case jsapi.RanOut(delivered):
				p.vain = min(p.vain+1, waitsInVain)
				if p.late(msg.Subject) {
					p.vain = waitsInVain
				}
			case jsapi.HeldNothing(delivered):
				p.vain = 0
			}
		}
		// THE REQUEST THE STATUS NAMES, wherever it stands, and none if it
		// names one no longer counted. Matching the oldest was wrong: a
		// request with a byte bound whose batch fills is followed by a
		// `409 Batch Completed` after its last record was counted, which then
		// ended the next fetch's request, and the server held two
		// (TestAPullHonoursBothOfItsBounds).
		for i, r := range p.requests {
			if r.reply == msg.Subject {
				if jsapi.HeldNothing(delivered) {
					p.empty = r.sent
				}
				r.pastBytes, r.none = jsapi.EndedPastBytes(delivered), jsapi.NoneWaited(delivered)
				p.requests = append(p.requests[:i:i], p.requests[i+1:]...)
				break
			}
		}
		if failure != nil {
			p.failure = failure
		}
	}
	p.mu.Unlock()
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

// fetch returns the next burst of records — up to maxMessages of them and
// maxBytes (zero: no byte bound) — waiting up to wait for the first.
//
// It sends a request only when none the server may still be serving is
// standing, so what stands is at most one fetch's worth; a request that
// outlives this call goes on delivering into the buffer, and the next fetch
// takes what it delivered.
//
// A CONTEXT THAT ENDS leaves everything delivered in the buffer, in flight
// against the consumer: a caller that is stopping would drop what it was
// returned beside the error. A loop that starts puts its reader back instead,
// and the buffer goes with the pull ([DomainConsumer.ResumeAt]).
func (p *puller) fetch(ctx context.Context, maxMessages, maxBytes int,
	wait time.Duration) ([]*record, error) {

	p.fetching.Lock()
	defer p.fetching.Unlock()
	start := time.Now()
	deadline := start.Add(max(wait, 0))
	if wait <= 0 {
		// A no-wait request's only end is its 404, so the grace alone
		// bounds it.
		deadline = start.Add(pullGrace)
	}
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()
	asked := false
	for {
		now := time.Now()
		p.mu.Lock()
		if failure := p.failure; failure != nil {
			// WHAT THE PULL HELD GOES WITH THE FAILURE, never to the next
			// fetch: the applier reads a failure as the point after which the
			// broker may be another history (a restore under a running node),
			// so a record kept from before it would arrive as though delivered
			// after. The reader goes back to its checkpoint before it fetches
			// again ([DomainConsumer.ResumeAt]), and is handed it as it is now.
			p.buffered, p.failure = nil, nil
			p.mu.Unlock()
			return nil, failure
		}
		for len(p.requests) > 0 && !now.Before(p.requests[0].until) {
			// Presumed gone — see [pullGrace]. What it still
			// delivers lands in the buffer all the same.
			p.requests = p.requests[1:]
		}
		standing := len(p.requests) > 0
		if len(p.buffered) > 0 &&
			(p.settled || !standing || !now.Before(deadline) || p.full(maxMessages, maxBytes)) {
			taken := p.take(maxMessages, maxBytes)
			p.mu.Unlock()
			return taken, nil
		}
		if !standing {
			if asked && (wait <= 0 || !now.Before(deadline)) {
				// The no-wait request ended, or the wait is spent,
				// and nothing came.
				p.mu.Unlock()
				return nil, nil
			}
			ask := deadline.Sub(now)
			if wait <= 0 {
				ask = 0
			}
			if _, err := p.request(maxMessages, maxBytes, p.standFor(ask)); err != nil {
				p.mu.Unlock()
				return nil, err
			}
			asked = true
		}
		wakeAt := p.wakeAt(now, deadline)
		p.mu.Unlock()
		timer.Reset(time.Until(wakeAt))
		select {
		case <-p.wake:
		case <-timer.C:
			// The deadline, or the oldest request presumed gone: the
			// loop hands over what came, sends the request that
			// replaces it, or finds that nothing did.
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// errUnanswered is a read of what a consumer holds now that the broker never
// answered within its bound ([puller.ask]): a failure, since the consumer may
// hold what the read was for, never an empty answer.
var errUnanswered = errors.New("jetstream: the broker did not answer a read of what the consumer holds")

// pullEnd is how an attachment's fetch ended.
type pullEnd int

const (
	// pullUnanswered is one refused, never sent or presumed gone, which a stalled
	// member had not yet served, so mail waiting for it was not yet in hand (#2480).
	pullUnanswered pullEnd = iota
	// pullAnswered is one the broker answered: filled, or run out, which is no word
	// that nothing waits ([jsapi.RanOut]).
	pullAnswered
	// pullNone is one answered with that word: no more mail was due.
	pullNone
	// pullFull is one answered as its next record would pass the byte bound: the
	// consumer holds more, whatever came.
	pullFull
)

// answered reports whether the broker answered the fetch.
func (e pullEnd) answered() bool { return e != pullUnanswered }

// ask is an attachment's fetch: up to n records and maxBytes of them (zero: no byte
// bound), the buffer's first, whatever their size, then one request standing up to
// wait, returned once it ends or is presumed gone so none stands while a handler runs.
//
// A WAIT OF ZERO IS A READ OF WHAT THE CONSUMER HOLDS NOW, ended by the broker's
// answer alone: presumed gone, it read as empty a consumer a stalled broker had not
// answered for, and a drain decided on that. unanswered bounds it, failing with
// [errUnanswered], whatever is sent meanwhile in the place of a pull the broker LOST
// ([Queue.pullLoss]), whose late answer waits in the buffer as any other.
func (p *puller) ask(ctx context.Context, n, maxBytes int, wait, unanswered time.Duration) ([]*record, pullEnd, error) {
	p.fetching.Lock()
	defer p.fetching.Unlock()
	p.mu.Lock()
	defer p.mu.Unlock()
	p.room = max(p.room, n)
	got := p.take(n, 0)
	if len(got) >= n {
		return got, pullAnswered, nil
	}
	if maxBytes > 0 {
		for _, msg := range got {
			maxBytes -= msg.Size()
		}
		if maxBytes <= 0 {
			return got, pullFull, nil
		}
	}
	if err := ctx.Err(); err != nil {
		return got, pullUnanswered, err
	}
	wait = p.standFor(wait)
	readNow := wait <= 0
	judge := func() lossOf { return nil }
	if readNow && p.loss != nil {
		judge = p.loss
	}
	// A PULL AN ENDED READ LEFT IS COUNTED NO MORE: this one's mail would be counted
	// against it, and this read stand on with its mail in hand.
	p.requests = nil
	lost := judge()
	r, err := p.request(n-len(got), maxBytes, wait)
	if err != nil {
		return got, pullUnanswered, err
	}
	if readNow {
		r.until = p.lastSent.Add(unanswered)
	}
	check, why := checkForLoss(ctx, lost), ""
	defer check.end()
	p.standing = n - len(got)
	defer func() { p.standing = 0 }()
	timer := time.NewTimer(time.Until(r.until))
	defer timer.Stop()
	for {
		if failure := p.failure; failure != nil {
			p.failure = nil
			return append(got, p.take(n-len(got), 0)...), pullUnanswered, failure
		}
		if ended := !slices.Contains(p.requests, r); ended || !time.Now().Before(r.until) {
			p.requests = slices.DeleteFunc(p.requests, func(s *standingRequest) bool {
				return s == r || !time.Now().Before(s.until)
			})
			got = append(got, p.take(n-len(got), 0)...)
			if !ended {
				p.tally.doubted()
			}
			if readNow && !ended {
				return got, pullUnanswered, fmt.Errorf("%w (consumer %s, %s)", errUnanswered,
					p.key.consumer, unanswered)
			}
			switch {
			case !ended:
				return got, pullUnanswered, nil
			case r.pastBytes:
				return got, pullFull, nil
			case r.none:
				return got, pullNone, nil
			}
			return got, pullAnswered, nil
		}
		if why != "" {
			before := p.lastSent
			p.tally.doubted()
			lost = judge()
			p.requests = slices.DeleteFunc(p.requests, func(s *standingRequest) bool { return s == r })
			left := 0
			if r.bounded {
				left = r.bytesLeft
			}
			again, err := p.request(r.batch, left, wait)
			if err != nil {
				return append(got, p.take(n-len(got), 0)...), pullUnanswered, err
			}
			p.log.InfoContext(ctx, "pull_sent_again", "stream", p.key.stream, "consumer", p.key.consumer,
				"after", p.lastSent.Sub(before).String(), "detail", "the broker lost a read of what the "+
					"mailbox holds: "+why)
			again.until, r, why = r.until, again, ""
			check.again(lost)
		}
		p.mu.Unlock()
		select {
		case <-p.wake:
		case <-timer.C:
		case <-check.due():
			check.ask()
		case why = <-check.answers():
			if why == "" {
				check.again(lost)
			}
		case <-ctx.Done():
			p.mu.Lock()
			return got, pullUnanswered, ctx.Err()
		}
		if p.woken != nil {
			p.woken()
		}
		p.mu.Lock()
	}
}

// asked is how many requests p has sent; emptiedAfter reports whether the
// broker answered one sent after the asked-th with its word that no mail was due,
// on time or after its fetch presumed it gone. A pull sent after a return was
// owed and answered empty is what puts the mail waiting then ahead of it.
func (p *puller) asked() uint64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.sent
}

func (p *puller) emptiedAfter(asked uint64) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.emptied > asked
}

// emptySince is when the newest request was sent that the broker answered with
// nothing to deliver, zero for none: whatever was due by then it did not hold as due.
func (p *puller) emptySince() time.Time {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.empty
}

// requestNumber is the number of p's request whose reply subject is subject.
func (p *puller) requestNumber(subject string) (uint64, bool) {
	suffix, ours := strings.CutPrefix(subject, p.inbox+".")
	if !ours {
		return 0, false
	}
	n, err := strconv.ParseUint(suffix, 10, 64)
	return n, err == nil
}

// held is what the buffer holds, left in it; drained is the same, taken out.
func (p *puller) held() []*record {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.buffered)
}

func (p *puller) drained() []*record {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := p.buffered
	p.buffered = nil
	return out
}

// drainedOf is drained for the records at stream sequence seq alone.
func (p *puller) drainedOf(seq uint64) []*record {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []*record
	p.buffered = slices.DeleteFunc(p.buffered, func(msg *record) bool {
		md, err := msg.Metadata()
		if err != nil || md.Sequence.Stream != seq {
			return false
		}
		out = append(out, msg)
		return true
	})
	return out
}

// wakeAt is when a fetch waiting at now has to look again without being woken:
// its deadline, or the instant the oldest standing request is presumed gone,
// whichever is first, and past the deadline always the latter. Held under
// p.mu, with a request standing.
//
// THE PRESUMPTION IS WHAT BOUNDS THE WAIT, because a request's ending status
// may never arrive: a dropped connection takes the server's copy with it, and
// a slow consumer's inbox drops statuses. Checked only on a delivery, a fetch
// past its deadline would wait on a request nothing serves, and one before it
// could not send its own while an earlier fetch's request stood.
func (p *puller) wakeAt(now, deadline time.Time) time.Time {
	until := p.requests[0].until
	if !now.Before(deadline) || until.Before(deadline) {
		return until
	}
	return deadline
}

// undelivered is how many records of the consumer no fetch has taken yet: what
// the pull holds, plus what the newest delivery's metadata counted behind it
// (the consumer info's count, as of that delivery). False until a delivery's
// metadata could be read.
//
// IT ASKS THE BROKER NOTHING, unlike a consumer info: the applier asks on
// every run that holds records, and an info is answered only by the consumer's
// leader, behind its API queue, on the commit path. A record appended after
// the newest delivery is counted once a standing request delivers it.
func (p *puller) undelivered() (uint64, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.counted {
		return 0, false
	}
	return p.behind + uint64(len(p.buffered)), true
}

// full reports whether the buffer already holds a whole fetch. Held under p.mu.
func (p *puller) full(maxMessages, maxBytes int) bool {
	if len(p.buffered) >= maxMessages {
		return true
	}
	if maxBytes <= 0 {
		return false
	}
	total := 0
	for _, msg := range p.buffered {
		total += msg.Size()
	}
	return total >= maxBytes
}

// take removes and returns the buffer's head: up to maxMessages records and
// maxBytes of them, and always at least one — a record larger than the bound
// is one the server would not have sent under it, so it came under another
// request's and is handed over rather than stranded. Held under p.mu.
func (p *puller) take(maxMessages, maxBytes int) []*record {
	n, total := 0, 0
	for n < len(p.buffered) && n < maxMessages {
		size := p.buffered[n].Size()
		if n > 0 && maxBytes > 0 && total+size > maxBytes {
			break
		}
		total += size
		n++
	}
	taken := make([]*record, n)
	copy(taken, p.buffered[:n])
	if n == len(p.buffered) {
		p.buffered = nil
	} else {
		p.buffered = append([]*record(nil), p.buffered[n:]...)
	}
	return taken
}
