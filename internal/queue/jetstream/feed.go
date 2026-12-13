package jetstream

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/nats-io/nuid"

	"github.com/crewlet/crewlet/internal/backoff"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/statelog"
)

// FeedRestart is why a live feed ([Queue.SubscribeStream]) began a new
// consumer where the last one stopped: the events since its last delivery are
// replayed from the stream, so a restart alone loses nothing.
type FeedRestart string

const (
	// FeedLost is a consumer the broker stopped serving (reaped after a
	// minute's absence, deleted, or on a member that went away).
	FeedLost FeedRestart = "lost"
	// FeedMissed is a consumer that counted deliveries this client never
	// received: sent while its connection was away, or dropped by a client
	// that fell behind.
	FeedMissed FeedRestart = "missed"
)

// Valid reports whether r is a restart this backend reports.
func (r FeedRestart) Valid() bool { return r == FeedLost || r == FeedMissed }

// FeedGap is why a live feed told its subscriber it missed events
// ([queue.OnStreamGap]).
type FeedGap string

const (
	// FeedPurged is a restart whose resume point the stream no longer holds:
	// its age bound or a purge removed what the feed had not yet delivered.
	FeedPurged FeedGap = "purged"
	// FeedReplaced is a restart that found the stream deleted and created
	// again since the feed's resume point: the new stream's sequences say
	// nothing of the old one's, so the feed begins at its end.
	FeedReplaced FeedGap = "replaced"
)

// Valid reports whether g is a gap this backend reports.
func (g FeedGap) Valid() bool { return g == FeedPurged || g == FeedReplaced }

// OnFeedRestart has every live feed of this client report each restart to
// count, on its supervisor's goroutine before the new consumer is asked for:
// what the node's metric counts. Safe beside running feeds; nil counts nothing.
func (q *Queue) OnFeedRestart(count func(FeedRestart)) {
	if count == nil {
		q.feedRestarts.Store(nil)
		return
	}
	q.feedRestarts.Store(&count)
}

// OnFeedGap has every live feed of this client report each gap to count, once
// a gap, on the goroutine that tells the subscriber: what the node's metric
// counts. Safe beside running feeds; nil counts nothing.
func (q *Queue) OnFeedGap(count func(FeedGap)) {
	if count == nil {
		q.feedGaps.Store(nil)
		return
	}
	q.feedGaps.Store(&count)
}

// feeding is the timing a live feed runs at, production's unless this
// package's tests set [Queue.feedTiming]: a watch's ([watchTiming]), whose
// lost consumer is replaced the same way.
func (q *Queue) feeding() watchTiming {
	if q.feedTiming != (watchTiming{}) {
		return q.feedTiming
	}
	return watchTiming{heartbeat: pullHeartbeat, recheck: pullHeartbeat,
		attempt: q.provisioning().AskTerm,
		retry:   watchRetry, retryCeiling: watchRetryCeiling}
}

