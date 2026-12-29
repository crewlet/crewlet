package jsapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/crewlet/crewlet/internal/jsprovision"
)

// Proof is a stream leader's word that every other member follows it ([Index.Settled]), kept
// for [provenFor] from every answer that brings it, and shared by all who read the stream
// through one ([Leader.Sharing]). The zero value holds none.
type Proof struct {
	mu    sync.Mutex
	asked time.Time     // when the question was sent that it answers
	trip  time.Duration // how long that answer took
	ended time.Time     // what was asked before is not kept
}

// provenFor is how long a leader's word is gone by, from the moment it was asked. AN ANSWER
// TAKEN ON IT IS NO OLDER THAN THIS, whatever became of the leader meanwhile: when it gave its
// word nobody else led, so nothing was stored without it before then. An older one takes both
// in that time, a leader that hears its group no more and another elected in its place. Half a
// second has reads that follow one another, a line of writes' among them, cost one question.
const provenFor = 500 * time.Millisecond

// keep takes the word of a leader asked at asked, whose answer took trip.
func (p *Proof) keep(asked time.Time, trip time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if asked.After(p.asked) && !asked.Before(p.ended) {
		p.asked, p.trip = asked, trip
	}
}

// End lets go of what p holds, for a caller that was told otherwise: a compared write was
// refused, so somebody wrote since, or whoever was read leads no more.
func (p *Proof) End() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.ended = time.Now()
	p.asked = time.Time{}
}

// until is when an answer has to be here to be taken on p's word. false where p holds none, or
// where one that takes arrival beside the word's own trip would come too late.
func (p *Proof) until(arrival time.Duration) (time.Time, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	end := p.asked.Add(provenFor)
	return end, !p.asked.IsZero() && time.Until(end) > p.trip+arrival
}

// Reading is how [Leader.Proven] is to read.
type Reading struct {
	// Anew asks the leader for its word whatever its [Proof] holds: for a subject expected to hold
	// nothing, which the asking alone answers, and a caller whose answer may not be older than
	// its own start.
	Anew bool
	// From is the sequence of a write on the subject that the caller was just told is stored,
	// or 0. AN ANSWER AT IT OR PAST IT NEEDS NOBODY'S WORD: a copy that holds the write holds
	// all that was stored before it. One from before it is not taken.
	From uint64
	// HeadersOnly is a caller that wants none of the message's data. It gets it all the same but
	// from a pass.
	HeadersOnly bool
	// Asking is how the message is asked for, by a caller that times its reads itself
	// ([Leader.Read]); the zero value is the reader's own way.
	Asking jsprovision.Timing
	// Term and Quiet are the [Pass]'s that a read ends in while a member is away.
	Term, Quiet time.Duration
}

// ErrHeaders is a message whose headers do not decode, so nothing can say what it is.
//
// A fact about the STORED message, not the read: every copy answers the same bytes until the
// subject is written again.
var ErrHeaders = errors.New("jsapi: the message's headers do not decode")

// Proven answers the newest message on subject as the group held it after the call began, or
// at most [provenFor] before, or [ErrNoMessage]: the package doc has why, under "A read that a
// replaced leader can't answer". Never subject as a filter: one read names one subject.
//
// ErrOtherCopy is a broker of somebody else's while a member of its group is away, which has
// no way to say whose copy it reads.
func (l *Leader) Proven(ctx context.Context, subject string, r Reading) (Delivery, error) {
	ctx, cancel := context.WithTimeout(ctx, l.asked(ctx)+l.arrival())
	defer cancel()
	if !r.Anew {
		if d, ok := l.atOnce(ctx, subject, r); ok {
			return d, nil
		}
	}
	var unread, lost error
	for {
		index, named, err := l.holds(ctx, []string{subject})
		switch {
		case err != nil && lost != nil:
			return Delivery{}, fmt.Errorf("%w (before it: %w)", err, lost)
		case err != nil:
			return Delivery{}, err
		case !named && index.Last >= r.From:
			return Delivery{}, ErrNoMessage
		}
		var d Delivery
		switch {
		case index.Last < r.From:
			err = fmt.Errorf("%w: the leader's, at %d, before %d", errBehind, index.Last, r.From)
		case index.Settled:
			d, err = l.last(ctx, subject, r)
		default:
			d, err = l.reaching(ctx, subject, index, r)
		}
		if err == nil && d.Sequence < r.From {
			err = fmt.Errorf("%w: the message at %d, before %d", errBehind, d.Sequence, r.From)
		}
		switch {
		case errors.Is(err, ErrNoMessage) && unread == nil:
			// REMOVED SINCE, or not to be read: the leader's names tell ([Leader.Confirm]).
			unread = fmt.Errorf("jsapi: read %s from its leader: %w", l.stream, ErrUnread)
		case errors.Is(err, ErrNoMessage):
			return Delivery{}, unread
		case errors.Is(err, ErrPassLost), errors.Is(err, errBehind):
			lost = err
			if err = BetweenPasses(ctx); err != nil {
				return Delivery{}, fmt.Errorf("jsapi: read %s from its leader: %w (before it: %w)", l.stream, err, lost)
			}
		default:
			return d, err
		}
	}
}

