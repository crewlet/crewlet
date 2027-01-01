package jetstream

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/topics"
)

// Peer returns a second client on the same broker: another node of the fleet,
// in this process, as a fleet test needs. The embedded server and its clients
// are separate things, as in a real fleet where each node dials the cluster.
//
// The peer does not own the broker: stopping it leaves the server running for
// every other client. Nor does it inherit this client's node, which would name
// the wrong origin on everything it sent; it names itself through opts.
func (q *Queue) Peer(ctx context.Context, opts ...queue.Option) (*Queue, error) {
	return newQueueOn(ctx, q.cfg, q.embedded, false, queue.Resolve(opts...))
}

// Backlog reads the mail a subscription holds without consuming it
// ([queue.EventQueue.Backlog]): each mailbox from its group's ack floor on
// ([Queue.mailFrom]), the lane's first, at most limit. From the ack floor, so it
// can return mail above the floor already acked, or past what the consumer
// delivered where all it has unacknowledged is aside here: aside mail pins the
// floor for hours, read past ([asideHeld]).
//
// SIZED FROM THE STREAM, NEVER FROM THE GROUP'S CONSUMER: the stream stores and
// acks a publish before that consumer's pending count catches up, so a read
// sized from it answers "no mail" for mail that is there. The conformance suite
// asserts absences with no wait, so a lagging view would blame the operation
// under test.
func (q *Queue) Backlog(ctx context.Context, topic, group string, limit int) ([]*events.Event, error) {
	if err := queue.CheckBacklogLimit(limit); err != nil {
		return nil, err
	}
	return q.backlogFor(ctx, topic, group, limit, q.heldOf(attachKey{topic, group}))
}

// backlogFor is [Queue.Backlog] read over q's connection for the client whose
// hand aside describes: this client's own, or, in this package's tests, the
// client under test read beside it.
func (q *Queue) backlogFor(ctx context.Context, topic, group string, limit int, aside asideHeld) (
	[]*events.Event, error) {
	evs, _, err := q.backlogFrom(ctx, topic, group, queue.MailPlace{}, limit, aside)
	return evs, err
}

// BacklogFrom reads on from a place ([queue.EventQueue.BacklogFrom]): each mailbox's is the
// stream sequence of the last letter answered, which a letter keeps however often it is handed back.
func (q *Queue) BacklogFrom(ctx context.Context, topic, group string, from queue.MailPlace, limit int) (
	[]*events.Event, queue.MailPlace, error) {
	if err := queue.CheckBacklogLimit(limit); err != nil {
		return nil, from, err
	}
	return q.backlogFrom(ctx, topic, group, from, limit, q.heldOf(attachKey{topic, group}))
}

// backlogFrom is [Queue.BacklogFrom] for the client whose hand aside describes.
func (q *Queue) backlogFrom(ctx context.Context, topic, group string, from queue.MailPlace, limit int,
	aside asideHeld) ([]*events.Event, queue.MailPlace, error) {

	stream, err := q.streamFor(ctx, topic)
	if err != nil {
		return nil, from, err
	}
	var out []*events.Event
	var undecoded []queue.UndecodedLetter
	next := from
	read := func(mailbox string, place *uint64, inHand int) error {
		room := limit - len(out) - len(undecoded)
		if room <= 0 {
			return nil
		}
		held, err := q.backlogOf(ctx, stream, mailbox, consumerName(mailbox, group), *place, room, aside, inHand)
		if err != nil {
			return q.brokerFailed(ctx, err)
		}
		for _, l := range held {
			if *place = l.seq; l.undecoded != nil {
				undecoded = append(undecoded, queue.UndecodedLetter{Subject: mailbox, Place: l.seq, Err: l.undecoded})
				continue
			}
			out = append(out, l.ev)
		}
		return nil
	}
	if queue.HasLane(topic) {
		if err := read(queue.LaneOf(topic), &next.Lane, aside.lane); err != nil {
			return nil, from, err
		}
	}
	if err := read(topic, &next.Own, aside.background); err != nil {
		return nil, from, err
	}
	if len(undecoded) > 0 {
		return out, next, &queue.UndecodedError{Letters: undecoded}
	}
	return out, next, nil
}

