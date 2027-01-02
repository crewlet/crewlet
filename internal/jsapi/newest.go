package jsapi

import (
	"cmp"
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
// ([Leader.Newest]), or all of them ([Leader.Messages]).
//
// The broker puts an ordinary consumer on any member's copy, one that stopped being written among
// them. A DIRECT one ([server.ConsumerConfig.Direct]) only the stream's leader makes, over its own
// and by the check a message read passes (JetStreamIsStreamLeader). It proposes and stores nothing,
// so nobody removes it: the leader drops it once unheard for [passStays].
//
// NEVER OVER A STREAM THAT DROPS WHAT WAS READ, a work queue (every mailbox stream) or one by interest:
// [Leader.Messages] and [Leader.Next] refuse it, [Leader.Newest] is for a bucket or a state log and doesn't
// ask. The leader alone counts the pass as a reader (v2.15.4). Without acks it deletes what no other reader
// is to have. With them, what others ack meanwhile goes from its copy alone, or stays (a queue of one copy).

// ErrPassLost is a pass that did not come to its end: its consumer refused, not answered
// for, silent, or a delivery short. Nothing of it is used, and another may be made.
var ErrPassLost = errors.New("jsapi: a pass of the leader's copy did not come to its end")

// errNoWord is a pass lost ([ErrPassLost]) in whose whole [Pass.Quiet] not even a small word of the
// leader arrived ([word]): what the leader sends may not get here at all, and another pass could wait as
// long.
var errNoWord = errors.New("no word of the leader arrived either")

// ErrLedBefore is a pass lost ([ErrPassLost]) to a server that led before and does not know
// that it leads no more. IT ANSWERS WHATEVER THE LEADER IS ASKED, and shows itself in a pass by
// one of two signs: the copy read ends before [Pass.UpTo], or what arrives counts back, because
// both made the consumer and deliver to the one inbox ([deliveries]).
var ErrLedBefore = errors.New("a server that led before answers too")

// ErrOtherCopy is a server that made a pass's consumer an ordinary one, which any member's copy may
// serve, or a stream not kept by age or limits, over which none is asked for ([Leader.Messages]). Another pass
// would be no better.
var ErrOtherCopy = errors.New("jsapi: no pass is to be had over the stream leader's own copy")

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
	// from a copy that ends sooner, and nothing it says of its group tells. Zero is no such word:
	// the pass is over once it delivered what it counted, or its consumer stands still short of it.
	UpTo uint64
	// Mark is the subject of the stream's newest message ([Index.Newest]), or empty. It is read
	// beside the filters, so the copy shows its end by that message and not by a beat
	// ([passBeat]) later; visit is handed what the filters cover alone.
	Mark string
	// Quiet is the longest that nothing may arrive, not even a heartbeat ([passBeat]), before the
	// consumer is taken for lost: [PassIdle], and the crossing of the largest message that may be on
	// its way on top ([PassQuiet]). Where the leader shows that nothing is, it is taken for lost after
	// [PassIdle] ([word]).
	Quiet time.Duration

	// first, where it is set, ends the pass with the first message from that sequence on, and the
	// server sends no other ([Leader.none]).
	first uint64
	// beat is how often its consumer says that it is there, and [passBeat] where it is zero.
	beat time.Duration
}

// Delivery is one message a pass delivered.
type Delivery struct {
	Subject  string
	Sequence uint64
	Header   nats.Header
	Data     []byte
	Time     time.Time
	// Pending is how many newer messages its consumer had to deliver then.
	Pending uint64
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

// passStays is how long the leader keeps a pass's consumer once nobody listens to it. Its own
// five to six seconds are for a client that connects again and reads on; a pass whose reader is
// gone is over or lost. A listing of some of a bucket's keys makes two ([Leader.IndexAndNewest]),
// so kept that long, what a fleet lists would stand on the leader by the dozen.
//
// NO SHORTER THAN A SECOND: through a member that doesn't lead, word of the listener goes by
// another connection than the request for the consumer, and behind whatever that member is sending
// the leader. Behind an upload of 2 MiB at a time over 50 Mbit/s a quarter of a second lost each
// listing a pass, and a second none at 25 Mbit/s.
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
	says := func(ctx context.Context) error { return l.spoken(ctx, p.Term) }
	heard := func(ctx context.Context) (*nats.Msg, error) { return word(ctx, p.Quiet, next, says) }
	if err := deliveries(ctx, pending, p, heard, resume, visit); err != nil {
		return l.lost(ctx, err)
	}
	return nil
}

