package jetstream

import (
	"cmp"
	"context"
	"slices"
	"sync"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/queue"
)

// An attachment reads each consumer through a standing pull its queue lends it
// (package doc, "A pull is answered on an inbox that outlives it"); a late
// answer waits for one take at most, and otherwise goes back through the budget.

// mail is a delivery as an attachment acts on it: the verbs of jetstream.Msg
// it uses, which a standing pull's records carry too ([inboxMail]).
type mail interface {
	Metadata() (*jetstream.MsgMetadata, error)
	Data() []byte
	Ack() error
	Nak() error
	NakWithDelay(delay time.Duration) error
	InProgress() error
	Term() error
	// NakAgain is Nak for a delivery already handed back, which the broker never
	// took (lostreturn.go).
	NakAgain() error
	// CameAgain ends what is still open of its hand-back, a newer delivery of the
	// message having come.
	CameAgain()
}

// mailbox is one consumer an attachment reads: a standing pull its queue lends
// it ([standingMailbox]), or a script in this package's tests.
type mailbox interface {
	// take is one fetch of up to n deliveries and maxBytes of them, zero for no
	// byte bound, waiting up to wait; a wait of zero reads what the consumer holds
	// now, ended by the broker's answer ([puller.ask]).
	take(ctx context.Context, n, maxBytes int, wait time.Duration) ([]mail, pullEnd, error)
	// asked is how many requests the reader has sent; emptiedAfter reports
	// whether the broker answered one sent after the asked-th with its word that
	// no mail was due, on time or late ([puller.emptiedAfter]).
	asked() uint64
	emptiedAfter(asked uint64) bool
	// emptySince is when the newest request was sent that the broker answered
	// with nothing to deliver, zero for none ([puller.emptySince]).
	emptySince() time.Time
	// consumer is the durable name of the consumer it reads.
	consumer() string
	// late is what earlier requests delivered and no take returned, taken
	// out; held is the same, left in.
	late() []mail
	held() []mail
	// again is, of what late would take out, the deliveries of the message at
	// stream sequence seq.
	again(seq uint64) []mail
	// countFrom has every delivery counted on from what info says was given out before
	// this attachment reads, and neverArrived is what was given out since and lost on
	// its way here, owed deliveries of what this attachment hands back aside. accounted
	// is n lost deliveries of a message that came since (lostdelivery.go).
	countFrom(info *jetstream.ConsumerInfo)
	neverArrived(ctx context.Context, owed uint64) ([]returnedMail, error)
	accounted(n uint64)
	// lend starts the attachment's reading: a late answer past what one take
	// hands over goes to handBack. release ends it: everything does. end, for
	// a stop, tells the broker first that nobody reads on ([Queue.endPull]).
	lend(handBack func(mail))
	release(handBack func(mail))
	end(handBack func(mail))
}

// record is a delivery a standing pull took, and whether it was answered.
type record struct {
	*nats.Msg
	answered *answered
}

// inboxMail is a record a standing pull took, as [mail]: what settles or returns
// it is sent until the broker confirms it ([answers]).
type inboxMail struct {
	msg     *record
	key     pullKey
	answers *answers
}

func (m inboxMail) Metadata() (*jetstream.MsgMetadata, error) {
	md, err := m.msg.Metadata()
	if err != nil {
		return nil, err
	}
	return &jetstream.MsgMetadata{
		Sequence:     jetstream.SequencePair{Consumer: md.Sequence.Consumer, Stream: md.Sequence.Stream},
		NumDelivered: md.NumDelivered, NumPending: md.NumPending, Timestamp: md.Timestamp,
		Stream: md.Stream, Consumer: md.Consumer, Domain: md.Domain,
	}, nil
}

func (m inboxMail) Data() []byte { return m.msg.Data }
func (m inboxMail) InProgress() error {
	return m.msg.answered.progress(func() error { return m.msg.InProgress() })
}
func (m inboxMail) Ack() error  { return m.settle(server.AckAck) }
func (m inboxMail) Term() error { return m.settle(server.AckTerm) }

func (m inboxMail) settle(body []byte) error {
	return m.msg.answered.first(func(until time.Time) error { return m.answers.settle(m.key, until, m.msg.Reply, body) })
}

