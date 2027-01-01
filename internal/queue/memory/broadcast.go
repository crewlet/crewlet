package memory

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/crewlet/crewlet/internal/panics"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/topics"
)

// listenSub is one client's registration as a listener on a pattern.
//
// Registered on the BROKER, for [Queue.SubscribeStream]'s reason: a
// broadcast is a broker fact, or presence would never leave the node.
//
// # Delivered from a queue of its own, one message at a time
//
// The real backend calls a core subscription's callback one message at a
// time on the client's goroutine, never the publisher's. This twin does the
// same, so a listener taking its own lock and a publisher broadcasting
// under it behave as in production; inline dispatch would deadlock the one,
// certify the other, and let a slow listener hold every publisher.
type listenSub struct {
	owner   *Queue
	pattern string
	handler queue.ListenFunc

	// inbox is the messages accepted and not yet handled. A broadcast that
	// finds it full is dropped for this listener, which is the broker's own
	// answer to a slow consumer: at most once means a listener that falls
	// behind loses messages rather than holding the publisher.
	inbox chan broadcastMsg

	// serving is the listener's lifetime, cancelled when its registration
	// ends; gate is what a withdrawal waits on. The gate is the scatter's
	// ([queue.AnswerGate]), because the rule is the same one: a withdrawal
	// waits for what is in flight.
	serving context.Context
	retire  context.CancelFunc
	gate    *queue.AnswerGate
	done    chan struct{}
}

// broadcastMsg is one message as a listener receives it: the literal subject
// and the listener's own copy of the bytes.
type broadcastMsg struct {
	subject string
	payload []byte

	// passed, when set, makes this a BARRIER rather than a message: run
	// closes it in place of calling the handler, which it reaches only once
	// every message ahead of it in the inbox has been handled. See
	// [Queue.ListenBarrier].
	passed chan struct{}
}

// listenerBacklog is how many messages one listener may hold unhandled before
// further ones are dropped for it.
//
// 4096: a presence room fans out at most a few frames a second per node, so
// even a fleet of busy rooms on one listener stays far below it, while a
// listener that has truly stopped is bounded at a few megabytes of the
// smallest frames. The real broker's own default is larger and is bounded by
// bytes as well; the twin needs only the behaviour, which is that the
// overflow is dropped rather than queued for ever.
const listenerBacklog = 4096

// Broadcast hands payload to every listener whose pattern matches subject.
func (q *Queue) Broadcast(_ context.Context, subject string, payload []byte) error {
	if err := queue.LiteralSubject(subject); err != nil {
		return fmt.Errorf("memory: broadcast: %w", err)
	}
	if len(payload) > queue.MaxPayloadBytes {
		return fmt.Errorf("memory: broadcast %s: %d bytes exceeds the %d-byte limit: %w",
			subject, len(payload), queue.MaxPayloadBytes, queue.ErrTooLarge)
	}
	q.broker.mu.Lock()
	if q.notStartedLocked() {
		q.broker.mu.Unlock()
		return ErrNotStarted
	}
	if q.broker.down {
		// REFUSED, never buffered: see [queue.EventQueue.Broadcast].
		q.broker.mu.Unlock()
		return ErrBrokerDown
	}
	targets := q.broker.listeningLocked(subject)
	q.broker.mu.Unlock()
	hand(targets, subject, payload)
	return nil
}

// Hear calls h after a letter was stored on topic, a mailbox, or its lane: one listener
// on each of [queue.HeardOn]'s subjects, and one call at a time over both. Nothing is
// missed here, where no link and no leader stands between.
func (q *Queue) Hear(ctx context.Context, topic string, h func()) (queue.Unsubscribe, error) {
	if h == nil {
		return nil, ErrNilHandler
	}
	subjects, err := queue.HeardOn(topic)
	if err != nil {
		return nil, err
	}
	var (
		calling sync.Mutex
		stops   []queue.Unsubscribe
	)
	stop := func(ctx context.Context) error {
		errs := make([]error, 0, len(stops))
		for _, s := range stops {
			errs = append(errs, s(ctx))
		}
		return errors.Join(errs...)
	}
	for _, subject := range subjects {
		one, err := q.Listen(ctx, subject, func(string, []byte) {
			calling.Lock()
			defer calling.Unlock()
			h()
		})
		if err != nil {
			return nil, errors.Join(err, stop(context.WithoutCancel(ctx)))
		}
		stops = append(stops, one)
	}
	return stop, nil
}

// listeningLocked is the listeners whose pattern matches subject. Called with mu held.
func (b *Broker) listeningLocked(subject string) []*listenSub {
	var targets []*listenSub
	for _, l := range b.listeners {
		// topics.Match, never a private copy, for the reason
		// feedStreamsLocked gives.
		if topics.Match(l.pattern, subject) {
			targets = append(targets, l)
		}
	}
	return targets
}

// hand gives each of targets the message, but one that has no room for it.
func hand(targets []*listenSub, subject string, payload []byte) {
	dropped := 0
	for _, l := range targets {
		// EACH LISTENER ITS OWN COPY, because a broker is a serialization
		// boundary: a listener that kept or edited the slice it was handed
		// must not change what the next one reads.
		msg := broadcastMsg{subject: subject, payload: bytes.Clone(payload)}
		select {
		case l.inbox <- msg:
		case <-l.serving.Done():
		default:
			dropped++
		}
	}
	if dropped > 0 {
		log.Debug("broadcast_dropped_for_slow_listeners", "subject", subject,
			"listeners", dropped)
	}
}

