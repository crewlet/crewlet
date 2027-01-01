package jetstream

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/queue"
)

// unrenewed is a held delivery whose progress never reaches the broker, as on a
// node that stalled past its ack window: the window runs out for real.
type unrenewed struct{ mail }

func (unrenewed) InProgress() error { return nil }

// A MESSAGE DELIVERED AGAIN WHILE IT WAITS ASIDE TAKES ONE PLACE, and comes back
// once: the newer delivery stands for it, at the count the broker has spent.
//
// Mutation: keep the older delivery beside the newer, and two places are taken
// and the Readmit hands the handler the message twice.
func TestAMessageDeliveredAgainWhileItWaitsAsideTakesOnePlace(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	q := openForTest(t, Config{})
	const topic = "aside.again"
	type call struct {
		events, left, room int
	}
	calls := make(chan call, 16)
	n := 0
	if err := q.SubscribeBatch(ctx, topic, "grp", func(hctx context.Context, evs []*events.Event) queue.Result {
		n++
		left, _ := queue.DeliveriesLeftFor(hctx, evs[0].ID)
		room, _ := queue.AsideRoom(hctx)
		calls <- call{events: len(evs), left: left, room: room}
		if n <= 2 {
			return queue.Aside("k", "the case sets it aside")
		}
		return queue.Ack()
	}, func(*events.Event) string { return "one" }, queue.DefaultBatchOptions()); err != nil {
		t.Fatalf("SubscribeBatch: %v", err)
	}
	next := func(what string) call {
		t.Helper()
		select {
		case c := <-calls:
			return c
		case <-time.After(heldPullStepWithin): //fixedwait:liveness
			t.Fatalf("%s: the handler was never called", what)
			return call{}
		}
	}
	if err := q.Publish(ctx, topic, ev(1)); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	a := attachmentOf(t, q, topic)
	// renewable is how many deliveries a holds aside that it can renew.
	renewable := func() int {
		return len(slices.DeleteFunc(slices.Clone(a.aside), func(d asideDelivery) bool {
			_, lapses := d.msg.(unrenewed)
			return lapses
		}))
	}
	untilAside := func(what string) {
		t.Helper()
		heldPullStep(t, what, func() ([]string, error) {
			a.asideMu.Lock()
			defer a.asideMu.Unlock()
			if renewable() == 0 {
				return []string{"nothing set aside"}, nil
			}
			return nil, nil
		})
	}
	first := next("the first delivery")
	untilAside("the first delivery to be aside")
	a.asideMu.Lock()
	a.aside[0].msg = unrenewed{a.aside[0].msg}
	a.asideMu.Unlock()

	second := next("the delivery again, its window run out")
	if second.left != first.left-1 || second.room != queue.MaxAside {
		t.Errorf("delivered again with %d deliveries left and room for %d, want %d and %d: its own place is free",
			second.left, second.room, first.left-1, queue.MaxAside)
	}
	untilAside("the newer delivery to be aside")
	a.asideMu.Lock()
	held := len(a.aside)
	a.asideMu.Unlock()
	if held != 1 {
		t.Errorf("the message takes %d places aside, want one", held)
	}
	if back, err := q.Readmit(ctx, topic, "grp", "k"); err != nil || back != 1 {
		t.Errorf("Readmit = %d, %v, want the message once", back, err)
	}
	if third := next("the message readmitted"); third.events != 1 || third.left != second.left {
		t.Errorf("readmitted, the handler was handed %d deliveries with %d left, want one with %d",
			third.events, third.left, second.left)
	}
}

