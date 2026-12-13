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
)

// FeedGap is why a live feed ([Queue.SubscribeStream]) told its subscriber it
// may have missed events ([queue.OnStreamGap]).
type FeedGap string

const (
	// FeedLost is a consumer the broker stopped serving (reaped after a
	// minute's absence, deleted, or on a member that went away), replaced by
	// one that begins at the stream's end.
	FeedLost FeedGap = "lost"
	// FeedMissed is a consumer that counted deliveries this client never
	// received: sent while its connection was away, or dropped by a client
	// that fell behind.
	FeedMissed FeedGap = "missed"
)

// Valid reports whether g is a gap this backend reports.
func (g FeedGap) Valid() bool { return g == FeedLost || g == FeedMissed }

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
// Its supervisor goroutine replaces a lost consumer at the stream's end, the
// gap between the two consumers reported before the new one's first event.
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
	// gapPending is the Gap a loss owes, told before the replacement's first
	// event or by the supervisor once it began, whichever is first.
	gapPending bool
	// lost is what the client reported when gen stopped serving; closed is
	// the connection closed for good, which ends the feed.
	lost   error
	closed bool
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

// config is a generation's consumer: from the stream's end (DeliverNew), since
// replaying history on every refresh would be unusable and the durable half is
// a query; acknowledging nothing, so a dashboard never holds a message; reaped
// by the broker once nothing pulls ([ephemeralInactive]).
func (f *feed) config(name string) jetstream.ConsumerConfig {
	return jetstream.ConsumerConfig{
		Name:              name,
		FilterSubject:     f.pattern,
		DeliverPolicy:     jetstream.DeliverNewPolicy,
		AckPolicy:         jetstream.AckNonePolicy,
		InactiveThreshold: ephemeralInactive,
	}
}

// begin creates generation gen's consumer under ctx and starts its pull. NAMED
// per generation, so a create asked again while unanswered finds the first's
// consumer, not a second (#2482).
func (f *feed) begin(ctx context.Context, gen uint64) error {
	name := f.prefix + strconv.FormatUint(gen, 10)
	f.q.noteConsumerProposal()
	var cons jetstream.Consumer
	err := f.q.provisioning().Write(ctx, func(ctx context.Context) error {
		var createErr error
		cons, createErr = f.q.js.CreateOrUpdateConsumer(ctx, f.stream, f.config(name))
		return createErr
	}, func(int) { f.q.noteConsumerProposal() })
	if err != nil {
		return fmt.Errorf("create stream consumer %s on %s: %w", name, f.pattern, f.q.brokerFailed(ctx, err))
	}
	f.mu.Lock()
	f.gen, f.live, f.name, f.delivered = gen, true, name, 0
	f.mu.Unlock()
	cc, err := cons.Consume(func(msg jetstream.Msg) { f.take(gen, msg) },
		jetstream.PullHeartbeat(f.timing.heartbeat),
		jetstream.ConsumeErrHandler(func(_ jetstream.ConsumeContext, err error) { f.failed(gen, err) }))
	if err != nil {
		f.mu.Lock()
		if f.gen == gen {
			f.live = false
		}
		f.mu.Unlock()
		return fmt.Errorf("consume stream %s: %w", f.pattern, f.q.brokerFailed(ctx, err))
	}
	f.mu.Lock()
	f.consume, f.consumed = cc, cc.Closed()
	f.mu.Unlock()
	return nil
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
	// one. Unreadable, nothing is known either way.
	if metaErr == nil {
		if count := meta.Sequence.Consumer; count != f.delivered+1 {
			f.q.log.Info("jetstream_feed_missed", "pattern", f.pattern, "consumer", f.name,
				"last_taken", f.delivered, "delivered", count,
				"detail", "the feed's consumer counted deliveries this node never received; "+
					"its subscriber is told it may have missed events")
			f.tellGap(FeedMissed)
		}
		f.delivered = meta.Sequence.Consumer
	}
	if decodeErr != nil {
		f.q.log.Warn("stream_decode_failed", "pattern", f.pattern, "error", decodeErr.Error())
		return
	}
	f.q.runStreamHandler(f.ctx, f.h, msg.Subject(), &ev)
}

// flushGap tells the Gap a loss owes, once. Under mu.
func (f *feed) flushGap() {
	if f.gapPending {
		f.gapPending = false
		f.tellGap(FeedLost)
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

// lose marks generation gen no longer serving, owing a Gap, and wakes the
// supervisor.
func (f *feed) lose(gen uint64, err error, closed bool) {
	f.mu.Lock()
	if !f.live || gen != f.gen {
		f.mu.Unlock()
		return
	}
	f.live, f.gapPending = false, true
	f.lost, f.closed = err, closed
	f.mu.Unlock()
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
	gen, name, cause, cc := f.gen, f.name, f.lost, f.consume
	f.consume, f.consumed = nil, nil
	f.mu.Unlock()
	if cc != nil {
		cc.Stop()
	}
	f.q.log.Info("jetstream_feed_lost", "pattern", f.pattern, "consumer", name,
		"error", fmt.Sprint(cause),
		"detail", "the broker is not serving this live feed's consumer; it begins again "+
			"at the stream's end, and its subscriber is told it may have missed events")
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
