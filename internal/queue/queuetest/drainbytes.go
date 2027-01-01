package queuetest

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/topics"
)

// largeText is the text of a letter a seat's mailbox takes ([queue.MaxWakeBytes]), of
// which four fit one drain ([queue.MaxDrainBytes]) and a fifth does not.
const largeText = 7 << 18

// largeEvent is an event of conv with a text of [largeText] bytes.
func largeEvent(label, conv string) *events.Event {
	ev := newConvEvent(label, conv)
	ev.Payload["text"] = strings.Repeat("x", largeText)
	return ev
}

func encodedSize(t *testing.T, ev *events.Event) int {
	t.Helper()
	wire, err := json.Marshal(ev)
	if err != nil {
		t.Errorf("encode %s: %v", labelOf(ev), err)
	}
	return len(wire)
}

// turnsWithin is a handler that journals each turn, refusing one whose events' texts
// alone pass [queue.MaxDrainBytes].
func turnsWithin(t *testing.T, turns *batchJournal) queue.BatchHandler {
	return func(_ context.Context, evs []*events.Event) queue.Result {
		total := 0
		for _, ev := range evs {
			text, _ := ev.Payload["text"].(string)
			total += len(text)
		}
		if total > queue.MaxDrainBytes {
			t.Errorf("%v were one turn with %d bytes of text, want at most %d", labelsOf(evs), total, queue.MaxDrainBytes)
		}
		turns.record(evs)
		return queue.Ack()
	}
}

// runDrainBytes covers a drain's other end: its bytes ([queue.Filling]). That a failed
// batch is not split by them is each backend's own test: a broker waits for the batch
// against the clock, which megabytes under the race detector outlast.
func (s *suite) runDrainBytes(t *testing.T) {
	ctx := t.Context()
	inOrderOf := func(t *testing.T, turns *batchJournal, want ...string) {
		t.Helper()
		var got []string
		turns.await(t, "every event to have had its turn", func(all [][]string) bool {
			got = slices.Concat(all...)
			return len(got) >= len(want)
		})
		if !slices.Equal(got, want) {
			t.Errorf("the turns %v ran in this order, want %v", turns.all(), want)
		}
	}

	for name, marked := range map[string]bool{"the_topic": false, "the_lane": true} {
		t.Run("nothing_overtakes_what_did_not_fit/"+name, func(t *testing.T) {
			t.Parallel()
			// The last, a small one, would fit beside the first four.
			// Mutations, each red: take past the bytes; go on past the first that
			// does not fit.
			q, topic := s.start(ctx, t), topics.AgentInbox(uuid.New())
			backlog := []*events.Event{largeEvent("a", "c1"), largeEvent("b", "c1"), largeEvent("c", "c1"),
				largeEvent("d", "c1"), largeEvent("e", "c1"), newConvEvent("f", "c1")}
			for _, ev := range backlog {
				if marked {
					queue.Prioritize(ev)
				}
			}
			queueBacklog(ctx, t, q, topic, "g", backlog...)
			turns := newBatchJournal()
			subscribeBatch(ctx, t, q, topic, "g", turnsWithin(t, turns), queue.DefaultBatchOptions())
			inOrderOf(t, turns, "a", "b", "c", "d", "e", "f")
		})
	}

	t.Run("the_largest_event_there_is_has_its_turn", func(t *testing.T) {
		t.Parallel()
		// Mutation: hold a drain's first event to the bytes left as well, and one at
		// the ceiling never runs where a backend counts more than its encoding.
		// ON THE MAILBOX WHOSE LETTERS FILL A DRAIN: any other's largest has room in one.
		const topic = topics.CustodyRecords
		// MADE IN THE ORDER THEY RUN IN, which is their instants' ([queue.Dispatch.Gather]).
		before, largest := newConvEvent("before", "c1"), newConvEvent("largest", "c1")
		largest.Payload["text"] = ""
		room := queue.LargestEvent(topic) - encodedSize(t, s.stamped(ctx, t, largest))
		largest.Payload["text"] = strings.Repeat("x", room)
		q := s.start(ctx, t)
		queueBacklog(ctx, t, q, topic, "g", before, largest, newConvEvent("after", "c1"))
		turns := newBatchJournal()
		subscribeBatch(ctx, t, q, topic, "g", turnsWithin(t, turns), queue.DefaultBatchOptions())
		inOrderOf(t, turns, "before", "largest", "after")
	})

	for name, tc := range map[string]struct {
		conv string
		want []string
	}{
		// Mutations, each red: join it though it does not fit; run it ahead of the
		// turn it could not join.
		"behind_the_turn_of_its_conversation": {conv: "c1", want: []string{"first", "a", "b", "c", "d", "person"}},
		// Mutation: keep it waiting for room.
		"ahead_of_another_conversations": {conv: "c2", want: []string{"first", "person", "a", "b", "c", "d"}},
	} {
		t.Run("lane_mail_that_does_not_fit_what_waits_runs/"+name, func(t *testing.T) {
			t.Parallel()
			topic := topics.AgentInbox(uuid.New())
			q, opts, collected, noWindow := s.wholeAtFirst(ctx, t, topic, 5)
			queueBacklog(ctx, t, q, topic, "g", newConvEvent("first", "c0"), largeEvent("a", "c1"), largeEvent("b", "c1"),
				largeEvent("c", "c1"), largeEvent("d", "c1"))
			turns := newBatchJournal()
			check, published := turnsWithin(t, turns), false
			subscribeBatch(ctx, t, q, topic, "g", func(hctx context.Context, evs []*events.Event) queue.Result {
				noWindow()
				if !published {
					published = true
					person := largeEvent("person", tc.conv)
					queue.Prioritize(person)
					if err := q.Publish(hctx, topic, person); err != nil {
						t.Errorf("publish the person's message: %v", err)
					}
					s.awaitLane(hctx, t, q, topic, 1)
				}
				return check(hctx, evs)
			}, opts)
			collected(turns)
			inOrderOf(t, turns, tc.want...)
		})
	}
}

// awaitLane waits, on a handler's goroutine, until topic's lane counts n messages.
func (s *suite) awaitLane(ctx context.Context, t *testing.T, q queue.EventQueue, topic string, n int) {
	deadline := time.Now().Add(stallFor)
	for {
		if w, err := q.Waiting(ctx, topic, "g"); err == nil && w.Priority == n {
			return
		}
		if time.Until(deadline) <= 0 { //fixedwait:measure a poll's own deadline
			t.Errorf("the lane never counted %d", n)
			return
		}
		time.Sleep(2 * time.Millisecond) //fixedwait:liveness
	}
}

// stamped is ev as a publish encodes it: what it lacks is stamped by the client
// ([queue.Options.Stamp]), which counts against the ceiling too.
func (s *suite) stamped(ctx context.Context, t *testing.T, ev *events.Event) *events.Event {
	t.Helper()
	q := s.start(ctx, t)
	queueBacklog(ctx, t, q, "topic.stamp", "g", ev)
	got := s.backlog(ctx, t)(q, "topic.stamp", "g")
	if len(got) != 1 {
		t.Fatalf("the backlog holds %d events, want the one published", len(got))
	}
	return got[0]
}
