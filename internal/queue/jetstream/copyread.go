package jetstream

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/queue"
)

// ownConsumer names a consumer this client alone reads ([jsapi.API.OwnConsumer]): what it is
// for, and the id of the ask that makes it ([jsprovision.MakeOwn]).
func (q *Queue) ownConsumer(kind, id string) string { return q.API().OwnConsumer(kind, id) }

// whose says what a consumer or a watch made for this client is, by its node's name where it has
// one: what an operator listing a stream's consumers reads.
func (q *Queue) whose(what string) string {
	if node := q.contract.Node; node != "" {
		return "node " + node + "'s " + what
	}
	return "a " + what
}

// discard has the broker remove the consumer of stream called name, one this client alone reads
// and is done with, and waits for no answer ([jsapi.API.DiscardNamed]). An empty name is none.
func (q *Queue) discard(stream, name string) {
	if name != "" {
		q.API().DiscardNamed(q.nc, stream, name)
	}
}

// throwawayBackstop reaps a throwaway consumer whose reader never returned.
//
// A BACKSTOP, NOT A LIFETIME: every reader deletes its own, so this covers only one
// that died half way; a live one pulls again every [copyQuiet]. Kept short because a
// leaked ack-none consumer holds INTEREST, and on an interest-retention stream keeps
// messages the real subscription acked: an inspection that changes what the stream
// retains.
const throwawayBackstop = 30 * time.Second

// copyQuiet is how long a reader of a throwaway consumer hears nothing from its pull
// before it asks the consumer about itself ([jsapi.Pulls.Quiet]); a pull the consumer
// says it is answering, a whole message crossing a link among them, is waited on past
// it.
//
// One second, for internal/objstore/natsobj's quietWait reason: a cluster
// routinely drops a new consumer's first pull (sent before the reader's member
// hears who serves it), and a read that waited out a long pull would wait
// for every such drop. Asked after a quiet second, the consumer says it
// delivered nothing, and the next pull reaches it.
const copyQuiet = time.Second

// throwaway makes a consumer of stream, as cfg says, for its reader to read and
// drop, and answers it with the drop the reader defers. It acknowledges
// nothing, since a read must never change what the stream retains, and the
// broker reaps it [throwawayBackstop] after its reader stops pulling should the
// reader die first, or its removal be lost.
func (q *Queue) throwaway(ctx context.Context, stream string,
	cfg jetstream.ConsumerConfig) (jetstream.Consumer, func(), error) {

	cfg.AckPolicy = jetstream.AckNonePolicy
	cfg.InactiveThreshold = throwawayBackstop
	cons, err := jsprovision.MakeOwn(ctx, q.provisioning(), func(ctx context.Context, id string) (jetstream.Consumer, error) {
		q.noteConsumerProposal()
		own := cfg
		own.Name = q.ownConsumer("copy", id)
		return q.js.CreateConsumer(ctx, stream, own)
	}, func(id string, _ jetstream.Consumer) { q.discard(stream, q.ownConsumer("copy", id)) })
	if err != nil {
		return nil, nil, err
	}
	return cons, func() { q.API().Discard(q.nc, stream, cons) }, nil
}

// pulls opens a reader's pulls of cons, a consumer of stream, on an inbox of
// their own ([jsapi.Pulls]), the consumer's info asked at the queue's timing
// ([Queue.provisioning]).
func (q *Queue) pulls(stream string, cons jetstream.Consumer) (*jsapi.Pulls, error) {
	return jsapi.NewPulls(q.nc, q.API(), stream, cons, q.provisioning())
}

// errExpired is a pull the broker ended because its wait ran out with
// nothing more to deliver ([jsapi.Expired]).
var errExpired = errors.New("the consumer's pull expired")

// errPastMaxBytes is a pull the broker ended in place of a delivery larger
// than its byte bound ([jsapi.PastMaxBytes]).
var errPastMaxBytes = errors.New("the consumer's next message is larger than its pull's byte bound")

// nexter is the next word on a reader's inbox ([jsapi.Pulls.Next]).
type nexter interface {
	Next(ctx context.Context) (jsapi.Event, error)
}

