package screen

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/queue/topics"
)

// Broadcaster is the broker's broadcast verb, the one a node sends its hubs'
// screens on: internal/queue's Broadcast, at most once and never held by a
// listener that lags.
type Broadcaster interface {
	Broadcast(ctx context.Context, subject string, payload []byte) error
}

// PublisherOptions are what a node's publisher sends with.
type PublisherOptions struct {
	// Broker is the node's queue. Required.
	Broker Broadcaster
	// Wires are the node's ([NewWires]). Required.
	Wires *Wires
	// Now is the clock a message's validity is counted on; nil is the wall
	// clock.
	Now func() time.Time
}

// ErrNoPublisher is a hub asked for without its node's publisher.
var ErrNoPublisher = errors.New("screen: a hub is watched through its node's publisher, and none was handed")

// errPublisherOptions is a publisher asked for without a broker or wires.
var errPublisherOptions = errors.New("screen: a publisher sends on its node's broker, sealed with its " +
	"node's wires, and PublisherOptions.Broker and PublisherOptions.Wires are both required")

// Publisher sends what a node's watched hubs broadcast (the package doc's
// "What leaves the holder"): one sender a watched hub, each a goroutine the
// publisher counts, and [Publisher.Close] ends them all. One a node, handed to
// every hub there. Safe for concurrent use.
type Publisher struct {
	broker Broadcaster
	wires  *Wires
	now    func() time.Time
	// base is every sender's lifetime, ended by Close.
	base context.Context
	end  context.CancelFunc

	mu      sync.Mutex
	closing bool
	senders map[*sender]struct{}
	running sync.WaitGroup
}

// NewPublisher builds a node's publisher, refusing one with no broker or no
// wires.
func NewPublisher(o PublisherOptions) (*Publisher, error) {
	if o.Broker == nil || o.Wires == nil {
		return nil, errPublisherOptions
	}
	now := o.Now
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}
	base, end := context.WithCancel(context.Background())
	return &Publisher{broker: o.Broker, wires: o.Wires, now: now, base: base, end: end,
		senders: map[*sender]struct{}{}}, nil
}

// Close stops every sender, a teardown's last word for the hubs on the node:
// first it marks itself closing, so a sender drops the frame and the view it
// still holds; then it sends itself, under ctx's values but never its
// cancellation, every `closed` a sender still holds, since a hub closed as its
// seat was released hands its `closed` to a sender that may not have run;
// only then does it cancel the senders and wait for them. Safe to call more
// than once.
func (p *Publisher) Close(ctx context.Context) {
	p.mu.Lock()
	if p.closing {
		p.mu.Unlock()
		p.running.Wait()
		return
	}
	p.closing = true
	var last []held
	for s := range p.senders {
		if s.closed != nil {
			last = append(last, held{subject: s.subject, message: *s.closed})
			s.closed = nil
		}
	}
	p.mu.Unlock()
	sendCtx := context.WithoutCancel(ctx)
	for _, c := range last {
		p.send(sendCtx, c.subject, c.message)
	}
	p.end()
	p.running.Wait()
}

// held is a `closed` the publisher took from a sender to send itself.
type held struct {
	subject string
	message liveMessage
}

// start begins hub h's sender, nil once the publisher is closing: a hub
// watched then broadcasts nothing. Called under h's lock.
func (p *Publisher) start(h *Hub) *sender {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closing {
		return nil
	}
	ctx, cancel := context.WithCancel(p.base)
	s := &sender{pub: p, hub: h, subject: topics.BrowserLive(h.launch), wake: make(chan struct{}, 1),
		cancel: cancel}
	p.senders[s] = struct{}{}
	p.running.Add(1)
	go s.run(ctx)
	return s
}

// send seals m, valid for [liveValidity] from now, and broadcasts it on
// subject. A failure is logged and dropped: a follower that misses a message
// sees the gap in its numbers and asks the holder again.
func (p *Publisher) send(ctx context.Context, subject string, m liveMessage) {
	m.Until = p.now().Add(liveValidity)
	sealed, err := p.wires.frames.Seal(m)
	if err != nil {
		log.ErrorContext(ctx, "executor_browser_screen_not_sealed", "launch_id", m.LaunchID.String(), "hub", m.Hub,
			"n", m.N, "kind", string(m.Kind), "error", err)
		return
	}
	if err := p.broker.Broadcast(ctx, subject, sealed); err != nil {
		log.DebugContext(ctx, "executor_browser_screen_not_sent", "launch_id", m.LaunchID.String(), "hub", m.Hub,
			"n", m.N, "kind", string(m.Kind), "error", err,
			"detail", "a follower that misses it sees the gap in its numbers and asks the seat's holder again")
	}
}

// sender broadcasts one watched hub's newest view and frame, each taken from
// the hub as it is sent, so a slow broker costs older frames, never the box's
// post. Started by the hub's first lease, stopped by its last, or by its close
// once it has sent `closed`.
type sender struct {
	pub     *Publisher
	hub     *Hub
	subject string
	// wake says the hub has something new, or its `closed`.
	wake   chan struct{}
	cancel context.CancelFunc
	// closed is the hub's `closed`, handed over once; under pub.mu, so
	// exactly one of this sender and [Publisher.Close] sends it.
	closed *liveMessage
}

// poke wakes the sender, never waiting: one wake covers every change since.
func (s *sender) poke() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// hand gives the sender its hub's `closed` and wakes it; dropped once the
// publisher is closing, whose senders are ending. Called under the hub's lock,
// and never waits on the broker.
func (s *sender) hand(m liveMessage) {
	s.pub.mu.Lock()
	defer s.pub.mu.Unlock()
	if s.pub.closing {
		return
	}
	s.closed = &m
	s.poke()
}

// stop ends the sender, dropping what it holds: its hub's last lease ended.
// Called under the hub's lock.
func (s *sender) stop() { s.cancel() }

// next is the sender's `closed` where its hub handed one, taken from it, and
// whether the publisher is closing.
func (s *sender) next() (*liveMessage, bool) {
	s.pub.mu.Lock()
	defer s.pub.mu.Unlock()
	closed := s.closed
	s.closed = nil
	return closed, s.pub.closing
}

// forget takes the sender off its publisher's: it has ended, and holds nothing
// a close could send.
func (s *sender) forget() {
	s.pub.mu.Lock()
	defer s.pub.mu.Unlock()
	delete(s.pub.senders, s)
}

// run sends what its hub has new on every wake, its `closed` before anything
// else and then nothing more, until its lifetime ends; it takes nothing once
// that has ended, a `closed` included, which a close took first.
func (s *sender) run(ctx context.Context) {
	defer s.pub.running.Done()
	defer s.forget()
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.wake:
		}
		for ctx.Err() == nil {
			closed, closing := s.next()
			if closed != nil {
				s.pub.send(context.WithoutCancel(ctx), s.subject, *closed)
				return
			}
			if closing {
				return
			}
			m, ok := s.hub.next(s)
			if !ok {
				break
			}
			s.pub.send(ctx, s.subject, m)
		}
	}
}
