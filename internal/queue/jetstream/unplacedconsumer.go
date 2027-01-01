package jetstream

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/jsprovision"
)

// UnplacedDomainConsumer is this node's reader of a log without a leader, for which the broker
// is asked nothing: a reader is kept on members that keep its log, so it has no leader either,
// and none can be made. The handle names no consumer, and refuses a fetch, until its loop
// places it ([DomainConsumer.ResumeAt]), as every run of that begins.
func (q *Queue) UnplacedDomainConsumer(stream, nodeID string) (*DomainConsumer, error) {
	if nodeID == "" {
		return nil, fmt.Errorf("jetstream: a domain consumer has no node id — " +
			"every data node reads the whole log, so the consumer is named " +
			"after the node and a shared name would deliver each record to " +
			"one of them")
	}
	return &DomainConsumer{q: q, stream: stream, name: domainConsumerName(stream, nodeID), unopened: true}, nil
}

// Placed is whether this handle names a consumer, which one opened while nobody led doesn't yet.
func (c *DomainConsumer) Placed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cons != nil
}

// openAt is an open's judgement ([Queue.DomainConsumer]) made by the loop, for a reader that the
// start left to it. cons is what the lookup found and err why it found none.
//
// BY THE BROKER'S OWN ACCOUNT of a consumer that an earlier process left, never by what this
// handle acknowledged ([DomainConsumer.standsAt]), which is nothing: one that was told of
// records past the checkpoint would be moved, and an acknowledgement still on its way would
// count for a record handed over again.
func (c *DomainConsumer) openAt(ctx context.Context, cons jetstream.Consumer, err error, after uint64) error {
	switch {
	case errors.Is(err, jetstream.ErrConsumerNotFound):
		if err = c.Reset(ctx, after); err == nil {
			c.q.log.InfoContext(ctx, "jetstream_domain_consumer_made", "stream", c.stream, "consumer", c.name,
				"checkpoint", after, "detail", "nobody led this log or its readers as the node started, so its reader is made now")
		}
	case err == nil:
		c.noteAcked(after)
		err = c.resumeAt(ctx, cons, after)
	}
	if err != nil {
		return fmt.Errorf("jetstream: open the domain consumer %s on %s: %w", c.name, c.stream, err)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.place != after+1 {
		// Kept where it stands, which is no failure of an open: the loop asks again before it fetches.
		return fmt.Errorf("jetstream: the domain consumer %s on %s is kept, and doesn't stand at %d yet", c.name, c.stream, after)
	}
	return nil
}

// refusal is err with what somebody has to change, where the broker refused a consumer for that.
func (c *DomainConsumer) refusal(err error) error {
	detail := jsprovision.ConsumerRefusal(c.stream, err)
	if jsprovision.NoApplicableLimit(err) {
		detail = jsprovision.NoApplicableLimitDetail(c.q.cfg.Replicas)
	}
	if detail == "" {
		return err
	}
	return fmt.Errorf("%w%s", err, detail)
}

// noLeaderWatch ends an open once the broker has answered for [resumeBound] that its reader's
// group, or the metadata group, has no leader, or that one made now would have none. The log is led then, and a start goes on
// without the reader: the loop asks for it again, each time for as long. SILENCE DOESN'T
// COUNT, nor does it end the count: it says nothing about who leads.
type noLeaderWatch struct {
	stop context.CancelFunc

	mu    sync.Mutex
	timer *time.Timer
	ended bool
}

// watchNoLeader is ctx as the watch may end it, and the watch.
func watchNoLeader(ctx context.Context) (context.Context, *noLeaderWatch) {
	ctx, stop := context.WithCancel(ctx)
	return ctx, &noLeaderWatch{stop: stop}
}

// heard is told how each request of the open ended, and hands that on. Nil watches nothing.
func (w *noLeaderWatch) heard(ctx context.Context, err error) error {
	if w == nil {
		return err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	switch {
	case leaderless(err):
		if w.timer == nil {
			w.timer = time.AfterFunc(resumeBound, w.end)
		}
	case !unsaid(ctx, err) && w.timer != nil && w.timer.Stop():
		w.timer = nil
	}
	return err
}

func (w *noLeaderWatch) end() {
	w.mu.Lock()
	w.ended = true
	w.mu.Unlock()
	w.stop()
}

// over is whether the watch ended the open.
func (w *noLeaderWatch) over() bool {
	if w == nil {
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.ended
}

// close ends the watch with the open.
func (w *noLeaderWatch) close() {
	w.mu.Lock()
	if w.timer != nil {
		w.timer.Stop()
	}
	w.mu.Unlock()
	w.stop()
}

// leaderless is whether err says that a reader has no leader, or would have none: one is made only where a majority of the
// members that keep its log run, and the log's old leader answers on for some seconds once they don't.
func leaderless(err error) bool {
	return jsprovision.Leaderless(err) || jsprovision.Unplaceable(err)
}

// unsaid is whether err is a request's that nobody answered, one called off or out of its caller's time among them.
func unsaid(ctx context.Context, err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || jsprovision.Unanswered(ctx, err)
}
