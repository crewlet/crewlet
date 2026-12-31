package jsapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nuid"

	"github.com/crewlet/crewlet/internal/jsprovision"
)

// A STREAM'S MESSAGES IN ONE PASS, FROM THE LEADER'S OWN COPY: the newest of every subject
// ([Leader.Newest]), or all from a sequence on ([Leader.Messages]).
//
// The broker puts an ordinary consumer on any member's copy, one that stopped being
// written among them. A DIRECT one ([server.ConsumerConfig.Direct]) only the stream's
// leader makes, from its own copy and by the check a message read passes
// (JetStreamIsStreamLeader). Nothing is proposed to the metadata group and nothing is
// stored, so none is removed either: the leader drops it once nobody has listened to it for
// [passLinger].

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

// Pass is one reading of the messages under its filters ([Leader.Newest], [Leader.Messages]).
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
	// Quiet is the longest that nothing may arrive, not even a heartbeat ([passBeat]), before the
	// consumer is taken for lost: across a link, the crossing of the largest message too. Where
	// the leader shows that nothing is crossing, it is taken for lost sooner ([word]).
	Quiet time.Duration

	// from has the pass deliver every message from that sequence on, and 0 the newest of every
	// subject. most ends it after that many, and the server sends no more; 0 is no limit.
	from uint64
	most int
}

// Delivery is one message a pass delivered.
type Delivery struct {
	Subject  string
	Sequence uint64
	Header   nats.Header
	Data     []byte
	Time     time.Time
	// Garbled is headers that do not decode ([ErrHeaders]): the client hands the message on
	// without a word of them.
	Garbled bool
}

// passBeat is how often a pass's consumer that stands still says so, and how far it is: what
// ends a pass whose last messages were removed before their turn, and one whose copy no
// message shows the end of (Pass.Mark). A caller waits for it, so it is THE SHORTEST THE
// SERVER TAKES (nats-server consumer.go, NewJSConsumerSmallHeartbeatError). One that is
// delivering beats too, now and then, and is not cut by it ([deliveries]).
const passBeat = 100 * time.Millisecond

// passLinger is how long the leader keeps a pass's consumer once nobody listens to it. A QUARTER
// OF A SECOND, where the server's own is five: one that is left before its end still counts as a
// reader that wants the rest, so a stream that keeps what somebody wants holds on to messages
// everybody else is done with. Nothing ends it sooner: in a cluster a request to delete it finds
// no such consumer (measured on v2.15.4). None is dropped before it began, since the server hears
// of its inbox before it is asked for the consumer, on one connection.
const passLinger = 250 * time.Millisecond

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
	inbox, next, stop, err := openInbox(l.nc())
	if err != nil {
		return l.lost(ctx, fmt.Errorf("listen for it: %w", err))
	}
	defer stop()
	pending, err := l.pass(ctx, inbox, policy, p)
	if err != nil {
		return err
	}
	resume := func(subject string) error { return l.nc().Publish(subject, nil) }
	heard := func(ctx context.Context) (*nats.Msg, error) { return word(ctx, p.Quiet, next, behind{l, p.Quiet}) }
	if err := deliveries(ctx, pending, p, heard, resume, visit); err != nil {
		return l.lost(ctx, err)
	}
	return nil
}

// word is the next word of a pass's consumer, waited for as long as quiet.
//
// SILENT FOR [PassIdle] ACROSS A LINK, a message of megabytes may be crossing, for minutes, or the
// consumer is gone, as one is that a link lost for longer than [passLinger]. So ask puts a small
// question to the leader: its answer comes after all that was sent before it, and a consumer that
// is there says so every [passBeat]. A second of silence more is a consumer that is gone.
func word(ctx context.Context, quiet time.Duration, next func(context.Context) (*nats.Msg, error),
	ask jsprovision.Question) (*nats.Msg, error) {

	ctx, cancel := context.WithTimeout(ctx, quiet)
	defer cancel()
	msg, err := waited(ctx, PassIdle, next)
	if err == nil || quiet <= PassIdle || ctx.Err() != nil {
		return msg, err
	}
	var asking sync.WaitGroup
	defer asking.Wait()
	ctx, heard := context.WithCancel(ctx)
	defer heard()
	asking.Go(func() {
		if ask.Ask(ctx) != nil {
			return
		}
		select {
		case <-ctx.Done():
		case <-time.After(jsprovision.ReadTerm):
			heard()
		}
	})
	return next(ctx)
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
		msg, err := next(ctx)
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
			Data: msg.Data, Time: meta.Timestamp, Garbled: garbled(msg)})
		reached = reached || meta.Sequence.Stream >= p.UpTo
		if meta.NumPending == 0 && reached || p.most > 0 && read == uint64(p.most) {
			return nil
		}
	}
	return nil
}

// garbled reports whether msg came with headers and the client could not decode them: it counts
// their bytes all the same.
func garbled(msg *nats.Msg) bool {
	return msg.Header == nil && msg.Size() > len(msg.Subject)+len(msg.Reply)+len(msg.Data)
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
		DeliverPolicy: policy, OptStartSeq: p.from, AckPolicy: server.AckNone, MaxDeliver: 1,
		HeadersOnly: p.HeadersOnly, FlowControl: true, Heartbeat: passBeat, InactiveThreshold: passLinger,
		MemoryStorage: true}
	if p.most > 0 {
		// THE SERVER STOPS AT THE LIMIT: it sends no more than it waits to hear of, and nobody
		// tells it of any. By its flow control alone it sends two megabytes before it waits.
		config.AckPolicy, config.MaxAckPending = server.AckExplicit, p.most
	}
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
		return l.nc().RequestWithContext(ctx, subject, req)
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
		l.api.DiscardNamed(l.nc(), l.stream, name)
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
