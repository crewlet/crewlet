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

	"github.com/crewlet/crewlet/internal/jsprovision"
)

// Proof is where a stream ended at a moment not long ago, which an answer of [Leader.Proven] is
// held to: as its leader stated it, or as a write of the process's own showed. ONE FOR A STREAM,
// shared by all in the process who read it by [Leader.Proven] or write to it, over whichever
// connection. The zero value holds nothing.
type Proof struct {
	mu    sync.Mutex
	made  time.Time     // which stream this is of ([Index.Made])
	end   uint64        // the stream's last sequence, as far as is known
	less  lesser        // what a leader states below that
	asked time.Time     // when the question was sent, or the write, that end answers
	own   []stored      // the last writes of the process ([Proof.Wrote])
	over  time.Time     // what was asked before is not gone by
	trip  time.Duration // about how long a small answer takes to come ([Proof.took])
}

// ProofOf is one that holds nothing yet of the stream set was read of, and knows which that is: a
// write to it is then held against no stream made anew after it.
func ProofOf(set Settings) *Proof { return &Proof{made: set.Created} }

// provenFor is how long the end of a stream is gone by, from the moment it was asked for. AN ANSWER
// IS NO OLDER THAN THIS where a leader that was replaced gives it; the leader's own is its newest
// whatever is kept. Half a second has reads that follow one another cost one question.
const provenFor = 500 * time.Millisecond

// stored is a write of the process's own: its sequence, and when it was told of.
type stored struct {
	sequence uint64
	told     time.Time
}

// lesser is a leader that states less than is known: a lower end, or a stream made before this one. The
// one that was replaced does for a moment, and so does the leader of a stream that lost its last messages, or
// was made anew by the clock of a server that is behind.
type lesser struct {
	by    string    // its name, none for a server alone
	made  time.Time // the stream it is of
	since time.Time // when its first word came
}

// lessFor is how far apart two such words of ONE LEADER have to be, with nothing said in between that
// is not less, for the second to be taken, however seldom anybody asks: longer than one that was
// replaced goes on. It last heard from a majority before anything was stored without it, and the word of
// one that hasn't for [heardWithin] is not taken. So an end that was heard is held FOR GOOD against a
// leader of before.
const lessFor = heardWithin

// Wrote takes that a write sent at sent is stored at sequence: no read by p answers from a copy that
// lacks it. It is a word of the stream's end as well, as of when it was sent: what was stored by
// then stands before it.
func (p *Proof) Wrote(sequence uint64, sent time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	// ONE, BUT FOR A STREAM MADE ANEW: a word that holds this one holds all below it. A higher one of before
	// stays, since two that crossed are told of in either order, or this is of a stream that counts anew.
	p.own = append(slices.DeleteFunc(p.own, func(w stored) bool { return w.sequence <= sequence }), stored{sequence, time.Now()})
	if sequence >= p.end {
		p.end = sequence
		if p.less.made.Equal(p.made) { // Else it may be of the stream that the word is of.
			p.less = lesser{}
		}
	}
	if sent.After(p.asked) && !sent.Before(p.over) {
		p.asked = sent
	}
	if p.trip == 0 { // The leader wasn't asked yet, and this went the same way.
		p.took(time.Since(sent))
	}
}

// tripMost is the longest that an answer is taken to have been on its way: there and back between any two
// places. One that took longer waited for something, an election above all, and a silent member is
// waited for no longer than this for it.
const tripMost = 250 * time.Millisecond

// took takes that a small answer came after trip: at once where that is shorter than what is held, and
// an eighth of the way where it is longer. One that waited behind a large message on a link says
// little of the next.
func (p *Proof) took(trip time.Duration) {
	trip = min(trip, tripMost)
	if p.trip == 0 || trip < p.trip {
		p.trip = trip
		return
	}
	p.trip += (trip - p.trip) / 8
}

// End has the next read ask where the stream ends, for a caller that was told otherwise: a compared
// write was refused, so somebody wrote since. And for one that was told nothing: a write whose answer
// was lost may be stored, and at which sequence nobody says. What is known stays held against a leader
// that states less.
func (p *Proof) End() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.over, p.asked = time.Now(), time.Time{}
}

// reach is how far the copy has to go that an answer is taken from. trip is about how long a member's
// small answer takes.
type reach struct {
	upTo uint64
	trip time.Duration
	// named is the leader's word, asked for by this read, that it holds a message on the subject. A
	// read without it goes by an end that was kept, and asks where a copy says anything else.
	named bool
}