func (m inboxMail) NakWithDelay(delay time.Duration) error {
	return m.msg.answered.first(func(until time.Time) error {
		return m.answers.handBackAfter(m.key, until, m.msg.Reply, delay)
	})
}

func (m inboxMail) handBack(bodies ...[]byte) error {
	return m.msg.answered.first(func(until time.Time) error { return m.answers.handBack(m.key, until, m.msg.Reply, bodies...) })
}

// handBackKept is when a delivery handed back at once is back at the latest,
// had the broker forgotten its bare Nak ([inboxMail.Nak]). A second: far past
// the gap between two messages sent back to back, since the broker knows a
// return by its stream sequence alone, and one landing after the redelivery
// would hand that over again; and about when a broker first looks over the
// deliveries it restored, half a second to one and a half.
const handBackKept = time.Second

// Nak hands the delivery back at once, in two messages, one delivery spent. A
// bare Nak waits on a redelivery queue the consumer's leader holds in memory
// alone: a leader that stops or moves before a pull takes the message (a lone
// node draining, a roll, an inbox held meanwhile) forgets it, and the next
// restores the delivery as outstanding, unseen for the rest of its ack window.
// A delayed Nak moves the delivery's stored time, so it goes first, and alone
// it brings the message back after [handBackKept]; the other order would have
// it take the bare one back. After a restart, mail never delivered may go out
// ahead until the broker has looked over what it restored.
func (m inboxMail) Nak() error { return m.handBack(nakAfter(handBackKept), server.AckNak) }

func (m inboxMail) NakAgain() error {
	m.msg.answered.mu.Lock()
	until := m.msg.answered.until
	m.msg.answered.mu.Unlock()
	m.CameAgain()
	return m.answers.handBack(m.key, until, m.msg.Reply, nakAfter(handBackKept), server.AckNak)
}

func (m inboxMail) CameAgain() { m.answers.superseded(m.msg.Reply) }

// standingMailbox is a standing pull q lent an attachment.
type standingMailbox struct {
	q *Queue
	p *puller
}

func (b standingMailbox) mail(msg *record) mail {
	return inboxMail{msg: msg, key: b.p.key, answers: &b.q.answers}
}

func (b standingMailbox) mails(msgs []*record) []mail {
	out := make([]mail, len(msgs))
	for i, msg := range msgs {
		out[i] = b.mail(msg)
	}
	return out
}

func (b standingMailbox) take(ctx context.Context, n, maxBytes int, wait time.Duration) ([]mail, pullEnd, error) {
	b.q.awaitReturned(ctx, b.p.key)
	msgs, end, err := b.p.ask(ctx, n, maxBytes, wait, b.q.unansweredRead())
	return b.mails(msgs), end, err
}

func (b standingMailbox) asked() uint64                  { return b.p.asked() }
func (b standingMailbox) emptiedAfter(asked uint64) bool { return b.p.emptiedAfter(asked) }
func (b standingMailbox) emptySince() time.Time          { return b.p.emptySince() }
func (b standingMailbox) consumer() string               { return b.p.key.consumer }
func (b standingMailbox) late() []mail                   { return b.mails(b.p.drained()) }
func (b standingMailbox) held() []mail                   { return b.mails(b.p.held()) }
func (b standingMailbox) again(seq uint64) []mail        { return b.mails(b.p.drainedOf(seq)) }

func (b standingMailbox) lend(handBack func(mail)) {
	b.p.mu.Lock()
	defer b.p.mu.Unlock()
	b.p.owner, b.p.lent = b.asOwner(handBack), true
}

func (b standingMailbox) release(handBack func(mail)) { b.q.returnPull(b.p, b.asOwner(handBack)) }

func (b standingMailbox) end(handBack func(mail)) {
	b.q.endPull(b.p)
	for _, m := range b.mails(b.p.givenUp(b.asOwner(handBack))) {
		handBack(m)
	}
}

func (b standingMailbox) asOwner(handBack func(mail)) func(*record) {
	return func(msg *record) { handBack(b.mail(msg)) }
}

// pullKey names the consumer a standing pull reads.
type pullKey struct{ stream, consumer string }

// pullPool is the standing pulls no attachment holds, by consumer: at most one
// per attachment of it this client has run at once. Each ends an ack window
// past its newest request, at its consumer's deletion here, or at the stop.
type pullPool struct {
	mu    sync.Mutex
	byKey map[pullKey][]*puller
	// deleted counts each consumer's deletions, so a pull lent before one
	// ends when it comes back rather than waiting for the next attachment.
	deleted map[pullKey]uint64
}

