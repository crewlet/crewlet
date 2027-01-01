package jetstream

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/queue"
)

// A LIFTED GATE IS READ AT ONCE, not at the loop's next poll, whichever loop waits
// at it and whichever of the two shut it. A seat that has started, was resumed or is
// proven again may have mail waiting, and a person who waits for the answer.
//
// The poll is longer than the case, so only the lift can have woken the loop.
//
// Mutation: wait the poll out at a shut gate, in either loop, or leave the wake out
// of ResumeTopic or of Unquiesce.
func TestALiftedGateIsReadAtOnce(t *testing.T) {
	t.Parallel()
	const topic, group = "seat.reopened", "grp"
	ack := func(done chan<- struct{}) queue.Result {
		done <- struct{}{}
		return queue.Ack()
	}
	attach := map[string]func(ctx context.Context, q *Queue, done chan<- struct{}) error{
		"one by one": func(ctx context.Context, q *Queue, done chan<- struct{}) error {
			return q.Subscribe(ctx, topic, group,
				func(context.Context, *events.Event) queue.Result { return ack(done) })
		},
		"in batches": func(ctx context.Context, q *Queue, done chan<- struct{}) error {
			return q.SubscribeBatch(ctx, topic, group,
				func(context.Context, []*events.Event) queue.Result { return ack(done) },
				func(*events.Event) string { return "" }, nil)
		},
	}
	for how, attachTo := range attach {
		for _, quiesced := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/quiesced=%v", how, quiesced), func(t *testing.T) {
				t.Parallel()
				ctx := t.Context()
				q := openForTest(t, Config{FetchWait: time.Hour})
				step := func(what string, err error) {
					t.Helper()
					if err != nil {
						t.Fatalf("%s: %v", what, err)
					}
				}
				at, err := q.Attachment(ctx, topic, group)
				step("Attachment", err)
				// HELD THROUGH THE ATTACH, as a starting seat's inbox is: no pull
				// of the loop is open when the case shuts the gate.
				step("PauseTopic", q.PauseTopic(ctx, topic, group, at, "case"))
				done := make(chan struct{}, 2)
				step("attach", attachTo(ctx, q, done))
				a := attachmentOf(t, q, topic)
				parked := func(top uint64) {
					t.Helper()
					heldPullStep(t, "the loop to stand at the shut gate", func() ([]string, error) {
						l, err := loopOf(q, a)
						if err != nil || l.Parked && l.Cycles >= top {
							return nil, err
						}
						return []string{fmt.Sprintf("the loop at cycle %d, parked %v", l.Cycles, l.Parked)}, nil
					})
				}
				parked(1)
				step("Publish", q.Publish(ctx, topic, &events.Event{ID: uuid.New(), Type: "e1", Timestamp: time.Now().UTC()}))

				if quiesced {
					_, err = q.Quiesce(ctx, topic, group)
					step("Quiesce", err)
				}
				step("ResumeTopic", q.ResumeTopic(ctx, topic, group, at, "case"))
				if quiesced {
					// THE HOLD'S OWN WAKE IS SPENT FIRST, or it would stand in for
					// the other's.
					parked(2)
					_, err = q.Unquiesce(ctx, topic, group)
					step("Unquiesce", err)
				}
				select {
				case <-done:
				case <-time.After(heldPullStepWithin): //fixedwait:liveness
					t.Fatal("the lift woke nobody: the mail waits for the loop's next poll")
				}
			})
		}
	}
}
