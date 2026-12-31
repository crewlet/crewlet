package jetstream

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/topics"
)

// hearing is how this client hears of the letters one mailbox stream stores, for
// everyone on it who listens to one of its mailboxes ([Queue.Hear]). The stream's
// leader says each letter again, with its sequence ([streamSpec]'s heard), and
// nobody keeps that: a client whose link is down misses it, and a leader that is
// only just elected may leave it unsaid.
//
// SO IT HEARS OF THE WHOLE STREAM AND COUNTS, where a subscription for each mailbox
// couldn't tell that one was missed. A sequence that skips says so at once, and the
// leader's last sequence, asked for every so often, where nothing came after it. No
// one knows which mailbox a missed letter is in, so everyone who listens is called.
type hearing struct {
	stream string
	log    *slog.Logger
	// last asks the stream's leader for its last sequence, every so often.
	last  func(context.Context) (uint64, error)
	every time.Duration
	// settle is how long the word of a letter that the leader has may still be on its
	// way here.
	settle time.Duration

	subs []*nats.Subscription
	stop context.CancelFunc
	done chan struct{}

	mu sync.Mutex
	// at is the last letter this client heard of, or the leader's last where it had
	// a later one: zero before either, so the first word of a stream with letters
	// calls everyone.
	at      uint64
	hearers map[*hearer]struct{}
}

// hearer is one [Queue.Hear], whose calls are made one at a time on a goroutine of
// its own: one that is slow holds up nobody else's.
type hearer struct {
	subjects []string
	// due holds one call at most: what is stored while one runs is in the next.
	due  chan struct{}
	stop context.CancelFunc
	done chan struct{}
}

// call has h's function called, once however often it is due before it is.
func (h *hearer) call() {
	select {
	case h.due <- struct{}{}:
	default:
	}
}

// heard takes the stream's word that it stored a letter.
func (s *hearing) heard(msg *nats.Msg) {
	seq, err := strconv.ParseUint(msg.Header.Get(jetstream.SequenceHeader), 10, 64)
	s.mu.Lock()
	defer s.mu.Unlock()
	missed := err != nil || seq > s.at+1
	if missed {
		s.log.Debug("mailbox_letters_missed", "stream", s.stream, "heard_to", s.at, "stored_to", seq)
	}
	s.at = max(s.at, seq)
	for h := range s.hearers {
		if missed || slices.Contains(h.subjects, msg.Subject) {
			h.call()
		}
	}
}

// heardTo is the last letter this client knows of.
func (s *hearing) heardTo() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.at
}

