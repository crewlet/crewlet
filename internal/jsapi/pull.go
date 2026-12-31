package jsapi

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/jsprovision"
)

// A CONSUMER'S PULLS, ASKED BY HAND ON ONE INBOX THE READER HOLDS.
//
// A reader of a consumer it made for one read (internal/queue/jetstream's copy
// reads and dead-letter listings, internal/objstore/natsobj's downloads and
// walks) asks the pulls itself (`CONSUMER.MSG.NEXT`), all on ONE INBOX it holds until done
// ([Pulls]), not through the client's fetch, which drops its inbox when the
// CLIENT decides the pull is over: a delivery the server made before then,
// still crossing a link, lands on an inbox nobody holds and a read counted it
// lost. Held for the whole read, the inbox takes a delivery however late, and
// the consumer's own count ([Pulls.Next]) tells a delivery that never arrived
// from one on its way. Statuses: [Event]; a quiet pull: [Pulls.Quiet].

// The headers the connection parses a status line into: a status arrives as
// `NATS/1.0 408 Request Timeout` with no payload, and the client library
// parses those two parts into these two headers under names it does not
// export.
const (
	statusHeader      = "Status"
	descriptionHeader = "Description"
)

// The status codes a pull's inbox receives.
const (
	// StatusHeartbeat is an idle heartbeat (`100`), sent while the
	// consumer holds a pull asked with one and has nothing to deliver.
	StatusHeartbeat    = "100"
	statusNoMsgs       = "404"
	statusTimeout      = "408"
	statusConflict     = "409"
	statusNoResponders = "503"
)

// PullStatus reads a delivery as a status: empty for a record, and for a
// status, whether it ends the request as a FAILURE.
//
// THE ORDINARY ENDINGS ARE NOT FAILURES: the wait running out (`408`), a
// no-wait request finding nothing (`404`), and the two `409`s that are the
// server's own bounds doing their job — the next record would pass the byte
// bound, or the batch filled with bytes to spare. Every other status is the
// request refused or cut off — the consumer deleted under it, its leader
// moving, too many requests already waiting, no JetStream answering — and
// the reader reports it rather than returning what looks like an empty log.
func PullStatus(msg *nats.Msg) (string, error) {
	if len(msg.Data) > 0 || len(msg.Header) == 0 {
		return "", nil
	}
	code := msg.Header.Get(statusHeader)
	if code == "" {
		return "", nil
	}
	description := msg.Header.Get(descriptionHeader)
	switch code {
	case StatusHeartbeat, statusNoMsgs, statusTimeout:
		return code, nil
	case statusConflict:
		if EndedPastBytes(msg) || batchCompleted(msg) {
			return code, nil
		}
	}
	return code, fmt.Errorf("%w: the server ended the pull with %s %s",
		ErrPullRefused, code, description)
}

// NothingWaited reports a status that ended a pull with nothing left to
// deliver it: the wait running out (`408`) or a no-wait request finding
// nothing (`404`).
func NothingWaited(status string) bool { return status == statusTimeout || status == statusNoMsgs }

// HeldNothing reports a status in which the consumer's leader says it had nothing due
// for the pull: its wait ran out ([RanOut]), or a no-wait one found none. NARROWER THAN
// [NothingWaited]: a `408` also refuses a pull that others stand ahead of ("Requests
// Pending"), which says nothing of the mail. A consumer at its bound of unacknowledged
// messages says it truthfully: what is due again goes out ahead of that bound
// (nats-server v2.15.4, consumer.go's getNextMsg).
func HeldNothing(msg *nats.Msg) bool { return RanOut(msg) || NoneWaited(msg) }

// NoneWaited reports the one status that is the leader's word that no mail was due: a
// no-wait pull found none. What may only be done where none waits rests on this, never
// on [RanOut].
func NoneWaited(msg *nats.Msg) bool {
	return msg.Header.Get(statusHeader) == statusNoMsgs && msg.Header.Get(descriptionHeader) == "No Messages"
}