// pulled is the next delivery on p's inbox before ctx ends, or what the broker
// said of the pull instead: expired ([errExpired]), past its byte bound
// ([errPastMaxBytes]) or refused ([jsapi.Event.Refusal]). Heartbeats and
// spare-bytes counts say nothing a throwaway's reader acts on, and are passed
// over. The consumer's own count guards every delivery
// ([jsapi.ErrDeliveryLost]): a reader that went past a lost one would take the
// next for it.
func pulled(ctx context.Context, p nexter) (jsapi.Event, error) {
	for {
		ev, err := p.Next(ctx)
		if err != nil {
			return jsapi.Event{}, err
		}
		switch ev.Kind {
		case jsapi.Delivered:
			return ev, nil
		case jsapi.Expired:
			return jsapi.Event{}, errExpired
		case jsapi.PastMaxBytes:
			return jsapi.Event{}, errPastMaxBytes
		case jsapi.Refused:
			return jsapi.Event{}, ev.Refusal()
		}
	}
}

// errQuiet is a wait for a delivery that ended with nothing arrived before
// its quiet did, while the read's own context goes on.
var errQuiet = errors.New("no delivery yet")

// unservedPause is how long a reader waits before it goes on from a pull that nobody
// serving its consumer received ([jsapi.ErrPullUnserved]).
//
// TEN MILLISECONDS, a floor under the asking and no wait for the answer: the reader asks
// the consumer about itself before it pulls again, and by the time that is answered its
// own server has heard who serves the consumer (over 5,400 reads in a fleet of three, 329
// pulls were refused, never three of one read). Where a server never hears, it is at most
// a hundred small questions a second until the reader's silence ends it.
const unservedPause = 10 * time.Millisecond

// within is [pulled], waited for no longer than quiet: [errQuiet] where the
// quiet ended it and ctx goes on.
//
// A PULL NOBODY RECEIVED IS A QUIET ONE, [unservedPause] later: a cluster makes a
// throwaway on any of its members, and the reader's own refuses the pull while it has
// yet to hear who serves it. The reader asks the consumer about itself next, which tells
// one that never had the pull from one that is gone.
func within(ctx context.Context, p nexter, quiet time.Duration) (jsapi.Event, error) {
	soon, cancel := context.WithTimeout(ctx, quiet)
	defer cancel()
	d, err := pulled(soon, p)
	switch {
	case errors.Is(err, jsapi.ErrPullUnserved):
		if err = paused(ctx, unservedPause); err != nil {
			return jsapi.Event{}, err
		}
		return jsapi.Event{}, errQuiet
	case errors.Is(err, context.DeadlineExceeded) && soon.Err() != nil && ctx.Err() == nil:
		return jsapi.Event{}, errQuiet
	}
	return d, err
}

// leaderCarries reports whether a stream leader's read of a message of
// messageBytes, header block and payload, reaches this queue's connection
// (package doc, "A message too large for a leader's reply is read raw"):
// always, unless a leaf's link stands between ([link.leaf]); across one, only
// where the leader's reply ([jsapi.ReplyBytes]) is within what the leaf's
// server holds a message to, past which it closes its whole link.
//
// NEVER BY HOW LONG THE REPLY TAKES TO CROSS: the leader's read is given its
// reply's arrival beyond the read term and the lookup ceiling
// ([jsapi.Leader.Carrying], [DomainLog.At]), so a reply the leaf's server
// carries lands however slow the link.
func (q *Queue) leaderCarries(messageBytes int) bool {
	return !q.link.leaf || int64(jsapi.ReplyBytes(messageBytes)) <= q.nc.MaxPayload()
}

// copyRead reads one stream's messages raw, through consumers placed on the
// server that leads it, where a leader's JSON reply would close a leaf's link
// (package doc, "A message too large for a leader's reply is read raw").
type copyRead struct {
	q      *Queue
	stream string
	// leading names the server that leads the stream, and how many
	// replicas the stream keeps, as the leader states them
	// ([jsapi.Leader.Leading]).
	leading func(ctx context.Context) (string, int, error)
	// leader says whether nothing delivered is nothing held
	// ([jsapi.Leader.Confirm]): a consumer finds nothing where the server
	// cannot open a file, as a read by the leader does.
	leader *jsapi.Leader
	// pause is how long a read waits before each consumer it makes past
	// its first draw ([placementPause]).
	pause time.Duration
}