// feed is one running [Queue.SubscribeStream]: DomainWatch's supervision for a
// subscription that carries whole events.
//
// Its supervisor goroutine replaces a lost consumer with one that begins at the
// stream sequence after the last one delivered, so the stream replays what the
// feed missed; a gap is told, before the new consumer's first event, only when
// the stream no longer holds that sequence or is no longer the stream it was
// taken in ([feed.begin]).
// Deliveries arrive on the client's goroutine, its reports on another, the
// supervisor's Gap on a third: every handler and Gap call is made under mu,
// which makes them one at a time ([queue.StreamHandler]). Unsubscribe takes no
// lock, so a handler may unsubscribe its own feed.
type feed struct {
	q       *Queue
	stream  string
	pattern string
	h       queue.StreamHandler
	gap     func(context.Context)
	timing  watchTiming
	prefix  string

	// ctx is the subscription's own, handed to every call; cancel ends it,
	// which stops the supervisor.
	ctx    context.Context
	cancel context.CancelFunc
	// wake tells the supervisor a loss was reported. Capacity one, so a
	// report is never lost and its sender never blocks.
	wake chan struct{}
	// ended is closed once the supervisor has returned and the last
	// consumption it started has delivered for the last time
	// ([Queue.StreamSubscriptions]).
	ended   chan struct{}
	stopped atomic.Bool
	stop    sync.Once

	mu sync.Mutex
	// gen is the generation whose deliveries are taken, and live whether it
	// still serves.
	gen  uint64
	live bool
	// name, consume and consumed are gen's consumer, its standing pull and
	// the pull's end.
	name     string
	consume  jetstream.ConsumeContext
	consumed <-chan struct{}
	// delivered is the consumer's own count of the last delivery taken.
	delivered uint64
	// resume is the stream sequence of the last delivery taken, or of the
	// stream's end when generation 1 began: the next generation begins at the
	// one after it. born is the identity of the stream resume counts in
	// ([feed.streamBorn], [feed.begin]).
	resume uint64
	born   time.Time
	// gapPending is the Gap a restart owes, and why, empty for none: told
	// before the replacement's first event or by the supervisor once it
	// began, whichever is first.
	gapPending FeedGap
	// lost is what the client reported when gen stopped serving, and why the
	// feed restarts; closed is the connection closed for good, which ends the
	// feed.
	lost    error
	restart FeedRestart
	closed  bool
}

// newFeed is a feed of pattern on stream, not yet begun.
func (q *Queue) newFeed(stream, pattern string, h queue.StreamHandler, opts queue.StreamOptions) *feed {
	life, cancel := context.WithCancel(context.Background())
	return &feed{
		q: q, stream: stream, pattern: pattern, h: h, gap: opts.Gap,
		timing: q.feeding(), prefix: "feed_" + nuid.Next() + "_",
		ctx: life, cancel: cancel,
		wake: make(chan struct{}, 1), ended: make(chan struct{}),
	}
}

// config is a generation's consumer: the first from the stream's end
// (DeliverNew), since replaying history on every refresh would be unusable and
// the durable half is a query; a later one from start, the sequence after the
// last delivered, so a lost consumer loses nothing the stream holds.
// Acknowledging nothing, so a dashboard never holds a message; reaped by the
// broker once nothing pulls ([ephemeralInactive]).
func (f *feed) config(name string, start uint64) jetstream.ConsumerConfig {
	cfg := jetstream.ConsumerConfig{
		Name:              name,
		FilterSubject:     f.pattern,
		DeliverPolicy:     jetstream.DeliverNewPolicy,
		AckPolicy:         jetstream.AckNonePolicy,
		InactiveThreshold: ephemeralInactive,
	}
	if start > 0 {
		cfg.DeliverPolicy, cfg.OptStartSeq = jetstream.DeliverByStartSequencePolicy, start
	}
	return cfg
}

