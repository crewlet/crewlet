package jetstream

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/jetstream/linktest"
)

// deferBudget is the budget the deferral cases run under: a head deferred on
// every delivery is retired at its third.
const deferBudget = 3

// A DEFERRAL ACROSS A STALL KEEPS ITS PLACE AHEAD OF THE MAIL THE STALL HANDED
// OUT LATE, AND THAT MAIL SPENDS NOTHING HOWEVER OFTEN THE HEAD IS DEFERRED.
//
// The member hands e1 to the pull the leaf's loop has open, and the link holds
// it until the loop has given that pull up; mended, it carries e1 and then e2,
// the next pull's answer, which waits in the mailbox as the handler defers e1.
// Each deferral's gate is reopened before the loop reads it (beforeGate), as an
// Unquiesce right behind it would be; every step is read off the broker.
//
// Mutation: keep nothing behind a deferral (atTop's owesHead case), and e2 is
// handed over ahead of e1's redelivery; hand it back through the broker there
// instead (setBackLate), and the next deferral queues e1 behind it.
func TestADeferralAcrossAStallKeepsItsPlaceAheadOfLateMail(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		defers int
	}{
		{"deferred once", 1},
		{"deferred until it retires", deferBudget},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var want []string
			for range min(tc.defers+1, deferBudget) {
				want = append(want, "e1")
			}
			want = append(want, "e2")
			seen, left := deferAcrossStall(t, tc.defers, len(want))
			if !slices.Equal(seen, want) {
				t.Fatalf("the handler saw %v, want %v: mail the stall handed out late "+
					"overtook the deferred e1", seen, want)
			}
			if left != deferBudget-1 {
				t.Fatalf("e2 reached the handler with %d deliveries left, want %d: "+
					"waiting behind the deferral spent a delivery of it", left, deferBudget-1)
			}
		})
	}
}

// deferAcrossStall publishes e1 and e2 across a stalled pull, defers e1 on its
// first defers deliveries, and returns the labels of the handler's first calls
// calls and the deliveries e2 had left, once nothing is pending or in flight.
func deferAcrossStall(t *testing.T, defers, calls int) ([]string, int) {
	t.Helper()
	ctx := t.Context()
	topic := "defer.behind"
	var link *linktest.Link
	var q *Queue
	q = openLeafAcross(t, Config{MaxDeliver: deferBudget, FetchWait: latePullWait, AckWait: leafAckWait,
		beforeGate: func() { _, _ = q.Unquiesce(ctx, topic, "grp") }},
		func(member string) string {
			link = linktest.Slow(t, member, 1<<30)
			return link.Addr()
		})
	type call struct {
		label string
		left  int
	}
	called := make(chan call, 2*deferBudget)
	inHand, release := make(chan struct{}), make(chan struct{})
	e1s := 0 // the loop's alone: it calls the handler one delivery at a time
	if err := q.Subscribe(ctx, topic, "grp", func(hctx context.Context, ev *events.Event) queue.Result {
		left, _ := queue.DeliveriesLeftFor(hctx, ev.ID)
		called <- call{ev.Type, left}
		if ev.Type != "e1" {
			return queue.Ack()
		}
		if e1s++; e1s == 1 {
			inHand <- struct{}{}
			select {
			case <-release:
			case <-ctx.Done():
			}
		}
		if e1s <= defers {
			return queue.Defer(queue.DeferSeatMoved, "the seat moved")
		}
		return queue.Ack()
	}); err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	a := attachmentOf(t, q, topic)
	member := inspector(q)
	// TWO TOPS: the second's pull went into the held link, so the member,
	// mended, answers it with e2 as e1 crosses back. One top leaves a loop
	// that may take e1 off the mend before sending any pull, and nothing
	// asks for e2 while the handler holds e1.
	mend := stallPull(t, q, a, topic, link, 2, func() {
		for _, label := range []string{"e1", "e2"} {
			if err := member.Publish(ctx, topic, &events.Event{ID: uuid.New(), Type: label,
				Timestamp: time.Now().UTC(), Source: "defer-behind"}); err != nil {
				t.Fatalf("Publish %s: %v", label, err)
			}
		}
	})
	mend()
	select {
	case <-inHand:
	case <-time.After(lateHandoutWithin): //fixedwait:liveness
		t.Fatalf("e1 never reached the handler within %v", lateHandoutWithin)
	}
	// E2 WAITS IN THE MAILBOX as the handler defers e1.
	heldPullStep(t, "e2 to wait in the mailbox", func() ([]string, error) {
		if !a.holdsLate() {
			return []string{"nothing waiting in the mailbox"}, nil
		}
		return nil, nil
	})
	close(release)

	var seen []string
	left := -1
	for len(seen) < calls {
		select {
		case c := <-called:
			seen = append(seen, c.label)
			if c.label == "e2" {
				left = c.left
			}
		case <-time.After(lateHandoutWithin): //fixedwait:liveness
			t.Fatalf("the handler saw only %v within %v", seen, lateHandoutWithin)
		}
	}
	// NOTHING IS LEFT TO DELIVER, so no call can follow the ones seen.
	cons, err := member.js.Consumer(ctx, member.mustStream(t, topic), consumerName(topic, "grp"))
	if err != nil {
		t.Fatalf("Consumer: %v", err)
	}
	heldPullStep(t, "the consumer to hold nothing pending or in flight", func() ([]string, error) {
		info, err := cons.Info(ctx)
		if err != nil {
			return nil, fmt.Errorf("consumer info: %w", err)
		}
		if info.NumPending > 0 || info.NumAckPending > 0 {
			return []string{fmt.Sprintf("%d pending, %d in flight", info.NumPending, info.NumAckPending)}, nil
		}
		return nil, nil
	})
	select {
	case c := <-called:
		seen = append(seen, c.label)
	default:
	}
	return seen, left
}
