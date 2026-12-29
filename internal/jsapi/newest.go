package jsapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nuid"

	"github.com/crewlet/crewlet/internal/jsprovision"
)

// THE NEWEST MESSAGE OF EVERY SUBJECT, FROM THE LEADER'S OWN COPY.
//
// The broker puts an ordinary consumer on any member's copy, one that stopped being
// written among them. A DIRECT one ([server.ConsumerConfig.Direct]) only the stream's
// leader makes, from its own copy and by the check a message read passes
// (JetStreamIsStreamLeader). Nothing is proposed to the metadata group and nothing is
// stored, so none is removed either: the leader drops it once nobody has listened to it for
// five seconds.

// ErrPassLost is a pass that did not come to its end: its consumer refused, not answered
// for, silent, or a delivery short. Nothing of it is used, and another may be made.
var ErrPassLost = errors.New("jsapi: a pass of the leader's copy did not come to its end")

// ErrLedBefore is a pass lost ([ErrPassLost]) to a server that led before and does not know
// that it leads no more. IT ANSWERS WHATEVER THE LEADER IS ASKED, and shows itself in a pass by
// one of two signs: the copy read ends before [Pass.UpTo], or what arrives counts back, because
// both made the consumer and deliver to the one inbox ([deliveries]).
var ErrLedBefore = errors.New("a server that led before answers too")

// ErrOtherCopy is a server that made a pass's consumer an ordinary one, which any member's
// copy may serve. Another pass would be no better.
var ErrOtherCopy = errors.New("jsapi: the server does not read a pass from the stream leader's own copy")

// Pass is one reading of the newest message of every subject under its filters
// ([Leader.Newest]).
type Pass struct {
	Filters []string
	// HeadersOnly delivers each message's headers and none of its data.
	HeadersOnly bool
	// Term is how long the leader is given to make the consumer.
	Term time.Duration
	// UpTo is the stream's last sequence as its leader stated it before the pass ([Index]).
	// THE COPY READ ALWAYS SHOWS THAT IT REACHES IT ([ErrLedBefore]), by a delivery from there
	// or past it, or by a heartbeat: a server that led before may still answer as the leader,
	// from a copy that ends sooner, and nothing it says of its group tells.
	UpTo uint64
	// Mark is the subject of the stream's newest message ([Index.Newest]), or empty. It is read
	// beside the filters, so the copy shows its end by that message and not by a beat
	// ([passBeat]) later; visit is handed what the filters cover alone.
	Mark string
	// Quiet is how long nothing may arrive, not even a heartbeat ([passBeat]), before the
	// consumer is taken for lost: across a link, the crossing of the largest message too.
	Quiet time.Duration
}

// Delivery is one message a pass delivered.
type Delivery struct {
	Subject  string
	Sequence uint64
	Header   nats.Header
	Data     []byte
	Time     time.Time
}

// passBeat is how often a pass's consumer that stands still says so, and how far it is: what
// ends a pass whose last messages were removed before their turn, and one whose copy no
// message shows the end of (Pass.Mark). A caller waits for it, so it is THE SHORTEST THE
// SERVER TAKES (nats-server consumer.go, NewJSConsumerSmallHeartbeatError). One that is
// delivering beats too, now and then, and is not cut by it ([deliveries]).
const passBeat = 100 * time.Millisecond

// passStays is how long the leader keeps a pass's consumer once nobody listens to it. Its own
// five to six seconds are for a client that connects again and reads on; a pass whose reader is
// gone is over or lost. A listing of some of a bucket's keys makes two ([Leader.IndexAndNewest]),
// so kept that long, what a fleet lists would stand on the leader by the dozen. A second is
// longer than word of a new listener takes to a leader on another member.
const passStays = time.Second