// RanOut reports a status that ended a pull because its wait ran out. NO PROOF THAT
// NOTHING WAITED: the server loads a message before it looks at the wait, and says the
// same where the load outlasted it (nats-server v2.15.4, consumer.go's nextWaiting).
func RanOut(msg *nats.Msg) bool {
	return msg.Header.Get(statusHeader) == statusTimeout &&
		msg.Header.Get(descriptionHeader) == "Request Timeout"
}

// EndedPastBytes reports a status that ended a pull because the next record
// would pass the pull's byte bound — the `409` whose text says so, which the
// server sends in place of that record rather than deliver it (nats-server
// v2.15.4, consumer.go's nextWaiting: "Message Size Exceeds MaxBytes").
func EndedPastBytes(msg *nats.Msg) bool {
	return msg.Header.Get(statusHeader) == statusConflict &&
		strings.Contains(strings.ToLower(msg.Header.Get(descriptionHeader)), "exceeds maxbytes")
}

// batchCompleted reports a status that ended a pull because its count was
// delivered with bytes of its byte bound to spare — the `409` the server sends
// after the delivery that filled the count (nats-server v2.15.4, consumer.go's
// loopAndGatherMsgs: JsPullRequestRemainingBytesT, "Batch Completed").
func batchCompleted(msg *nats.Msg) bool {
	return msg.Header.Get(statusHeader) == statusConflict &&
		strings.Contains(strings.ToLower(msg.Header.Get(descriptionHeader)), "batch completed")
}

// ErrPullRefused is a pull the server ended as a failure rather than by
// running out of time or filling a bound.
var ErrPullRefused = errors.New("jsapi: pull refused")

// ErrPullUnserved is a pull nobody serving the consumer received (`503`): its
// leader not yet elected, its interest not yet across the route the pull
// took, or the consumer gone. A [Refused] event's refusal wraps it beside
// [ErrPullRefused], and it wraps [nats.ErrNoResponders], so a reader that
// reads that error as a request nobody answered still does.
var ErrPullUnserved = fmt.Errorf("jsapi: nobody serves the consumer's pulls: %w", nats.ErrNoResponders)

// ErrDeliveryLost is a delivery that is not the next in its consumer's own
// count: one before it never reached the reader, or the consumer was made anew
// and stands elsewhere. A reader that went on past it would take the delivery
// for the one it lost, and a message missing from a read reads to its reader as
// one that is not there.
var ErrDeliveryLost = errors.New("jsapi: a delivery is not the next the consumer counted")

// EventKind is what one word on a pull's inbox is ([Event]).
type EventKind string

// The words a pull's inbox carries.
const (
	// Delivered is a message the consumer delivered.
	Delivered EventKind = "delivered"
	// Heartbeat is an idle heartbeat (`100`): the consumer holds the pull,
	// asked with a heartbeat, and has nothing to deliver to it now.
	Heartbeat EventKind = "heartbeat"
	// Expired is the pull's expiry (`408`), or the end of a pull asked to
	// end at its consumer's ([Pulls.AskToEnd]) once it has delivered what
	// the consumer holds (`404`).
	Expired EventKind = "expired"
	// PastMaxBytes is the pull ended in place of a message larger than what
	// is left of its byte bound (`409 Message Size Exceeds MaxBytes`).
	PastMaxBytes EventKind = "past max bytes"
	// BatchCompleted is the pull's count delivered with bytes of its byte
	// bound to spare (`409 Batch Completed`), sent after the delivery that
	// filled it.
	BatchCompleted EventKind = "batch completed"
	// Refused is any other status: the consumer deleted under the pull, its
	// leader moving, too many pulls waiting, nobody answering (`503`).
	Refused EventKind = "refused"
)

// Valid reports whether k is one of the kinds a pull's inbox carries.
func (k EventKind) Valid() bool {
	switch k {
	case Delivered, Heartbeat, Expired, PastMaxBytes, BatchCompleted, Refused:
		return true
	}
	return false
}