// Waiting reports what a subscription holds that no handler of this client is
// running on ([queue.EventQueue.Waiting]).
//
// From each mailbox consumer's own state: undelivered plus delivered and
// unacknowledged, less what this client's handlers are running on
// ([attachment.running]). One fetched and not yet dispatched, or handed back
// for redelivery, stays counted. Consumer state trails a publish by a moment,
// which a display can carry and a decision could not.
func (q *Queue) Waiting(ctx context.Context, topic, group string) (queue.Waiting, error) {
	stream, err := q.streamFor(ctx, topic)
	if err != nil {
		return queue.Waiting{}, err
	}
	background, err := q.unfinished(ctx, stream, consumerName(topic, group))
	if err != nil {
		return queue.Waiting{}, err
	}
	var priority int
	if queue.HasLane(topic) {
		lane := queue.LaneOf(topic)
		if priority, err = q.unfinished(ctx, stream, consumerName(lane, group)); err != nil {
			return queue.Waiting{}, err
		}
	}
	runPriority, runBackground := q.runningOn(attachKey{topic, group})
	return queue.Waiting{
		Priority:   max(priority-runPriority, 0),
		Background: max(background-runBackground, 0),
	}, nil
}

// unfinished is what one durable consumer has not finished: undelivered plus
// delivered and unacknowledged. A consumer the broker does not hold has
// nothing.
func (q *Queue) unfinished(ctx context.Context, stream, name string) (int, error) {
	info, err := q.consumerInfo(ctx, stream, name)
	if errors.Is(err, jetstream.ErrConsumerNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("consumer info %s: %w", name, q.brokerFailed(ctx, err))
	}
	return int(info.NumPending) + info.NumAckPending, nil
}

// consumerInfo is a durable consumer's info, read as every metadata read is
// ([jsprovision.ReadWith]): the lookup's own reply carries it, so one request
// is asked where a lookup and then an info asked two, each held to the
// client's five seconds (#2482).
func (q *Queue) consumerInfo(ctx context.Context, stream, name string) (*jetstream.ConsumerInfo, error) {
	return jsprovision.ReadWith(ctx, q.provisioning(), func(ctx context.Context) (*jetstream.ConsumerInfo, error) {
		cons, err := q.js.Consumer(ctx, stream, name)
		if err != nil {
			return nil, err
		}
		return cons.CachedInfo(), nil
	}, nil)
}

// consumerGone is whether the broker holds no such consumer.
func (q *Queue) consumerGone(ctx context.Context, key pullKey) (bool, error) {
	_, err := q.consumerInfo(ctx, key.stream, key.consumer)
	if errors.Is(err, jetstream.ErrConsumerNotFound) {
		return true, nil
	}
	return false, err
}

// runningOn is the mail this client's handlers on one subscription are running
// on, per mailbox, summed over its attachments.
func (q *Queue) runningOn(key attachKey) (priority, background int) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, a := range q.attachments[key] {
		priority += int(a.running.priority.Load())
		background += int(a.running.background.Load())
	}
	return priority, background
}

// letter is an event as its mailbox's stream holds it, at seq, or why what it holds there is none.
type letter struct {
	ev        *events.Event
	seq       uint64
	undecoded error
}

// backlogOf is [Queue.Backlog] for one durable consumer reading one subject,
// at most most events past the sequence after, none of aside's ids; inHand is how
// many of the consumer's unacknowledged messages this client holds aside, -1 where
// it holds others too.
func (q *Queue) backlogOf(ctx context.Context, stream, topic, name string, after uint64, most int, aside asideHeld,
	inHand int) ([]letter, error) {
	info, err := q.consumerInfo(ctx, stream, name)
	if err != nil {
		if errors.Is(err, jetstream.ErrConsumerNotFound) {
			return nil, nil
		}
		return nil, fmt.Errorf("consumer info: %w", err)
	}
	stored, lastSeq, err := q.storedOn(ctx, stream, topic)
	if err != nil {
		return nil, err
	}

	// The window is (what this GROUP has finished with, what the STREAM
	// still holds]. Each bound can only err wide: the stream's counts are
	// synchronous with the publish ack, and the ack floor lags backwards. A
	// wider window costs a letter acked above the floor; a narrower one
	// loses mail.
	from := info.AckFloor.Stream + 1
	if inHand >= 0 && inHand >= info.NumAckPending && info.Delivered.Stream >= from {
		// NOTHING UNACKNOWLEDGED WAITS FOR A REDELIVERY: what the consumer
		// delivered is acked or aside here, so only what it has not delivered
		// yet is waiting.
		from = info.Delivered.Stream + 1
	}
	if after <= lastSeq { // Else a stream restored since, which counts from lower again: read from its front.
		from = max(from, after+1)
	}
	above := int(lastSeq) - int(from) + 1
	limit := min(stored, above, most+len(aside.ids))
	if limit <= 0 {
		return nil, nil
	}
	mail, err := q.mailFrom(ctx, stream, topic, from, limit)
	if err != nil {
		return nil, err
	}
	mail = slices.DeleteFunc(mail, func(l letter) bool {
		if l.undecoded != nil {
			return false
		}
		_, held := aside.ids[l.ev.ID]
		return held
	})
	return mail[:min(len(mail), most)], nil
}