// begin creates generation gen's consumer under ctx and starts its pull. NAMED
// per generation, so a create asked again while unanswered finds the first's
// consumer, not a second (#2482); a failed begin changes no feed state, so a
// retry asks the identical create, the broker refusing a changed start for good.
//
// THE GAP IS DECIDED BY THE CREATE ITSELF. Asked to start at a sequence the
// stream no longer holds, the broker starts the consumer at the stream's first
// instead, in the step that creates it, and reports where it starts in the
// create's answer (Delivered.Stream, one before its start). So the answer is
// past the resume point exactly when what the feed missed is gone, whatever
// removed it. The first delivered sequence could not say it: a filtered
// consumer skips the sequences of every other subject.
func (f *feed) begin(ctx context.Context, gen uint64) error {
	name := f.prefix + strconv.FormatUint(gen, 10)
	f.mu.Lock()
	start, resume, born := uint64(0), f.resume, f.born
	if gen > 1 {
		start = resume + 1
	}
	f.mu.Unlock()
	if gen == 1 {
		var err error
		if born, err = f.streamBorn(ctx); err != nil {
			return err
		}
	}
	cons, err := f.create(ctx, name, start)
	if err != nil {
		return err
	}
	now, err := f.streamBorn(ctx)
	if err != nil {
		return err
	}
	// A RESUME POINT HOLDS ONLY IN THE STREAM IT WAS TAKEN IN. A create is
	// trusted once reads of the stream's identity on both sides of it agree
	// (generation 1's own, a later one's recorded at its predecessor's
	// create): a replacement before the create is read after it, and one
	// between the create and the read took the consumer with the old stream
	// and is read too; one after the read is a loss the next create checks.
	// Otherwise the consumer is placed again at the end of the stream read,
	// under a name no earlier create used, since the broker would refuse
	// this one's start changed. Generation 1 begins at the end anyway, so
	// only a later one has missed events.
	replaced := false
	for !now.Equal(born) {
		replaced = replaced || gen > 1
		if err = f.drop(ctx, name); err != nil {
			return err
		}
		name = f.prefix + strconv.FormatUint(gen, 10) + "_new"
		if cons, err = f.create(ctx, name, 0); err != nil {
			return err
		}
		born = now
		if now, err = f.streamBorn(ctx); err != nil {
			return err
		}
	}
	from := cons.CachedInfo().Delivered.Stream
	var owed FeedGap
	switch {
	case replaced:
		owed = FeedReplaced
	case gen > 1 && from > resume:
		owed = FeedPurged
	}
	// COMMITTED WITH THE PULL, UNDER mu: its first delivery can come before
	// Consume returns, and waits here for the generation it is taken under;
	// a Consume that fails does so before it subscribes, having delivered
	// nothing, and leaves the feed as it was.
	f.mu.Lock()
	defer f.mu.Unlock()
	cc, err := cons.Consume(func(msg jetstream.Msg) { f.take(gen, msg) },
		jetstream.PullHeartbeat(f.timing.heartbeat),
		jetstream.ConsumeErrHandler(func(_ jetstream.ConsumeContext, err error) { f.failed(gen, err) }))
	if err != nil {
		return fmt.Errorf("consume stream %s: %w", f.pattern, f.q.brokerFailed(ctx, err))
	}
	switch owed {
	case FeedReplaced:
		f.q.log.Info("jetstream_feed_replaced", "pattern", f.pattern, "consumer", name,
			"resume_at", start, "stream_from", from+1,
			"detail", "the stream was deleted and created again while this live feed was away; "+
				"it begins at the new stream's end and its subscriber is told it missed events")
	case FeedPurged:
		f.q.log.Info("jetstream_feed_purged", "pattern", f.pattern, "consumer", name,
			"resume_at", start, "stream_from", from+1,
			"detail", "the stream no longer holds what this live feed missed; its subscriber "+
				"is told it missed events")
	}
	if owed != "" {
		f.gapPending = owed
	}
	f.gen, f.live, f.name, f.delivered, f.resume, f.born = gen, true, name, 0, from, born
	f.consume, f.consumed = cc, cc.Closed()
	return nil
}

// create asks for consumer name, beginning at stream sequence start (zero: the
// stream's end).
func (f *feed) create(ctx context.Context, name string, start uint64) (jetstream.Consumer, error) {
	f.q.noteConsumerProposal()
	var cons jetstream.Consumer
	err := f.q.provisioning().Write(ctx, func(ctx context.Context) error {
		var createErr error
		cons, createErr = f.q.js.CreateOrUpdateConsumer(ctx, f.stream, f.config(name, start))
		return createErr
	}, func(int) { f.q.noteConsumerProposal() })
	if err != nil {
		return nil, fmt.Errorf("create stream consumer %s on %s: %w", name, f.pattern, f.q.brokerFailed(ctx, err))
	}
	return cons, nil
}

// drop deletes consumer name, one already gone (with a replaced stream) being
// the answer wanted.
func (f *feed) drop(ctx context.Context, name string) error {
	err := f.q.deleteConsumer(ctx, f.stream, name)
	if err != nil && !errors.Is(err, jetstream.ErrConsumerNotFound) {
		return fmt.Errorf("delete stream consumer %s on %s: %w", name, f.pattern, f.q.brokerFailed(ctx, err))
	}
	return nil
}