// none is [Leader.Next] once whoever took itself for the leader found nothing, with nobody's
// word that it still led. THE NOTHING ALONE WANTS ONE: a message is what it was on the copy of
// a leader that was replaced too, and whatever lies before it had been stored by then; what was
// stored since is what that copy lacks.
//
// While a member is away a pass that shows how far its copy reaches finds the message, by its
// headers alone ([Leader.Messages]). A broker of somebody else's that makes none has no way to
// say more than the first answer did.
func (l *Leader) none(ctx context.Context, subject string, from uint64) (Message, error) {
	for {
		index, held, err := l.holds(ctx, []string{subject})
		switch {
		case err != nil:
			return Message{}, err
		case !held, index.Last < from:
			return Message{}, ErrNoMessage
		case index.Settled:
			return l.next(ctx, subject, from)
		}
		var at uint64
		err = l.over(ctx, Pass{Filters: []string{subject}, HeadersOnly: true, Term: jsprovision.OwnTerm(true),
			Quiet: PassIdle + l.crossing, UpTo: index.Last, Prove: true, from: max(from, 1), most: 1},
			func(d Delivery) { at = d.Sequence })
		switch {
		case errors.Is(err, ErrOtherCopy), err == nil && at == 0:
			return Message{}, ErrNoMessage
		case err != nil && !errors.Is(err, ErrPassLost):
			return Message{}, err
		case err == nil:
			var msg Message
			if msg, err = l.get(ctx, server.JSApiMsgGetRequest{Seq: at}); err == nil {
				return l.on(msg, subject)
			}
			if !errors.Is(err, ErrNoMessage) {
				return Message{}, err
			}
			err = ErrUnread // or removed since, or the leader before this one was asked
		}
		if ended := BetweenPasses(ctx); ended != nil {
			return Message{}, fmt.Errorf("jsapi: read %s from its leader: %w (before it: %w)", l.stream, ended, err)
		}
	}
}

// betweenPasses is a tenth of the second in which a leader that was replaced and is back hears
// of the next (nats-server raft.go, hbInterval), so whoever waits for that waits little longer.
const betweenPasses = 100 * time.Millisecond

// BetweenPasses is the pause before another pass once one was lost ([ErrPassLost]) and a leader
// that was replaced may be why. It answers why ctx ended, where it did.
func BetweenPasses(ctx context.Context) error {
	timer := time.NewTimer(betweenPasses)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// atOnce is the leader's answer where it needs no word of its own, past the caller's write or
// while the word that r's proof holds of it is good, or false: with nothing found too, which the
// leader's names have to confirm. Whatever else keeps it from an answer, the read that asks anew
// meets as well.
func (l *Leader) atOnce(ctx context.Context, subject string, r Reading) (Delivery, bool) {
	if r.From == 0 {
		until, good := l.proof.until(l.arrival())
		if !good {
			return Delivery{}, false
		}
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, until)
		defer cancel()
	}
	d, err := l.last(ctx, subject, r)
	return d, err == nil && d.Sequence >= r.From
}

// last is one question for the newest message on subject, as whoever takes itself for the
// leader answers it.
func (l *Leader) last(ctx context.Context, subject string, r Reading) (Delivery, error) {
	var msg Message
	var err error
	if q := (server.JSApiMsgGetRequest{LastFor: subject}); r.Asking.Lookup > 0 {
		msg, err = l.Read(ctx, q, r.Asking)
	} else {
		msg, err = l.get(ctx, q)
	}
	if err != nil {
		return Delivery{}, err
	}
	if msg, err = l.on(msg, subject); err != nil {
		return Delivery{}, err
	}
	return msg.Delivery()
}

// Delivery is m with its headers decoded, none for none, or [ErrHeaders] beside the rest of it.
func (m Message) Delivery() (Delivery, error) {
	d := Delivery{Subject: m.Subject, Sequence: m.Sequence, Data: m.Data, Time: m.Time}
	if len(m.Header) == 0 {
		return d, nil
	}
	header, err := nats.DecodeHeadersMsg(m.Header)
	if err != nil {
		d.Garbled = true
		return d, fmt.Errorf("%w: %w", ErrHeaders, err)
	}
	d.Header = header
	return d, nil
}