// word is the next word of a pass's consumer, waited for as long as quiet.
//
// PAST [PassIdle] A MESSAGE OF MEGABYTES MAY BE CROSSING, a link or a slow route between two members,
// or the consumer is gone, as one is that a link lost for longer than [passStays]. So shortly
// before, ask has the leader say another word, which comes behind all that it sent until then. A
// consumer that is there says something every [passBeat]: one still silent a [jsprovision.ReadTerm]
// after that word is gone. Where the word doesn't come either, it is [errNoWord]. A leader that took
// over says nothing of what the one before it sent: that costs another pass.
func word(ctx context.Context, quiet time.Duration, next func(context.Context) (*nats.Msg, error),
	ask func(context.Context) error) (*nats.Msg, error) {

	if quiet <= PassIdle {
		return waited(ctx, quiet, next)
	}
	bounded, cancel := context.WithTimeout(ctx, quiet)
	defer cancel()
	msg, err := waited(bounded, PassIdle-jsprovision.ReadTerm, next)
	if err == nil || bounded.Err() != nil {
		return msg, err
	}
	msg, err = unlessSpoken(bounded, next, ask)
	if err != nil && !errors.Is(err, errSilent) && ctx.Err() == nil && bounded.Err() != nil {
		return nil, fmt.Errorf("nothing arrived for %v: %w: %w", quiet, errNoWord, err)
	}
	return msg, err
}

// errSilent is a consumer of which nothing arrived although nothing is on its way ([unlessSpoken]).
var errSilent = fmt.Errorf("nothing arrived in the %v after the leader's word that nothing is on its way", jsprovision.ReadTerm)

// unlessSpoken is the next word of a consumer, waited for until a [jsprovision.ReadTerm] after ask had
// the leader say one that comes behind all it sent before: [errSilent] then.
func unlessSpoken(ctx context.Context, next func(context.Context) (*nats.Msg, error),
	ask func(context.Context) error) (*nats.Msg, error) {

	var asking sync.WaitGroup
	defer asking.Wait()
	waiting, heard := context.WithCancel(ctx)
	defer heard()
	asking.Go(func() {
		if ask(waiting) != nil {
			return
		}
		select {
		case <-waiting.Done():
		case <-time.After(jsprovision.ReadTerm):
			heard()
		}
	})
	msg, err := next(waiting)
	if err == nil || ctx.Err() != nil || waiting.Err() == nil {
		return msg, err
	}
	return nil, errSilent // Nobody called it off, so the end of waiting is not said as one.
}

// spoken returns once a word of the leader has arrived behind all that it had sent, or with why
// ctx ended.
//
// BY ANOTHER CONSUMER'S FIRST WORD, never by an answer of the API: that comes over the system
// account's connection between two members, and overtakes a message on the account's own
// (nats-server route.go). One word may be lost, which says nothing of the pass, so another is asked
// for after [PassIdle], and then at doubling waits: one given up sooner than what is ahead of it has
// crossed says nothing either. ONE AT A TIME: the leader drops the one given up ([passStays]). term is
// the pass's own ([Pass.Term]): what makes that consumer in time makes this one. A leader that is away
// makes none, and the waits begin anew: they grow by what is on its way, never by how long it was gone.
func (l *Leader) spoken(ctx context.Context, term time.Duration) error {
	return patiently(ctx, func(ctx context.Context) (*nats.Msg, error) { return l.firstWord(ctx, term) })
}

// patiently returns once first has a word, given longer after each that was waited for in vain
// ([Leader.spoken]), or with why ctx ended. A server that makes no such consumer ([ErrOtherCopy]) has
// answered, which is all the word there is of it.
func patiently(ctx context.Context, first func(context.Context) (*nats.Msg, error)) error {
	for patience := PassIdle; ; {
		began := time.Now()
		_, err := waited(ctx, patience, first)
		switch {
		case err == nil, errors.Is(err, ErrOtherCopy):
			return nil
		case time.Since(began) >= patience:
			patience *= 2
		default:
			patience = PassIdle
		}
		if err := pause(ctx); err != nil {
			return err
		}
	}
}

// wordBeat is the beat of a consumer that is asked for its first word alone ([Leader.firstWord]): that is a
// message where the stream has any, so the beat is waited for on an empty one only, and half of the least patience
// is soon enough. At [passBeat] the words that a node's thirty watches wait for behind a large message on a slow
// link were more than the slowest link carries.
const wordBeat = PassIdle / 2

// firstWord is the first word of a pass over the headers of the stream's newest message: its body may
// be megabytes, on the link that is waited for.
func (l *Leader) firstWord(ctx context.Context, term time.Duration) (*nats.Msg, error) {
	inbox, next, stop, err := openInbox(l.nc())
	if err != nil {
		return nil, err
	}
	defer stop()
	if _, err := l.pass(ctx, inbox, server.DeliverLast, Pass{HeadersOnly: true, Term: term, beat: wordBeat}); err != nil {
		return nil, err
	}
	return next(ctx)
}