// A NEWER DELIVERY TAKES THE OLDER ONE'S PLACE WHEREVER AN ATTACHMENT HOLDS IT:
// readmitted for the drain whose own fetch brings the newer, behind a deferral,
// among the late answers of one mailbox, owed a spaced return, or in a partition waiting for the one before it, whose
// handler outlasted its window. A handler is handed the message once, the newer
// delivery of it, which is what settles, and nothing answers for the older.
//
// Mutations, each red: append what a drain fetches unread; leave a list out of
// supersede; join the lane's message to the partition that waits with it.
func TestANewerDeliveryTakesTheOlderOnesPlace(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		held  func(a *attachment, older delivery)
		lane  func(older, newer mail) []pullAnswer
		topic func(older, newer mail) []pullAnswer
		// waiting is what an earlier pull of the topic left in its mailbox.
		waiting func(older, newer mail) []mail
	}{
		"readmitted, its own drain fetching it": {
			held: func(a *attachment, older delivery) { a.keepForNextDrain([]delivery{older}) },
			topic: func(_, newer mail) []pullAnswer {
				return []pullAnswer{{delivered: []mail{newer}}, {}}
			},
		},
		"readmitted, the lane fetching it first": {
			held:  func(a *attachment, older delivery) { a.keepForNextDrain([]delivery{older}) },
			lane:  func(_, newer mail) []pullAnswer { return []pullAnswer{{delivered: []mail{newer}}, {}} },
			topic: func(_, _ mail) []pullAnswer { return []pullAnswer{{}} },
		},
		"behind a deferral": {
			held: func(a *attachment, older delivery) {
				a.deferAtHead([]delivery{{seq: 1}}, []bool{false})
				a.setQuiesced(false) // The seat held again: mail is taken.
				a.keepBehind([]delivery{older})
			},
			topic: func(_, newer mail) []pullAnswer {
				return []pullAnswer{{delivered: []mail{newer}}, {}}
			},
		},
		"twice among the late answers a deferral holds back": {
			held: func(a *attachment, _ delivery) {
				a.deferAtHead([]delivery{{seq: 1}}, []bool{false})
				a.setQuiesced(false) // The seat held again: mail is taken.
				a.keepBehind(a.lateMail())
			},
			waiting: func(older, newer mail) []mail { return []mail{older, newer} },
			topic:   func(_, _ mail) []pullAnswer { return []pullAnswer{{}} },
		},
		"owed a spaced return": {
			held: func(a *attachment, older delivery) {
				a.returnMsg(t.Context(), older.msg, older.ev, time.Second, queue.OutcomePass, "", false)
			},
			topic: func(_, newer mail) []pullAnswer {
				return []pullAnswer{{delivered: []mail{newer}}, {}}
			},
		},
		"in a partition that waits": {
			lane: func(older, newer mail) []pullAnswer {
				first := conversationMsg(t, "first", "first", 2, 0, true)
				return []pullAnswer{{delivered: []mail{first, older}}, {delivered: []mail{newer}}, {}}
			},
			topic: func(_, _ mail) []pullAnswer { return []pullAnswer{{}} },
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			older := conversationMsg(t, "again", "again", 7, 1, tc.lane != nil)
			newer := &answeredMsg{data: older.data,
				md: &jetstream.MsgMetadata{NumDelivered: 2, Sequence: older.md.Sequence}}
			cons := &scriptedConsumer{t: t, answers: tc.topic(older, newer)}
			if tc.waiting != nil {
				cons.leave(tc.waiting(older, newer))
			}
			a := spacingAttachment(t, cons)
			if tc.lane != nil {
				a.lane = &scriptedConsumer{t: t, answers: tc.lane(older, newer)}
			}
			if tc.held != nil {
				d, ok := a.toDelivery(older)
				if !ok {
					t.Fatal("the older delivery does not decode")
				}
				tc.held(a, d)
			}
			var got [][]string
			key := func(ev *events.Event) string { c, _ := ev.Payload["conversation"].(string); return c }
			opts := queue.DefaultBatchOptions()
			for range 2 {
				a.dispatchBatch(t.Context(), a.drain(t.Context(), opts), func(_ context.Context, evs []*events.Event) queue.Result {
					var types []string
					for _, ev := range evs {
						types = append(types, ev.Type)
					}
					if slices.Contains(types, "again") {
						got = append(got, types)
					}
					return queue.Ack()
				}, key, opts)
			}
			if fmt.Sprint(got) != "[[again]]" {
				t.Errorf("handlers were handed the message as %v, want it once", got)
			}
			if older.acked != 0 || newer.acked != 1 || older.naked != 0 || len(older.delays) != 0 {
				t.Errorf("the older delivery was acknowledged %d times and returned %d and %v, the newer "+
					"acknowledged %d, want the newer once and nothing else", older.acked, older.naked,
					older.delays, newer.acked)
			}
		})
	}
}