// kept is the end that a read may go by with nobody asked, or false where it is too old or none.
func (p *Proof) kept() (reach, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return reach{upTo: p.end, trip: p.trip}, !p.asked.IsZero() && time.Since(p.asked) < provenFor
}

// known is what is held against a leader's word: which stream, and an end of it that was heard.
type known struct {
	made time.Time
	end  uint64
	own  []stored
}

// known is taken BEFORE THE LEADER IS ASKED: two questions that cross, or a write, may show a later
// end than the one that is true as this one is answered.
func (p *Proof) known() known {
	p.mu.Lock()
	defer p.mu.Unlock()
	return known{made: p.made, end: p.end, own: slices.Clone(p.own)}
}

// keep takes the leader's word, asked for at asked, or answers [errBehind]: it is that of one that was
// replaced, of a stream before this one or from before what was known.
//
// A WRITE OF THE PROCESS'S OWN that it was told of before it asked is in the word of whoever leads, unless
// the stream was made after it, by the broker's clock beside this one's. Told of longer than [lessFor]
// before it says nothing more than the end does: no leader that was replaced goes on for as long.
//
// A STREAM MADE ANEW COUNTS FROM ONE AGAIN, below what was known of the one before it, which is held
// against no copy of this one.
func (p *Proof) keep(index Index, asked time.Time, before known) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.took(time.Since(asked))
	end := min(before.end, p.end) // One that was let go of since is held against nobody.
	older := index.Made.Before(p.made)
	lower := index.Last < end && (index.Made.Equal(before.made) || before.made.IsZero())
	if (older || lower) && (p.less.since.IsZero() || p.less.by != index.By || !p.less.made.Equal(index.Made)) {
		p.less = lesser{by: index.By, made: index.Made, since: time.Now()}
	}
	again := asked.Sub(p.less.since) >= lessFor
	wrote := func(own []stored, when func(told time.Time) bool) (last uint64) {
		for _, w := range own {
			if when(w.told) && !index.Made.After(w.told) {
				last = max(last, w.sequence)
			}
		}
		return last
	}
	own := wrote(before.own, func(told time.Time) bool { return asked.Sub(told) < lessFor })
	switch {
	case index.Last < own:
		return fmt.Errorf("%w: the leader's, at %d, before %d, which this process wrote", errBehind, index.Last, own)
	case older && !again:
		return fmt.Errorf("%w: the leader's is of the stream made %v, and there is one made %v", errBehind, index.Made, p.made)
	case lower && !again:
		return fmt.Errorf("%w: the leader's, at %d, before %d", errBehind, index.Last, end)
	}
	if older || lower || index.Made.After(p.made) && !p.made.IsZero() {
		p.end, p.asked = wrote(p.own, asked.Before), time.Time{} // A write of meanwhile isn't in its word.
	}
	p.made, p.end, p.less = index.Made, max(p.end, index.Last), lesser{} // A write may have shown more meanwhile.
	if asked.After(p.asked) && !asked.Before(p.over) {
		p.asked = asked
	}
	return nil
}

// Reading is how [Leader.Proven] is to read.
type Reading struct {
	// Proof is the stream's own.
	Proof *Proof
	// Anew asks the leader where the stream ends whatever Proof holds, for a caller whose answer may
	// not be older than its own start.
	Anew bool
	// Past is a sequence that the copy has to reach besides, for a caller that knows of one.
	Past uint64
	// Term and Quiet are the [Pass]'s that a read ends in where no member answers a direct read.
	Term, Quiet time.Duration
	// Unproven is told why nothing can say whose copy a read hears, and has the read take the word
	// of whoever takes itself for the leader, as a broker of somebody else's may have no other.
	// nil has it fail with [ErrOtherCopy].
	Unproven func(error)
}

// ErrHeaders is a message whose headers do not decode, so nothing can say what it is.
//
// A fact about the STORED message, not the read: every copy answers the same bytes until the
// subject is written again.
var ErrHeaders = errors.New("jsapi: the message's headers do not decode")

