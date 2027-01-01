package queuetest

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/topics"
)

// runTurnHolds covers a turn's bound that its consumer states ([queue.TurnHolds]): what
// it does not hold waits, unspent and in its place, and what failed together comes back
// whole.
func (s *suite) runTurnHolds(t *testing.T) {
	ctx := t.Context()
	atMost := func(n int) queue.TurnHolds {
		return func(evs []*events.Event) bool { return len(evs) <= n }
	}
	turnsAre := func(t *testing.T, turns *batchJournal, want ...[]string) {
		t.Helper()
		turns.await(t, "every message to have had its turn", func(all [][]string) bool {
			return len(slices.Concat(all...)) >= len(slices.Concat(want...))
		})
		if got := turns.all(); !slices.EqualFunc(got, want, slices.Equal[[]string]) {
			t.Errorf("the turns held %v, want %v", got, want)
		}
	}

	for name, marked := range map[string]bool{"the_topic": false, "the_lane": true} {
		t.Run("a_turn_takes_what_it_holds_and_the_rest_waits_unspent/"+name, func(t *testing.T) {
			t.Parallel()
			// Mutations, each red: never ask; hand back what does not fit, which
			// spends a delivery of it; let f overtake.
			q, topic := s.start(ctx, t), topics.AgentInbox(uuid.New())
			var backlog []*events.Event
			for _, label := range []string{"a", "b", "c", "d", "e"} {
				ev := newConvEvent(label, "c1")
				if marked {
					queue.Prioritize(ev)
				}
				backlog = append(backlog, ev)
			}
			queueBacklog(ctx, t, q, topic, "g", backlog...)
			turns, fresh := newBatchJournal(), -1
			subscribeBatch(ctx, t, q, topic, "g", func(hctx context.Context, evs []*events.Event) queue.Result {
				left, known := queue.DeliveriesLeft(hctx)
				if fresh < 0 {
					fresh = left
				}
				if !known || left != fresh {
					t.Errorf("%v has %d deliveries left (known: %v), want the %d of a first one", labelsOf(evs), left, known, fresh)
				}
				turns.record(evs)
				return queue.Ack()
			}, queue.DefaultBatchOptions().Holding(atMost(2)))
			turnsAre(t, turns, []string{"a", "b"}, []string{"c", "d"}, []string{"e"})
		})
	}

	t.Run("a_failed_turn_comes_back_whole_ahead_of_an_older_message", func(t *testing.T) {
		t.Parallel()
		// late was made before the two and comes as they fail.
		// Mutation: take them by their instants alone, and the second turn is late and a.
		topic := topics.AgentInbox(uuid.New())
		q, opts, collected, noWindow := s.wholeAtFirst(ctx, t, topic, 2)
		late := newConvEvent("late", "c1")
		queueBacklog(ctx, t, q, topic, "g", newConvEvent("a", "c1"), newConvEvent("b", "c1"))
		turns, failed := newBatchJournal(), false
		subscribeBatch(ctx, t, q, topic, "g", func(hctx context.Context, evs []*events.Event) queue.Result {
			noWindow()
			turns.record(evs)
			if failed {
				return queue.Ack()
			}
			failed = true
			queue.Prioritize(late)
			if err := q.Publish(hctx, topic, late); err != nil {
				t.Errorf("publish the late message: %v", err)
			}
			s.awaitLane(hctx, t, q, topic, 1)
			return queue.Nak(errors.New("the provider is down"))
		}, opts.Holding(atMost(2)))
		collected(turns)
		turns.await(t, "both to come back and the late one to run", func(all [][]string) bool {
			return len(slices.Concat(all...)) >= 5
		})
		for _, turn := range turns.all() {
			if slices.Contains(turn, "a") != slices.Contains(turn, "b") {
				t.Errorf("the turns held %v, want a and b in one each time", turns.all())
			}
		}
	})
}
