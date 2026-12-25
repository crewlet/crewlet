package queuetest

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/queue"
)

// runFailedBatches covers what a partition that fails comes back as: ONE TURN,
// not one per message, with its messages tried alone so that none is retired for
// another's failure (alone.go in internal/queue, whose own tests hold the rule
// itself; these hold that a backend dispatches by it).
func (s *suite) runFailedBatches(t *testing.T) {
	ctx := t.Context()

	// failing answers every partition holding one of bad with a failure, and
	// records what each turn held.
	failing := func(batches *batchJournal, bad ...string) queue.BatchHandler {
		return func(_ context.Context, evs []*events.Event) queue.Result {
			batches.record(evs)
			for _, label := range labelsOf(evs) {
				if slices.Contains(bad, label) {
					return queue.Nak(errors.New(label + " fails"))
				}
			}
			return queue.Ack()
		}
	}
	batchOf := func(labels ...string) []*events.Event {
		out := make([]*events.Event, len(labels))
		for i, label := range labels {
			out[i] = newConvEvent(label, "c1")
		}
		return out
	}

	t.Run("a_failed_partition_comes_back_as_one_turn", func(t *testing.T) {
		t.Parallel()
		// Six turns' worth of an outage, then an end to it: the partition is
		// whole each time but for the three tried alone at its third failure.
		// Mutation: space each message's return by a draw of its own, and the
		// second failure is already several turns.
		q := s.start(ctx, t)
		all := []string{"a", "b", "c", "d", "e", "f"}
		queueBacklog(ctx, t, q, "topic.whole", "g", batchOf(all...)...)
		batches := newBatchJournal()
		turns := 0 // one consume loop runs the handler
		subscribeBatch(ctx, t, q, "topic.whole", "g",
			func(_ context.Context, evs []*events.Event) queue.Result {
				batches.record(evs)
				if turns++; turns <= 8 {
					return queue.Nak(errors.New("the provider is down"))
				}
				return queue.Ack()
			}, queue.DefaultBatchOptions())
		batches.awaitSizes(t, "the partition to come back whole after each failure", 6, 6, 6, 1, 1, 1, 6, 6, 6)
	})

	t.Run("a_failing_message_retires_no_other_of_its_partition", func(t *testing.T) {
		t.Parallel()
		newQueueWithAttempts := s.needAttempts(t)
		deadLetters := s.needDeadLetters(t)
		for name, bad := range map[string][]string{
			"at_the_front": {"a"}, "in_the_middle": {"c"}, "at_the_end": {"e"}, "two": {"b", "d"},
			// Taken for a common cause, and told apart at the last delivery.
			"three_at_the_front": {"a", "b", "c"},
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				// Mutation, each red: never try a message alone, and the others
				// are retired with it; answer the whole partition as the trial
				// opens, and what works alone runs again. The second shows on the
				// memory backend alone: JetStream sends a failed message's return
				// later than the lone turn's ack, and refuses it.
				q := s.startQueue(ctx, t, newQueueWithAttempts(t, 5))
				queueBacklog(ctx, t, q, "topic.t", "g", batchOf("a", "b", "c", "d", "e")...)
				batches := newBatchJournal()
				subscribeBatch(ctx, t, q, "topic.t", "g", failing(batches, bad...), queue.DefaultBatchOptions())
				awaitState(t, "the failing messages to be retired", func() bool {
					return len(deadLetters(q, "topic.t", "g")) >= len(bad)
				})
				if err := s.caps.Settle(ctx, t, q); err != nil {
					t.Fatalf("Settle: %v", err)
				}
				retired := labelsOf(deadLetters(q, "topic.t", "g"))
				slices.Sort(retired)
				if !equalStrings(retired, bad) {
					t.Errorf("retired %v, want only what fails, %v", retired, bad)
				}
				for _, label := range []string{"a", "b", "c", "d", "e"} {
					// ONCE: a message that worked alone is settled there and then.
					done, want := 0, 1
					if slices.Contains(bad, label) {
						want = 0
					}
					for _, turn := range batches.all() {
						if slices.Contains(turn, label) &&
							!slices.ContainsFunc(turn, func(l string) bool { return slices.Contains(bad, l) }) {
							done++
						}
					}
					if done != want {
						t.Errorf("%s had %d turns without a failing message, want %d, in %v", label, done, want,
							batches.all())
					}
				}
			})
		}
	})

	t.Run("a_failed_partition_stays_one_turn_on_the_seats_next_holder", func(t *testing.T) {
		t.Parallel()
		// Mutation: keep the wait in the consumer that drew it.
		peer := s.needPeer(t)
		q := s.start(ctx, t)
		p := peer(t, q)
		s.startQueue(ctx, t, p)
		queueBacklog(ctx, t, q, "topic.moves", "g", batchOf("a", "b", "c", "d")...)

		before := newBatchJournal()
		moved := make(chan struct{})
		subscribeBatch(ctx, t, q, "topic.moves", "g",
			func(hctx context.Context, evs []*events.Event) queue.Result {
				before.record(evs)
				if _, err := q.Quiesce(hctx, "topic.moves", "g"); err != nil {
					t.Errorf("Quiesce: %v", err)
				}
				defer close(moved)
				return queue.Nak(errors.New("fails on its first holder"))
			}, queue.DefaultBatchOptions())
		before.awaitSizes(t, "the first holder's turn", 4)
		<-moved
		if _, err := q.Detach(ctx, "topic.moves", "g"); err != nil {
			t.Fatalf("Detach: %v", err)
		}
		after := newBatchJournal()
		subscribeBatch(ctx, t, p, "topic.moves", "g", recordingBatchHandler(after), queue.DefaultBatchOptions())
		after.awaitSizes(t, "the next holder's one turn", 4)
	})
}