// streamBorn is the stream's identity, ADR-0083's one reading of it
// ([statelog.StreamCreatedAt]): fixed for the stream's life, a snapshot
// restore included, and new when it is deleted and created again. A read
// ([askRead]).
func (f *feed) streamBorn(ctx context.Context) (time.Time, error) {
	stream, err := askRead(ctx, f.q, func(ctx context.Context) (jetstream.Stream, error) {
		return f.q.js.Stream(ctx, f.stream)
	})
	if err != nil {
		return time.Time{}, fmt.Errorf("read stream %s: %w", f.stream, f.q.brokerFailed(ctx, err))
	}
	return statelog.StreamCreatedAt(stream.CachedInfo())
}

// take hands one delivery of generation gen to the handler, after the Gap
// anything before it owes.
func (f *feed) take(gen uint64, msg jetstream.Msg) {
	meta, metaErr := msg.Metadata()
	var ev events.Event
	decodeErr := json.Unmarshal(msg.Data(), &ev)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.stopped.Load() || !f.live || gen != f.gen {
		return
	}
	f.flushGap()
	// THE CONSUMER'S OWN COUNT: it delivers in stream order, so a delivery it
	// counted and this client never received carried an event before this
	// one. This one is dropped and the feed begins again after the last it
	// took, which replays both in order. Unreadable, nothing is known either
	// way, and the resume point stays where it was.
	if metaErr == nil {
		if count := meta.Sequence.Consumer; count != f.delivered+1 {
			f.q.log.Info("jetstream_feed_missed", "pattern", f.pattern, "consumer", f.name,
				"last_taken", f.delivered, "delivered", count,
				"detail", "the feed's consumer counted deliveries this node never received; "+
					"it begins again after the last it took")
			f.loseLocked(gen, errors.New("the consumer counted deliveries this node never received"),
				false, FeedMissed)
			return
		}
		f.delivered, f.resume = meta.Sequence.Consumer, meta.Sequence.Stream
	}
	if decodeErr != nil {
		f.q.log.Warn("stream_decode_failed", "pattern", f.pattern, "error", decodeErr.Error())
		return
	}
	f.q.runStreamHandler(f.ctx, f.h, msg.Subject(), &ev)
}

// flushGap tells the Gap a restart owes, once. Under mu.
func (f *feed) flushGap() {
	if why := f.gapPending; why != "" {
		f.gapPending = ""
		f.tellGap(why)
	}
}

// tellGap counts one gap and tells the subscriber, its panic contained as a
// handler's is. Under mu.
func (f *feed) tellGap(why FeedGap) {
	if count := f.q.feedGaps.Load(); count != nil {
		(*count)(why)
	}
	if f.gap == nil {
		return
	}
	defer func() {
		if r := recover(); r != nil {
			queue.LogStreamHandlerPanic(f.q.log, f.pattern, nil, r)
		}
	}()
	f.gap(f.ctx)
}

// failed is the client's report about generation gen's pull: a loss stops the
// generation serving and wakes the supervisor; the connection closed for good
// ends the feed; anything else the client recovers from by itself.
func (f *feed) failed(gen uint64, err error) {
	closed := connectionClosed(err)
	if !closed && !lostConsumer(err) {
		return
	}
	f.lose(gen, err, closed)
}

// lose marks generation gen no longer serving, the broker having stopped
// serving it, and wakes the supervisor.
func (f *feed) lose(gen uint64, err error, closed bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.loseLocked(gen, err, closed, FeedLost)
}

// loseLocked is [feed.lose] for a restart of either cause. Under mu; the wake
// never blocks.
func (f *feed) loseLocked(gen uint64, err error, closed bool, why FeedRestart) {
	if !f.live || gen != f.gen {
		return
	}
	f.live = false
	f.lost, f.restart, f.closed = err, why, closed
	select {
	case f.wake <- struct{}{}:
	default:
	}
}

