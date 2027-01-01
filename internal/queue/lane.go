package queue

import (
	"maps"
	"strings"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/queue/topics"
)

// PRIORITY LANES: a person waiting on a seat is never queued behind the seat's
// background work, which a FIFO inbox drained from its head cannot promise. A
// laned topic ([HasLane]) is two mailboxes under ONE subscription: a
// [Prioritize]d event is written to the lane ([SubjectFor]), every drain takes
// the lane first and again before each partition ([Dispatch.Join]), and
// [OrderForDispatch] dispatches its partition first. Every call naming the
// topic (EnsureSubscription, Quiesce, PauseTopic, Detach, ...) acts on both, so
// a paused, parked or handed-off seat holds its lane too. The mark rides the
// event, never the call, so a requeue returns to its lane.

// A drain fills from the topic's head after the lane, up to its count and its
// bytes ([Filling]): a same-partition topic event in that window joins the
// person's turn, one deeper is delivered later as its own partition (a chat
// message already answered is dropped as worked by the completion ledger's
// chat key). Reaching past the window would take mail outside the consumer's
// ack state, which no ack, Nak or crash could keep exact.

// A DRAIN READS EACH MAILBOX AS THE BROKER ANSWERS, never on its own clock: an
// event the lane counts ([Waiting]'s Priority) before a partition ends is in the
// next partition or an earlier one, and what the topic counts when the drain
// reads it is in the drain, as far as there is room.
//
// BUT FOR WANT OF ROOM: a lane event that does not fit its conversation's waiting
// turn runs after it, and one behind lane mail that waits for room waits too
// ([Dispatch.Join]).

// AND BUT FOR MAIL THE CONSUMER KEEPS, taken in hand and not run: readmitted, held, or in
// a drain a read cut off. NOTHING OVERTAKES IT WITHIN ITS CONVERSATION: before every
// partition, what is kept of the conversations the drain holds goes in with them
// ([Dispatch.Gather]), and what has no room is kept behind it, for as many turns as that
// takes. So a person waits for their own older mail, and one who wrote later than it for
// the turns of it that a person waits on ([Partition.Hurried]). Background mail that is
// kept and nobody waits on waits for a gap in the lane, as it would at the broker.

// THE CONSUMER KEEPS NO MORE OF THE LANE THAN TWO DRAINS TAKE: past a drain's worth the
// lane is not read until some of it has run, and a person of another conversation whose
// message is behind that in the lane waits so long. What a Readmit hands back comes on
// top, up to [MaxAside].

// MAIL AT THE BROKER HAS NO SUCH PLACE, handed back there or never read. A read the broker
// REFUSES ends the collecting and not the drain, for a refusal may last and would hold the
// person up too, so a turn can run on part of its conversation's mail.

// AN EVENT STORED AND NOT YET COUNTED (Waiting may trail a Publish) is taken by the
// first read that counts it: no reader can order its own Publish against another
// node's boundary. So a person's message the lane had not counted when the first
// drain began may run alone, the follow-up it would have joined already dispatched.

// A READ THE BROKER DOES NOT ANSWER ENDS THE DRAIN with nothing more
// dispatched: what it held is kept for the next, its deliveries unspent. So no
// partition runs past a lane read that failed, and a person's turn never misses the
// read that would join its tail.

// PriorityField is the envelope bag key that marks an event for its topic's
// priority lane. See [Prioritize].
const PriorityField = "priority_lane"

// Prioritize marks ev to travel its topic's priority lane, on the envelope's
// bag, which every backend and republish keeps verbatim. A nil event is left
// alone: Publish is the one place that refuses it.
func Prioritize(ev *events.Event) {
	if ev == nil {
		return
	}
	if ev.Payload == nil {
		ev.Payload = map[string]any{}
	}
	ev.Payload[PriorityField] = true
}

// Prioritized reports whether ev is marked for its topic's priority lane.
func Prioritized(ev *events.Event) bool {
	if ev == nil {
		return false
	}
	marked, _ := ev.Payload[PriorityField].(bool)
	return marked
}

// HasLane reports whether a topic carries a priority lane: only a seat's
// inbox, the one mailbox a person's message shares with background work. A
// lane costs a second durable consumer, so every other topic is a single
// mailbox and ignores the mark.
func HasLane(topic string) bool {
	_, ok := topics.SeatFromInbox(topic)
	return ok
}

// LaneOf names a laned topic's priority lane, under the topic's own subject so
// it lives on the topic's stream. It is no inbox to [topics.SeatFromInbox], so
// it carries no lane of its own.
func LaneOf(topic string) string { return topics.AgentInboxLane(topic) }

// TopicOf is the topic whose mail subject holds: the inbox a lane belongs to, and
// any other subject itself.
func TopicOf(subject string) string {
	if topic, ok := strings.CutSuffix(subject, topics.AgentInboxLaneSuffix); ok && HasLane(topic) {
		return topic
	}
	return subject
}

// SubjectFor is the subject a publish of ev to topic is written to: the
// topic's lane for a marked event on a laned topic, and the topic itself for
// everything else. The one rule every backend's Publish applies.
func SubjectFor(topic string, ev *events.Event) string {
	if Prioritized(ev) && HasLane(topic) {
		return LaneOf(topic)
	}
	return topic
}

// Together is a partition as a requeue publishes it: when any of its events is
// marked for the priority lane, every one of them is, so the partition returns
// to the lane as one unit rather than its siblings to the topic's tail. The
// events it marks are COPIES: the caller's are the delivery it still answers
// for, and a requeue must not change what that delivery held.
func Together(evs []*events.Event) []*events.Event {
	marked := false
	for _, ev := range evs {
		if Prioritized(ev) {
			marked = true
			break
		}
	}
	if !marked {
		return evs
	}
	out := make([]*events.Event, len(evs))
	for i, ev := range evs {
		if ev == nil || Prioritized(ev) {
			out[i] = ev
			continue
		}
		cp := *ev
		cp.Payload = maps.Clone(ev.Payload)
		Prioritize(&cp)
		out[i] = &cp
	}
	return out
}

// Waiting is the mail a subscription holds that no handler is running on yet
// ([EventQueue.Waiting]), per mailbox: Priority on a laned topic's priority
// lane, Background on the topic itself. A topic with no lane counts
// everything as Background.
type Waiting struct {
	Priority   int
	Background int
}

// Total is everything waiting, in both mailboxes.
func (w Waiting) Total() int { return w.Priority + w.Background }
