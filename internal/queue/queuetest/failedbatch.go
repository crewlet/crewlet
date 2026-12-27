package queuetest

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/topics"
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
		// Eight turns' worth of an outage, then an end to it: the partition is
		// whole each time but for those tried alone, three at its third failure
		// and one at its fourth.
		// ON A SEAT'S INBOX, whose node knows what it handed back and waits for it: any
		// other topic is one turn only as far as the broker hands it out at once.
		// Mutation: space each message's return a delay longer than the one's
		// before it, and the second failure is already several turns.
		all, topic := []string{"a", "b", "c", "d", "e", "f"}, topics.AgentInbox(uuid.New())
		q, opts, collected, noWindow := s.wholeAtFirst(ctx, t, topic, len(all))
		queueBacklog(ctx, t, q, topic, "g", batchOf(all...)...)
		batches := newBatchJournal()
		turns := 0 // one consume loop runs the handler
		subscribeBatch(ctx, t, q, topic, "g",
			func(_ context.Context, evs []*events.Event) queue.Result {
				noWindow()
				batches.record(evs)
				if turns++; turns <= 8 {
					return queue.Nak(errors.New("the provider is down"))
				}
				return queue.Ack()
			}, opts)
		collected(batches)
		batches.awaitSizes(t, "the partition to come back whole after each failure", 6, 6, 6, 1, 1, 1, 6, 1, 6)
	})

	t.Run("a_failing_message_retires_no_other_of_its_partition", func(t *testing.T) {
		t.Parallel()
		newQueueWithAttempts := s.needAttempts(t)
		deadLetters := s.needDeadLetters(t)
		for name, bad := range map[string][]string{
			"at_the_front": {"a"}, "in_the_middle": {"c"}, "at_the_end": {"e"}, "two": {"b", "d"},
			// Taken for a common cause at the third failure, and told apart after.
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

	t.Run("healthy_messages_are_done_the_round_after_an_outage_ends", func(t *testing.T) {
		t.Parallel()
		// Eight turns fail whatever they hold, c every one. The round after, the
		// batch fails for c alone, and e, never tried yet, is the first tried.
		// On a seat's inbox, as above.
		// Mutation: remember what a trial left untried as tried, and the batch
		// fails whole until the end of its budget.
		topic := topics.AgentInbox(uuid.New())
		q, opts, collected, noWindow := s.wholeAtFirst(ctx, t, topic, 5)
		queueBacklog(ctx, t, q, topic, "g", batchOf("a", "b", "c", "d", "e")...)
		batches := newBatchJournal()
		turns := 0 // one consume loop runs the handler
		subscribeBatch(ctx, t, q, topic, "g",
			func(_ context.Context, evs []*events.Event) queue.Result {
				noWindow()
				batches.record(evs)
				if turns++; turns <= 8 || slices.Contains(labelsOf(evs), "c") {
					return queue.Nak(errors.New("fails"))
				}
				return queue.Ack()
			}, opts)
		collected(batches)
		round := []string{"abcde", "abcde", "abcde", "a", "b", "c", "abcde", "d", "abcde", "e", "a", "b", "c", "d"}
		var got []string
		batches.await(t, "every healthy message to be tried alone the round after", func(all [][]string) bool {
			got = nil
			for _, turn := range all {
				got = append(got, strings.Join(turn, ""))
			}
			return len(got) >= len(round)
		})
		if !slices.Equal(got[:len(round)], round) {
			t.Errorf("the turns held %v, want %v", got, round)
		}
	})

	t.Run("a_stop_in_the_last_trials_retires_no_message_untried", func(t *testing.T) {
		t.Parallel()
		// An outage lasts until a delivery near the end of the budget, and each
		// turn that then works stops the drain with the others still waiting.
		newQueueWithAttempts := s.needAttempts(t)
		deadLetters := s.needDeadLetters(t)
		labels := []string{"a", "b", "c", "d"}

		// outage fails every turn until a message has left deliveries left.
		outage := func(done *batchJournal, left int, stop func(context.Context)) queue.BatchHandler {
			return func(hctx context.Context, evs []*events.Event) queue.Result {
				if n, known := queue.DeliveriesLeft(hctx); !known || n > left {
					return queue.Nak(errors.New("the provider is down"))
				}
				stop(hctx)
				done.record(evs)
				return queue.Ack()
			}
		}
		check := func(t *testing.T, done *batchJournal, on ...queue.EventQueue) {
			t.Helper()
			done.await(t, "every message to be done, each in a turn of its own", func(all [][]string) bool {
				return len(all) == len(labels)
			})
			for _, q := range on {
				if err := s.caps.Settle(ctx, t, q); err != nil {
					t.Fatalf("Settle: %v", err)
				}
			}
			if dead := labelsOf(deadLetters(on[0], "topic.last", "g")); len(dead) != 0 {
				t.Errorf("%v were retired, want none: none failed once the outage was over", dead)
			}
		}

		t.Run("held", func(t *testing.T) {
			t.Parallel()
			// On the very last delivery: a hold spends nothing, and lasts until
			// the consumer has taken it in.
			// Mutation: hand back what a drain holds under a hold, and three are
			// retired with no turn of their own.
			q := s.startQueue(ctx, t, newQueueWithAttempts(t, 5))
			queueBacklog(ctx, t, q, "topic.last", "g", batchOf(labels...)...)
			done, holds := newBatchJournal(), make(chan struct{}, len(labels))
			subscribeBatch(ctx, t, q, "topic.last", "g", outage(done, 0, func(hctx context.Context) {
				if err := q.PauseTopic(hctx, "topic.last", "g",
					attachmentOf(hctx, t, q, "topic.last", "g"), holdReason); err != nil {
					t.Errorf("PauseTopic: %v", err)
				}
				holds <- struct{}{}
			}), queue.DefaultBatchOptions())
			for range labels {
				select {
				case <-holds:
				case <-time.After(stallFor): //fixedwait:liveness
					t.Fatalf("no turn worked after %v", done.all())
				}
				s.awaitParked(ctx, t, q, "topic.last", "g")
				if err := q.ResumeTopic(ctx, "topic.last", "g",
					attachmentOf(ctx, t, q, "topic.last", "g"), holdReason); err != nil {
					t.Fatalf("ResumeTopic: %v", err)
				}
			}
			check(t, done, q)
		})

		t.Run("moved", func(t *testing.T) {
			t.Parallel()
			// Within the last fifth of a budget of ten, with one delivery to
			// spare: the seat's next holder gives each its turn.
			// Mutation: try the messages alone at the last delivery only, and the
			// four are one turn here, with none to spare for a move there.
			peer := s.needPeer(t)
			q := s.startQueue(ctx, t, newQueueWithAttempts(t, 10))
			p := peer(t, q)
			s.startQueue(ctx, t, p)
			queueBacklog(ctx, t, q, "topic.last", "g", batchOf(labels...)...)
			done, moved := newBatchJournal(), make(chan struct{})
			subscribeBatch(ctx, t, q, "topic.last", "g", outage(done, 2, func(hctx context.Context) {
				if _, err := q.Detach(hctx, "topic.last", "g"); err != nil {
					t.Errorf("Detach: %v", err)
				}
				close(moved)
			}), queue.DefaultBatchOptions())
			select {
			case <-moved:
			case <-time.After(stallFor): //fixedwait:liveness
				t.Fatal("no turn worked")
			}
			subscribeBatch(ctx, t, p, "topic.last", "g", outage(done, 2, func(context.Context) {}),
				queue.DefaultBatchOptions())
			check(t, done, q, p)
		})
	})

	t.Run("a_failed_partition_reaches_the_seats_next_holder_whole", func(t *testing.T) {
		t.Parallel()
		// WHOLE, NOT IN ONE TURN: the next holder doesn't know what failed together, so
		// how many turns they are is how far apart the broker hands them out.
		// Mutation: settle a message as its return is owed.
		peer := s.needPeer(t)
		q, opts, collected, _ := s.wholeAtFirst(ctx, t, "topic.moves", 4)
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
			}, opts)
		collected(before)
		before.awaitSizes(t, "the first holder's turn", 4)
		<-moved
		if _, err := q.Detach(ctx, "topic.moves", "g"); err != nil {
			t.Fatalf("Detach: %v", err)
		}
		after := newBatchJournal()
		subscribeBatch(ctx, t, p, "topic.moves", "g", recordingBatchHandler(after), queue.DefaultBatchOptions())
		var got []string
		after.await(t, "each of the batch to reach the next holder", func(all [][]string) bool {
			got = slices.Concat(all...)
			return len(got) >= 4
		})
		slices.Sort(got)
		if want := []string{"a", "b", "c", "d"}; !slices.Equal(got, want) {
			t.Errorf("the next holder was given %v, want %v", got, want)
		}
	})
}

// wholeAtFirst is a queue whose first turn holds all n of topic's backlog, which a drain with no
// window takes in parts where the broker hands it out so. That turn's window ends once it holds
// them, by its cap or by the clock that collected moves; noWindow is for every turn after it.
func (s *suite) wholeAtFirst(ctx context.Context, t *testing.T, topic string, n int) (q queue.EventQueue, opts *queue.BatchOptions,
	collected func(*batchJournal), noWindow func()) {
	t.Helper()
	inWindow, clock := s.needInWindow(t), &Clock{}
	q = s.startQueue(ctx, t, s.needLingerClock(t)(t, clock))
	opts = queue.NewBatchOptions(clockedWindow.Seconds(), n)
	collected = func(turns *batchJournal) {
		t.Helper()
		awaitState(t, "the first turn's window to hold the whole partition", func() bool {
			return inWindow(q, topic, "g") == n || len(turns.all()) > 0
		})
		clock.Advance(clockedWindow)
	}
	return q, opts, collected, func() { opts.Set(0, queue.DefaultBatchOptions().EffectiveMaxBatch()) }
}