// copiesOf is a copy read of stream, its leader named by leader.
func (q *Queue) copiesOf(stream string, leader *jsapi.Leader) *copyRead {
	return &copyRead{q: q, stream: stream, leading: leader.Leading, leader: leader,
		pause: placementPause}
}

// copyAt is a message the stream holds, read from its headers, or none.
type copyAt struct {
	held bool
	// place is its sequence and when it was stored.
	place jsapi.Place
	// subject is the message's, which never changes.
	subject string
	// bytes is the message as stored, header block and payload — what a raw
	// read carries — counted from its headers' delivery (a few bytes over,
	// for the size header the broker adds).
	bytes int
}

// replyRoom is the most a delivery's reply subject takes beside the stream's
// name in the broker's count against a pull's byte bound (nats-server v2.15.2,
// consumer.go: subject, reply, header block and payload): `$JS.ACK.`, the
// JetStream domain (jsapi.Domain on the embedded fleet), the account's
// eight-character hash, the client's twenty-two-character consumer name and
// five numbers of up to twenty digits, with dots: about 160 bytes, plus room.
const replyRoom = 256

// delivered is the most the broker counts a delivery of a's message of stream
// as against a pull's byte bound: the message as probed, its subject and its
// reply ([replyRoom]). A later message on the subject larger by more than the
// room is refused by the bound; one inside it is carried and discarded.
func (a copyAt) delivered(stream string) int {
	return a.bytes + len(a.subject) + len(stream) + replyRoom
}

// stored is one message as the leader's server delivered it, raw.
type stored struct {
	subject string
	header  nats.Header
	data    []byte
	time    time.Time
}

// at is what the stream holds at seq: nothing where the first message from there is a
// later one, or none.
func (c *copyRead) at(ctx context.Context, seq uint64) (copyAt, error) {
	found, err := c.next(ctx, seq)
	if err != nil || found.place.Seq != seq {
		return copyAt{}, err
	}
	return found, nil
}

// next is the first message the stream holds at or past seq, read from its headers
// alone (none of its payload) on the leader's own copy. None is held there where the
// stream's newest lies before seq.
func (c *copyRead) next(ctx context.Context, seq uint64) (copyAt, error) {
	return c.nextOn(ctx, ">", seq)
}

// nextOn is [copyRead.next] among the messages on a subject filter matches.
func (c *copyRead) nextOn(ctx context.Context, filter string, seq uint64) (found copyAt, err error) {
	ctx, cancel := c.bounded(ctx, 0)
	defer cancel()
	_, err = c.leader.Confirm(func() (bool, error) {
		found, err = c.nextDelivered(ctx, filter, seq)
		return found.held, err
	}, func() (bool, error) {
		newest, newestErr := c.newest(ctx, filter)
		return newest.Seq > 0 && newest.Seq >= seq, newestErr
	})
	return found, err
}

// nextDelivered is [copyRead.nextOn] on the word of one consumer.
func (c *copyRead) nextDelivered(ctx context.Context, filter string, seq uint64) (found copyAt, err error) {
	cfg := jetstream.ConsumerConfig{
		Description:   fmt.Sprintf("a read of the first message %s holds on %s from %d, headers only", c.stream, filter, seq),
		DeliverPolicy: jetstream.DeliverByStartSequencePolicy,
		// A STREAM STARTS AT 1, and the broker refuses a start at zero.
		OptStartSeq: max(seq, 1),
		// NO PAYLOAD CROSSES: the broker delivers the message's headers and
		// states its payload's size in place of it.
		HeadersOnly: true,
	}
	if filter != ">" {
		// UNFILTERED OTHERWISE, to see a message whatever subject it is on.
		cfg.FilterSubject = filter
	}
	err = c.read(ctx, cfg, 0, 0, func(d jsapi.Event) error {
		if early := atOrPast(d, seq); early != nil {
			return early
		}
		size, sizeErr := strconv.Atoi(d.Msg.Header.Get(nats.MsgSize))
		if sizeErr != nil {
			return fmt.Errorf("the message at %d was delivered without the size of its "+
				"payload: %w", d.Meta.Sequence.Stream, sizeErr)
		}
		found = copyAt{held: true, place: placed(d), subject: d.Msg.Subject,
			bytes: (&nats.Msg{Header: d.Msg.Header}).Size() + size}
		return nil
	})
	return found, err
}

