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
// ([queue.EventQueue.Backlog]): each mailbox from its group's ack floor
// ([Queue.peek]), the lane's first, at most limit.
// From the ack floor, so it can return mail above the floor already acked, or
// past what the consumer delivered where all it has unacknowledged is aside
// here: aside mail pins the floor for hours, read past ([asideHeld]).
//
// READ FROM THE STREAM, NEVER SIZED BY THE GROUP'S CONSUMER: the stream stores and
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
			return nil, laneErr
		}
		out = append(out, held...)
	}
	if len(out) >= limit {
		return out, nil
	}
	held, err := q.backlogOf(ctx, stream, topic, consumerName(topic, group), limit-len(out), aside,
		aside.background)
	if err != nil {
		return nil, err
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

	// FROM WHAT THIS GROUP HAS FINISHED WITH, which can only err wide: the ack
	// floor lags backwards. Read wider, a message this group acked that another
	// still holds comes along; narrower, mail is lost. Never from the head: under
	// interest retention the first N on a shared subject are another group's.
	from := info.AckFloor.Stream + 1
	if inHand >= 0 && inHand >= info.NumAckPending && info.Delivered.Stream >= from {
		// NOTHING UNACKNOWLEDGED WAITS FOR A REDELIVERY: what the consumer
		// delivered is acked or aside here, so only what it has not delivered
		// yet is waiting.
		from = info.Delivered.Stream + 1
	}
	evs, err := q.peek(ctx, stream, []string{topic}, from, most+len(aside.ids))
	if err != nil {
		return nil, err
	}
	evs = slices.DeleteFunc(evs, func(ev *events.Event) bool {
		_, held := aside.ids[ev.ID]
		return held
	})
	return evs[:min(len(evs), most)], nil
}

// DeadLetters reports the events a subscription gave up on: what both of its
// pair's dead-letter subjects hold, its poison and its unhandled deliveries
// ([queue.RetiredTo]), in the order the stream kept them.
func (q *Queue) DeadLetters(ctx context.Context, topic, group string) ([]*events.Event, error) {
	subjects := []string{topics.DeadLetter(topic, group), topics.Unhandled(topic, group)}
	stream, err := q.streamFor(ctx, subjects[0])
	if err != nil {
		return nil, err
	}
	return q.peek(ctx, stream, subjects, 1, 0)
}

// peek reads the events on subjects from a stream sequence on, limit of them at
// the most (0 is all), in the stream's order and WITHOUT consuming them
// ([Queue.fromLeader]): inspecting a backlog must never change it.
func (q *Queue) peek(ctx context.Context, stream string, subjects []string, from uint64, limit int) (
	[]*events.Event, error) {

	held, err := q.fromLeader(ctx, stream, subjects, from, limit, false)
	if err != nil {
		return nil, fmt.Errorf("peek %s: %w", strings.Join(subjects, ", "), err)
	}
	var out []*events.Event
	for _, d := range held {
		var ev events.Event
		if err := json.Unmarshal(d.Data, &ev); err != nil {
			// REPORTED, never skipped: "this build cannot read the mail"
			// and "there is no mail" are different facts, and the
			// conformance suite's absence assertions read through here.
			return nil, fmt.Errorf("peek %s: decode: %w", strings.Join(subjects, ", "), err)
		}
		out = append(out, &ev)
	}
	return out, nil
}

// fromLeader is every message on subjects from sequence from on, most of them at the
// most (0 is all), by their headers alone where headers says so: one pass over the
// stream leader's own copy ([jsapi.Leader.Messages]). NEVER THROUGH AN ORDINARY
// CONSUMER, which the broker puts on any member's copy: one that is behind, or that a
// failed disk stopped, reads as fewer messages than there are, without an error.
//
// It acknowledges nothing, writes nothing to the broker's list of consumers, and holds
// back what others are done with for no longer than a pass's end ([jsapi.Leader.Messages]).
// PAST most up to two megabytes more can come, which a slow link still carries.
func (q *Queue) fromLeader(ctx context.Context, stream string, subjects []string, from uint64, most int,
	headers bool) ([]jsapi.Delivery, error) {

	leader, err := jsapi.NewLeader(q.js, stream)
	if err != nil {
		return nil, err
	}
	timing := q.provisioning()
	held, err := leader.Within(timing.Lookup).Messages(ctx, jsapi.Pass{Filters: subjects, HeadersOnly: headers,
		Term: timing.OwnTerm, Quiet: jsapi.PassQuiet(int(q.nc.MaxPayload()), q.link.pace)}, from, most)
	return held, q.brokerFailed(ctx, err)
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