// reaching is the newest message on subject, which index named, from a copy that holds
// whatever the group did as index was answered: whichever member answers a direct read, or the
// leader's by a pass.
//
// THE DIRECT READ FIRST, which costs one request and no consumer. One copy in three may be the
// one that stands still, so one that ends too soon is asked past once. One that answers
// nothing within the read's term is not asked again.
func (l *Leader) reaching(ctx context.Context, subject string, index Index, r Reading) (Delivery, error) {
	if index.Direct {
		for range 2 {
			d, err := waited(ctx, l.Term(), func(ctx context.Context) (Delivery, error) {
				return l.direct(ctx, subject, index.Last)
			})
			if err == nil {
				return d, nil
			}
			if !errors.Is(err, errBehind) {
				break
			}
		}
	}
	var held Delivery
	err := l.Newest(ctx, Pass{Filters: []string{subject}, HeadersOnly: r.HeadersOnly, Term: r.Term, Quiet: r.Quiet,
		UpTo: index.Last, Prove: true},
		func(d Delivery) { held = d })
	switch {
	case err != nil:
		return Delivery{}, err
	case held.Sequence == 0:
		return Delivery{}, ErrNoMessage
	case held.Garbled:
		return held, ErrHeaders
	}
	return held, nil
}

// errBehind is a copy that ends before what it had to reach.
var errBehind = errors.New("jsapi: the copy that answered ends too soon")

// direct is the newest message on subject as whichever member is asked holds it, if its copy
// reaches upTo. `multi_last`, though it is one subject: the server then states where its copy
// ended as it read, at the end of the answer (nats-server stream.go, getDirectMulti).
//
// NOTHING FOUND IS NO ANSWER, and says so by the error of any other: it comes without that
// statement, and a server has answered so for a message it holds.
func (l *Leader) direct(ctx context.Context, subject string, upTo uint64) (Delivery, error) {
	//metaterm:bound asked within one read's term (Leader.reaching)
	to, err := l.api.Subject(fmt.Sprintf(server.JSDirectMsgGetT, l.stream))
	if err != nil {
		return Delivery{}, err
	}
	inbox, next, stop, err := openInbox(l.nc())
	if err != nil {
		return Delivery{}, err
	}
	defer stop()
	req, err := json.Marshal(server.JSApiMsgGetRequest{MultiLastFor: []string{subject}})
	if err != nil {
		return Delivery{}, fmt.Errorf("jsapi: encode the read: %w", err)
	}
	if err = l.nc().PublishRequest(to, inbox, req); err != nil {
		return Delivery{}, err
	}
	var held Delivery
	for {
		msg, err := next(ctx)
		if err != nil {
			return Delivery{}, err
		}
		status := msg.Header.Get(statusHeader)
		if status == "" {
			if held, err = directly(msg, subject); err != nil {
				return Delivery{}, err
			}
			continue
		}
		reach, err := strconv.ParseUint(msg.Header.Get(server.JSUpToSequence), 10, 64)
		switch {
		case err != nil || held.Sequence == 0:
			return Delivery{}, fmt.Errorf("jsapi: a member of %s answered %s %s", l.stream, status, msg.Header.Get(descriptionHeader))
		case reach < upTo:
			return Delivery{}, fmt.Errorf("%w: at %d, before %d", errBehind, reach, upTo)
		}
		return held, nil
	}
}

// directly is a message a direct read of subject brought: what was stored, without what the
// server says of it in headers of its own.
func directly(msg *nats.Msg, subject string) (Delivery, error) {
	seq, seqErr := strconv.ParseUint(msg.Header.Get(server.JSSequence), 10, 64)
	stored, timeErr := time.Parse(time.RFC3339Nano, msg.Header.Get(server.JSTimeStamp))
	on := msg.Header.Get(server.JSSubject)
	if err := errors.Join(seqErr, timeErr); err != nil {
		return Delivery{}, fmt.Errorf("jsapi: read what a member says of a message on %q: %w", subject, err)
	}
	if on != subject {
		return Delivery{}, fmt.Errorf("jsapi: a member answered with %q for %q", on, subject)
	}
	for _, said := range [...]string{server.JSStream, server.JSSubject, server.JSSequence, server.JSTimeStamp,
		server.JSNumPending, server.JSLastSequence} {
		msg.Header.Del(said)
	}
	d := Delivery{Subject: on, Sequence: seq, Data: msg.Data, Time: stored}
	if len(msg.Header) > 0 {
		d.Header = msg.Header
	}
	return d, nil
}
