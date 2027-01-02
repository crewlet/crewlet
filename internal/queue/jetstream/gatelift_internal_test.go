package jetstream

import (
	"context"
	"log/slog"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/queue"
)

// liftHold is an [Config.afterGate] that drops a's holds once its gate was read shut for the nth time.
func liftHold(nth int) func(*attachment) {
	shut := 0
	return func(a *attachment) {
		a.q.mu.Lock()
		defer a.q.mu.Unlock()
		if len(a.q.holds[a.key]) == 0 {
			return
		}
		if shut++; shut == nth {
			delete(a.q.holds, a.key)
		}
	}
}

// heldAttachment is an attachment on a queue whose messages have budget deliveries and whose gate
// readings after is told of, and what holds its inbox. It reads nothing: the case hands it its mail.
func heldAttachment(t *testing.T, budget int, after func(*attachment)) (a *attachment, hold func()) {
	t.Helper()
	q := openForTest(t, Config{MaxDeliver: budget})
	q.cfg.afterGate = after
	a = &attachment{q: q, key: attachKey{"gate.lift", "grp"}, log: slog.New(slog.DiscardHandler),
		cons: &scriptedConsumer{t: t, answers: []pullAnswer{{}}}, fetching: t.Context()}
	return a, func() {
		q.mu.Lock()
		defer q.mu.Unlock()
		q.holds[a.key] = map[string]struct{}{"the case's": {}}
	}
}

// inHandAs is msg in a's hand, taken with the gate open, on the given delivery.
func inHandAs(t *testing.T, a *attachment, msg *answeredMsg, nth int) delivery {
	t.Helper()
	msg.md.NumDelivered = uint64(nth)
	d, ok := a.toDelivery(msg)
	if !ok || d.gateShut {
		t.Fatalf("premise: the message came as %+v, %v, want it taken with the gate open", d, ok)
	}
	return d
}

// A HOLD LIFTED AS THE LOOP READS ITS GATE COSTS THE MAIL IN HAND NOTHING, wherever the loop meets it:
// the gate was shut by the hold, whatever is so a moment later, so the mail waits here for the next
// drain. ON ITS LAST DELIVERY the message would be given up, with nothing wrong with it.
//
// Mutation: read the reason apart from the gate at any of the places, and its cases go red.
func TestAHoldLiftedAsTheGateIsReadSpendsNothing(t *testing.T) {
	t.Parallel()
	const budget = 3
	for place, meets := range map[string]func(a *attachment, hold func(), msg *answeredMsg, nth int){
		"before its handler": func(a *attachment, hold func(), msg *answeredMsg, nth int) {
			msg.md.NumDelivered = uint64(nth)
			// THE HOLD LANDS WITH THE MESSAGE IN HAND, and is lifted at the reading after.
			lift, taken := a.q.cfg.afterGate, false
			a.q.cfg.afterGate = func(a *attachment) {
				if !taken {
					taken = true
					hold()
					return
				}
				lift(a)
			}
			a.dispatchOne(t.Context(), msg, false, func(context.Context, *events.Event) queue.Result {
				t.Error("a handler ran on mail the hold met")
				return queue.Ack()
			})
		},
		"between two turns of a drain": func(a *attachment, hold func(), msg *answeredMsg, nth int) {
			first := inHandAs(t, a, conversationMsg(t, "first", "C1", 1, 1, false), 1)
			a.dispatchBatch(t.Context(), []delivery{first, inHandAs(t, a, msg, nth)},
				func(_ context.Context, evs []*events.Event) queue.Result {
					if evs[0].Type == "first" {
						hold()
					}
					return queue.Ack()
				}, func(ev *events.Event) string { return ev.Type }, queue.DefaultBatchOptions())
		},
		"with no room for it in the drain": func(a *attachment, hold func(), msg *answeredMsg, nth int) {
			d := inHandAs(t, a, msg, nth)
			hold()
			a.putOff(t.Context(), []delivery{d})
		},
	} {
		// AT THE SECOND READING TOO: another may come before the one that decides.
		for lifted := 1; lifted <= 2; lifted++ {
			for _, nth := range []int{1, budget} {
				t.Run(place+"/lifted at reading "+strconv.Itoa(lifted)+"/delivery "+strconv.Itoa(nth), func(t *testing.T) {
					t.Parallel()
					a, hold := heldAttachment(t, budget, liftHold(lifted))
					msg := conversationMsg(t, "second", "C2", 2, 2, false)
					meets(a, hold, msg, nth)
					if msg.naked != 0 || msg.termed != 0 || len(msg.delays) != 0 {
						t.Errorf("the message went back %d times and was given up %d times, want it kept", msg.naked, msg.termed)
					}
				})
			}
		}
	}
}

