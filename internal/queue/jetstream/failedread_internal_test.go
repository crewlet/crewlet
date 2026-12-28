package jetstream

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/queuetest"
)

// unansweredRead is a read the broker did not answer within its bound, as a
// scripted broker answers it.
var unansweredRead = pullAnswer{refusal: fmt.Errorf("%w (scripted)", errUnanswered)}

// A DRAIN A READ THE BROKER DID NOT ANSWER ENDED DISPATCHES NOTHING MORE, and
// what it held comes back in the next drain, its deliveries unspent (lane.go in
// internal/queue). Each case fails one read over two drains of scripted mailboxes:
// the lane's before the next partition, a person's message waiting there; the
// topic's tail, their follow-up waiting there; the lane's at the drain's start;
// and the topic's first with some mail in hand, and one in an open window, each
// before the message that belongs with what came.
//
// Mutation: dispatch past a failed read, and each case's order breaks; Nak what
// the drain held, and the kept message's delivery is spent.
func TestADrainAReadFailedDispatchesNothingMore(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		lane, topic func(m map[string]*answeredMsg) []pullAnswer
		want        [][]string
		kept        string
		// window is the drain's, half of it gone with each read of the topic.
		window time.Duration
	}{
		"the_lane_before_the_next_partition": {
			lane: func(m map[string]*answeredMsg) []pullAnswer {
				return []pullAnswer{{}, unansweredRead, {delivered: []mail{m["person"]}}, {}}
			},
			topic: func(m map[string]*answeredMsg) []pullAnswer {
				return []pullAnswer{{delivered: []mail{m["background-0"]}},
					{delivered: []mail{m["background-1"]}}, {}}
			},
			want: [][]string{{"background-0"}, {"person"}, {"background-1"}},
			kept: "background-1",
		},
		"the_tail_after_the_persons_message": {
			lane: func(m map[string]*answeredMsg) []pullAnswer {
				return []pullAnswer{{delivered: []mail{m["person"]}}, {}}
			},
			topic: func(m map[string]*answeredMsg) []pullAnswer {
				return []pullAnswer{unansweredRead,
					{delivered: []mail{m["followup"], m["background-0"]}}, {}}
			},
			want: [][]string{{"followup", "person"}, {"background-0"}},
			kept: "person",
		},
		"the_lane_at_the_drains_start": {
			lane: func(m map[string]*answeredMsg) []pullAnswer {
				return []pullAnswer{unansweredRead, {delivered: []mail{m["person"]}}, {}}
			},
			topic: func(m map[string]*answeredMsg) []pullAnswer {
				return []pullAnswer{{delivered: []mail{m["background-0"]}}, {}}
			},
			want: [][]string{{"person"}, {"background-0"}},
		},
		"the_first_with_some_mail_in_hand": {
			lane: func(m map[string]*answeredMsg) []pullAnswer {
				return []pullAnswer{{}, {delivered: []mail{m["person"]}}, {}}
			},
			topic: func(m map[string]*answeredMsg) []pullAnswer {
				return []pullAnswer{{delivered: []mail{m["followup"]}, refusal: unansweredRead.refusal},
					{delivered: []mail{m["background-0"]}}, {}}
			},
			want: [][]string{{"followup", "person"}, {"background-0"}},
			kept: "followup",
		},
		"one_in_an_open_window": {
			lane: func(m map[string]*answeredMsg) []pullAnswer {
				return []pullAnswer{{}, {delivered: []mail{m["person"]}}, {}}
			},
			topic: func(m map[string]*answeredMsg) []pullAnswer {
				return []pullAnswer{{delivered: []mail{m["followup"]}}, unansweredRead,
					{delivered: []mail{m["background-0"]}}, {}}
			},
			want:   [][]string{{"followup", "person"}, {"background-0"}},
			kept:   "followup",
			window: time.Minute,
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := map[string]*answeredMsg{
				"followup":     conversationMsg(t, "followup", "direct", 1, 0, false),
				"background-0": conversationMsg(t, "background-0", "background-0", 2, 1, false),
				"background-1": conversationMsg(t, "background-1", "background-1", 3, 2, false),
				"person":       conversationMsg(t, "person", "direct", 4, 3, true),
			}
			clock := &queuetest.Clock{}
			a := spacingAttachment(t, &scriptedConsumer{t: t, answers: c.topic(m), clock: clock, step: c.window / 2})
			a.q.cfg.clock = clock
			a.lane = &scriptedConsumer{t: t, answers: c.lane(m)}
			var got [][]string
			h := func(_ context.Context, evs []*events.Event) queue.Result {
				var labels []string
				for _, ev := range evs {
					labels = append(labels, ev.Type)
				}
				got = append(got, labels)
				return queue.Ack()
			}
			key := func(ev *events.Event) string { c, _ := ev.Payload["conversation"].(string); return c }
			opts := queue.NewBatchOptions(c.window.Seconds(), queue.DefaultBatchOptions().EffectiveMaxBatch())
			for range 2 {
				a.dispatchBatch(t.Context(), a.drain(t.Context(), opts), h, key, opts)
			}
			if fmt.Sprint(got) != fmt.Sprint(c.want) {
				t.Fatalf("two drains dispatched %v, want %v", got, c.want)
			}
			if c.kept == "" {
				return
			}
			if kept := m[c.kept]; kept.naked != 0 || len(kept.delays) != 0 || kept.termed != 0 ||
				kept.progressed == 0 || kept.acked != 1 {
				t.Errorf("the message the failed read kept was naked %d, returned %v, termed %d, "+
					"kept in progress %d, acked %d; want it renewed and acked once, its delivery "+
					"unspent", kept.naked, kept.delays, kept.termed, kept.progressed, kept.acked)
			}
		})
	}
}

// conversationMsg is the first delivery, stored at seq, of an event of type typ
// on conversation conv, stamped at seconds past a fixed instant, and marked for
// the lane where person says.
func conversationMsg(t *testing.T, typ, conv string, seq uint64, at int, person bool) *answeredMsg {
	t.Helper()
	ev := &events.Event{ID: uuid.New(), Type: typ,
		Timestamp: time.Date(2026, 1, 1, 0, 0, at, 0, time.UTC),
		Payload:   map[string]any{"conversation": conv}}
	if person {
		queue.Prioritize(ev)
	}
	data, err := json.Marshal(ev)
	if err != nil {
		t.Fatalf("encode %s: %v", typ, err)
	}
	return &answeredMsg{data: data,
		md: &jetstream.MsgMetadata{NumDelivered: 1, Sequence: jetstream.SequencePair{Stream: seq}}}
}