// placed is where the message d delivered lies in its stream.
func placed(d jsapi.Event) jsapi.Place {
	return jsapi.Place{Seq: d.Meta.Sequence.Stream, At: d.Meta.Timestamp.UTC()}
}

// message is the message at seq, which a probe ([copyRead.at]) found as at
// says, read RAW from the leader's own copy, with held false where the leader
// has removed it since; the probe's word is never taken for the payload's. Its
// consumer is filtered to the message's subject and bounded at
// [copyAt.delivered], so a removed message hands over at most the next on that
// subject no larger than it. Where it hands over none, or answers with the byte
// bound, the sequence is probed again, so a message still there never reads as gone.
// The read waits for the message's crossing ([copyRead.crossing]).
func (c *copyRead) message(ctx context.Context, seq uint64, at copyAt) (stored, bool, error) {
	var (
		got  stored
		held bool
	)
	err := c.read(ctx, jetstream.ConsumerConfig{
		Description:   fmt.Sprintf("a read of the message %s holds at %d", c.stream, seq),
		FilterSubject: at.subject,
		DeliverPolicy: jetstream.DeliverByStartSequencePolicy,
		OptStartSeq:   seq,
	}, c.crossing(at.bytes), at.delivered(c.stream), func(d jsapi.Event) error {
		if early := atOrPast(d, seq); early != nil || d.Meta.Sequence.Stream > seq {
			return early
		}
		got = stored{subject: d.Msg.Subject, header: d.Msg.Header, data: d.Msg.Data,
			time: d.Meta.Timestamp}
		held = true
		return nil
	})
	if held || err != nil && !errors.Is(err, errPastMaxBytes) {
		return got, held, err
	}
	// THE MESSAGE THE PROBE FOUND DID NOT COME: none did, a later one, or one the
	// bound held back, larger than it. That says it is gone only while the
	// leader's copy says so too.
	again, err := c.at(ctx, seq)
	switch {
	case err != nil:
		return stored{}, false, err
	case again.held:
		return stored{}, false, fmt.Errorf("the broker did not deliver the message at %d, %d bytes, "+
			"to a pull bounded at %d, and holds it", seq, again.bytes, at.delivered(c.stream))
	}
	return stored{}, false, nil
}

// carrying is the stream leader's read of a message of messageBytes on this
// connection: presumed lost only once its reply has had time to arrive across it
// at its pace ([jsapi.Leader.Carrying], [link.pace]).
func (c *copyRead) carrying(messageBytes int) *jsapi.Leader {
	return c.leader.Carrying(messageBytes, c.q.link.pace)
}

// byReply is the message at seq in the leader's reply, where a probe
// ([copyRead.at]) found one whose reply the link carries. Where the leader finds
// none the sequence is PROBED AGAIN: what follows it may be of any size
// ([jsapi.Leader.AtWhere]).
func (c *copyRead) byReply(ctx context.Context, seq uint64, at copyAt) (jsapi.Message, error) {
	return c.carrying(at.bytes).AtWhere(ctx, seq, func(ctx context.Context) (bool, error) {
		again, err := c.at(ctx, seq)
		return again.held, err
	})
}

// crossing is how long a message of messageBytes takes to cross this
// connection raw at its pace ([jsapi.Sending], [link.pace]): what a read of
// it waits for beside the ceiling ([copyRead.bounded]).
func (c *copyRead) crossing(messageBytes int) time.Duration {
	return jsapi.Sending(messageBytes, c.q.link.pace)
}

// last is the newest sequence the stream holds on subject, with false where it
// holds none: from the headers of the leader's newest message there, none of
// its payload.
func (c *copyRead) last(ctx context.Context, subject string) (uint64, bool, error) {
	newest, err := c.newest(ctx, subject)
	return newest.Seq, newest.Seq > 0, err
}