// WHAT A LATE ANSWER BRINGS WHILE THE ASIDE LIST IS FULL IS HANDED OVER, its delivery
// unspent, by either loop, which asks the broker for nothing: left in the mailbox it would
// be delivered again once its window lapsed.
//
// Mutation: leave it in the mailbox, or hand it back.
func TestALateAnswerWhileTheAsideListIsFullIsHandedOver(t *testing.T) {
	t.Parallel()
	opts := queue.DefaultBatchOptions()
	for name, cycle := range map[string]func(a *attachment, h queue.Handler){
		"a batch": func(a *attachment, h queue.Handler) {
			a.dispatchBatch(t.Context(), a.drain(t.Context(), opts), func(ctx context.Context, evs []*events.Event) queue.Result {
				return h(ctx, evs[0])
			}, func(ev *events.Event) string { return ev.Type }, opts)
		},
		"one at a time": func(a *attachment, h queue.Handler) { a.takeOne(t.Context(), h) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			late := deliveredEvent("late", 7)
			cons := &scriptedConsumer{t: t} // Asked for anything, it fails the case.
			cons.leave([]mail{late})
			a := spacingAttachment(t, cons)
			for range queue.MaxAside + 1 {
				a.aside = append(a.aside, asideDelivery{key: "k"})
			}
			var got []string
			for range 2 {
				cycle(a, func(_ context.Context, ev *events.Event) queue.Result {
					got = append(got, ev.Type)
					return queue.Ack()
				})
			}
			if !slices.Equal(got, []string{"late"}) || late.acked != 1 || late.naked != 0 || len(late.delays) != 0 {
				t.Errorf("handed over %v, acknowledged %d times, returned %d and %v; want it once, and no return",
					got, late.acked, late.naked, late.delays)
			}
		})
	}
}

// WHAT WAS HANDED BACK COUNTS UNTIL IT HAS RUN: with as many aside as the bound, one kept for
// the next drain, or still waiting its turn in this one, has neither mailbox asked for more.
//
// Mutations, each red: count none that is kept, or none waiting its turn; or read the lane
// past the bound, before a drain or between two turns.
func TestWhatIsHandedBackCountsAsideUntilItHasRun(t *testing.T) {
	t.Parallel()
	for name, back := range map[string][]string{"kept for the drain": {"a"}, "waiting its turn in it": {"a", "b"}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			// ASKED FOR ANYTHING, either fails the case: neither has an answer.
			a := spacingAttachment(t, &scriptedConsumer{t: t})
			a.lane = &scriptedConsumer{t: t}
			for range queue.MaxAside {
				a.aside = append(a.aside, asideDelivery{key: "k"})
			}
			for i, typ := range back {
				d, ok := a.toDelivery(deliveredEvent(typ, uint64(7+i)))
				if !ok {
					t.Fatalf("%s does not decode", typ)
				}
				a.keepForNextDrain([]delivery{d})
			}
			opts := queue.DefaultBatchOptions()
			var ran []string
			a.dispatchBatch(t.Context(), a.drain(t.Context(), opts), func(_ context.Context, evs []*events.Event) queue.Result {
				for _, ev := range evs {
					ran = append(ran, ev.Type)
				}
				return queue.Ack()
			}, func(ev *events.Event) string { return ev.Type }, opts)
			if !slices.Equal(ran, back) {
				t.Errorf("ran %v, want %v", ran, back)
			}
		})
	}
}