// Proven answers the newest message on subject as the group held it after the call began, or
// at most [provenFor] before, or [ErrNoMessage]: the package doc has why, under "A read that a
// replaced leader can't answer". Never subject as a filter: one read names one subject. What it
// answers is never from before a write that the process was told is stored ([Proof.Wrote]).
//
// ONE BOUND FOR ALL IT ASKS: the read's own.
func (l *Leader) Proven(ctx context.Context, subject string, r Reading) (Delivery, error) {
	bound := l.timeout
	if _, set := ctx.Deadline(); set || bound <= 0 {
		bound = jsprovision.LookupBudget
	}
	ctx, cancel := context.WithTimeout(ctx, bound+l.arrival())
	defer cancel()
	var before error // why the try before gave no answer
	for anew, unread := r.Anew, false; ; anew = true {
		d, asked, err := l.once(ctx, subject, r, anew)
		switch {
		case isShort(err) && !asked:
			before = err // It went by an end that was kept, so the leader is asked, and at once.
			continue
		case errors.Is(err, ErrUnread) && !unread:
			unread = true // Named and not found: removed since, which the names tell now.
		case isShort(err), errors.Is(err, ErrPassLost):
		case err != nil && before != nil && ctx.Err() != nil:
			return Delivery{}, fmt.Errorf("%w (before it: %w)", err, before)
		default:
			return d, err
		}
		before = err
		if err = pause(ctx); err != nil {
			return Delivery{}, fmt.Errorf("jsapi: read %s from its leader: %w (before it: %w)", l.stream, err, before)
		}
	}
}

// betweenTries is a tenth of the second in which a leader that was replaced and is back hears
// of the next (nats-server raft.go, hbInterval), so whoever waits for that waits little longer.
const betweenTries = 100 * time.Millisecond