// Event is one word on a pull's inbox: a delivery, or a status about the pull.
type Event struct {
	Kind EventKind
	// Msg and Meta are the delivery and where it stands, for [Delivered].
	Msg  *nats.Msg
	Meta *nats.MsgMetadata
	// Code and Description are the status line's, for every other kind.
	Code        string
	Description string
	// Ended says the event ends the pull the reader asked last ([Pulls.Ask]):
	// every status but a heartbeat, and a delivery only where the server
	// sends nothing after it — one that used the pull's byte bound exactly,
	// or the last of the count of a pull asked with no byte bound. A pull
	// whose count runs out with bytes of its bound to spare ends at the
	// [BatchCompleted] that always follows its last delivery, never at the
	// delivery: read as the end there, that status would arrive after the
	// next pull was asked and end it in the reader's books.
	Ended bool

	refusal error
}

// Refusal is the pull's refusal, wrapping [ErrPullRefused], for [Refused];
// nil for every other kind.
func (e Event) Refusal() error { return e.refusal }

// openPull is the pull the reader asked last, as the server counts what it
// still owes it.
type openPull struct {
	// count is how many deliveries the pull may still bring.
	count int
	// bytesLeft is what is left of its byte bound, and bounded whether it
	// carried one.
	bytesLeft int
	bounded   bool
}

// Pulls is one reader's pulls of one consumer, every one of them asked on ONE
// INBOX the reader holds until it is done ([Pulls.Stop]) — see this file's
// head — the consumer's own count of the last delivery the reader took, and
// the pull it asked last.
//
// ITS OWN RATHER THAN THE CLIENT'S FETCH, which drops its inbox when the
// client decides the pull is over; and rather than internal/queue/jetstream's
// standing pull of a domain consumer, which keeps a buffer, hands records back
// and keeps requests standing for an applier that reads a consumer for its
// whole life: these pulls are one reader's, for a consumer it reads and is done
// with. One reader at a time: nothing here is safe for two goroutines at once.
type Pulls struct {
	nc   *nats.Conn
	cons jetstream.Consumer
	// timing is what the consumer's info is asked at ([Pulls.Quiet]).
	timing jsprovision.Timing
	// subject is the subject the consumer's pulls are asked on, in the API
	// the connection speaks.
	subject string
	// stream and consumer are what a pull nobody serves names ([Unserved]).
	stream, consumer string
	sub              *nats.Subscription
	// arrived is the consumer's count of the last delivery the reader
	// took.
	arrived uint64
	open    openPull
}

// NewPulls opens a reader's pulls of cons, a consumer of stream, on an inbox
// of their own on nc, addressed in api; the consumer's info is asked at timing
// ([Pulls.Quiet]).
func NewPulls(nc *nats.Conn, api API, stream string, cons jetstream.Consumer,
	timing jsprovision.Timing) (*Pulls, error) {

	if nc == nil {
		return nil, errors.New("jsapi: a NATS connection is required for a consumer's pulls")
	}
	//metaterm:bound a pull, which the server holds for its own expiry (Pulls.Ask refuses none)
	next, err := api.Subject(fmt.Sprintf(server.JSApiRequestNextT, stream, cons.CachedInfo().Name))
	if err != nil {
		return nil, fmt.Errorf("address the pulls of %s: %w", stream, err)
	}
	sub, err := nc.SubscribeSync(nc.NewInbox())
	if err != nil {
		return nil, fmt.Errorf("subscribe the pulls of %s: %w", stream, err)
	}
	return &Pulls{nc: nc, cons: cons, timing: timing, subject: next, stream: stream,
		consumer: cons.CachedInfo().Name, sub: sub}, nil
}

// Stop ends the reader's pulls: a delivery that arrives after it is dropped,
// as the consumer it was delivered for is about to be.
func (p *Pulls) Stop() { _ = p.sub.Unsubscribe() }