// newest is where the newest message the stream holds on subject lies, or none. A
// consumer begun at the newest of ">" begins at the stream's last sequence, removed or
// not, so where that delivers nothing the two filters ">" is made of are read
// ([jsapi.EverySubject]).
func (c *copyRead) newest(ctx context.Context, subject string) (jsapi.Place, error) {
	ctx, cancel := c.bounded(ctx, 0)
	defer cancel()
	if subject != ">" {
		return c.newestOn(ctx, subject)
	}
	newest, err := c.newestDelivered(ctx, subject)
	if err != nil || newest.Seq > 0 {
		return newest, err
	}
	for _, filter := range jsapi.EverySubject {
		on, err := c.newestOn(ctx, filter)
		if err != nil {
			return jsapi.Place{}, err
		}
		if on.Seq > newest.Seq {
			newest = on
		}
	}
	return newest, nil
}

// newestOn is [copyRead.newest] on any filter but ">", held against the leader's
// index.
func (c *copyRead) newestOn(ctx context.Context, subject string) (newest jsapi.Place, err error) {
	_, err = c.leader.Confirm(func() (bool, error) {
		newest, err = c.newestDelivered(ctx, subject)
		return newest.Seq > 0, err
	}, func() (bool, error) { return c.leader.Names(ctx, subject) })
	return newest, err
}

// newestDelivered is [copyRead.newest] on the word of one consumer.
func (c *copyRead) newestDelivered(ctx context.Context, subject string) (newest jsapi.Place, err error) {
	err = c.read(ctx, jetstream.ConsumerConfig{
		Description:   fmt.Sprintf("a read of the newest message on %s, headers only", subject),
		FilterSubject: subject,
		// THE NEWEST ON THE SUBJECT, as the leader's copy holds it when the
		// consumer is made — which counts it, or counts nothing there.
		DeliverPolicy: jetstream.DeliverLastPolicy,
		HeadersOnly:   true,
	}, 0, 0, func(d jsapi.Event) error {
		newest = placed(d)
		return nil
	})
	return newest, err
}

// since is where the oldest message stored at or after the instant at lies, or none,
// as [jsapi.Leader.ConfirmSince] takes it: read from headers on the leader's own copy.
func (c *copyRead) since(ctx context.Context, at time.Time) (jsapi.Place, error) {
	ctx, cancel := c.bounded(ctx, 0)
	defer cancel()
	return c.leader.ConfirmSince(at,
		func() (jsapi.Place, error) { return c.sinceDelivered(ctx, at) },
		func() (jsapi.Place, error) { return c.newest(ctx, ">") },
		func(seq uint64) (jsapi.Place, error) { return c.before(ctx, seq) })
}

// sinceDelivered is [copyRead.since] on the word of one consumer.
func (c *copyRead) sinceDelivered(ctx context.Context, at time.Time) (oldest jsapi.Place, err error) {
	err = c.read(ctx, jetstream.ConsumerConfig{
		Description:   fmt.Sprintf("a read of the oldest message in %s since an instant, headers only", c.stream),
		DeliverPolicy: jetstream.DeliverByStartTimePolicy,
		OptStartTime:  &at,
		HeadersOnly:   true,
	}, 0, 0, func(d jsapi.Event) error {
		oldest = placed(d)
		return nil
	})
	return oldest, err
}

// before is where the newest message before seq lies, or none
// ([jsapi.Leader.NewestBefore]).
func (c *copyRead) before(ctx context.Context, seq uint64) (jsapi.Place, error) {
	ctx, cancel := c.bounded(ctx, 0)
	defer cancel()
	return c.leader.NewestBefore(ctx, seq, func(from uint64) (jsapi.Place, error) {
		found, err := c.next(ctx, from)
		return found.place, err
	})
}

// atOrPast refuses a delivery before seq: a consumer begun at seq never
// delivers one, so it is a consumer that did not begin where it was asked.
func atOrPast(d jsapi.Event, seq uint64) error {
	if d.Meta.Sequence.Stream < seq {
		return fmt.Errorf("a consumer begun at %d delivered %d, before it", seq, d.Meta.Sequence.Stream)
	}
	return nil
}