// SO IT IS AS A DRAIN'S WINDOW CLOSES on a hold, through a subscription's own loop: the next drain
// hands the message over with no delivery spent, on its last one too.
//
// Mutation: read the reason apart from the gate past the drain, and the last one is given up.
func TestAHoldLiftedAsADrainEndsSpendsNothing(t *testing.T) {
	t.Parallel()
	for lifted := 1; lifted <= 3; lifted++ {
		for _, budget := range []int{1, 3} {
			t.Run("lifted at reading "+strconv.Itoa(lifted)+"/of "+strconv.Itoa(budget), func(t *testing.T) {
				t.Parallel()
				ctx := t.Context()
				const topic, group = "gate.window", "grp"
				q := openForTest(t, Config{MaxDeliver: budget, FetchWait: 25 * time.Millisecond})
				q.cfg.afterGate = liftHold(lifted)
				var mu sync.Mutex
				var lefts []int
				if err := q.SubscribeBatch(ctx, topic, group, func(hctx context.Context, evs []*events.Event) queue.Result {
					left, _ := queue.DeliveriesLeftFor(hctx, evs[0].ID)
					mu.Lock()
					defer mu.Unlock()
					lefts = append(lefts, left)
					return queue.Ack()
				}, nil, queue.NewBatchOptions(1, 10)); err != nil {
					t.Fatal(err)
				}
				at, err := q.Attachment(ctx, topic, group)
				if err != nil {
					t.Fatal(err)
				}
				if err := q.Publish(ctx, topic, &events.Event{ID: uuid.New(), Type: "e1",
					Timestamp: time.Now().UTC(), Source: "gate-lift"}); err != nil {
					t.Fatal(err)
				}
				heldPullStep(t, "the window to hold the message", func() ([]string, error) {
					if q.InWindow(topic, group) == 0 {
						return []string{"nothing in a window"}, nil
					}
					return nil, nil
				})
				if err := q.PauseTopic(ctx, topic, group, at, "the case's"); err != nil {
					t.Fatal(err)
				}
				heldPullStep(t, "the message to be handed over", func() ([]string, error) {
					dead, err := inspector(q).DeadLetters(ctx, topic, group)
					mu.Lock()
					defer mu.Unlock()
					if err == nil && len(dead) == 0 && len(lefts) == 0 {
						return []string{"no handler ran"}, nil
					}
					return nil, err
				})
				mu.Lock()
				defer mu.Unlock()
				if !slices.Equal(lefts, []int{budget - 1}) {
					t.Errorf("the handler's calls left %v deliveries, want [%d]: the hold spends none", lefts, budget-1)
				}
			})
		}
	}
}

// WHAT A HELD ATTACHMENT HAS IN HAND AS IT IS LET GO GOES BACK AT ONCE, kept for no later drain: none
// comes, and the seat's next node would wait out the ack window for it.
//
// Mutation: name the hold ahead of the detach.
func TestAHeldAttachmentLetGoKeepsNothing(t *testing.T) {
	t.Parallel()
	a, hold := heldAttachment(t, 3, nil)
	msg := conversationMsg(t, "second", "C2", 2, 2, false)
	d := inHandAs(t, a, msg, 1)
	hold()
	a.detached.Store(true)
	a.putOff(t.Context(), []delivery{d})
	if kept := len(a.keeps()); msg.naked != 1 || kept != 0 {
		t.Errorf("the message went back %d times and %d are kept here, want it back once and none kept", msg.naked, kept)
	}
}