// Listen makes this client a listener on pattern.
func (q *Queue) Listen(ctx context.Context, pattern string, h queue.ListenFunc) (queue.Unsubscribe, error) {
	if h == nil {
		return nil, ErrNilHandler
	}
	if pattern == "" {
		return nil, ErrEmptySubject
	}
	// ONE ANSWER AT A TIME, the bound a listener's delivery already has: run
	// takes its inbox one message at a time, so the gate counts at most the
	// one in hand for the withdrawal to wait on, and a wider bound would
	// state a concurrency this registration never has.
	gate, err := queue.NewAnswerGate(1)
	if err != nil {
		return nil, fmt.Errorf("memory: listen on %s: %w", pattern, err)
	}
	serving, retire := context.WithCancel(context.WithoutCancel(ctx))
	l := &listenSub{owner: q, pattern: pattern, handler: h,
		inbox: make(chan broadcastMsg, listenerBacklog), serving: serving, retire: retire,
		gate: gate, done: make(chan struct{})}
	q.broker.mu.Lock()
	if q.notStartedLocked() {
		q.broker.mu.Unlock()
		retire()
		return nil, ErrNotStarted
	}
	if q.broker.down {
		q.broker.mu.Unlock()
		retire()
		return nil, ErrBrokerDown
	}
	q.broker.listeners = append(q.broker.listeners, l)
	q.broker.mu.Unlock()
	go l.run()
	log.Debug("broadcast_listener_added", "pattern", pattern)

	return func(ctx context.Context) error {
		q.broker.mu.Lock()
		removed := q.broker.removeListenerLocked(l)
		q.broker.mu.Unlock()
		if err := l.close(ctx); err != nil {
			return fmt.Errorf("memory: stop listening on %s: %w", pattern, err)
		}
		if removed {
			log.Debug("broadcast_listener_removed", "pattern", pattern)
		}
		return nil
	}, nil
}

// removeListenerLocked takes l off the broker, reporting whether it was on it.
// Caller holds mu.
func (b *Broker) removeListenerLocked(l *listenSub) bool {
	before := len(b.listeners)
	b.listeners = slices.DeleteFunc(b.listeners, func(s *listenSub) bool { return s == l })
	return before != len(b.listeners)
}

// ListenBarrier returns once every broadcast already handed to THIS client's
// listeners has been handled — each listener's handler called on it and
// returned — or answers ctx's error when ctx ends first.
//
// THE TWIN OF THE NATS CLIENT'S OWN BARRIER (nats.Conn.Barrier), the one
// view a test has of a listener having caught up. Here a broadcast is
// handed to its listeners inside the Broadcast that sends it, so it is in
// their inboxes by the time this is called, and a marker behind it in each
// inbox is reached only once that handler has run on everything ahead. A
// listener whose loop has ended is passed. That a WITHDRAWN listener
// hears nothing more no later broadcast can fence, so the conformance
// suite reads it behind this.
func (q *Queue) ListenBarrier(ctx context.Context) error {
	q.broker.mu.Lock()
	var mine []*listenSub
	for _, l := range q.broker.listeners {
		if l.owner == q {
			mine = append(mine, l)
		}
	}
	q.broker.mu.Unlock()
	for _, l := range mine {
		passed := make(chan struct{})
		select {
		case l.inbox <- broadcastMsg{passed: passed}:
		case <-l.done:
			continue
		case <-ctx.Done():
			return fmt.Errorf("memory: listen barrier on %s: %w", l.pattern, ctx.Err())
		}
		select {
		case <-passed:
		case <-l.done:
		case <-ctx.Done():
			return fmt.Errorf("memory: listen barrier on %s: %w", l.pattern, ctx.Err())
		}
	}
	return nil
}

// run delivers l's messages one at a time until its registration ends.
func (l *listenSub) run() {
	defer close(l.done)
	for {
		select {
		case <-l.serving.Done():
			return
		case msg := <-l.inbox:
			if msg.passed != nil {
				close(msg.passed)
				continue
			}
			if !l.gate.Enter(l.serving) {
				return
			}
			l.deliver(msg)
			l.gate.Leave()
		}
	}
}

// deliver runs the handler on one message, turning a panic into a lost
// message: a broadcast reaches every listener on its subject, so one bad
// handler must cost its own message and nothing else.
func (l *listenSub) deliver(msg broadcastMsg) {
	defer func() {
		if r := recover(); r != nil {
			panics.Recovered(panics.ScopeQueue, r)
			log.Error("broadcast_listener_panicked", "pattern", l.pattern,
				"subject", msg.subject, "panic", fmt.Sprint(r))
		}
	}()
	l.handler(msg.subject, msg.payload)
}

// close ends l's delivery and waits, bounded by ctx, for a handler already
// running. Idempotent.
func (l *listenSub) close(ctx context.Context) error {
	// CANCELLED BEFORE THE WAIT, so the delivery loop takes nothing more.
	l.retire()
	if err := l.gate.Close(ctx); err != nil {
		return fmt.Errorf("a handler is still running: %w", err)
	}
	select {
	case <-l.done:
		return nil
	case <-ctx.Done():
		return errors.Join(errors.New("the delivery loop has not ended"), ctx.Err())
	}
}