// deliveries hands visit the pending messages of p as next gives them, and answers
// what cut it short. resume tells the server to go on ([beat]).
//
// A BEAT SHORT OF p.UpTo, or any where that is zero, IS NO END until a second one from the same
// place: a consumer held back that goes on can beat before it delivers (nats-server consumer.go,
// loopAndGatherMsgs, in v2.15.4), and says then what one with nothing left says. ONCE, NEVER TWICE:
// an answer to its flow control leaves it less to hear of than it may send, so it delivers next.
// One that has looked past its last message stands at the end of its copy, whatever its filters.
//
// A NUMBER THAT GOES BACK IS A SECOND SERVER'S ([ErrLedBefore]): each counts from one and in
// order, so the later one's first word, a delivery or a beat, names fewer than have arrived.
// One that goes forward is a delivery lost, and says nothing of who leads.
func deliveries(ctx context.Context, pending uint64, p Pass, next func(context.Context) (*nats.Msg, error),
	resume func(subject string) error, visit func(Delivery)) error {

	reached := p.UpTo == 0
	var short *uint64 // where the last beat that was no end stood, which every delivery moves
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
			case p.UpTo > 0 && end >= p.UpTo:
				return nil
			case p.UpTo == 0 && short != nil && *short == end:
				return nil // The rest was removed before its turn, or its server can't read it: nothing tells which.
			case short != nil && *short == end:
				return fmt.Errorf("%w: the copy read ends at %d, before %d", ErrLedBefore, end, p.UpTo)
			}
			short = &end
			continue
		}
		d, number, err := delivered(msg)
		if err != nil {
			return err
		}
		if number != read+1 {
			return miscounted(number <= read, "delivery %d arrived where %d was next", number, read+1)
		}
		read++
		visit(d)
		reached = reached || d.Sequence >= p.UpTo
		if d.Pending == 0 && reached || p.first > 0 {
			return nil
		}
	}
	return nil
}

// delivered is msg as a consumer delivered it, and the number it gave it: one more than the last's.
func delivered(msg *nats.Msg) (d Delivery, number uint64, err error) {
	meta, err := msg.Metadata()
	if err != nil {
		return Delivery{}, 0, err
	}
	return Delivery{Subject: msg.Subject, Sequence: meta.Sequence.Stream, Header: msg.Header, Data: msg.Data,
		Time: meta.Timestamp, Pending: meta.NumPending, Garbled: garbled(msg)}, meta.Sequence.Consumer, nil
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
	config := server.ConsumerConfig{Name: name, Direct: true, DeliverSubject: inbox,
		DeliverPolicy: policy, AckPolicy: server.AckNone, MaxDeliver: 1,
		HeadersOnly: p.HeadersOnly, FlowControl: true, Heartbeat: cmp.Or(p.beat, passBeat), InactiveThreshold: passStays,
		MemoryStorage: true, Replicas: 1}
	if p.first > 0 {
		// THE SERVER STOPS AFTER ONE: it sends no more than it waits to hear of, and nobody tells it
		// of any. By its flow control alone it sends two megabytes before it waits.
		config.OptStartSeq, config.AckPolicy, config.MaxAckPending = p.first, server.AckExplicit, 1
	}
	made, err := waited(ctx, p.Term, func(ctx context.Context) (*server.ConsumerInfo, error) {
		return l.api.makeConsumer(ctx, l.nc(), l.stream, config, p.Filters)
	})
	switch {
	case err != nil:
		return 0, l.lost(ctx, err)
	case made == nil || made.Config == nil || !made.Config.Direct:
		l.api.DiscardNamed(l.nc(), l.stream, name)
		return 0, fmt.Errorf("%w: %s", ErrOtherCopy, l.stream)
	}
	return made.NumPending, nil
}

// makeConsumer asks once for a new consumer of stream over filters, all its subjects where there are none.
func (a API) makeConsumer(ctx context.Context, nc *nats.Conn, stream string, config server.ConsumerConfig,
	filters []string) (*server.ConsumerInfo, error) {

	//metaterm:bound asked once within its caller's term: a pass's own (Pass.Term), a follower's (jsprovision.MakeOwn)
	subject, err := a.Subject(fmt.Sprintf(server.JSApiConsumerCreateT, stream) + "." + config.Name)
	if err != nil {
		return nil, err
	}
	if len(filters) == 1 {
		config.FilterSubject = filters[0]
	} else {
		config.FilterSubjects = filters
	}
	req, err := json.Marshal(server.CreateConsumerRequest{Stream: stream, Config: config, Action: server.ActionCreate})
	if err != nil {
		return nil, fmt.Errorf("encode its consumer: %w", err)
	}
	reply, err := nc.RequestWithContext(ctx, subject, req)
	if err != nil {
		return nil, fmt.Errorf("ask for its consumer: %w", err)
	}
	var made server.JSApiConsumerCreateResponse
	if err := json.Unmarshal(reply.Data, &made); err != nil {
		return nil, fmt.Errorf("decode the answer for its consumer: %w", err)
	}
	if made.Error != nil {
		return nil, made.Error
	}
	return made.ConsumerInfo, nil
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
