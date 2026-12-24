package jetstream

import (
	"context"
	"errors"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

// firstLostCheck is how long a read of what a consumer holds now goes unanswered
// before it asks whether its pull was lost, and mostLostCheck what the doubling wait
// between two such questions grows to. An answer takes a round trip, so a second is
// silence; ten bound what a lead that moves late in a stall costs, at one info each.
//
// THE WAIT GROWS ONLY WHERE A LEADER ANSWERS. While nobody leads, one question stands
// and asks the broker again about each second ([jsprovision.ReadWith]), as often as an
// idle seat pulls, and is answered as soon as a leader is.
const (
	firstLostCheck = time.Second
	mostLostCheck  = 10 * time.Second
)

// lostPullCheck is a read's standing question whether the broker lost its pull. A nil
// one, for a pull that names no way to find out, is never due and finds nothing.
type lostPullCheck struct {
	ctx    context.Context //nolint:containedctx // the read's own, which ends its questions with it
	cancel context.CancelFunc
	lost   func(context.Context) bool
	timer  *time.Timer
	wait   time.Duration
	found  chan bool
}

// checkForLoss starts the check of the pull lost judges. It ends with
// [lostPullCheck.end].
func checkForLoss(ctx context.Context, lost func(context.Context) bool) *lostPullCheck {
	if lost == nil {
		return nil
	}
	c := &lostPullCheck{lost: lost, wait: firstLostCheck, timer: time.NewTimer(firstLostCheck),
		found: make(chan bool, 1)}
	c.ctx, c.cancel = context.WithCancel(ctx)
	return c
}

func (c *lostPullCheck) due() <-chan time.Time {
	if c == nil {
		return nil
	}
	return c.timer.C
}

func (c *lostPullCheck) answers() <-chan bool {
	if c == nil {
		return nil
	}
	return c.found
}

// ask asks beside the read, so an answer to the pull, or a stop, ends it meanwhile.
func (c *lostPullCheck) ask() {
	go func(lost func(context.Context) bool) { c.found <- lost(c.ctx) }(c.lost)
}

// again has the next question asked a doubled wait from now, of the pull lost judges.
func (c *lostPullCheck) again(lost func(context.Context) bool) {
	c.lost = lost
	c.wait = min(2*c.wait, mostLostCheck)
	c.timer.Reset(c.wait)
}

// end stops the check, and a question still out by its context: not waited for, since
// a read's caller is a stop or a hold as often as an answer.
func (c *lostPullCheck) end() {
	if c == nil {
		return
	}
	c.timer.Stop()
	c.cancel()
}

// pullLoss is how a pull of key's consumer finds out that the broker lost it: called as
// one is sent, it answers the question about that one.
//
// A LEADER THAT STOPS LEADING DROPS PULLS IN SILENCE: the ones it had registered hear
// `409 Leadership Change`, one it had only received hears nothing (setLeader in
// nats-server's consumer.go). So does a pull on the wire as this connection breaks.
//
// ONLY A PULL ITS LEADER NEVER HEARD ([pullLead]). A second pull beside one still held is
// told `404` while the first one's message waits for its group, and a drain would run past
// that mail. Not seen, and left to the read's bound: a pull lost between two brokers whose
// lead stays, and one to a consumer of a single copy whose broker restarts.
func (q *Queue) pullLoss(key pullKey) func() func(context.Context) bool {
	return func() func(context.Context) bool {
		sent, renewed := time.Now(), q.nc.Stats().Reconnects
		var lead pullLead
		return func(ctx context.Context) bool {
			why := "the connection to the broker was renewed after it was sent"
			if q.nc.Stats().Reconnects == renewed {
				info, err := q.consumerInfo(ctx, key.stream, key.consumer)
				switch {
				case errors.Is(err, jetstream.ErrConsumerNotFound):
					why = "the consumer is gone, which the next one is told"
				case err != nil || !lead.movedSince(info, time.Since(sent)):
					return false
				default:
					why = "the consumer's lead moved after it was sent"
				}
			}
			q.log.InfoContext(ctx, "pull_sent_again", "stream", key.stream, "consumer", key.consumer,
				"after", time.Since(sent).String(), "detail", "the broker lost a read of what the "+
					"mailbox holds: "+why)
			return true
		}
	}
}

// pullLead is the leader the questions about one pull have found.
type pullLead struct{ name string }

// movedSince reports whether info's leader never heard the pull, sent age ago: it was
// elected since, or an earlier question about this pull found another. A consumer of one
// copy has no election to tell of.
//
// THE ORDER OF THE TWO, NO MARGIN: a pull sent after the election and before the leader
// listens is refused (`503`), never dropped, and both of the leader's instants are its own
// clock's. The earlier question is for a leader cut off from its group, which takes pulls
// until it finds out, ten to twenty seconds and an election later; one that finds out
// before the first question leaves its pull to the read's bound.
func (l *pullLead) movedSince(info *jetstream.ConsumerInfo, age time.Duration) bool {
	if info.Cluster == nil || info.Cluster.LeaderSince == nil {
		return false
	}
	found := l.name
	l.name = info.Cluster.Leader
	return info.TimeStamp.Sub(*info.Cluster.LeaderSince) < age || (found != "" && found != l.name)
}
