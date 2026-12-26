package memory

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/crewlet/crewlet/internal/panics"
	"github.com/crewlet/crewlet/internal/queue"
)

// serveSub is one client's registration as an answerer on a subject.
//
// Registered on the BROKER rather than on the client, for the reason
// [Queue.SubscribeStream] gives for the same choice: a scatter is a broker
// fact, and a twin where one client's ask could not reach another client's
// server would model a fleet in which the fan-out never leaves the node.
type serveSub struct {
	owner   *Queue
	subject string
	answer  queue.AnswerFunc

	// serving is the ANSWERER's context, cancelled when its registration
	// ends — which is what the contract hands an answerer, and what the
	// real backend hands it. This twin used to pass the asker's instead,
	// so an answer here ended when its asker left and one on the broker
	// ran on, and a case written against one taught nothing about the
	// other.
	serving context.Context
	retire  context.CancelFunc

	// gate bounds the answers in flight and is what a withdrawal waits
	// on — the contract's rule, in the one implementation both backends
	// share.
	gate *queue.AnswerGate
}

// Serve makes this client one of subject's answerers.
func (q *Queue) Serve(ctx context.Context, subject string, answers int,
	h queue.AnswerFunc) (queue.Unsubscribe, error) {

	if h == nil {
		return nil, ErrNilHandler
	}
	if subject == "" {
		return nil, ErrEmptySubject
	}
	// THE REAL BACKEND'S BOUND on the requests waiting for a slot, its
	// subscription's pending defaults, so the twin drops where it does.
	gate, err := queue.NewServeGate(answers, nats.DefaultSubPendingMsgsLimit, nats.DefaultSubPendingBytesLimit)
	if err != nil {
		return nil, fmt.Errorf("memory: serve %s: %w", subject, err)
	}
	serving, retire := context.WithCancel(context.WithoutCancel(ctx))
	sub := &serveSub{owner: q, subject: subject, answer: h,
		serving: serving, retire: retire, gate: gate}
	q.broker.mu.Lock()
	if q.notStartedLocked() {
		q.broker.mu.Unlock()
		retire()
		return nil, ErrNotStarted
	}
	if q.broker.down {
		q.broker.mu.Unlock()
		return nil, ErrBrokerDown
	}
	q.broker.servers = append(q.broker.servers, sub)
	q.broker.mu.Unlock()
	log.Debug("scatter_server_added", "subject", subject)

	return func(ctx context.Context) error {
		// SHUT FIRST, so nothing it holds waiting is answered after the
		// withdrawal ([queue.AnswerGate.Shut]).
		sub.gate.Shut()
		q.broker.mu.Lock()
		before := len(q.broker.servers)
		q.broker.servers = slices.DeleteFunc(q.broker.servers,
			func(s *serveSub) bool { return s == sub })
		removed := before != len(q.broker.servers)
		q.broker.mu.Unlock()
		// CANCELLED BEFORE THE WAIT, so an answer watching its context
		// returns now rather than finishing work nobody will read.
		sub.retire()
		if err := sub.gate.Close(ctx); err != nil {
			return fmt.Errorf("memory: stop serving %s: answers still in "+
				"flight: %w", subject, err)
		}
		if removed {
			log.Debug("scatter_server_removed", "subject", subject)
		}
		return nil
	}, nil
}

// Answering reports, of THIS client's registrations on subject, the answers
// they are running and the requests they are holding for a slot — the sum of
// their gates' [queue.AnswerGate.Occupancy].
//
// Reported so the conformance suite can see a registration's bound hold a
// request: here a request waits for a slot in the gate's queue, where nothing
// else this twin exports can see it.
func (q *Queue) Answering(subject string) (running, waiting int) {
	q.broker.mu.Lock()
	var gates []*queue.AnswerGate
	for _, s := range q.broker.servers {
		if s.owner == q && s.subject == subject {
			gates = append(gates, s.gate)
		}
	}
	q.broker.mu.Unlock()
	for _, g := range gates {
		r, w := g.Occupancy()
		running, waiting = running+r, waiting+w
	}
	return running, waiting
}

// Ask scatters one request and collects what answers.
//
// # Concurrently, unlike every other dispatch in this twin
//
// The twin dispatches inline everywhere else, and the suite is written to
// tolerate that. Here it may not: a serial scatter takes the SUM of the
// answerers' latencies where a broker takes the MAX, so a deadline that bounds
// the real backend's ask would not bound this one, and the two would disagree
// about the one thing this verb promises — that an ask costs at most the time
// its caller gave it. An answerer that ignores its context would additionally
// make every later answerer unreachable rather than merely itself.
func (q *Queue) Ask(ctx context.Context, subject string, request []byte, want int) ([][]byte, error) {
	replies := [][]byte{}
	err := q.AskEach(ctx, subject, request, func(reply []byte) bool {
		replies = append(replies, reply)
		return want <= 0 || len(replies) < want
	})
	if err != nil {
		return nil, err
	}
	if len(replies) == 0 {
		return nil, nil
	}
	return replies, nil
}