// mailboxFor finds an attachment a standing pull of consumer: an idle one,
// handing back for its last reader until [mailbox.lend], or a new one.
func (q *Queue) mailboxFor(stream, consumer string) (mailbox, error) {
	key := pullKey{stream, consumer}
	q.idlePulls.mu.Lock()
	if idle := q.idlePulls.byKey[key]; len(idle) > 0 {
		p := idle[len(idle)-1]
		q.idlePulls.byKey[key] = idle[:len(idle)-1]
		p.idle.Stop()
		q.idlePulls.mu.Unlock()
		return standingMailbox{q, p}, nil
	}
	gen := q.idlePulls.deleted[key]
	q.idlePulls.mu.Unlock()
	p, err := q.newPuller(stream, consumer)
	if err != nil {
		return nil, err
	}
	p.gen = gen
	return standingMailbox{q, p}, nil
}

// returnPull keeps p, STILL SUBSCRIBED, for the consumer's next attachment, and
// hands what it held and what still arrives to owner; a pull whose consumer was
// deleted since it was made ends instead.
func (q *Queue) returnPull(p *puller, owner func(*record)) {
	for _, msg := range p.givenUp(owner) {
		owner(msg)
	}
	p.mu.Lock()
	expires := p.lastSent.Add(q.ackWait())
	p.mu.Unlock()
	q.idlePulls.mu.Lock()
	defer q.idlePulls.mu.Unlock()
	if p.gen != q.idlePulls.deleted[p.key] {
		p.closed()
		return
	}
	if q.idlePulls.byKey == nil {
		q.idlePulls.byKey = map[pullKey][]*puller{}
	}
	q.idlePulls.byKey[p.key] = append(q.idlePulls.byKey[p.key], p)
	p.idle = time.AfterFunc(time.Until(expires), func() { q.expirePulls(time.Now()) })
}

// expirePulls ends every idle pull whose newest request is an ack window old
// at now: a handout to it the broker has redelivered by then, so ending it
// loses nothing, and it stops holding the attachment that returned it.
func (q *Queue) expirePulls(now time.Time) {
	ackWait := q.ackWait()
	q.idlePulls.mu.Lock()
	defer q.idlePulls.mu.Unlock()
	for key, idle := range q.idlePulls.byKey {
		kept := idle[:0]
		for _, p := range idle {
			p.mu.Lock()
			expired := !now.Before(p.lastSent.Add(ackWait))
			p.mu.Unlock()
			if !expired {
				kept = append(kept, p)
				continue
			}
			p.idle.Stop()
			p.closed()
		}
		if len(kept) == 0 {
			delete(q.idlePulls.byKey, key)
			continue
		}
		q.idlePulls.byKey[key] = kept
	}
}

// dropPulls ends the standing pulls of consumers the broker deleted, which will
// be delivered nothing more: the idle ones now, a lent one when it comes back.
func (q *Queue) dropPulls(stream string, consumers ...string) {
	q.idlePulls.mu.Lock()
	defer q.idlePulls.mu.Unlock()
	if q.idlePulls.deleted == nil {
		q.idlePulls.deleted = map[pullKey]uint64{}
	}
	for _, consumer := range consumers {
		key := pullKey{stream, consumer}
		q.answers.dropped(key)
		q.idlePulls.deleted[key]++
		for _, p := range q.idlePulls.byKey[key] {
			p.idle.Stop()
			p.closed()
		}
		delete(q.idlePulls.byKey, key)
	}
}

// mailboxesFor finds an attachment of topic and group its standing pulls: the
// topic's, and its lane's where it carries one (nil otherwise).
func (q *Queue) mailboxesFor(stream, topic, group string) (cons, lane mailbox, err error) {
	if cons, err = q.mailboxFor(stream, consumerName(topic, group)); err != nil {
		return nil, nil, err
	}
	if !queue.HasLane(topic) {
		return cons, nil, nil
	}
	if lane, err = q.mailboxFor(stream, consumerName(queue.LaneOf(topic), group)); err != nil {
		releaseUnread(cons)
		return nil, nil, err
	}
	return cons, lane, nil
}