// WHAT AN ATTACHMENT HOLDS ASIDE HAS A MOST (the package doc of queue): the bound, the
// drain in hand as it is passed, and what a late answer brings in each of its two mailboxes,
// a drain's worth each. The broker is asked for no more.
//
// Mutation: take new mail past the bound, and the script runs out of answers.
func TestTheMostAnAttachmentHoldsAside(t *testing.T) {
	t.Parallel()
	for batch, most := range map[int]int{20: 124, 100: 364} {
		t.Run(fmt.Sprint(batch), func(t *testing.T) {
			t.Parallel()
			seq := uint64(0)
			mails := func(lane bool) []mail {
				out := make([]mail, batch)
				for i := range out {
					seq++
					name := fmt.Sprint("m", seq)
					out[i] = conversationMsg(t, name, name, seq, 0, lane)
				}
				return out
			}
			topic := &scriptedConsumer{t: t, answers: []pullAnswer{{delivered: mails(false)}}}
			lane := &scriptedConsumer{t: t, answers: []pullAnswer{{}}}
			a := spacingAttachment(t, topic)
			a.lane = lane
			for range queue.MaxAside {
				a.aside = append(a.aside, asideDelivery{key: "k"})
			}
			opts := queue.NewBatchOptions(0, batch)
			handed := 0
			for range 4 { // The drain in hand, the one that keeps the late mail, and that in two.
				a.dispatchBatch(t.Context(), a.drain(t.Context(), opts), func(_ context.Context, evs []*events.Event) queue.Result {
					if handed++; handed == 1 {
						topic.leave(mails(false))
						lane.leave(mails(true))
					}
					return queue.Aside("k", "the case sets it aside")
				}, func(ev *events.Event) string { return ev.Type }, opts)
			}
			if got := len(a.aside); got != most || handed != 3*batch {
				t.Errorf("%d are held aside, %d of them new, want %d and %d", got, handed, most, 3*batch)
			}
		})
	}
}

// A LOOP TAKING ONE AT A TIME FORGETS THE RETURN IT OWES a message it is handed
// again, before it sends what it owes: sent, the return would reschedule the
// delivery its handler runs on.
//
// Mutation: send what the loop owes before reading what it was handed, and the
// older delivery is returned.
func TestALoopOwesNoReturnOfAMessageItWasHandedAgain(t *testing.T) {
	t.Parallel()
	older := deliveredEvent("again", 7)
	newer := &answeredMsg{data: older.data,
		md: &jetstream.MsgMetadata{NumDelivered: 2, Sequence: older.md.Sequence}}
	a := spacingAttachment(t, &scriptedConsumer{t: t, answers: []pullAnswer{{delivered: []mail{older}},
		{delivered: []mail{newer}}, {}}})
	outcomes := []queue.Result{spacedOutcomes["pass"], queue.Ack()}
	for _, res := range outcomes {
		a.takeOne(t.Context(), func(context.Context, *events.Event) queue.Result { return res })
	}
	if len(older.delays) != 0 || older.acked != 0 || newer.acked != 1 {
		t.Errorf("the older delivery was returned %v and acknowledged %d times, the newer acknowledged %d; "+
			"want the newer once and nothing else", older.delays, older.acked, newer.acked)
	}
}

// A MESSAGE DELIVERED AGAIN WHILE ITS HANDLER RUNS WAITS FOR THAT HANDLER'S
// ANSWER, which settles the newer delivery: acknowledged it reaches no second
// handler, returned it is judged at the count the broker has spent, and set
// aside it takes one place, the newer delivery's. Held to both loops.
//
// Mutation, red for each: apply the answer to the delivery the handler was
// handed ([attachment.newest]).
func TestAHandlersAnswerSettlesTheDeliveryThatCameMeanwhile(t *testing.T) {
	t.Parallel()
	key := func(*events.Event) string { return "one" }
	opts := queue.DefaultBatchOptions()
	loops := map[string]func(ctx context.Context, a *attachment, h queue.Handler){
		"one at a time": func(ctx context.Context, a *attachment, h queue.Handler) { a.takeOne(ctx, h) },
		"a batch": func(ctx context.Context, a *attachment, h queue.Handler) {
			a.dispatchBatch(ctx, a.drain(ctx, opts), func(ctx context.Context, evs []*events.Event) queue.Result {
				return h(ctx, evs[0])
			}, key, opts)
		},
	}
	outcomes := map[string]struct {
		res  queue.Result
		want func(a *attachment, newer *answeredMsg) bool
	}{
		"acknowledged": {queue.Ack(), func(_ *attachment, newer *answeredMsg) bool { return newer.acked == 1 }},
		"passed":       {spacedOutcomes["pass"], func(_ *attachment, newer *answeredMsg) bool { return len(newer.delays) == 1 }},
		"set aside": {queue.Aside("k", "the case sets it aside"), func(a *attachment, newer *answeredMsg) bool {
			return len(a.aside) == 1 && a.aside[0].msg == mail(newer)
		}},
	}
	for loop, take := range loops {
		for outcome, tc := range outcomes {
			t.Run(loop+", "+outcome, func(t *testing.T) {
				t.Parallel()
				older := deliveredEvent("again", 7)
				newer := &answeredMsg{data: older.data,
					md: &jetstream.MsgMetadata{NumDelivered: 2, Sequence: older.md.Sequence}}
				other := deliveredEvent("other", 8)
				cons := &scriptedConsumer{t: t, answers: []pullAnswer{{delivered: []mail{older}}, {}}}
				a := spacingAttachment(t, cons)
				var handed []string
				h := func(_ context.Context, ev *events.Event) queue.Result {
					handed = append(handed, ev.Type)
					if len(handed) == 1 {
						cons.leave([]mail{newer, other})
						return tc.res
					}
					return queue.Ack()
				}
				for range 3 {
					take(t.Context(), a, h)
				}
				if !slices.Equal(handed, []string{"again", "other"}) {
					t.Errorf("handlers were handed %q, want the message once and then the other", handed)
				}
				if older.acked+older.naked+older.termed+len(older.delays) != 0 || !tc.want(a, newer) {
					t.Errorf("the older delivery was answered (%+v) or the newer was not (%+v), %d aside",
						older, newer, len(a.aside))
				}
			})
		}
	}
}

