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
// and asks the broker again every two seconds or so ([jsprovision.ReadWith]), half as
// often as an idle seat pulls, and is answered as soon as a leader is.
const (
	firstLostCheck = time.Second
	mostLostCheck  = 10 * time.Second
)

// lossOf answers why the broker lost one pull, and nothing for one it may still hold.
type lossOf func(context.Context) (why string)

// lostPullCheck is a read's standing question whether the broker lost its pull. A nil
// one, for a pull that names no way to find out, is never due and finds nothing.
type lostPullCheck struct {
	ctx    context.Context //nolint:containedctx // the read's own, which ends its questions with it
	cancel context.CancelFunc
	lost   lossOf
	timer  *time.Timer
	wait   time.Duration
	found  chan string
}

// checkForLoss starts the check of the pull lost judges. It ends with
// [lostPullCheck.end].
func checkForLoss(ctx context.Context, lost lossOf) *lostPullCheck {
	if lost == nil {
		return nil
	}
	c := &lostPullCheck{lost: lost, wait: firstLostCheck, timer: time.NewTimer(firstLostCheck),
		found: make(chan string, 1)}
	c.ctx, c.cancel = context.WithCancel(ctx)
	return c
}

func (c *lostPullCheck) due() <-chan time.Time {
	if c == nil {
		return nil
	}
	return c.timer.C
}

func (c *lostPullCheck) answers() <-chan string {
	if c == nil {
		return nil
	}
	return c.found
}

// ask asks beside the read, so an answer to the pull, or a stop, ends it meanwhile.
func (c *lostPullCheck) ask() {
	go func(lost lossOf) { c.found <- lost(c.ctx) }(c.lost)
}

// again has the next question asked a doubled wait from now, of the pull lost judges.
func (c *lostPullCheck) again(lost lossOf) {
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
// SENT AGAIN ONLY WHERE THE LEADER SHOWS IT HOLDS NONE ([pullLead]): a second pull beside
// one still held is told `404` while the first one's message waits for its group, and a
// drain runs past that mail. That is all it costs where the leader had the pull after all:
// one sent while the connection was down, which the renewed one carries, one sent within
// an answer's way of the election, and one whose message its group is seconds in keeping.
func (q *Queue) pullLoss(key pullKey) func() lossOf {
	return func() lossOf {
		sent, renewed := time.Now(), q.nc.Stats().Reconnects
		var lead pullLead
		return func(ctx context.Context) string {
			if q.nc.Stats().Reconnects != renewed {
				return "the connection to the broker was renewed after it was sent"
			}
			info, err := q.consumerInfo(ctx, key.stream, key.consumer)
			return lead.lost(info, err, time.Since(sent))
		}
	}
}

// heldByNone is how many answers in a row must find no pull at a consumer's leader before
// the one asked about is lost. One is no proof: a pull whose message waits for its group
// is no longer counted either, which a group that keeps up ends long before the third, seven
// seconds after the pull. A seat whose read was lost hears nothing meanwhile.
const heldByNone = 3

// pullLead is what the questions about ONE pull have found of its consumer's leader: its
// name, and how many of the last answers in a row named no pull it holds.
type pullLead struct {
	name string
	none int
}

// lost judges one answer about the pull, sent age ago, and says why it is lost, or
// nothing for one its leader may hold. A question nobody answered says nothing, and ends
// the row.
//
// THE COUNT IS FOR A PULL LOST BETWEEN TWO BROKERS WHOSE LEAD STAYS, as their link breaks:
// no election and no renewed connection shows it.
//
// ONE READER A MAILBOX IS WHAT LETS THE LEADER'S COUNT SPEAK FOR ONE: only a seat's
// inbox and its lane are read this way, by the one attachment its lease admits. Another
// reader's pulls standing there would leave this one to the read's bound.
func (l *pullLead) lost(info *jetstream.ConsumerInfo, err error, age time.Duration) string {
	switch {
	case errors.Is(err, jetstream.ErrConsumerNotFound):
		return "the consumer is gone, which the next one is told"
	case err != nil:
		l.none = 0
		return ""
	case l.movedSince(info, age):
		return "the consumer's lead moved after it was sent"
	case info.NumWaiting > 0:
		l.none = 0
		return ""
	}
	if l.none++; l.none < heldByNone {
		return ""
	}
	return "the consumer's leader holds none"
}

// movedSince reports whether info's leader never heard the pull, sent age ago: it was
// elected since, or an earlier question about this pull found another. A consumer of one
// copy has no election to tell of.
//
// THE ORDER OF THE TWO, NO MARGIN: a pull sent after the election and before the leader
// listens is refused (`503`), never dropped. Age counts the answer's way back too, so one
// sent within that of the election goes out twice: it costs a drain that passes a message,
// where the other error costs a stall. The earlier question is for a leader cut off
// from its group, which takes pulls until it finds out, ten to twenty seconds and an
// election later; one that finds out before the first question leaves its pull to the
// count of [pullLead.lost].
func (l *pullLead) movedSince(info *jetstream.ConsumerInfo, age time.Duration) bool {
	if info.Cluster == nil || info.Cluster.LeaderSince == nil {
		return false
	}
	found := l.name
	l.name = info.Cluster.Leader
	return info.TimeStamp.Sub(*info.Cluster.LeaderSince) < age || (found != "" && found != l.name)
}