// Newest hands visit the newest message of every subject under p's filters as the leader
// holds them, in stream order.
//
// A SUBJECT WRITTEN AGAIN BEFORE ITS TURN CAN BE LEFT OUT: its message is gone from where the
// pass would have met it, and the new one lies past the count the pass ends at. So a caller
// that needs them all asks for the names as well ([Leader.Subjects]).
//
// NOTHING IS MENDED UNDER WAY: a delivery missing, or silence for p.Quiet, is [ErrPassLost],
// and what visit was handed until then is nothing to go by.
func (l *Leader) Newest(ctx context.Context, p Pass, visit func(Delivery)) error {
	// Filters that overlap are refused, so a mark they cover is none of its own.
	if p.Mark == "" || slices.ContainsFunc(p.Filters, func(filter string) bool { return server.SubjectMatchesFilter(p.Mark, filter) }) {
		return l.over(ctx, server.DeliverLastPerSubject, p, visit)
	}
	p.Filters = append(slices.Clone(p.Filters), p.Mark)
	return l.over(ctx, server.DeliverLastPerSubject, p, func(d Delivery) {
		if d.Subject != p.Mark {
			visit(d)
		}
	})
}

// IndexAndNewest is [Leader.Index] with [Index.Newest]: asked beside it, so it costs no round
// trip of its own, and waited for past it no longer than the beat it spares ([Pass.Mark]).
func (l *Leader) IndexAndNewest(ctx context.Context, filter string, visit func(map[string]uint64) error) (Index, error) {
	beside, stop := context.WithCancel(ctx)
	defer stop()
	newest := make(chan string, 1)
	go func() { newest <- l.newestSubject(beside) }()
	index, err := l.Index(ctx, filter, visit)
	if err != nil {
		return Index{}, err
	}
	late := time.NewTimer(passBeat)
	defer late.Stop()
	select {
	case index.Newest = <-newest:
	case <-late.C:
	}
	return index, nil
}

// newestSubject is the subject of the stream's newest message, or empty where nothing says.
//
// READ AS A PASS IS, its headers alone: a read of the last message ([Leader.Last]) answers
// with its value too, megabytes for a listing of a few bytes, and across a link for longer
// than the pass behind it is waited for ([Pass.Quiet]).
func (l *Leader) newestSubject(ctx context.Context) (subject string) {
	_ = l.over(ctx, server.DeliverLast, Pass{HeadersOnly: true, Term: jsprovision.ReadTerm, Quiet: jsprovision.ReadTerm},
		func(d Delivery) { subject = d.Subject }) // Without it the pass is shown its copy's end by a beat.
	return subject
}

// over is a pass that begins as policy says ([Leader.Newest]).
func (l *Leader) over(ctx context.Context, policy server.DeliverPolicy, p Pass, visit func(Delivery)) error {
	inbox, next, stop, err := l.listen()
	if err != nil {
		return l.lost(ctx, fmt.Errorf("listen for it: %w", err))
	}
	defer stop()
	pending, err := l.pass(ctx, inbox, policy, p)
	if err != nil {
		return err
	}
	resume := func(subject string) error { return l.nc.Publish(subject, nil) }
	if err := deliveries(ctx, pending, p, next, resume, visit); err != nil {
		return l.lost(ctx, err)
	}
	return nil
}