// pause waits betweenTries, or answers why ctx ended.
func pause(ctx context.Context) error {
	timer := time.NewTimer(betweenTries)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// once is one try of [Leader.Proven]. asked is whether the leader was asked where the stream ends,
// as it is with anew and where no end is kept: an absence is its alone to say.
//
// BESIDE THE MESSAGE, so it costs no round trip of its own.
func (l *Leader) once(ctx context.Context, subject string, r Reading, anew bool) (d Delivery, asked bool, err error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	came := make(chan answered, 1)
	go func() { d, lastErr := l.last(ctx, subject); came <- answered{d, lastErr} }()
	to, kept := r.Proof.kept()
	if asked = anew || !kept; asked {
		if to, err = l.ends(ctx, subject, r); err != nil {
			return Delivery{}, true, err
		}
	}
	to.upTo = max(to.upTo, r.Past)
	held := <-came
	switch none := errors.Is(held.err, ErrNoMessage); {
	case none && !asked:
		return Delivery{}, false, errNotHeld
	case none: // Newer than nothing, then.
	case held.err != nil:
		return Delivery{}, asked, held.err
	case held.d.Sequence >= to.upTo:
		return held.d, asked, nil // It shows by itself how far that copy reaches.
	}
	newer, err := l.newer(ctx, subject, held.d.Sequence, to, r)
	switch {
	case err == nil && newer.Sequence > held.d.Sequence:
		return newer, asked, nil
	case err == nil:
		return held.d, asked, nil
	case held.d.Sequence == 0 && (errors.Is(err, errNotHeld) || errors.Is(err, ErrOtherCopy)):
		return Delivery{}, asked, fmt.Errorf("jsapi: read %s from its leader: %w", l.stream, ErrUnread)
	case errors.Is(err, ErrOtherCopy) && !isShort(err) && r.Unproven != nil:
		r.Unproven(err)
		return held.d, asked, nil
	}
	return Delivery{}, asked, err
}

// answered is what one of several questions out at a time came to.
type answered struct {
	d   Delivery
	err error
}

// ends asks the leader where the stream ends and whether it holds a message on subject, for how far
// a copy has to reach, or [ErrNoMessage].
func (l *Leader) ends(ctx context.Context, subject string, r Reading) (reach, error) {
	before, asked, named := r.Proof.known(), time.Now(), false
	index, err := l.Index(ctx, subject, func(held map[string]uint64) error {
		named = named || len(held) > 0
		return nil
	})
	if err != nil {
		return reach{}, err
	}
	switch err = r.Proof.keep(index, asked, before); {
	case err != nil:
		return reach{}, err
	case index.Last < r.Past:
		return reach{}, fmt.Errorf("%w: the leader's, at %d, before %d", errBehind, index.Last, r.Past)
	case !named:
		return reach{}, ErrNoMessage
	}
	to, _ := r.Proof.kept()
	return reach{upTo: index.Last, trip: to.trip, named: true}, nil
}

// last is one question for the newest message on subject, as whoever takes itself for the
// leader answers it.
func (l *Leader) last(ctx context.Context, subject string) (Delivery, error) {
	msg, err := l.get(ctx, server.JSApiMsgGetRequest{LastFor: subject})
	if err != nil {
		return Delivery{}, err
	}
	if msg, err = l.on(msg, subject); err != nil {
		return Delivery{}, err
	}
	return msg.Delivery()
}

// Delivery is m with its headers decoded, none for none, or [ErrHeaders].
func (m Message) Delivery() (Delivery, error) {
	d := Delivery{Subject: m.Subject, Sequence: m.Sequence, Data: m.Data, Time: m.Time}
	if len(m.Header) == 0 {
		return d, nil
	}
	header, err := nats.DecodeHeadersMsg(m.Header)
	if err != nil {
		return Delivery{}, fmt.Errorf("%w: %w", ErrHeaders, err)
	}
	d.Header = header
	return d, nil
}

// errBehind is a copy that ends before what it had to reach.
var errBehind = errors.New("jsapi: the copy that answered ends too soon")

// errNotHeld is a copy that holds nothing on the subject, which is no answer to whether there is
// anything newer: the message went since, or that copy is behind and never had it.
var errNotHeld = errors.New("jsapi: the copy that answered holds no message there")

// isShort reports whether err is a copy that doesn't say what was asked: it ends too soon, or holds
// nothing there. Another may.
func isShort(err error) bool { return errors.Is(err, errBehind) || errors.Is(err, errNotHeld) }

// newer answers the newest message on subject where it is past sequence, and an empty one where a
// copy that reaches to.upTo holds none past it.
//
// ANY MEMBER IS ASKED FIRST ([Leader.members]), at a round trip and nothing left standing on a
// server. THE LEADER'S PASS BEGINS BESIDE THE SECOND QUESTION where the first is not answered: an
// account may let no member answer, and a pass costs a consumer and up to a heartbeat.
func (l *Leader) newer(ctx context.Context, subject string, sequence uint64, to reach, r Reading) (Delivery, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	type said struct {
		answered
		pass bool
	}
	came, silent := make(chan said, 2), make(chan struct{})
	go func() {
		d, err := l.members(ctx, subject, sequence, to, sync.OnceFunc(func() { close(silent) }))
		came <- said{answered{d, err}, false}
	}()
	pass := func() {
		go func() { d, err := l.passed(ctx, subject, sequence, to, r); came <- said{answered{d, err}, true} }()
	}
	var failed error
	for out := 1; ; {
		select {
		case <-silent:
			silent = nil
			out++
			pass()
		case a := <-came:
			switch {
			case a.err == nil, a.pass && errors.Is(a.err, errNotHeld), !to.named && isShort(a.err):
				return a.d, a.err
			}
			failed = errors.Join(failed, a.err)
			if out--; !a.pass && silent != nil {
				silent = nil // Every member it asked answered, and none of them so that it says anything.
				out++
				pass()
			}
			if out == 0 {
				return Delivery{}, failed
			}
		}
	}
}

// memberWait is how long a member is given for its small answer beyond a round trip. One that hangs
// or is cut off stays among those that are asked for as long as its connections stand, so a read that
// meets it waits this out. Thirty milliseconds are several times what one took with thirty reads at
// a time.
const memberWait = 30 * time.Millisecond

// membersMost is how many questions go to the members for one read. Each goes to one of them by
// chance: with one in three silent, one read in eighty is answered by none of four.
const membersMost = 4

// members is [Leader.newer] from whichever member is asked. silent is told once one gave no answer in a
// round trip and [memberWait], and others are asked beside it, one each [memberWait], whose answers or
// the late one are taken. One whose copy is short is asked past at once. ACROSS A LINK A LARGE MESSAGE
// may be what is late: that one is waited for, and not asked for again.
func (l *Leader) members(ctx context.Context, subject string, sequence uint64, to reach, silent func()) (Delivery, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	came := make(chan answered, membersMost)
	short := fmt.Errorf("jsapi: no member of %s answered a direct read", l.stream)
	wait, ask := to.trip+l.patience, true
	for n := range membersMost {
		if ask {
			go func() { d, err := l.member(ctx, subject, sequence, to.upTo); came <- answered{d, err} }()
			if n == membersMost-1 {
				wait = to.trip + l.patience // Nobody is asked after it.
			}
		}
		a, late := waited(ctx, wait, func(ctx context.Context) (answered, error) {
			select {
			case a := <-came:
				return a, nil
			case <-ctx.Done():
				return answered{}, ctx.Err()
			}
		})
		switch {
		case ctx.Err() != nil:
			return Delivery{}, ctx.Err()
		case late != nil:
			silent()
			if !ask {
				return Delivery{}, short
			}
			if wait = l.patience; l.crossing > 0 {
				wait, ask = l.arrival(), false
			}
		case to.named && isShort(a.err):
			short, wait, ask = a.err, to.trip+l.patience, true // That was the late one, if one was waited for.
		default:
			return a.d, a.err
		}
	}
	return Delivery{}, short
}

// member asks one member, whichever the server picks, for the message on subject past sequence, and
// answers it, or an empty one, from a copy that reaches upTo.
//
// `multi_last`, though it is one subject, FROM THE SEQUENCE AFTER THE ONE HELD: the server then
// states where its copy ended as it looked, and sends no message that is not newer (nats-server
// stream.go, getDirectMulti). So the answer is mostly small whatever the message held. A copy without
// any message on subject says so, and not where it ends ([errNotHeld]).
//
// AN ANSWER IS TWO MESSAGES, the newer one and the end of the copy, and the end alone says that there is
// none. So each question has an inbox of its own: another member's end is not taken for this one's. No
// wildcard over them all, for which every server looks through its whole cache of who listens to what.
func (l *Leader) member(ctx context.Context, subject string, sequence, upTo uint64) (newer Delivery, err error) {
	//metaterm:bound asked again after a round trip, and so often at most (membersMost)
	member, err := l.api.Subject(fmt.Sprintf(server.JSDirectMsgGetT, l.stream))
	if err != nil {
		return Delivery{}, err
	}
	req, err := json.Marshal(server.JSApiMsgGetRequest{MultiLastFor: []string{subject}, Seq: sequence + 1})
	if err != nil {
		return Delivery{}, fmt.Errorf("jsapi: encode the question for a newer message: %w", err)
	}
	inbox, next, stop, err := openInbox(l.nc())
	if err != nil {
		return Delivery{}, err
	}
	defer stop()
	if err = l.nc().PublishRequest(member, inbox, req); err != nil {
		return Delivery{}, err
	}
	for {
		msg, err := next(ctx)
		if err != nil {
			return Delivery{}, err
		}
		switch status := msg.Header.Get(statusHeader); status {
		case "":
			if newer, err = directly(msg, subject); err != nil {
				return Delivery{}, err
			}
		case statusEnd:
			end, err := strconv.ParseUint(msg.Header.Get(server.JSUpToSequence), 10, 64)
			switch {
			case err != nil:
				return Delivery{}, fmt.Errorf("jsapi: read where a member's copy ends: %w", err)
			case end < upTo:
				return Delivery{}, fmt.Errorf("%w: at %d, before %d", errBehind, end, upTo)
			}
			return newer, nil
		case statusNoMsgs:
			return Delivery{}, errNotHeld
		default:
			return Delivery{}, fmt.Errorf("jsapi: a member answered %s %s", status, msg.Header.Get(descriptionHeader))
		}
	}
}

// statusEnd is the end of an answer to a direct read of several messages. One that found none, or
// could not read what it found, ends with [statusNoMsgs]: the server doesn't tell the two apart.
const statusEnd = "204"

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

// passed is [Leader.newer] by a pass over the leader's copy. What it mostly finds is the message held,
// so where one takes long to cross a link the headers are read first, and the message if it is newer.
func (l *Leader) passed(ctx context.Context, subject string, sequence uint64, to reach, r Reading) (Delivery, error) {
	pass := Pass{Filters: []string{subject}, HeadersOnly: l.crossing > 0, Term: r.Term, Quiet: r.Quiet, UpTo: to.upTo}
	for {
		var held Delivery
		err := l.Newest(ctx, pass, func(d Delivery) { held = d })
		switch {
		case err != nil:
			return Delivery{}, err
		case held.Sequence == 0:
			return Delivery{}, errNotHeld
		case held.Sequence <= sequence:
			return Delivery{}, nil
		case !pass.HeadersOnly && held.Garbled:
			return Delivery{}, ErrHeaders
		case !pass.HeadersOnly:
			return held, nil
		}
		pass.HeadersOnly = false
	}
}