// releaseUnread gives back mailboxes found for an attachment that never
// started: what still arrives goes back with a Nak, as no loop of this client
// reads it.
func releaseUnread(boxes ...mailbox) {
	for _, box := range boxes {
		if box != nil {
			box.release(func(m mail) { _ = m.Nak() })
		}
	}
}

// mailboxes is every mailbox a reads.
func (a *attachment) mailboxes() []mailbox {
	var out []mailbox
	for _, box := range []mailbox{a.lane, a.cons} {
		if box != nil {
			out = append(out, box)
		}
	}
	return out
}

// lateMail is what late answers left in a's mailboxes, taken out, in the
// stream's order: a redelivery a given-up pull took goes ahead of what followed.
func (a *attachment) lateMail() []delivery {
	var late []delivery
	for _, box := range a.mailboxes() {
		for _, m := range box.late() {
			if d, ok := a.toDelivery(m); ok {
				late = inHand(late, d)
			}
		}
	}
	slices.SortStableFunc(late, func(x, y delivery) int { return cmp.Compare(x.seq, y.seq) })
	return late
}

// newest is items as a handler's answer settles them: a message its broker
// delivered again meanwhile, its ack window lapsed, by the delivery that waits
// in a's mailboxes, taken out. The broker counts an answer to either for the
// message (TestTheBrokerTakesAnAnswerToADeliveryItHasRepeated); the newer one's
// spends the count the broker has, is what is set aside, and reaches no second
// handler.
func (a *attachment) newest(items []delivery) []delivery {
	out := slices.Clone(items)
	for i := range out {
		if out[i].seq == 0 {
			continue
		}
		for _, box := range a.mailboxes() {
			for _, m := range box.again(out[i].seq) {
				out[i].msg = m
			}
		}
	}
	return out
}

// setBackLate hands back what late answers left in a's mailboxes, for a loop
// whose gate is shut: as mail a pull left open over a hold delivers is.
func (a *attachment) setBackLate(ctx context.Context, shut string) {
	if late := a.lateMail(); len(late) > 0 {
		a.setBack(ctx, late, shut)
	}
}

// handBackIdle hands back, through the budget check, a record a's mailbox will
// not keep for a take. It runs on a subscription's callback, which no caller's
// context reaches.
func (a *attachment) handBackIdle(m mail) {
	if d, ok := a.toDelivery(m); ok {
		a.handBackUndispatched(context.Background(), []delivery{d}, cmp.Or(a.gate(), handBackNoReader))
	}
}

// holdsLate reports whether a late answer waits in any of a's mailboxes.
func (a *attachment) holdsLate() bool {
	for _, box := range a.mailboxes() {
		if len(box.held()) > 0 {
			return true
		}
	}
	return false
}

// releaseMail gives a's mailboxes back to its queue once the loop has ended:
// what they hold, and every late answer still to come, is handed back. A stop
// ends them instead, before what a holds aside goes back to its own pull.
func (a *attachment) releaseMail() {
	for _, box := range a.mailboxes() {
		if a.fetching.Err() != nil {
			box.end(a.handBackIdle)
			continue
		}
		box.release(a.handBackIdle)
	}
}

// endPull ends p at q's stop with nothing it was handed lost. The broker is told
// first, so nothing p's owner then hands back comes to p again; what was on its way
// still reaches the owner, and [Queue.endPulls] waits for it.
func (q *Queue) endPull(p *puller) {
	q.ending.Begin()
	ended := sync.OnceFunc(q.ending.End)
	p.sub.SetClosedHandler(func(string) { ended() })
	if err := p.sub.Drain(); err != nil {
		ended()
	}
}

// endPulls ends every idle pull at q's stop, timers and all, and waits until every
// pull the stop ended has handed back what was on its way to it: for a request's
// term at most, and not at all with the connection down, which carries nothing.
func (q *Queue) endPulls(ctx context.Context) {
	q.idlePulls.mu.Lock()
	for _, idle := range q.idlePulls.byKey {
		for _, p := range idle {
			p.idle.Stop()
			q.endPull(p)
		}
	}
	q.idlePulls.byKey = nil
	q.idlePulls.mu.Unlock()
	if q.ending.Count() == 0 || !q.nc.IsConnected() {
		return
	}
	q.waitsFor(waitForPulls)
	_, _ = q.ending.Wait(ctx, jsapi.RequestTerm)
}