// listen is an inbox, the next message that came there, and how to stop listening.
//
// NOBODY ELSE LISTENS ON IT, so it is none under the client's shared one
// (Conn.NewRespInbox): every message would cross the connection for that one too.
//
// AND NO ROOM IS MADE AHEAD, as Conn.SubscribeSync does for 64 Ki messages, half a MiB of
// heap a pass: what came and was not taken waits in the client's own list, which the
// server's flow control bounds.
func (l *Leader) listen() (inbox string, next func(context.Context) (*nats.Msg, error), stop func(), err error) {
	came, over, closed := make(chan *nats.Msg), make(chan struct{}), make(chan struct{})
	sub, err := l.nc.Subscribe(l.nc.NewInbox(), func(msg *nats.Msg) {
		select {
		case came <- msg:
		case <-over:
		}
	})
	if err != nil {
		return "", nil, nil, err
	}
	sub.SetClosedHandler(func(string) { close(closed) })
	next = func(ctx context.Context) (*nats.Msg, error) {
		if err := ctx.Err(); err != nil { // Before what has come: the caller left.
			return nil, err
		}
		select {
		case msg := <-came:
			return msg, nil
		case <-closed:
			return nil, nats.ErrConnectionClosed
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	stop = func() {
		close(over)
		_ = sub.Unsubscribe() // Fails only on a connection that is gone.
	}
	return sub.Subject, next, stop, nil
}

// deliveries hands visit the pending messages of p as next gives them, and answers
// what cut it short. resume tells the server to go on ([beat]).
//
// A BEAT SHORT OF p.UpTo IS NO END, until a second one from the same place: a consumer held
// back that goes on can beat before it delivers (nats-server consumer.go, loopAndGatherMsgs,
// in v2.15.4), and says then what one with nothing left says. One that has looked past its
// last message stands at the end of its copy, whatever its filters.
//
// A NUMBER THAT GOES BACK IS A SECOND SERVER'S ([ErrLedBefore]): each counts from one and in
// order, so the later one's first word, a delivery or a beat, names fewer than have arrived.
// One that goes forward is a delivery lost, and says nothing of who leads.
func deliveries(ctx context.Context, pending uint64, p Pass, next func(context.Context) (*nats.Msg, error),
	resume func(subject string) error, visit func(Delivery)) error {

	reached := p.UpTo == 0
	var short *uint64 // where the last beat short of p.UpTo stood, which every delivery moves
	for read := uint64(0); read < pending || !reached; {
		msg, err := waited(ctx, p.Quiet, next)
		if err != nil {
			return fmt.Errorf("after %d of %d messages: %w", read, pending, err)
		}
		if msg.Header.Get(statusHeader) != "" && len(msg.Data) == 0 {
			end, ended, beatErr := beat(msg, read, resume)
			switch {
			case beatErr != nil:
				return beatErr
			case !ended:
				continue
			case end >= p.UpTo:
				return nil
			case short != nil && *short == end:
				return fmt.Errorf("%w: the copy read ends at %d, before %d", ErrLedBefore, end, p.UpTo)
			}
			short = &end
			continue
		}
		meta, err := msg.Metadata()
		if err != nil {
			return err
		}
		if number := meta.Sequence.Consumer; number != read+1 {
			return miscounted(number <= read, "delivery %d arrived where %d was next", number, read+1)
		}
		read++
		visit(Delivery{Subject: msg.Subject, Sequence: meta.Sequence.Stream, Header: msg.Header,
			Data: msg.Data, Time: meta.Timestamp})
		reached = reached || meta.Sequence.Stream >= p.UpTo
		if meta.NumPending == 0 && reached {
			return nil
		}
	}
	return nil
}

// miscounted is a count that is not what arrived: back, a second server's ([ErrLedBefore]).
func miscounted(back bool, format string, counts ...any) error {
	err := fmt.Errorf(format, counts...)
	if back {
		return fmt.Errorf("%w: %w", ErrLedBefore, err)
	}
	return err
}

// lost is err as [ErrPassLost], or ctx's own end where that is what it was.
func (l *Leader) lost(ctx context.Context, err error) error {
	if ended := ctx.Err(); ended != nil {
		return fmt.Errorf("jsapi: read %s from its leader's copy: %w", l.stream, ended)
	}
	return fmt.Errorf("%w: %s: %w", ErrPassLost, l.stream, err)
}

// waited is one wait of at most bound.
func waited[T any](ctx context.Context, bound time.Duration, wait func(context.Context) (T, error)) (T, error) {
	ctx, cancel := context.WithTimeout(ctx, bound)
	defer cancel()
	return wait(ctx)
}

// pass has the leader make p's consumer, delivering to inbox, and answers how many messages
// it has to deliver. ASKED ONCE: a request nobody answers is a pass lost, and the next pass
// asks again.
//
// THE SERVER'S SOURCE KEEPS `direct` FOR ITSELF ("Don't add to general clients": a mirror
// reads its origin so), and no client library sets it. What is rested on is that the leader
// alone answers, from its own copy, and says `direct` in the config it hands back. An answer
// without it is refused ([ErrOtherCopy]), and TestAListingIsNeverAnsweredFromACopyThatStopped
// (coord/kv) goes red where a server says so and reads another copy.
func (l *Leader) pass(ctx context.Context, inbox string, policy server.DeliverPolicy, p Pass) (pending uint64, err error) {
	name := l.api.OwnConsumer("pass", nuid.Next())
	//metaterm:bound asked once within the pass's own term (Pass.Term)
	subject, err := l.api.Subject(fmt.Sprintf(server.JSApiConsumerCreateT, l.stream) + "." + name)
	if err != nil {
		return 0, err
	}
	config := server.ConsumerConfig{Name: name, Direct: true, DeliverSubject: inbox,
		DeliverPolicy: policy, AckPolicy: server.AckNone, MaxDeliver: 1,
		HeadersOnly: p.HeadersOnly, FlowControl: true, Heartbeat: passBeat, InactiveThreshold: passStays,
		MemoryStorage: true, Replicas: 1}
	if len(p.Filters) == 1 {
		config.FilterSubject = p.Filters[0]
	} else {
		config.FilterSubjects = p.Filters
	}
	req, err := json.Marshal(server.CreateConsumerRequest{Stream: l.stream, Config: config, Action: server.ActionCreate})
	if err != nil {
		return 0, fmt.Errorf("jsapi: encode a pass over %s: %w", l.stream, err)
	}
	reply, err := waited(ctx, p.Term, func(ctx context.Context) (*nats.Msg, error) {
		return l.nc.RequestWithContext(ctx, subject, req)
	})
	if err != nil {
		return 0, l.lost(ctx, fmt.Errorf("ask for its consumer: %w", err))
	}
	var made server.JSApiConsumerCreateResponse
	if err := json.Unmarshal(reply.Data, &made); err != nil {
		return 0, l.lost(ctx, fmt.Errorf("decode the answer for its consumer: %w", err))
	}
	switch {
	case made.Error != nil:
		return 0, l.lost(ctx, made.Error)
	case made.ConsumerInfo == nil || made.Config == nil || !made.Config.Direct:
		l.api.DiscardNamed(l.nc, l.stream, name)
		return 0, fmt.Errorf("%w: %s", ErrOtherCopy, l.stream)
	}
	return made.NumPending, nil
}

// beat reads a status the server sent in place of a message, after read of them, and answers
// what it waits for. ended is a consumer held back by nothing, which has looked as far as end.
func beat(msg *nats.Msg, read uint64, resume func(subject string) error) (end uint64, ended bool, err error) {
	if code := msg.Header.Get(statusHeader); code != StatusHeartbeat {
		return 0, false, fmt.Errorf("its consumer ended: %s %s", code, msg.Header.Get(descriptionHeader))
	}
	// FLOW CONTROL: the server holds back what follows until it hears that everything before
	// this was taken in. A heartbeat of a consumer still held back names the same subject.
	held := msg.Reply
	if held == "" {
		held = msg.Header.Get(server.JSConsumerStalled)
	}
	if held != "" {
		return 0, false, resume(held)
	}
	last, err := strconv.ParseUint(msg.Header.Get(server.JSLastConsumerSeq), 10, 64)
	if err != nil {
		return 0, false, fmt.Errorf("read its heartbeat: %w", err)
	}
	if last != read {
		return 0, false, miscounted(last < read, "its consumer delivered %d messages, and %d arrived", last, read)
	}
	if end, err = strconv.ParseUint(msg.Header.Get(server.JSLastStreamSeq), 10, 64); err != nil {
		return 0, false, fmt.Errorf("read its heartbeat: %w", err)
	}
	return end, true, nil
}