// AND ITS PLACE AS KEPT MAIL, so that a stop met before it runs keeps it rather than
// charging it ([attachment.setBack]): whether the drain that takes the older one is
// brought the newer by its own read, or by the lane's before a later partition.
//
// Mutation: leave the newer unmarked, by either read.
func TestANewerDeliveryIsKeptMailAsTheOlderWas(t *testing.T) {
	t.Parallel()
	key := func(ev *events.Event) string { c, _ := ev.Payload["conversation"].(string); return c }
	for name, person := range map[string]bool{"its own drain's read": false, "the lane's between partitions": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			older := conversationMsg(t, "again", "again", 7, 1, person)
			newer := &answeredMsg{data: older.data,
				md: &jetstream.MsgMetadata{NumDelivered: 2, Sequence: older.md.Sequence}}
			brings := &scriptedConsumer{t: t, answers: []pullAnswer{{delivered: []mail{newer}}, {}}}
			a := spacingAttachment(t, brings)
			if person {
				a.cons = &scriptedConsumer{t: t, answers: []pullAnswer{{}}}
			}
			d, ok := a.toDelivery(older)
			if !ok {
				t.Fatal("the older delivery does not decode")
			}
			a.keepForNextDrain([]delivery{d})
			opts := queue.DefaultBatchOptions()
			var held []delivery
			if person {
				a.lane = &scriptedConsumer{t: t, answers: []pullAnswer{{}}}
				left := queue.NewDispatch(a.drain(t.Context(), opts), key, a.mailbag(), nil, &a.tried)
				a.lane = brings
				a.gatherWaiting(t.Context(), left, opts.EffectiveMaxBatch(), true)
				held = left.Rest()
			} else {
				held = a.drain(t.Context(), opts)
			}
			if len(held) != 1 || nthDelivery(held[0].msg) != 2 || !held[0].readmitted {
				t.Errorf("the drain holds %v, want the newer delivery alone, marked as kept", held)
			}
		})
	}
}

// NO TURN RUNS ON A GATHERING A GATE CUT SHORT, though the gate has opened again by the
// time the turn is due: the lane was not read, and a person's message may wait there.
//
// Mutation: say all was asked, and the turn runs ahead of that message.
func TestAShutGateIsNoGathering(t *testing.T) {
	t.Parallel()
	a := spacingAttachment(t, &scriptedConsumer{t: t, answers: []pullAnswer{{}}})
	left := queue.NewDispatch([]delivery{}, func(*events.Event) string { return "" }, a.mailbag(), nil, &a.tried)
	for _, shut := range []bool{true, false} {
		a.quiesced.Store(shut)
		if gathered, answered := a.gatherWaiting(t.Context(), left, 1, true); gathered == shut || !answered {
			t.Errorf("with the gate shut %v, gathered is %v and answered %v, want %v and true", shut, gathered, answered, !shut)
		}
	}
}