// mailFrom reads the first most events stream holds on subject at or after the
// sequence from, in its order, WITHOUT CONSUMING THEM: one after the other from
// the stream's LEADER, until it holds no more. A consumer would be put on any
// member's copy, and one that is behind, or that a failed disk stopped, shows
// less mail than was accepted, and says nothing of it. Nor does this leave
// anything behind: no write to the metadata group, and nobody who wants the mail
// that its seat is done with, and a work queue refuses such a consumer. Across a
// leaf's link too: no letter is too large for it ([queue.LargestMessage]). One
// that doesn't decode is in it, as that: it hides none behind it.
func (q *Queue) mailFrom(ctx context.Context, stream, subject string, from uint64, most int) ([]letter, error) {
	leader, err := q.mailLeader(stream, queue.LargestMessage(subject))
	if err != nil {
		return nil, fmt.Errorf("read the mail on %s: %w", subject, err)
	}
	var out []letter
	for len(out) < most {
		msg, readErr := leader.Next(ctx, subject, from)
		if errors.Is(readErr, jsapi.ErrNoMessage) {
			break
		}
		if readErr != nil {
			return nil, fmt.Errorf("read the mail on %s: %w", subject, readErr)
		}
		ev, decodeErr := decoded(msg.Data)
		out, from = append(out, letter{ev, msg.Sequence, decodeErr}), msg.Sequence+1
	}
	return out, nil
}

// mailLeader reads the letters of a mailboxes' stream from its leader, each given
// what one of largest bytes takes to arrive.
func (q *Queue) mailLeader(stream string, largest int) (*jsapi.Leader, error) {
	leader, err := jsapi.NewLeader(q.js, stream)
	if err != nil {
		return nil, err
	}
	return leader.Carrying(largest, q.link.pace), nil
}

// decoded is the event a message carries. One that can't be read is REPORTED,
// never skipped: "this build cannot read the mail" and "there is no mail" are
// different facts, and the conformance suite's absence assertions read through
// here.
func decoded(body []byte) (*events.Event, error) {
	var ev events.Event
	if err := json.Unmarshal(body, &ev); err != nil {
		return nil, fmt.Errorf("decode: %w", err)
	}
	return &ev, nil
}

// DeadLetters reports the events a subscription gave up on: what both of its
// pair's dead-letter subjects hold, its poison and its unhandled deliveries
// ([queue.RetiredTo]), in the order the stream kept them.
func (q *Queue) DeadLetters(ctx context.Context, topic, group string) ([]*events.Event, error) {
	subjects := []string{topics.DeadLetter(topic, group), topics.Unhandled(topic, group)}
	if _, err := q.streamFor(ctx, subjects[0]); err != nil {
		return nil, err
	}
	held, err := q.fromLeader(ctx, subjects, false)
	if err != nil {
		return nil, fmt.Errorf("read the dead letters of %s: %w", topic, err)
	}
	var out []*events.Event
	for _, d := range held {
		ev, err := decoded(d.Data)
		if err != nil {
			return nil, fmt.Errorf("read the dead letters of %s: %w", topic, err)
		}
		out = append(out, ev)
	}
	return out, nil
}

// storedOn reports how many messages the stream still holds on one subject,
// and the stream's last sequence: synchronous with a publish, since the server
// stores before it acks, which nothing derived from a consumer is (Backlog).
func (q *Queue) storedOn(ctx context.Context, stream, subject string) (int, uint64, error) {
	timing := q.provisioning()
	ctx, cancel := timing.Ceiling(ctx, timing.Lookup)
	defer cancel()
	leader, err := jsapi.NewLeader(q.js, stream)
	if err != nil {
		return 0, 0, fmt.Errorf("stream info %s: %w", stream, err)
	}
	held := 0
	last, err := leader.SubjectsSince(ctx, subject, func(page map[string]uint64) error {
		held += int(page[subject])
		return nil
	})
	if err != nil {
		return 0, 0, fmt.Errorf("stream info %s: %w", stream, err)
	}
	return held, last, nil
}

// Attachments reports every (topic, group) pair THIS client is attached to.
//
// Scoped to the client, never the broker: "attached to exactly the seats I
// own" is the assertion that catches a double-consumer split-brain.
func (q *Queue) Attachments() [][2]string {
	q.mu.Lock()
	defer q.mu.Unlock()
	out := make([][2]string, 0, len(q.attachments))
	for k, atts := range q.attachments {
		if len(atts) == 0 {
			continue
		}
		out = append(out, [2]string{k.topic, k.group})
	}
	slices.SortFunc(out, func(a, b [2]string) int {
		if c := strings.Compare(a[0], b[0]); c != 0 {
			return c
		}
		return strings.Compare(a[1], b[1])
	})
	return out
}