// Ask asks the consumer for up to n deliveries on the reader's inbox — none
// larger than maxBytes in all as the server counts them, where maxBytes is not
// zero — held by the server for no longer than expires, and sent an idle
// heartbeat every heartbeat while it holds the pull with nothing to deliver,
// where heartbeat is not zero. The pull is the reader's open one from here
// ([Event.Ended]); asked while another is open, the books follow this one, and
// a status the other still ends with reads as this one's end — so a reader
// that needs every end exact asks again only once the last has ended.
//
// A pull with no expiry would stand on the server for good, and one whose
// heartbeat is more than half its expiry the server refuses (nats-server
// v2.15.4, consumer.go's nextReqFromMsg), so both are refused here, by name.
func (p *Pulls) Ask(n, maxBytes int, expires, heartbeat time.Duration) error {
	return p.ask(n, maxBytes, expires, heartbeat, false)
}

// AskToEnd is [Pulls.Ask] for a pull the server ends at the consumer's end
// once it has delivered something there (no_wait, ended with `404`, or with
// `408` after a delivery its replicas had yet to agree on; both an [Expired]),
// rather than holding it for its expiry: a walk that reads what its consumer
// holds is answered as it gets there, and frees what it took to ask. A pull
// asked of a consumer holding nothing still waits for its expiry (nats-server
// v2.15.4, consumer.go's processWaiting).
func (p *Pulls) AskToEnd(n, maxBytes int, expires, heartbeat time.Duration) error {
	return p.ask(n, maxBytes, expires, heartbeat, true)
}

// ask sends a pull as [Pulls.Ask] does, ended at the consumer's end where
// toEnd says so ([Pulls.AskToEnd]).
func (p *Pulls) ask(n, maxBytes int, expires, heartbeat time.Duration, toEnd bool) error {
	switch {
	case n < 1:
		return fmt.Errorf("jsapi: a pull asks for at least one delivery, not %d", n)
	case maxBytes < 0:
		return fmt.Errorf("jsapi: a pull's byte bound is %d; zero is none", maxBytes)
	case expires <= 0:
		return fmt.Errorf("jsapi: a pull's expiry is %v; one with none would stand for good", expires)
	case heartbeat < 0 || 2*heartbeat > expires:
		return fmt.Errorf("jsapi: a pull's heartbeat of %v is not between none and half its "+
			"expiry of %v", heartbeat, expires)
	}
	body, err := json.Marshal(server.JSApiConsumerGetNextRequest{
		Batch: n, MaxBytes: maxBytes, Expires: expires, Heartbeat: heartbeat, NoWait: toEnd})
	if err != nil {
		return fmt.Errorf("encode a pull: %w", err)
	}
	if err := p.nc.PublishRequest(p.subject, p.sub.Subject, body); err != nil {
		return fmt.Errorf("send a pull: %w", err)
	}
	p.open = openPull{count: n, bytesLeft: maxBytes, bounded: maxBytes > 0}
	return nil
}

// Next is the next word on the reader's inbox before ctx ends ([Event]).
//
// THE CONSUMER'S OWN COUNT GUARDS EVERY DELIVERY: one it counted that never
// arrived fails the read at the delivery after it ([ErrDeliveryLost]).
func (p *Pulls) Next(ctx context.Context) (Event, error) {
	return p.word(p.sub.NextMsgWithContext(ctx))
}

// Ready is the next word already on the reader's inbox, as [Pulls.Next] reads
// it, without waiting for one: false where the inbox holds none.
//
// FOR A READER WHOSE OWN REQUESTS HELD IT FROM ITS INBOX — a publish, a probe
// of the consumer — and whose clock has run out meanwhile: what arrived while
// it was not reading is heard before the reader calls the consumer silent.
// [Pulls.Next] cannot answer that, since it fails at once on a context already
// over, whatever the inbox holds (nats.go's nextMsgWithContext).
func (p *Pulls) Ready() (Event, bool, error) {
	// A TIMEOUT OF NONE: the client takes a message already queued on the
	// subscription first, and otherwise answers its timeout at once
	// (nats.go's Subscription.NextMsg).
	msg, err := p.sub.NextMsg(0)
	if errors.Is(err, nats.ErrTimeout) {
		return Event{}, false, nil
	}
	ev, err := p.word(msg, err)
	return ev, err == nil, err
}