// supervise replaces a lost consumer until the feed is unsubscribed or its
// connection closes for good, then ends the last pull. A pull that ends with
// nobody having stopped it is a loss too: the client stops pulling on a
// consumer the broker deleted.
func (f *feed) supervise() {
	defer close(f.ended)
	defer f.endPull()
	for {
		f.mu.Lock()
		gen, consumed := f.gen, f.consumed
		f.mu.Unlock()
		select {
		case <-f.ctx.Done():
			return
		case <-f.wake:
		case <-consumed:
			if f.ctx.Err() != nil {
				return
			}
			f.lose(gen, errors.New("the client stopped pulling"), f.q.nc.IsClosed())
		}
		if !f.replace() {
			return
		}
	}
}

// endPull stops the current pull and waits for its last delivery.
func (f *feed) endPull() {
	f.mu.Lock()
	cc := f.consume
	f.consume, f.consumed = nil, nil
	f.mu.Unlock()
	if cc != nil {
		cc.Stop()
		<-cc.Closed()
	}
}

// replace begins a generation in place of one that stopped serving, asking at
// once and then again, spaced, and reports whether the feed goes on.
func (f *feed) replace() bool {
	f.mu.Lock()
	if f.closed {
		// The connection is gone and the node stops with it ([Queue.Lost]).
		f.mu.Unlock()
		return false
	}
	if f.live {
		f.mu.Unlock()
		return true
	}
	gen, name, cause, why, resume, cc := f.gen, f.name, f.lost, f.restart, f.resume, f.consume
	f.consume, f.consumed = nil, nil
	f.mu.Unlock()
	if cc != nil {
		cc.Stop()
	}
	if why == FeedLost {
		f.q.log.Info("jetstream_feed_lost", "pattern", f.pattern, "consumer", name,
			"error", fmt.Sprint(cause), "resume_at", resume+1,
			"detail", "the broker is not serving this live feed's consumer; it begins again "+
				"after the last event it delivered, which the stream replays")
	}
	if count := f.q.feedRestarts.Load(); count != nil {
		(*count)(why)
	}
	for attempt := 1; ; attempt++ {
		ctx, cancel := context.WithTimeout(f.ctx, f.timing.attempt)
		err := f.begin(ctx, gen+1)
		cancel()
		if err == nil {
			f.mu.Lock()
			// ONLY WHILE THE NEW CONSUMER STILL SERVES: one lost the moment
			// it began owes its own Gap, after ITS replacement.
			if f.live && f.gen == gen+1 && !f.stopped.Load() {
				f.flushGap()
			}
			name = f.name
			f.mu.Unlock()
			f.q.log.Info("jetstream_feed_resumed", "pattern", f.pattern, "consumer", name,
				"attempts", attempt)
			return true
		}
		if f.ctx.Err() != nil || connectionClosed(err) {
			return false
		}
		wait := backoff.Jitter(backoff.Doubling(attempt, f.timing.retry, f.timing.retryCeiling),
			watchRetryJitter)
		f.q.log.Warn("jetstream_feed_resume_failed", "pattern", f.pattern, "attempt", attempt,
			"error", err.Error(), "retry_in", wait.String(),
			"detail", "the broker refused or did not answer the create of the live feed's next "+
				"consumer; it asks again, and the feed delivers nothing meanwhile")
		timer := time.NewTimer(wait)
		select {
		case <-f.ctx.Done():
			timer.Stop()
			return false
		case <-timer.C:
		}
	}
}

// unsubscribe ends the feed: no delivery or Gap is handed over after it, but
// one already being handed over finishes. Takes no lock, so a handler may call
// it; the supervisor stops the pull.
func (f *feed) unsubscribe(context.Context) error {
	f.stop.Do(func() {
		f.stopped.Store(true)
		f.cancel()
	})
	return nil
}