// AskEach scatters one request and hands each reply to each as it arrives,
// until ctx is done, every answerer has answered or each answers false.
// Concurrently, for [Queue.Ask]'s reason.
func (q *Queue) AskEach(ctx context.Context, subject string, request []byte, each func(reply []byte) bool) error {
	if subject == "" {
		return ErrEmptySubject
	}
	if len(request) > queue.MaxPayloadBytes {
		return fmt.Errorf("memory: ask %s: %d bytes exceeds the %d-byte limit: %w",
			subject, len(request), queue.MaxPayloadBytes, queue.ErrTooLarge)
	}
	q.broker.mu.Lock()
	if q.notStartedLocked() {
		q.broker.mu.Unlock()
		return ErrNotStarted
	}
	if q.broker.down {
		// REFUSED, as the real backend refuses a request it cannot send
		// rather than buffering it — see [queue.EventQueue.Ask].
		q.broker.mu.Unlock()
		return ErrBrokerDown
	}
	servers := make([]*serveSub, 0, len(q.broker.servers))
	for _, s := range q.broker.servers {
		if s.subject == subject {
			servers = append(servers, s)
		}
	}
	q.broker.mu.Unlock()
	if len(servers) == 0 {
		return fmt.Errorf("memory: ask %s: %w", subject, queue.ErrNobodyServes)
	}

	// THE REQUEST REACHES EVERY SERVER NOW, and its arrival is stamped
	// before any wait for a slot, as the real backend's callback stamps it.
	arrived := time.Now()
	answers := make(chan []byte, len(servers))
	var wg sync.WaitGroup
	// silent says a server took the request and answered nothing, which no broker
	// tells the asker: it waits its deadline out, as for a server that is slow. Only
	// a subject NOBODY serves ends an ask at once.
	var silent atomic.Bool
	for _, s := range servers {
		wg.Add(1)
		// HELD FOR A SLOT IN THE GATE, in arrival order, whether or not
		// its asker still waits: a request queues past the cap rather than
		// drops, up to the real backend's bound, exactly as on the broker.
		// THE ANSWERER'S CONTEXT, which the contract hands an answerer: the
		// asker's deadline bounds the collection below, never the answer —
		// see [serveSub.serving].
		err := s.gate.Offer(arrived, len(request), func(arrived time.Time) { //nolint:contextcheck // as above
			defer wg.Done()
			answering, replied := queue.Replying(queue.Arriving(s.serving, arrived))
			reply, err := s.call(answering, request)
			if err != nil {
				silent.Store(true)
				replied()
				// AN ERROR ANSWERS NOTHING, which is the same
				// fact as a server that was down — see
				// [queue.AnswerFunc].
				log.Debug("scatter_answer_failed",
					"subject", subject, "error", err.Error())
				return
			}
			// THE REPLY WRITTEN, then what the answer holds of the
			// node's answer budget given back ([queue.Replying]).
			answers <- reply
			replied()
		}, wg.Done) // DROPPED BY A WITHDRAWAL: the scatter stops waiting on it
		if err != nil {
			wg.Done()
			queue.LogDropped(log, subject, err)
		}
	}
	// Closed by a goroutine of its own rather than after the loop, because
	// the collection below has to be able to leave on its deadline while
	// answerers are still running.
	go func() { wg.Wait(); close(answers) }()

	for {
		select {
		case reply, open := <-answers:
			if !open {
				if silent.Load() {
					<-ctx.Done()
				}
				return nil
			}
			if !each(reply) {
				return nil
			}
		case <-ctx.Done():
			// WHAT ARRIVED, NOT AN ERROR. A deadline reached
			// mid-scatter is the ordinary outcome this verb is
			// written for, and only the caller knows what a
			// missing answer costs it. ALL OF WHAT ARRIVED: with
			// a reply and the deadline both here, the select above
			// takes either, so the replies here now are read out.
			for range len(answers) {
				if !each(<-answers) {
					return nil
				}
			}
			return nil
		}
	}
}

// ErrEmptySubject is returned by the scatter verbs for a subject nobody could
// serve.
var ErrEmptySubject = errors.New("memory: empty scatter subject")

// call runs one answerer, turning a panic into a failure to answer.
//
// A PANICKING ANSWERER MUST NOT TAKE THE ASKER DOWN, on the reasoning
// [queue.LogListenerPanic] carries for a publish listener: a scatter reaches
// every process on the subject, so one bad answerer would otherwise fail every
// ask in the fleet rather than its own.
func (s *serveSub) call(ctx context.Context, request []byte) (reply []byte, err error) {
	defer func() {
		if r := recover(); r != nil {
			panics.Recovered(panics.ScopeQueue, r)
			err = fmt.Errorf("memory: scatter answerer on %s panicked: %v", s.subject, r)
		}
	}()
	reply, err = s.answer(ctx, request)
	if err == nil && len(reply) > queue.MaxPayloadBytes {
		// A REPLY OVER THE CEILING NEVER ARRIVES, which is what the real
		// broker does with one: the client refuses to publish it and the
		// asker sees an answerer that did not answer. Delivering it here
		// would certify an answerer whose every large reply is lost in
		// production — the ceiling is a CONTRACT number precisely so a
		// payload this twin accepts is one the broker accepts.
		return nil, fmt.Errorf("memory: reply on %s is %d bytes, over the %d-byte limit: %w",
			s.subject, len(reply), queue.MaxPayloadBytes, queue.ErrTooLarge)
	}
	return reply, err
}