// bounded is ctx for one copy read, its second question ([jsapi.Leader.Confirm])
// among it, of a message taking crossing to cross raw: the caller's own where it
// set a deadline, so a caller that goes stops the
// read; otherwise ended at the lookup ceiling ([jsprovision.LookupBudget]) plus
// that crossing, since a copy read is several requests and a delivery may wait
// on the link behind a whole message.
func (c *copyRead) bounded(ctx context.Context, crossing time.Duration) (context.Context, context.CancelFunc) {
	if _, set := ctx.Deadline(); set {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(ctx, c.q.provisioning().Lookup+crossing)
}

// errUnpulled is a consumer whose first pull never reached it, which the read
// makes again ([copyRead.first]).
var errUnpulled = errors.New("the consumer never got its first pull")

// read makes a consumer of the stream as cfg says — one replica, in memory,
// acknowledging nothing ([Queue.throwaway]) — on the server that leads the
// stream ([copyRead.onLeader]), and hands take its first delivery: what it
// was made to read. A consumer that counted nothing to deliver when it was
// made — nothing at or past where it begins, on the leader's copy, matching
// its filter — answers that without a pull, and take is never called.
//
// Its delivery is pulled no larger than maxBytes where that is not zero, and
// the whole read is bounded as [copyRead.bounded] says for a message taking
// crossing to cross. A consumer whose first pull a cluster dropped is made
// again ([jsapi.FirstPullRemakes]).
func (c *copyRead) read(ctx context.Context, cfg jetstream.ConsumerConfig, crossing time.Duration,
	maxBytes int, take func(jsapi.Event) error) error {

	ctx, cancel := c.bounded(ctx, crossing)
	defer cancel()
	for remade := 0; ; remade++ {
		cons, drop, err := c.onLeader(ctx, cfg)
		if err != nil {
			return err
		}
		got, err := c.first(ctx, cons, crossing, maxBytes, remade < jsapi.FirstPullRemakes)
		drop()
		switch {
		case errors.Is(err, errUnpulled):
			continue
		case err != nil:
			return err
		case got == nil:
			return nil
		}
		return take(*got)
	}
}

// first is the first message cons delivers, pulled once on an inbox of its own
// for as long as ctx allows, or nil where it has nothing to deliver — and
// [errUnpulled], where remake allows it, for a consumer whose first pull a
// cluster dropped. crossing is how long the message takes to cross raw, which
// the consumer's answer to a quiet pull may wait behind ([jsapi.Pulls.Quiet]).
func (c *copyRead) first(ctx context.Context, cons jetstream.Consumer, crossing time.Duration,
	maxBytes int, remake bool) (*jsapi.Event, error) {

	if cons.CachedInfo().NumPending == 0 {
		return nil, nil
	}
	p, err := c.q.pulls(c.stream, cons)
	if err != nil {
		return nil, err
	}
	defer p.Stop()
	// THE PULL WAITS FOR AS LONG AS THE READ DOES, which ctx always bounds
	// ([copyRead.bounded]).
	deadline, _ := ctx.Deadline()
	if err = c.ask(p, deadline, maxBytes); err != nil {
		return nil, err
	}
	got, err := within(ctx, p, copyQuiet)
	if errors.Is(err, errQuiet) {
		// ITS ANSWER BEHIND THE MESSAGE: what the consumer delivered
		// before the probe crosses the link ahead of the probe's answer.
		says, _, qerr := p.Quiet(ctx, crossing)
		switch {
		case errors.Is(qerr, jetstream.ErrConsumerNotFound):
			// GONE before it delivered anything — as good as one that
			// never had the pull.
			says = jsapi.Unpulled
		case qerr != nil:
			return nil, qerr
		}
		switch {
		case says == jsapi.Drained:
			// REMOVED since the consumer counted it: nothing there any
			// more.
			return nil, nil
		case says == jsapi.Unpulled && remake:
			return nil, errUnpulled
		case says == jsapi.Unpulled:
			// THE REMAKES ARE SPENT: asked once more, on the same inbox,
			// and waited for whole.
			if err = c.ask(p, deadline, maxBytes); err != nil {
				return nil, err
			}
		}
		got, err = pulled(ctx, p)
	}
	switch {
	case errors.Is(err, errExpired), errors.Is(err, context.DeadlineExceeded):
		return nil, c.undelivered(err)
	case err != nil:
		return nil, err
	}
	return &got, nil
}

// ask asks p for the one delivery a copy read takes, no larger than maxBytes
// where that is not zero, held by the broker until deadline — the read's own —
// and fails the read as [copyRead.undelivered] where the deadline has passed,
// since a pull asked to wait no time at all would stand nowhere.
func (c *copyRead) ask(p *jsapi.Pulls, deadline time.Time, maxBytes int) error {
	expires := time.Until(deadline)
	if expires <= 0 {
		return c.undelivered(context.DeadlineExceeded)
	}
	return p.Ask(1, maxBytes, expires, 0)
}

// undelivered is err, the read's deadline passing before its delivery
// arrived, as the read's failure.
func (c *copyRead) undelivered(err error) error {
	return fmt.Errorf("the consumer of %s delivered nothing that arrived before the read's "+
		"deadline: %w", c.stream, err)
}

// placementPause is how long a read waits before each consumer it makes past
// its first draw (as many as the stream keeps replicas, back to back) once all
// missed the stream's leader. One second, nats-server's raft heartbeat
// (raft.go's hbInterval): the broker prefers replicas its metadata leader
// counts as caught up (acknowledged since its election and heard from within
// three heartbeats, raft.go's IsFollowerCaughtUp), so a stream leader passed over is counted again within
// a heartbeat, and a consumer made sooner is placed by the same count.
const placementPause = time.Second

// onLeader makes a consumer of the stream as cfg says on the server that leads
// it: made again, the broker placing each afresh among the stream's replicas,
// until one is placed there — the first draw of them back to back, every one
// after a [copyRead.pause] past the last, for up to [placements] of them,
// past which the read fails rather than read a copy that is not the leader's,
// as an outage the caller may ask again after (queue.ErrUnavailable).
func (c *copyRead) onLeader(ctx context.Context, cfg jetstream.ConsumerConfig) (jetstream.Consumer, func(), error) {
	leader, replicas, err := c.leading(ctx)
	if err != nil {
		return nil, nil, err
	}
	// A READER'S THROWAWAY, as a listing's is: one replica, in memory.
	cfg.Replicas, cfg.MemoryStorage = 1, true
	tries := placements(replicas)
	for try := range tries {
		if try >= max(replicas, 1) {
			if err := paused(ctx, c.pause); err != nil {
				return nil, nil, err
			}
		}
		cons, drop, makeErr := c.q.throwaway(ctx, c.stream, cfg)
		if makeErr != nil {
			return nil, nil, makeErr
		}
		if hosted(cons.CachedInfo(), leader) {
			return cons, drop, nil
		}
		drop()
	}
	return nil, nil, fmt.Errorf("%w: the broker placed none of %d consumers on %s, the server "+
		"leading %s", queue.ErrUnavailable, tries, leader, c.stream)
}

// paused waits d, or until ctx ends.
func paused(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// hosted reports whether the consumer info describes is one the stream's
// leader runs: its own create answer names the server it runs on, and a
// consumer on a server that is not clustered names none — that server holds
// the stream's one copy, so it leads the stream.
func hosted(info *jetstream.ConsumerInfo, leader string) bool {
	return info != nil && (info.Cluster == nil || info.Cluster.Leader == leader)
}

// unplacedOdds is the most often a read in a healthy cluster may give up on
// placing its consumer on the stream's leader: once in a million reads.
const unplacedOdds = 1e-6

// placements is how many consumers a read makes before it gives up on one
// placed on the leader of a stream keeping replicas copies: enough that a
// broker picking uniformly among them (every live replica counts as caught up
// in a healthy cluster) misses the leader every time at most [unplacedOdds] of
// the time — 35 at three replicas, 62 at five, one at one. Past the first
// replicas each waits [placementPause], so a passed-over leader has 32
// heartbeats to be counted again at three replicas, 57 at five. Each costs a
// consumer made and deleted; a healthy read makes about replicas of them.
func placements(replicas int) int {
	if replicas <= 1 {
		return 1
	}
	miss := float64(replicas-1) / float64(replicas)
	return int(math.Ceil(math.Log(unplacedOdds) / math.Log(miss)))
}