// word is what the inbox handed over, msg or err, as an [Event].
//
// A `503` ARRIVES AS AN ERROR: the client takes a status-only `503` off a
// subscription as [nats.ErrNoResponders] and drops the message
// (nats.go's processNextMsgDelivered), so [PullStatus] never sees it. It is
// still the server ending the pull, the [Refused] end this file names for it,
// and a reader handed it as its own failure refuses work a fresh consumer
// would do (crewlet/crewlet#2037).
func (p *Pulls) word(msg *nats.Msg, err error) (Event, error) {
	switch {
	case errors.Is(err, nats.ErrNoResponders):
		p.open = openPull{}
		return Unserved(p.stream, p.consumer, p.nc.ConnectedServerName()), nil
	case err != nil:
		return Event{}, err
	}
	return p.read(msg)
}

// Unserved is the [Refused] end of a pull of stream's consumer that nobody
// serving it answered (`503`), asked through the broker server names. The
// client drops the status line ([Pulls.word]), so its Description is this
// reader's: the stream, the consumer and the server, which a reader that
// gives up on them reports.
func Unserved(stream, consumer, server string) Event {
	said := fmt.Sprintf("nobody serves stream %s's consumer %s, asked through server %s",
		stream, consumer, cmp.Or(server, "none, the connection being down"))
	return Event{Kind: Refused, Code: statusNoResponders, Description: said, Ended: true,
		refusal: fmt.Errorf("%w: %w: %s", ErrPullRefused, ErrPullUnserved, said)}
}

// read is msg, the next word on the reader's inbox, as an [Event], counted
// against the open pull.
func (p *Pulls) read(msg *nats.Msg) (Event, error) {
	code, failure := PullStatus(msg)
	if code == "" {
		return p.delivered(msg)
	}
	ev := Event{Code: code, Description: msg.Header.Get(descriptionHeader), Ended: true}
	switch {
	case failure != nil:
		ev.Kind, ev.refusal = Refused, failure
	case code == StatusHeartbeat:
		ev.Kind, ev.Ended = Heartbeat, false
	case NothingWaited(code):
		ev.Kind = Expired
	case EndedPastBytes(msg):
		ev.Kind = PastMaxBytes
	case batchCompleted(msg):
		ev.Kind = BatchCompleted
	default:
		// A STATUS [PullStatus] PASSED AND NOTHING HERE NAMES is no
		// ordinary end this reader knows the meaning of, so it is read as
		// the refusal every other unnamed status is, never as one of the
		// ends above.
		ev.Kind, ev.refusal = Refused, fmt.Errorf("%w: the server ended the pull with %s %s, "+
			"a status this build does not name", ErrPullRefused, code, ev.Description)
	}
	if ev.Ended {
		p.open = openPull{}
	}
	return ev, nil
}

// delivered is msg, a delivery, as an [Event]: refused where the consumer
// counted a delivery before it that never arrived, and ended where the server
// sends nothing more for the open pull after it.
func (p *Pulls) delivered(msg *nats.Msg) (Event, error) {
	meta, err := msg.Metadata()
	if err != nil {
		return Event{}, fmt.Errorf("a message was delivered with no position this build "+
			"can read: %w", err)
	}
	if meta.Sequence.Consumer != p.arrived+1 {
		return Event{}, fmt.Errorf("%w: the consumer counted delivery %d after %d",
			ErrDeliveryLost, meta.Sequence.Consumer, p.arrived)
	}
	p.arrived = meta.Sequence.Consumer
	ev := Event{Kind: Delivered, Msg: msg, Meta: meta}
	if p.open.count == 0 {
		// NO PULL OPEN in the reader's books: one asked before the last
		// ended, whose delivery is counted against none.
		return ev, nil
	}
	p.open.count--
	if p.open.bounded {
		// COUNTED AS THE SERVER COUNTS IT: the subject, the reply, the
		// header block and the payload (nats.go's Msg.Size, the server's
		// sz in consumer.go's loopAndGatherMsgs). A delivery that leaves
		// nothing of the bound is the server's last for the pull, and it
		// sends no status after it (consumer.go: at zero it sets the
		// request's count to one, and sends a Batch Completed only for
		// bytes to spare).
		p.open.bytesLeft -= msg.Size()
		ev.Ended = p.open.bytesLeft == 0
	} else {
		// WITH NO BYTE BOUND the count's last delivery is the end, and
		// nothing follows it.
		ev.Ended = p.open.count == 0
	}
	if ev.Ended {
		p.open = openPull{}
	}
	return ev, nil
}