// look asks the leader how far the stream is and calls everyone where this client
// hasn't heard that far, or where the stream was made anew and counts from its start.
func (s *hearing) look(ctx context.Context) {
	before := s.heardTo()
	last, err := s.last(ctx)
	if err != nil {
		return // The link or the leader is away. What was stored meanwhile, the next look finds.
	}
	if last > s.heardTo() {
		// MISSED, OR STILL ON ITS WAY: judged a moment later, or a company with steady
		// mail would have every busy seat's mail read at every look.
		select {
		case <-time.After(s.settle):
		case <-ctx.Done():
			return
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if last <= s.at && last >= before {
		return
	}
	s.log.DebugContext(ctx, "mailbox_letters_missed", "stream", s.stream, "heard_to", s.at, "stored_to", last)
	s.at = last
	for h := range s.hearers {
		h.call()
	}
}

// watch looks at once and then every so often, until ctx ends.
func (s *hearing) watch(ctx context.Context) {
	defer close(s.done)
	tick := time.NewTicker(s.every)
	defer tick.Stop()
	for {
		s.look(ctx)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// hearings is a client's hearings by their stream, each there while somebody listens.
type hearings struct {
	mu       sync.Mutex
	byStream map[string]*hearing
}

// Hear calls h after a letter was stored on topic or its lane, whoever published it.
func (q *Queue) Hear(ctx context.Context, topic string, h func()) (queue.Unsubscribe, error) {
	if h == nil {
		return nil, ErrNilHandler
	}
	subjects, err := queue.HeardOn(topic)
	if err != nil {
		return nil, err
	}
	// ITS OWN LIFETIME, for the reason Listen keeps one: the caller's context is the
	// call's, and the calls of h go on after it.
	serving, stop := context.WithCancel(context.WithoutCancel(ctx))
	one := &hearer{subjects: subjects, due: make(chan struct{}, 1), stop: stop, done: make(chan struct{})}
	stream, err := q.join(ctx, topic, one)
	if err != nil {
		stop()
		return nil, fmt.Errorf("hear of the mail on %s: %w", topic, err)
	}
	go func() {
		defer close(one.done)
		for {
			select {
			case <-serving.Done():
				return
			case <-one.due:
				q.tell(topic, h)
			}
		}
	}()
	withdraw := func(ctx context.Context) error {
		q.leave(stream, one)
		select {
		case <-one.done:
			return nil
		case <-ctx.Done():
			return fmt.Errorf("stop hearing of the mail on %s: a call is still running: %w", topic, ctx.Err())
		}
	}
	// FLUSHED BEFORE RETURNING, for Serve's reason: a letter stored right after the
	// call would otherwise race past the interest.
	if err := flush(ctx, q.nc); err != nil {
		return nil, errors.Join(fmt.Errorf("hear of the mail on %s: register the subscription: %w", topic,
			q.brokerFailed(ctx, err)), withdraw(context.WithoutCancel(ctx)))
	}
	return withdraw, nil
}

// tell calls h, who listens to topic, once. A panic loses that call and no later one.
func (q *Queue) tell(topic string, h func()) {
	defer q.listenerPanicked(topic, topic)
	h()
}

// join adds one to the hearing of topic's stream, begun by the first who listens, and
// names that stream.
func (q *Queue) join(ctx context.Context, topic string, one *hearer) (string, error) {
	q.hearings.mu.Lock()
	defer q.hearings.mu.Unlock()
	// ASKED UNDER THE LOCK that a stop ends every hearing under ([Queue.endHearings]),
	// after it closed the client: what is begun here is ended there.
	if q.isClosed() {
		return "", ErrClosed
	}
	spec, err := specForSubject(topic, q.cfg.EventRetention)
	if err != nil {
		return "", err
	}
	s := q.hearings.byStream[spec.name]
	if s == nil {
		if s, err = q.beginHearing(ctx, spec); err != nil {
			return "", err
		}
		if q.hearings.byStream == nil {
			q.hearings.byStream = map[string]*hearing{}
		}
		q.hearings.byStream[spec.name] = s
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hearers[one] = struct{}{}
	return spec.name, nil
}

// beginHearing hears of every letter of spec's stream, and looks at it every
// [watchTiming]'s recheck: a feed's heartbeat, so what a cut link hid is heard of as
// soon after it as a feed goes on. A tenth of that is the moment a letter's word may
// take longer than the leader's answer, which sets out after it: 500 ms.
//
// SUBSCRIBED BEFORE IT ASKS, so a letter stored in between is one that was missed.
func (q *Queue) beginHearing(ctx context.Context, spec streamSpec) (*hearing, error) {
	leader, err := jsapi.NewLeader(q.js, spec.name)
	if err != nil {
		return nil, err
	}
	watching, stop := context.WithCancel(context.WithoutCancel(ctx))
	every := q.feeding().recheck
	s := &hearing{stream: spec.name, log: q.log, every: every, settle: every / 10, stop: stop,
		done: make(chan struct{}), hearers: map[*hearer]struct{}{},
		last: func(ctx context.Context) (uint64, error) {
			info, err := leader.Info(ctx)
			if err != nil {
				return 0, err
			}
			return info.State.LastSeq, nil
		}}
	for _, subject := range spec.subjects {
		sub, err := q.nc.Subscribe(topics.HeardPrefix+subject, s.heard)
		if err != nil {
			s.end()
			return nil, q.brokerFailed(ctx, err)
		}
		s.subs = append(s.subs, sub)
	}
	go s.watch(watching)
	return s, nil
}

// end has s hear and look no more.
func (s *hearing) end() {
	for _, sub := range s.subs {
		_ = sub.Unsubscribe() // Refused only where the connection has closed, and it with it.
	}
	s.stop()
}

// leave takes one off its stream's hearing, and ends that with the last who listens.
func (q *Queue) leave(stream string, one *hearer) {
	one.stop()
	q.hearings.mu.Lock()
	defer q.hearings.mu.Unlock()
	s := q.hearings.byStream[stream]
	if s == nil {
		return
	}
	s.mu.Lock()
	delete(s.hearers, one)
	left := len(s.hearers)
	s.mu.Unlock()
	if left == 0 {
		s.end()
		delete(q.hearings.byStream, stream)
	}
}

// endHearings ends every hearing with the client, before the connection they look over
// closes. A call that runs is not waited for, as no broadcast listener's is.
func (q *Queue) endHearings(ctx context.Context) {
	q.hearings.mu.Lock()
	ended := q.hearings.byStream
	q.hearings.byStream = nil
	q.hearings.mu.Unlock()
	for _, s := range ended {
		s.end()
		s.mu.Lock()
		for h := range s.hearers {
			h.stop()
		}
		s.mu.Unlock()
	}
	for _, s := range ended {
		select {
		case <-s.done:
		case <-ctx.Done():
			return
		}
	}
}
