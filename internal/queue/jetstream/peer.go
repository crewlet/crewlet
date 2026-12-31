package jetstream

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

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

	stream, err := q.streamFor(ctx, topic)
	if err != nil {
		return nil, err
	}
	var out []*events.Event
	if queue.HasLane(topic) {
		lane := queue.LaneOf(topic)
		held, laneErr := q.backlogOf(ctx, stream, lane, consumerName(lane, group), limit, aside, aside.lane)
		if laneErr != nil {
			return nil, q.brokerFailed(ctx, laneErr)
		}
		out = append(out, held...)
	}
	if len(out) >= limit {
		return out, nil
	}
	held, err := q.backlogOf(ctx, stream, topic, consumerName(topic, group), limit-len(out), aside,
		aside.background)
	if err != nil {
		return nil, q.brokerFailed(ctx, err)
	}
	return append(out, held...), nil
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

// backlogOf is [Queue.Backlog] for one durable consumer reading one subject,
// at most most events, none of aside's ids; inHand is how many of the
// consumer's unacknowledged messages this client holds aside, -1 where it holds
// others too.
func (q *Queue) backlogOf(ctx context.Context, stream, topic, name string, most int, aside asideHeld,
	inHand int) ([]*events.Event, error) {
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
	// wider window costs a message this group acked that another still
	// holds; a narrower one loses mail. From the ack floor, not the head: under interest retention
	// the first N on a shared subject are another group's.
	from := info.AckFloor.Stream + 1
	if inHand >= 0 && inHand >= info.NumAckPending && info.Delivered.Stream >= from {
		// NOTHING UNACKNOWLEDGED WAITS FOR A REDELIVERY: what the consumer
		// delivered is acked or aside here, so only what it has not delivered
		// yet is waiting.
		from = info.Delivered.Stream + 1
	}
	above := int(lastSeq) - int(from) + 1
	limit := min(stored, above, most+len(aside.ids))
	if limit <= 0 {
		return nil, nil
	}
	evs, err := q.mailFrom(ctx, stream, topic, from, limit)
	if err != nil {
		return nil, err
	}
	evs = slices.DeleteFunc(evs, func(ev *events.Event) bool {
		_, held := aside.ids[ev.ID]
		return held
	})
	return evs[:min(len(evs), most)], nil
}

// mailFrom reads the first most events stream holds on subject at or after the
// sequence from, in its order, WITHOUT CONSUMING THEM: one after the other from
// the stream's LEADER, until it holds no more. A consumer would be put on any
// member's copy, and one that is behind, or that a failed disk stopped, shows
// less mail than was accepted, and says nothing of it. Nor does this leave
// anything behind: no write to the metadata group, and nobody who wants the mail
// that its seat is done with.
//
// ACROSS A LEAF'S LINK it is a consumer all the same ([Queue.peek]), with what its
// copy lacks: the leader's reply to one near the transport's ceiling closes that
// link (package doc, "A message too large for a leader's reply is read raw"), and
// nothing says how large the next one is.
func (q *Queue) mailFrom(ctx context.Context, stream, subject string, from uint64, most int) ([]*events.Event, error) {
	largest := int(q.nc.MaxPayload())
	if !q.leaderCarries(largest) {
		return q.peek(ctx, stream, []string{subject}, from, most)
	}
	leader, err := jsapi.NewLeader(q.js, stream)
	if err != nil {
		return nil, fmt.Errorf("read the mail on %s: %w", subject, err)
	}
	leader = leader.Carrying(largest, q.link.pace)
	var out []*events.Event
	for len(out) < most {
		msg, readErr := leader.Next(ctx, subject, from)
		if errors.Is(readErr, jsapi.ErrNoMessage) {
			break
		}
		if readErr != nil {
			return nil, fmt.Errorf("read the mail on %s: %w", subject, readErr)
		}
		ev, decodeErr := decoded(msg.Data)
		if decodeErr != nil {
			return nil, fmt.Errorf("read the mail on %s at %d: %w", subject, msg.Sequence, decodeErr)
		}
		out, from = append(out, ev), msg.Sequence+1
	}
	return out, nil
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
//
// The stream's count only skips a read where nothing is stored; the peek reads
// to its consumer's end ([Queue.peek]).
func (q *Queue) DeadLetters(ctx context.Context, topic, group string) ([]*events.Event, error) {
	subjects := []string{topics.DeadLetter(topic, group), topics.Unhandled(topic, group)}
	stream, err := q.streamFor(ctx, subjects[0])
	if err != nil {
		return nil, err
	}
	stored := 0
	for _, subject := range subjects {
		held, _, err := q.storedOn(ctx, stream, subject)
		if err != nil {
			return nil, err
		}
		stored += held
	}
	if stored == 0 {
		return nil, nil
	}
	return q.peek(ctx, stream, subjects, 1, stored)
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

// peekPage bounds ONE pull, so a long list is paged rather than silently cut.
const peekPage = 256

// peekBackstop reaps a throwaway consumer whose peek never returned.
//
// A BACKSTOP, NOT A LIFETIME: every peek deletes its own consumer, so this
// covers only a reader that died mid-walk; a live one pulls again every
// [letterQuiet]. Kept short because a leaked ack-none consumer holds INTEREST,
// and on an interest-retention stream keeps messages the real subscription
// acked: an inspection that changes what the stream retains.
const peekBackstop = 30 * time.Second

// peek reads up to limit messages from subjects, in the stream's order,
// starting at a stream sequence, WITHOUT consuming them — through a throwaway
// ack-none consumer. Inspecting a backlog must never change it.
//
// To the consumer's end ([walk]), never to a quiet pull: one the broker held
// past a client's wait read as fewer messages than it holds. limit only caps
// the read: the stream-sized count includes mail below a group's ack floor.
func (q *Queue) peek(
	ctx context.Context,
	stream string,
	subjects []string,
	from uint64,
	limit int,
) ([]*events.Event, error) {
	subject := strings.Join(subjects, ", ")
	cons, drop, err := q.throwaway(ctx, stream, jetstream.ConsumerConfig{
		FilterSubjects: subjects,
		// By sequence, so a caller can skip what it has finished with. A
		// filtered consumer starts at the first MATCHING message at or after
		// it, so a floor on another subject's message is harmless.
		DeliverPolicy: jetstream.DeliverByStartSequencePolicy,
		OptStartSeq:   from,
	})
	if err != nil {
		return nil, fmt.Errorf("peek consumer: %w", err)
	}
	defer drop()
	pending := cons.CachedInfo().NumPending
	if pending == 0 {
		return nil, nil
	}
	p, err := q.pulls(stream, cons)
	if err != nil {
		return nil, fmt.Errorf("peek %s: %w", subject, err)
	}
	defer p.Stop()

	var out []*events.Event
	err = walk(ctx, p, pending, peekPage, limit, func(d jsapi.Event) error {
		ev, decodeErr := decoded(d.Msg.Data)
		if decodeErr != nil {
			return decodeErr
		}
		out = append(out, ev)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("peek %s: %w", subject, err)
	}
	return out, nil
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