// QuietSays is what a consumer's own info says of a reader that heard nothing
// from it for a while ([Pulls.Quiet]).
type QuietSays string

const (
	// StillCrossing says the consumer delivered what the reader has not
	// had yet, or holds the reader's pull with something to deliver — what
	// the reader waits for is on its way.
	StillCrossing QuietSays = "still crossing"
	// Unpulled says the consumer holds messages, holds no pull, and
	// delivered nothing the reader has not had — the reader's pull never
	// reached it.
	Unpulled QuietSays = "unpulled"
	// Drained says the consumer holds nothing more, and the reader has had
	// all it delivered.
	Drained QuietSays = "drained"
)

// Valid reports whether s is one of the answers [Pulls.Quiet] gives.
func (s QuietSays) Valid() bool {
	switch s {
	case StillCrossing, Unpulled, Drained:
		return true
	}
	return false
}

// Quiet asks the consumer what it says of a reader that heard nothing for a
// while, asked again while nobody answers ([jsprovision.ReadWith]): only the
// consumer's leader answers, and a member believing in a leader its group lost
// drops the request. A consumer holding no pull that delivered nothing never
// got it (a cluster drops a new consumer's FIRST pull routinely) and is made
// again ([FirstPullRemakes]); one holding the pull, or owing a delivery, is
// waited on, on the same inbox.
//
// arrival is how long the answer may take behind what the consumer delivered
// ahead of it, beyond the lookup ceiling ([jsprovision.Timing.Trailing]):
// it crosses the same link and a message arrives whole only once its last byte
// is in, so a smaller allowance failed a read whose message was on its way.
func (p *Pulls) Quiet(ctx context.Context, arrival time.Duration) (QuietSays, *jetstream.ConsumerInfo, error) {
	info, err := jsprovision.ReadWith(ctx, p.timing.Trailing(arrival),
		func(ctx context.Context) (*jetstream.ConsumerInfo, error) { return p.cons.Info(ctx) }, nil)
	switch {
	case err != nil:
		return "", nil, err
	case info.Delivered.Consumer > p.arrived:
		return StillCrossing, info, nil
	case info.Delivered.Consumer < p.arrived:
		return "", nil, fmt.Errorf("the consumer counts %d deliveries, and its reader took %d",
			info.Delivered.Consumer, p.arrived)
	case info.NumPending == 0:
		return Drained, info, nil
	case info.NumWaiting > 0:
		return StillCrossing, info, nil
	}
	return Unpulled, info, nil
}

// Owed is how many deliveries the consumer info describes still owes its
// reader: what it holds, and what it delivered that has not arrived.
func (p *Pulls) Owed(info *jetstream.ConsumerInfo) uint64 {
	return info.NumPending + (info.Delivered.Consumer - p.arrived)
}

// FirstPullRemakes is how many times a reader makes its consumer again after
// one never got its first pull ([Unpulled]), before it waits for that
// consumer's delivery like any other. Every reader of one holds it
// (internal/queue/jetstream, internal/objstore/natsobj), since the drop is the cluster's whoever reads.
//
// THREE: a cluster dropped a first pull one read in twenty-five at the worst
// measured, and a remade consumer's pull as often, so after two remakes one
// read in fifteen thousand would still wait, after three one in four hundred
// thousand. A consumer still without its pull after three is behind a link slow
// enough to hold the pull back, where a fourth only adds a create.
const FirstPullRemakes = 3
