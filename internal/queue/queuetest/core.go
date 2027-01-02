package queuetest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/topics"
)

// runCore covers the properties every producer and consumer depends on:
// delivery, competition inside a group, isolation between groups, the durable
// mailbox, redelivery and its dead-letter floor, and the graceful-drain
// protocol.
func (s *suite) runCore(t *testing.T) {
	ctx := t.Context()

	t.Run("publish_subscribe", func(t *testing.T) {
		t.Parallel()
		q := s.start(ctx, t)
		j := newJournal()
		subscribe(ctx, t, q, "topic.a", "grp1", recordingHandler(j))

		ev := newEvent("test_event")
		publish(ctx, t, q, "topic.a", ev)

		j.awaitLabels(t, "the published event", "test_event")
	})

	t.Run("multiple_subscribers_different_topics", func(t *testing.T) {
		t.Parallel()
		q := s.start(ctx, t)
		a, b := newJournal(), newJournal()
		subscribe(ctx, t, q, "topic.a", "g", recordingHandler(a))
		subscribe(ctx, t, q, "topic.b", "g", recordingHandler(b))

		publish(ctx, t, q, "topic.a", newEvent("a"))
		publish(ctx, t, q, "topic.b", newEvent("b"))

		a.awaitLabels(t, "topic.a's subscriber", "a")
		b.awaitLabels(t, "topic.b's subscriber", "b")
	})

	t.Run("multiple_groups_receive_same_event", func(t *testing.T) {
		t.Parallel()
		// A LOG'S TOPIC: a mailbox has one group.
		const topic = "crewlet.events.y"
		q := s.start(ctx, t)
		g1, g2 := newJournal(), newJournal()
		subscribe(ctx, t, q, topic, "g1", recordingHandler(g1))
		subscribe(ctx, t, q, topic, "g2", recordingHandler(g2))

		publish(ctx, t, q, topic, newEvent("t"))

		// A copy each: competition happens BETWEEN the members of one
		// group, never across groups.
		g1.awaitLabels(t, "group g1's copy", "t")
		g2.awaitLabels(t, "group g2's copy", "t")
	})

	t.Run("distinct_pairs_never_share_a_subscription", func(t *testing.T) {
		t.Parallel()
		// Two pairs that differ only in a character a backend is tempted to
		// rewrite when it flattens (topic, group) into one broker-side name
		// (e.g. "." to "_"): topic `a.b` and `a_b` would land on ONE consumer,
		// two seats sharing an inbox, defeating seat ownership's mutual
		// exclusion. Every other topic here is plain lowercase dotted, so
		// nothing else would reveal it.
		//
		// A backend MAY REFUSE a name it cannot represent, and this skips if
		// it does. What it may not do is accept two distinct pairs and quietly
		// alias them.
		q := s.start(ctx, t)

		// Topic side: one group, two topics differing only by . vs _.
		dotted, under := newJournal(), newJournal()
		if err := q.Subscribe(ctx, "coll.a.b", "g", recordingHandler(dotted)); err != nil {
			t.Skipf("backend refuses the topic name coll.a.b: %v", err)
		}
		if err := q.Subscribe(ctx, "coll.a_b", "g", recordingHandler(under)); err != nil {
			t.Skipf("backend refuses the topic name coll.a_b: %v", err)
		}
		publish(ctx, t, q, "coll.a.b", newEvent("to-dotted"))
		publish(ctx, t, q, "coll.a_b", newEvent("to-under"))

		dotted.awaitLabels(t, "the dotted topic's own event", "to-dotted")
		under.awaitLabels(t, "the underscored topic's own event", "to-under")
		dotted.staysAt(ctx, t, 1, "two topics collapsed onto one subscription")
		under.staysAt(ctx, t, 1, "two topics collapsed onto one subscription")

		// Group side: one topic, two groups differing only by . vs _. Distinct
		// groups each get a copy; aliased ones would COMPETE for one.
		gd, gu := newJournal(), newJournal()
		if err := q.Subscribe(ctx, "crewlet.events.coll.shared", "h.i", recordingHandler(gd)); err != nil {
			t.Skipf("backend refuses the group name h.i: %v", err)
		}
		if err := q.Subscribe(ctx, "crewlet.events.coll.shared", "h_i", recordingHandler(gu)); err != nil {
			t.Skipf("backend refuses the group name h_i: %v", err)
		}
		publish(ctx, t, q, "crewlet.events.coll.shared", newEvent("fanout"))

		gd.awaitLabels(t, "the dotted group's copy", "fanout")
		gu.awaitLabels(t, "the underscored group's copy", "fanout")
	})

	t.Run("consumer_group_competing", func(t *testing.T) {
		t.Parallel()
		q := s.start(ctx, t)
		shared := newJournal()
		subscribe(ctx, t, q, "topic.x", "grp", recordingHandler(shared))
		subscribe(ctx, t, q, "topic.x", "grp", recordingHandler(shared))

		publish(ctx, t, q, "topic.x", newEvent("t"))

		shared.await(t, "exactly one member to take the event",
			func(seen []string) bool { return len(seen) == 1 })
		shared.staysAt(ctx, t, 1, "one event delivered to a two-member group")
	})

	t.Run("members_of_a_group_compete", func(t *testing.T) {
		t.Parallel()
		q := s.start(ctx, t)
		// Each member journals its own name, so the sequence records WHO
		// was chosen. Delivering always to the first-registered member
		// made a double-attach split-brain invisible: two nodes consuming
		// one seat looked like one, so "exactly one delivery" passed
		// while a real Shared subscription split the traffic and ran two
		// interleaved turn streams.
		by := newJournal()
		for _, who := range []string{"a", "b"} {
			subscribe(ctx, t, q, "topic", "grp", func(_ context.Context, ev *events.Event) queue.Result {
				by.record(who + "|" + labelOf(ev))
				return queue.Ack()
			})
		}

		for i := range 4 {
			publish(ctx, t, q, "topic", newEvent("e"+string(rune('0'+i))))
		}

		if s.caps.StrictRoundRobin {
			by.awaitLabels(t, "strict round-robin across the group",
				"a|e0", "b|e1", "a|e2", "b|e3")
			return
		}
		// Without strict rotation the group owes exactly one thing: every
		// event reaches exactly ONE member. It does NOT owe the sharing of a
		// burst — measured, a broker dispatching a shared subscription by
		// available permits hands one consumer as many entries as it has
		// room for, so a single member legitimately takes all four.
		// Requiring both to participate asserted the twin's dispatch
		// strategy as though it were a broker requirement.
		//
		// Each event carries its own label so this checks per-EVENT delivery
		// rather than counting deliveries, which a backend could satisfy by
		// handling two events twice and losing two.
		by.await(t, "every event to reach exactly one member", func(seen []string) bool {
			handled := map[string]int{}
			for _, entry := range seen {
				_, label, _ := strings.Cut(entry, "|")
				handled[label]++
			}
			if len(handled) != 4 {
				return false
			}
			for _, n := range handled {
				if n != 1 {
					return false
				}
			}
			return true
		})
	})

	t.Run("subscribe_after_start", func(t *testing.T) {
		t.Parallel()
		q := s.start(ctx, t)
		j := newJournal()
		subscribe(ctx, t, q, "topic.late", "grp", recordingHandler(j))
		publish(ctx, t, q, "topic.late", newEvent("late"))
		j.awaitLabels(t, "a subscription added after start", "late")
	})

	t.Run("an_unowned_subscription_holds_its_mail", func(t *testing.T) {
		t.Parallel()
		// The property seat ownership rests on. A subscription with
		// nothing attached retains what is published to it and replays it
		// on attach; without this a seat between owners loses every event
		// published in the gap.
		q := s.start(ctx, t)
		const topic, group = "crewlet.agent.alice.inbox", "agent-alice"
		created, err := q.EnsureSubscription(ctx, topic, group)
		if err != nil {
			t.Fatalf("EnsureSubscription: %v", err)
		}
		if !created {
			t.Fatalf("EnsureSubscription reported the subscription already existed")
		}
		for _, label := range []string{"e0", "e1", "e2"} {
			publish(ctx, t, q, topic, newEvent(label))
		}
		backlog := s.backlog(ctx, t)
		awaitState(t, "three retained events", func() bool {
			return len(backlog(q, topic, group)) == 3
		})

		j := newJournal()
		subscribe(ctx, t, q, topic, group, recordingHandler(j))
		j.awaitLabels(t, "the retained mail to replay in order", "e0", "e1", "e2")
	})

	t.Run("ensure_subscription_reports_creation", func(t *testing.T) {
		t.Parallel()
		q := s.start(ctx, t)
		created, err := q.EnsureSubscription(ctx, "topic.ensure", "grp")
		if err != nil || !created {
			t.Fatalf("first EnsureSubscription = (%v, %v), want (true, nil)", created, err)
		}
		// Creating one that exists is success, not an error — a boot that
		// re-declares every seat's inbox must be a no-op.
		created, err = q.EnsureSubscription(ctx, "topic.ensure", "grp")
		if err != nil || created {
			t.Fatalf("second EnsureSubscription = (%v, %v), want (false, nil)", created, err)
		}
	})

	t.Run("delete_subscription_discards_retained_mail", func(t *testing.T) {
		t.Parallel()
		// The destructive half: a decommissioned role's inbox must not
		// accumulate undeliverable events forever, and deleting must not
		// require a local consumer — role removal cannot depend on which
		// node happened to run the seat.
		backlog := s.backlog(ctx, t)
		q := s.start(ctx, t)
		if _, err := q.EnsureSubscription(ctx, "topic.gone", "grp"); err != nil {
			t.Fatalf("EnsureSubscription: %v", err)
		}
		publish(ctx, t, q, "topic.gone", newEvent("e1"))
		awaitState(t, "the event to be retained", func() bool {
			return len(backlog(q, "topic.gone", "grp")) == 1
		})

		deleted, err := q.DeleteSubscription(ctx, "topic.gone", "grp", 0)
		if err != nil || !deleted {
			t.Fatalf("DeleteSubscription = (%v, %v), want (true, nil)", deleted, err)
		}
		if got := backlog(q, "topic.gone", "grp"); len(got) != 0 {
			t.Fatalf("deleting the subscription left %v behind", labelsOf(got))
		}

		// Already gone is the desired end state, not an error.
		deleted, err = q.DeleteSubscription(ctx, "topic.gone", "grp", 0)
		if err != nil || deleted {
			t.Fatalf("second DeleteSubscription = (%v, %v), want (false, nil)", deleted, err)
		}
	})

	t.Run("handler_failure_triggers_redelivery", func(t *testing.T) {
		t.Parallel()
		s.handlerFailureTriggersRedelivery(ctx, t)
	})

	// A HANDLER RUNS UNDER ITS CONSUMER'S LIFETIME, NEVER ITS PUBLISHER'S.
	// The publisher is routinely another node, and one that stops cancels
	// the context it published with: on a real broker nothing carries that
	// to a consumer, and a twin that dispatched under it ran every
	// redelivery after the cancellation on a dead context — each failing
	// at its first database call — until the message was dead-lettered.
	t.Run("a_publishers_cancellation_never_reaches_a_handler", func(t *testing.T) {
		t.Parallel()
		q := s.start(ctx, t)
		j := newJournal()
		published, stopPublisher := context.WithCancel(ctx)
		defer stopPublisher()
		var attempts atomic.Int32
		subscribe(ctx, t, q, "topic.publisher_stops", "grp", func(hctx context.Context, _ *events.Event) queue.Result {
			if attempts.Add(1) == 1 {
				// The publisher stops while its first delivery is in hand.
				stopPublisher()
				return queue.Nak(errors.New("once"))
			}
			if hctx.Err() != nil {
				j.record("cancelled")
			} else {
				j.record("live")
			}
			return queue.Ack()
		})

		// The publish may itself report the publisher's cancellation: a
		// broker may deliver BEFORE it acknowledges the publish, so the
		// handler can stop the publisher while Publish still waits for its
		// acknowledgement. That is the case being certified, and only that
		// is excused — a cancellation before the delivery was in hand, or
		// any other error, means nothing was published.
		if err := q.Publish(published, "topic.publisher_stops", newEvent("t")); err != nil &&
			(!errors.Is(err, context.Canceled) || attempts.Load() == 0) {
			t.Fatalf("Publish(topic.publisher_stops): %v", err)
		}

		j.await(t, "the redelivery", func(seen []string) bool { return len(seen) == 1 })
		j.await(t, "the redelivery to run under a live context", func(seen []string) bool {
			return len(seen) == 1 && seen[0] == "live"
		})
	})

	// THE ORDER A RETURN TAKES, on every backend: two orders. A FAILURE comes
	// back BEHIND the mail waiting when it failed (the shipped broker
	// withholds it for its redelivery backoff and serves never-delivered
	// messages meanwhile). A HAND-BACK, a deferral, comes back at the HEAD
	// (a plain Nak's redelivery is served before new mail).
	// Not a capability only the twin declares: every engine and node test
	// runs on the twin, so a twin replaying a failure from the head would
	// certify a retry before the conversation's newer message, an order
	// production never gives.
	//
	// The mail is published under a hold the consumer took in (holdTakenIn,
	// on Parked), so both events wait unfetched and nothing races the backoff.
	t.Run("a_failure_returns_behind_waiting_mail_and_a_deferral_at_the_head", func(t *testing.T) {
		t.Parallel()
		quiescing := s.needQuiescing(t)

		run := func(t *testing.T, topic string, fail func() queue.Result) *journal {
			t.Helper()
			q := s.start(ctx, t)
			seen := newJournal()
			var once sync.Once
			subscribe(ctx, t, q, topic, "grp", func(_ context.Context, ev *events.Event) queue.Result {
				seen.record(labelOf(ev))
				res := queue.Ack()
				if labelOf(ev) == "e1" {
					once.Do(func() { res = fail() })
				}
				return res
			})
			s.holdTakenIn(ctx, t, q, topic, "grp", "test")
			publish(ctx, t, q, topic, newEvent("e1"))
			publish(ctx, t, q, topic, newEvent("e2"))
			if err := q.ResumeTopic(ctx, topic, "grp", attachmentOf(ctx, t, q, topic, "grp"), "test"); err != nil {
				t.Fatalf("ResumeTopic: %v", err)
			}
			return seen
		}

		t.Run("a_nak_returns_behind_the_mail_that_was_waiting", func(t *testing.T) {
			seen := run(t, "topic.failure_order", func() queue.Result {
				return queue.Nak(errors.New("once"))
			})
			seen.awaitLabels(t, "e2 to be served before the failed e1 comes back",
				"e1", "e2", "e1")
		})

		t.Run("a_deferral_returns_at_the_head", func(t *testing.T) {
			q := s.start(ctx, t)
			seen := newJournal()
			var once sync.Once
			const topic = "topic.handback_order"
			subscribe(ctx, t, q, topic, "grp", func(_ context.Context, ev *events.Event) queue.Result {
				seen.record(labelOf(ev))
				res := queue.Ack()
				if labelOf(ev) == "e1" {
					once.Do(func() { res = queue.Defer(queue.DeferSeatMoved, "hand it back") })
				}
				return res
			})
			s.holdTakenIn(ctx, t, q, topic, "grp", "test")
			publish(ctx, t, q, topic, newEvent("e1"))
			publish(ctx, t, q, topic, newEvent("e2"))
			if err := q.ResumeTopic(ctx, topic, "grp", attachmentOf(ctx, t, q, topic, "grp"), "test"); err != nil {
				t.Fatalf("ResumeTopic: %v", err)
			}
			seen.awaitLabels(t, "the deferral", "e1")
			awaitState(t, "the deferral to quiesce the attachment", func() bool {
				return quiescing(q, topic, "grp")
			})
			seen.staysAt(ctx, t, 1, "a quiesced attachment")
			if resumed, err := q.Unquiesce(ctx, topic, "grp"); err != nil || !resumed {
				t.Fatalf("Unquiesce = (%v, %v), want (true, nil)", resumed, err)
			}
			seen.awaitLabels(t, "the handed-back e1 to come back ahead of e2",
				"e1", "e1", "e2")
		})
	})

	t.Run("redelivery_rotates_across_members", func(t *testing.T) {
		t.Parallel()
		q := s.start(ctx, t)
		by := newJournal()
		subscribe(ctx, t, q, "topic", "grp", func(context.Context, *events.Event) queue.Result {
			by.record("a")
			return queue.Nak(errors.New("fail"))
		})
		subscribe(ctx, t, q, "topic", "grp", func(context.Context, *events.Event) queue.Result {
			by.record("b")
			return queue.Ack()
		})

		publish(ctx, t, q, "topic", newEvent("t"))

		if s.caps.StrictRoundRobin {
			// First delivery goes to member 0 (fails); the redelivery
			// advances the cursor to member 1, which succeeds.
			by.awaitLabels(t, "redelivery to move to the next member", "a", "b")
			return
		}
		by.await(t, "a healthy member to take the redelivery", func(seen []string) bool {
			return slices.Contains(seen, "b")
		})
	})

	t.Run("exhausted_redeliveries_dead_letter_the_event", func(t *testing.T) {
		t.Parallel()
		// A poison message is PRESERVED, not destroyed. The budget counts
		// redeliveries AFTER the first delivery — N+1 total attempts —
		// and the exhausted message moves to the dead-letter subject.
		// Counting total attempts and then dropping made every retry-count
		// assertion off by one and every "poison message is recoverable"
		// claim false.
		newQueueWithAttempts := s.needAttempts(t)
		deadLetters := s.needDeadLetters(t)
		backlog := s.backlog(ctx, t)
		// Three attempts total, however this backend's broker counts them.
		q := s.startQueue(ctx, t, newQueueWithAttempts(t, 3))

		j := newJournal()
		subscribe(ctx, t, q, "topic", "grp", func(context.Context, *events.Event) queue.Result {
			j.record("attempt")
			return queue.Nak(errors.New("permanent failure"))
		})
		publish(ctx, t, q, "topic", newEvent("t"))

		j.await(t, "the configured number of delivery attempts",
			func(seen []string) bool { return len(seen) == 3 })
		j.staysAt(ctx, t, 3, "a dead-lettered event")

		awaitState(t, "the event to reach the dead-letter subject", func() bool {
			return len(deadLetters(q, "topic", "grp")) == 1
		})
		// AND TO LEAVE THE BACKLOG, awaited rather than read once. A move
		// between two subjects is two writes, and the safe order copies
		// before it drops — dropped first, a dead letter that failed to
		// publish would be lost — so for a moment the event is in both. On
		// the broker the drop is a Term nobody waits on, which the
		// consumer's ack floor reflects only once the server has applied
		// it. Read once, the backlog caught that moment under load through
		// a leaf, and failed a backend doing what the contract asks; a
		// backend that never drops the event still fails here.
		awaitState(t, "the dead-lettered event to leave the backlog", func() bool {
			return len(backlog(q, "topic", "grp")) == 0
		})
		if got := labelsOf(deadLetters(q, "topic", "grp")); !equalStrings(got, []string{"t"}) {
			t.Fatalf("dead letters = %v, want [t]", got)
		}
	})

	t.Run("a_handler_is_told_how_many_deliveries_are_left", func(t *testing.T) {
		t.Parallel()
		// WHAT A HANDLER MAY BOUND ITS OWN RETRIES ON. Every return, a
		// deferral included, spends a budget the handler cannot otherwise
		// see: the count rides the MESSAGE and survives the restarts that
		// reset a process's memory (internal/sandbox.AnswerDeliveryReserve).
		//
		// THE CONTRACT'S CONVENTION: deliveries LEFT after the one in hand,
		// so the last attempt before the dead-letter reports zero.
		//
		// BOTH READERS, ON ONE MESSAGE. A backend states each message's own
		// count and the contract folds the partition's from it, so with one
		// message the two MUST agree: the only check of the fold against its
		// input, and of [queue.DeliveriesLeftFor], the engine's one caller.
		newQueueWithAttempts := s.needAttempts(t)
		q := s.startQueue(ctx, t, newQueueWithAttempts(t, 3))

		j := newJournal()
		var attempts int
		subscribe(ctx, t, q, "topic.left", "grp",
			func(hctx context.Context, ev *events.Event) queue.Result {
				attempts++
				left, known := queue.DeliveriesLeft(hctx)
				mine, stated := queue.DeliveriesLeftFor(hctx, ev.ID)
				switch {
				case !known:
					j.record("the partition stated nothing")
				case !stated:
					j.record("the message stated nothing")
				case mine != left:
					// One message, two numbers, one of them folded
					// from the other — a disagreement here is a
					// backend stating the two separately.
					j.record("partition " + strconv.Itoa(left) +
						" but message " + strconv.Itoa(mine))
				default:
					j.record(strconv.Itoa(left))
				}
				if !known {
					return queue.Ack()
				}
				if attempts < 3 {
					return queue.Nak(errors.New("still failing"))
				}
				return queue.Ack()
			})
		publish(ctx, t, q, "topic.left", newEvent("t"))

		// Three attempts were configured, so the first delivery has two
		// further ones and the third has none — the delivery after which
		// a hand-back dead-letters, which is where
		// exhausted_redeliveries_dead_letter_the_event draws the same
		// line from the other side.
		j.awaitLabels(t, "both headroom readers to count down to the last delivery, "+
			"agreeing on every one of them", "2", "1", "0")
	})

	t.Run("defer_delivery_leaves_the_event_and_stops_consuming", func(t *testing.T) {
		t.Parallel()
		// The third handler outcome, and the one a lost seat needs. It
		// does not claim the work (ack) and it does not leave the
		// attachment taking more of it: the events go back, in order,
		// and this consumer stops.
		//
		// What it COSTS is a delivery, on every backend — see
		// a_deferral_spends_one_delivery_like_every_other_hand_back.
		// The budget is sized for handoffs, which is why one deferral
		// here is nowhere near the dead-letter boundary.
		backlog := s.backlog(ctx, t)
		deadLetters := s.needDeadLetters(t)
		q := s.start(ctx, t)

		j := newJournal()
		subscribe(ctx, t, q, "topic.d", "grp", func(_ context.Context, ev *events.Event) queue.Result {
			j.record(labelOf(ev))
			return queue.Defer(queue.DeferSeatMoved, "lease moved")
		})
		publish(ctx, t, q, "topic.d", newEvent("e1"))
		publish(ctx, t, q, "topic.d", newEvent("e2"))

		j.awaitLabels(t, "the first delivery", "e1")
		j.staysAt(ctx, t, 1, "a deferral must stop the attachment taking new work")

		awaitState(t, "both events to be back in order", func() bool {
			return equalStrings(labelsOf(backlog(q, "topic.d", "grp")), []string{"e1", "e2"})
		})
		if got := deadLetters(q, "topic.d", "grp"); len(got) != 0 {
			t.Fatalf("one deferral killed a healthy event: %v. A deferral spends a "+
				"delivery, but a budget sized for handoffs must absorb far more "+
				"than one of them", labelsOf(got))
		}
	})

	// A PASS HANDS A MESSAGE BACK TO ITS GROUP AND KEEPS CONSUMING: the
	// fourth outcome, for a delivery THIS node will not handle and a peer may
	// (an older build meeting a newer one's record). Owed on every backend:
	//   - it comes back BEHIND the waiting mail, as a failure does;
	//   - the attachment is never quiesced, or one unreadable message stops
	//     every other;
	//   - it spends a delivery and is dead-lettered once the budget is spent,
	//     so no message circles its group for ever;
	//   - that dead letter is kept WITH THE GROUP'S UNHANDLED DELIVERIES
	//     (queue.RetiredTo), not a failure's poison
	//     (a_subscriptions_retired_event_is_one_more_dead_letter).
	// Published under a hold the consumer took in (holdTakenIn), as above.
	t.Run("a_pass_returns_behind_waiting_mail_keeps_consuming_and_dead_letters_once_spent", func(t *testing.T) {
		t.Parallel()
		newQueueWithAttempts := s.needAttempts(t)
		deadLetters := s.needDeadLetters(t)
		quiescing := s.needQuiescing(t)
		const topic, group = "topic.pass", "grp"
		// Three attempts in all, however this backend's broker counts them.
		q := s.startQueue(ctx, t, newQueueWithAttempts(t, 3))

		seen := newJournal()
		subscribe(ctx, t, q, topic, group, func(_ context.Context, ev *events.Event) queue.Result {
			seen.record(labelOf(ev))
			if labelOf(ev) == "e1" {
				return queue.Pass("newer_record", errors.New("a peer on a newer build reads it"))
			}
			return queue.Ack()
		})
		s.holdTakenIn(ctx, t, q, topic, group, "test")
		publish(ctx, t, q, topic, newEvent("e1"))
		publish(ctx, t, q, topic, newEvent("e2"))
		if err := q.ResumeTopic(ctx, topic, group, attachmentOf(ctx, t, q, topic, group), "test"); err != nil {
			t.Fatalf("ResumeTopic: %v", err)
		}

		seen.awaitLabels(t, "the passed e1 to come back behind e2, and again until its "+
			"budget is spent", "e1", "e2", "e1", "e1")
		seen.staysAt(ctx, t, 4, "a message whose three deliveries its passes spent")
		if quiescing(q, topic, group) {
			t.Error("a pass quiesced the attachment: nothing is wrong with a node that " +
				"passes a message, and a quiesced one takes none of its other mail")
		}
		awaitState(t, "the passed e1 to be dead-lettered once its budget is spent", func() bool {
			return equalStrings(labelsOf(deadLetters(q, topic, group)), []string{"e1"})
		})
		keptUnhandled(ctx, t, q, topic, group, "e1")
	})

	// A MESSAGE PASSED UNTIL A HAND-BACK SPENT ITS LAST DELIVERY IS KEPT WITH
	// ITS GROUP'S UNHANDLED DELIVERIES, where its passes would have kept it.
	// A pass leaves no failure on the message and a hand-back judges
	// nothing of it (queue.OutcomeDefer), so it never failed as itself
	// (queue.RetiredTo). Kept with the poison, a newer record's wake that a
	// roll's older nodes passed round would never reach a reader that can
	// handle it. A failure's copy still goes with the poison
	// (a_subscriptions_retired_event_is_one_more_dead_letter).
	//
	// Mutation: count a hand-back as a failure of its message, and the
	// unhandled subject holds nothing.
	t.Run("a_pass_then_a_hand_back_is_kept_with_the_unhandled_deliveries", func(t *testing.T) {
		t.Parallel()
		newQueueWithAttempts := s.needAttempts(t)
		quiescing := s.needQuiescing(t)
		const topic, group = "topic.passed_then_handed", "grp"
		// Three attempts in all: two passes, and the hand-back that spends
		// the last.
		q := s.startQueue(ctx, t, newQueueWithAttempts(t, 3))

		seen := newJournal()
		var deliveries atomic.Int32
		subscribe(ctx, t, q, topic, group, func(_ context.Context, ev *events.Event) queue.Result {
			seen.record(labelOf(ev))
			if deliveries.Add(1) < 3 {
				return queue.Pass("newer_record", errors.New("a peer on a newer build reads it"))
			}
			return queue.Defer(queue.DeferShedding, "the node sheds")
		})
		publish(ctx, t, q, topic, newEvent("e1"))

		seen.awaitLabels(t, "two passes and the hand-back that spends the budget", "e1", "e1", "e1")
		awaitState(t, "the hand-back to quiesce the attachment", func() bool {
			return quiescing(q, topic, group)
		})
		keptUnhandled(ctx, t, q, topic, group, "e1")
	})

	// A MESSAGE THAT FAILED AS ITSELF IS POISON, THOUGH A HAND-BACK SPENT ITS
	// LAST DELIVERY. Where a retired message is kept is decided by its
	// deliveries, not by the return that spent its budget (queue.RetiredTo):
	// a hand-back judges nothing of the message. Decided by the last return,
	// poison would be kept as unhandled, replayed at every start and failing
	// each time.
	//
	// Mutation: forget the message's earlier failures when a hand-back spends
	// its budget (the twin's subscription.failed unread, JetStream's
	// failedAsItself answering the return alone), and its copy is kept with
	// the unhandled deliveries.
	t.Run("a_message_that_failed_is_poison_though_a_hand_back_spent_it", func(t *testing.T) {
		t.Parallel()
		newQueueWithAttempts := s.needAttempts(t)
		const topic, group = "topic.failed_then_handed", "grp"
		q := s.startQueue(ctx, t, newQueueWithAttempts(t, 3))

		seen := newJournal()
		var deliveries atomic.Int32
		subscribe(ctx, t, q, topic, group, func(_ context.Context, ev *events.Event) queue.Result {
			seen.record(labelOf(ev))
			if deliveries.Add(1) < 3 {
				return queue.Nak(errors.New("the message cannot be handled"))
			}
			return queue.Defer(queue.DeferShedding, "the node sheds")
		})
		publish(ctx, t, q, topic, newEvent("e1"))

		seen.awaitLabels(t, "two failures and the hand-back that spends the budget", "e1", "e1", "e1")
		keptAs(ctx, t, q, topic, group, true, "e1")
	})

	// A MESSAGE ONLY ITS NODE FAILED IS KEPT WITH THE UNHANDLED DELIVERIES. A
	// handler whose node could not reach its broker, or whose stop ended it,
	// answers queue.NakNode: a failure of the node's, never of the message,
	// so a message whose budget it spends is a healthy delivery no member
	// handled. A newer record's wake the older nodes of a roll passed round,
	// whose last delivery reached a newer node that could not publish the
	// wake, was kept with the poison — a wake nobody replays.
	//
	// Mutation: count a node's own failure as the message's, and its copy is
	// kept with the poison.
	t.Run("a_message_only_its_node_failed_is_kept_with_the_unhandled_deliveries", func(t *testing.T) {
		t.Parallel()
		newQueueWithAttempts := s.needAttempts(t)
		const topic, group = "topic.passed_then_unreachable", "grp"
		q := s.startQueue(ctx, t, newQueueWithAttempts(t, 3))

		seen := newJournal()
		var deliveries atomic.Int32
		subscribe(ctx, t, q, topic, group, func(_ context.Context, ev *events.Event) queue.Result {
			seen.record(labelOf(ev))
			if deliveries.Add(1) < 3 {
				return queue.Pass("newer_record", errors.New("a peer on a newer build reads it"))
			}
			return queue.NakNode(errors.New("the node's broker did not answer"))
		})
		publish(ctx, t, q, topic, newEvent("e1"))

		seen.awaitLabels(t, "two passes and the node's own failure that spends the budget",
			"e1", "e1", "e1")
		keptUnhandled(ctx, t, q, topic, group, "e1")
	})

	// A MESSAGE ONE MEMBER FAILED IS POISON, THOUGH ANOTHER MEMBER'S HAND-BACK
	// SPENT IT. One message's deliveries go to every member of its group, so
	// the member whose return spends the budget is rarely the one that saw
	// its failures: what one member knows of a message's failures, every
	// member that may retire it has to know. Here the first member fails the
	// message and steps aside — a hold of its own, so the next delivery is
	// the other member's — and the second hands the budget's last delivery
	// back.
	//
	// Mutation: keep what a member knows of a message's failures to that
	// member (JetStream's failure mark neither written nor read), and the
	// second member keeps the copy with the unhandled deliveries.
	t.Run("a_message_one_member_failed_is_poison_though_another_spent_it", func(t *testing.T) {
		t.Parallel()
		peer := s.needPeer(t)
		newQueueWithAttempts := s.needAttempts(t)
		const topic, group = "topic.failed_elsewhere", "grp"
		first := s.startQueue(ctx, t, newQueueWithAttempts(t, 2))
		second := s.startQueue(ctx, t, peer(t, first))

		failedBy, handedBy := newJournal(), newJournal()
		subscribe(ctx, t, first, topic, group, func(hctx context.Context, ev *events.Event) queue.Result {
			failedBy.record(labelOf(ev))
			if err := first.PauseTopic(hctx, topic, group, attachmentOf(hctx, t, first, topic, group), "queuetest-failed-elsewhere"); err != nil {
				t.Errorf("PauseTopic: %v", err)
			}
			return queue.Nak(errors.New("the message cannot be handled"))
		})
		publish(ctx, t, first, topic, newEvent("e1"))
		failedBy.awaitLabels(t, "the first member to fail the message", "e1")

		subscribe(ctx, t, second, topic, group, func(_ context.Context, ev *events.Event) queue.Result {
			handedBy.record(labelOf(ev))
			return queue.Defer(queue.DeferShedding, "the node sheds")
		})
		handedBy.awaitLabels(t, "the second member to hand back the budget's last delivery", "e1")
		keptAs(ctx, t, first, topic, group, true, "e1")
	})

	t.Run("pause_topic_buffers_then_resume_flushes", func(t *testing.T) {
		t.Parallel()
		q := s.start(ctx, t)
		a, b := newJournal(), newJournal()
		subscribe(ctx, t, q, "topic.a", "grp", recordingHandler(a))
		subscribe(ctx, t, q, "topic.b", "grp", recordingHandler(b))

		if err := q.PauseTopic(ctx, "topic.a", "grp", attachmentOf(ctx, t, q, "topic.a", "grp"), "test"); err != nil {
			t.Fatalf("PauseTopic: %v", err)
		}
		publish(ctx, t, q, "topic.a", newEvent("a1"))
		publish(ctx, t, q, "topic.a", newEvent("a2"))
		// A different topic is unaffected while topic.a is held.
		publish(ctx, t, q, "topic.b", newEvent("b1"))

		b.awaitLabels(t, "an unpaused topic to keep flowing", "b1")
		a.staysAt(ctx, t, 0, "a paused topic buffers rather than delivering")

		if err := q.ResumeTopic(ctx, "topic.a", "grp", attachmentOf(ctx, t, q, "topic.a", "grp"), "test"); err != nil {
			t.Fatalf("ResumeTopic: %v", err)
		}
		a.awaitLabels(t, "the held events to flush in publish order", "a1", "a2")
	})

	t.Run("pause_topic_holds_are_reason_scoped", func(t *testing.T) {
		t.Parallel()
		// Two subsystems gating the same inbox take two holds. With one
		// flat hold, either releasing its own would un-gate the other, on
		// a completely ordinary code path.
		q := s.start(ctx, t)
		j := newJournal()
		subscribe(ctx, t, q, "seat.inbox", "grp", recordingHandler(j))

		for _, reason := range []string{holdReason, "second-subsystem"} {
			if err := q.PauseTopic(ctx, "seat.inbox", "grp", attachmentOf(ctx, t, q, "seat.inbox", "grp"), reason); err != nil {
				t.Fatalf("PauseTopic(%s): %v", reason, err)
			}
		}
		publish(ctx, t, q, "seat.inbox", newEvent("work"))

		if err := q.ResumeTopic(ctx, "seat.inbox", "grp", attachmentOf(ctx, t, q, "seat.inbox", "grp"), holdReason); err != nil {
			t.Fatalf("ResumeTopic: %v", err)
		}
		j.staysAt(ctx, t, 0, "one subsystem released its hold and un-gated another's")

		if err := q.ResumeTopic(ctx, "seat.inbox", "grp", attachmentOf(ctx, t, q, "seat.inbox", "grp"), "second-subsystem"); err != nil {
			t.Fatalf("ResumeTopic: %v", err)
		}
		j.awaitLabels(t, "the last hold to release the topic", "work")
	})

	t.Run("pause_topic_holds_are_keyed_by_the_pair", func(t *testing.T) {
		t.Parallel()
		// Keyed by topic alone, a hold gated every group on a shared
		// subject like crewlet.events.*, so a hold taken for one seat
		// silenced the fleet's routing.
		q := s.start(ctx, t)
		held, free := newJournal(), newJournal()
		subscribe(ctx, t, q, "crewlet.events.agent_phase_started", "held-grp", recordingHandler(held))
		subscribe(ctx, t, q, "crewlet.events.agent_phase_started", "free-grp", recordingHandler(free))

		if err := q.PauseTopic(ctx, "crewlet.events.agent_phase_started", "held-grp", attachmentOf(ctx, t, q, "crewlet.events.agent_phase_started", "held-grp"), holdReason); err != nil {
			t.Fatalf("PauseTopic: %v", err)
		}
		publish(ctx, t, q, "crewlet.events.agent_phase_started", newEvent("t"))

		free.awaitLabels(t, "the unheld group's copy", "t")
		held.staysAt(ctx, t, 0, "the held group")
	})

	t.Run("resume_topic_unpaused_is_noop", func(t *testing.T) {
		t.Parallel()
		q := s.start(ctx, t)
		// Releasing a hold that was never taken must not error.
		if err := q.ResumeTopic(ctx, "never.paused", "grp", attachmentOf(ctx, t, q, "never.paused", "grp"), "test"); err != nil {
			t.Fatalf("ResumeTopic on an unpaused subscription: %v", err)
		}
	})

	t.Run("pause_delivery_blocks_dispatch_but_accepts_publish", func(t *testing.T) {
		t.Parallel()
		// The graceful-shutdown contract: no new turns start (handlers
		// are paused) while in-flight ones complete and emit their
		// terminal events (publish still works).
		q := s.start(ctx, t)
		j := newJournal()
		subscribe(ctx, t, q, "topic.p", "grp", recordingHandler(j))

		publish(ctx, t, q, "topic.p", newEvent("before_pause"))
		j.awaitLabels(t, "the pre-pause delivery", "before_pause")

		if err := q.PauseDelivery(ctx); err != nil {
			t.Fatalf("PauseDelivery: %v", err)
		}
		publish(ctx, t, q, "topic.p", newEvent("after_pause"))
		j.staysAt(ctx, t, 1, "a paused queue dispatched")

		if history := s.caps.History; history != nil {
			// Accepted, not dispatched: the distinction is the whole
			// point of the pause being one-way and publish staying open.
			var found bool
			for _, ev := range history(q) {
				if labelOf(ev) == "after_pause" {
					found = true
				}
			}
			if !found {
				t.Fatalf("a publish after PauseDelivery was not accepted")
			}
		}
	})

	t.Run("pause_is_idempotent", func(t *testing.T) {
		t.Parallel()
		q := s.start(ctx, t)
		if err := q.PauseDelivery(ctx); err != nil {
			t.Fatalf("PauseDelivery: %v", err)
		}
		if err := q.PauseDelivery(ctx); err != nil {
			t.Fatalf("second PauseDelivery: %v", err)
		}
	})

	t.Run("stop_clears_pause", func(t *testing.T) {
		t.Parallel()
		if !s.caps.Restartable {
			t.Skip("backend treats Stop as terminal; a restart needs a fresh queue")
		}
		q := s.start(ctx, t)
		if err := q.PauseDelivery(ctx); err != nil {
			t.Fatalf("PauseDelivery: %v", err)
		}
		if err := q.Stop(ctx); err != nil {
			t.Fatalf("Stop: %v", err)
		}

		if err := q.Start(ctx); err != nil {
			t.Fatalf("restart: %v", err)
		}
		j := newJournal()
		subscribe(ctx, t, q, "topic.r", "grp", recordingHandler(j))
		publish(ctx, t, q, "topic.r", newEvent("resumed"))
		j.awaitLabels(t, "a restarted queue to deliver again", "resumed")
	})

	t.Run("wait_for_handlers_no_op_when_idle", func(t *testing.T) {
		t.Parallel()
		q := s.start(ctx, t)
		// quietFor here is only "a timeout that is not zero": an idle queue
		// returns without consuming any of it, so this assertion does not
		// depend on the length. It is not the positive-half dependency that
		// constant's doc warns against.
		remaining, err := q.WaitForHandlers(ctx, quietFor)
		if err != nil {
			t.Fatalf("WaitForHandlers: %v", err)
		}
		if remaining != 0 {
			t.Fatalf("WaitForHandlers on an idle queue = %d, want 0", remaining)
		}
	})

	t.Run("a_handler_may_start_while_a_drain_is_waiting", func(t *testing.T) {
		t.Parallel()
		// A DISPATCH LOOP STARTS HANDLERS AT MOMENTS NOBODY CHOSE.
		//
		// A sync.WaitGroup counter forbids this: "calls with a positive delta
		// that start when the counter is zero must happen before a Wait". A
		// queue cannot honour that, and Wait may return on a momentary zero
		// while a handler is starting, so a drain reports clean and shutdown
		// runs through a live handler.
		//
		// Every other case waits on a QUIET queue; this one overlaps the two
		// on purpose, and its real assertion is the RACE DETECTOR: under
		// -race a WaitGroup implementation reports a data race on itself
		// here. Without -race it still asserts the counts stay sane.
		q := s.start(ctx, t)
		// A JOURNAL, so the wait for every message to be handled restarts
		// its bound on each one handled: two hundred hand-overs are one
		// wait's length but never one pause (#1197), and a timeout names
		// what was handled.
		handled := newJournal()
		subscribe(ctx, t, q, "topic.overlap", "grp", recordingHandler(handled))

		var (
			wg        sync.WaitGroup
			published atomic.Int64
		)
		wg.Go(func() {
			for i := range overlapRounds {
				if q.Publish(ctx, "topic.overlap", newEvent(fmt.Sprintf("m%d", i))) == nil {
					published.Add(1)
				}
			}
		})
		wg.Go(func() {
			for range overlapRounds {
				// A drain against a queue that is mostly idle, so most of
				// these start their wait at zero — the case the WaitGroup
				// contract rules out and a dispatch loop cannot avoid.
				if _, err := q.WaitForHandlers(ctx, 0); err != nil && ctx.Err() == nil {
					t.Errorf("WaitForHandlers during publishing: %v", err)
					return
				}
			}
		})
		wg.Wait()

		if got := q.InFlightCount(); got < 0 {
			t.Fatalf("the in-flight count went negative (%d), so a drain would "+
				"never converge", got)
		}
		// EVERYTHING FINISHED IS EVERY MESSAGE HANDLED, not the publisher
		// and the waiter returning: the consumer may still be working
		// through the backlog then, and a wait begun there can wake on the
		// moment between two deliveries and read the count after the next
		// one began — a drain that reports one in flight, rightly, for a
		// handler that started after it woke. Only once nothing is left to
		// start is a non-zero answer a handler the count failed to end.
		handled.await(t, "every published message to be handled", func(seen []string) bool {
			return int64(len(seen)) >= published.Load()
		})
		remaining, err := q.WaitForHandlers(ctx, stallFor)
		if err != nil {
			t.Fatalf("WaitForHandlers after the overlap: %v", err)
		}
		if remaining != 0 {
			t.Fatalf("WaitForHandlers after everything finished = %d, want 0", remaining)
		}
	})

	t.Run("wait_for_handlers_drains_a_running_handler", func(t *testing.T) {
		t.Parallel()
		// The drain protocol an operator watches converge: pause, then
		// wait. A non-zero return is a timeout, not an error — the caller
		// owns any "too long" policy.
		q := s.start(ctx, t)
		entered := make(chan struct{})
		release := make(chan struct{})
		var once bool
		subscribe(ctx, t, q, "topic.drain", "grp", func(context.Context, *events.Event) queue.Result {
			if !once {
				once = true
				close(entered)
				<-release
			}
			return queue.Ack()
		})

		done := make(chan struct{})
		go func() {
			defer close(done)
			_ = q.Publish(ctx, "topic.drain", newEvent("slow"))
		}()
		awaitSignal(t, entered, "the handler to start", func() { close(release) })

		if got := q.InFlightCount(); got != 1 {
			t.Fatalf("InFlightCount during a handler = %d, want 1", got)
		}
		if err := q.PauseDelivery(ctx); err != nil {
			t.Fatalf("PauseDelivery: %v", err)
		}
		remaining, err := q.WaitForHandlers(ctx, quietFor)
		if err != nil {
			t.Fatalf("WaitForHandlers: %v", err)
		}
		if remaining != 1 {
			t.Fatalf("WaitForHandlers with a handler mid-flight = %d, want 1", remaining)
		}

		close(release)
		awaitSignal(t, done, "the publish to return", func() {})
		remaining, err = q.WaitForHandlers(ctx, stallFor)
		if err != nil {
			t.Fatalf("WaitForHandlers after release: %v", err)
		}
		if remaining != 0 {
			t.Fatalf("WaitForHandlers after the handler returned = %d, want 0", remaining)
		}
		if got := q.InFlightCount(); got != 0 {
			t.Fatalf("InFlightCount after the drain = %d, want 0", got)
		}
	})

	t.Run("idempotent_start_stop", func(t *testing.T) {
		t.Parallel()
		q := s.newQueue(t)
		for range 2 {
			if err := q.Start(ctx); err != nil {
				t.Fatalf("Start: %v", err)
			}
		}
		for range 2 {
			if err := q.Stop(ctx); err != nil {
				t.Fatalf("Stop: %v", err)
			}
		}
	})

	// EVERY VERB, AT THE TWO POINTS A QUEUE IS NOT LIVE. A backend must not
	// be internally inconsistent there: refusing Publish while
	// EnsureSubscription creates durable broker state, or PauseTopic takes a
	// hold that outlives the stop and leaves the next life silently deaf, or
	// returning SUCCESS from Quiesce, Unquiesce, Detach, PauseTopic and
	// ResumeTopic on a closed connection.
	//
	// The two points get different rules, and the asymmetry is deliberate;
	// see queue.EventQueue's Start and Stop.

	// BEFORE START a backend picks its answer and applies it to all twenty-five.
	t.Run("an_unstarted_queue_answers_the_same_way_for_every_verb", func(t *testing.T) {
		t.Parallel()
		q := s.newQueue(t)
		for _, verb := range lifecycleVerbs(ctx, q, "unstarted") {
			switch {
			case s.caps.RequiresStart && verb.err == nil:
				t.Errorf("%s accepted before Start; this backend requires "+
					"Start, so every verb must refuse — a caller cannot "+
					"reason about a lifecycle whose rules change per method",
					verb.name)
			case !s.caps.RequiresStart && verb.err != nil:
				t.Errorf("%s refused before Start (%v); this backend does "+
					"not require Start, so no verb may demand it",
					verb.name, verb.err)
			}
		}
	})

	// AFTER STOP there is no choice: a closed client mutates nothing.
	//
	// THIS IS ALSO WHAT CLOSES THE RESTART WINDOW. A backend that mutates
	// broker state on a stopped client (EnsureSubscription,
	// DeleteSubscription, PauseTopic) lets a hold survive, and the restarted
	// seat is silently deaf while reporting itself running: the incident
	// Stop's own doc exists to prevent. A restart-only case would be gated
	// per backend and could run nowhere; this one is ungated and requires
	// all twenty-five verbs to refuse with queue.ErrNotLive: a hold that
	// cannot be TAKEN cannot survive anything.
	t.Run("a_stopped_queue_refuses_every_verb", func(t *testing.T) {
		t.Parallel()
		q := s.start(ctx, t)
		if err := q.Stop(ctx); err != nil {
			t.Fatalf("Stop: %v", err)
		}
		for _, verb := range lifecycleVerbs(ctx, q, "stopped") {
			if verb.err == nil {
				t.Errorf("%s succeeded on a stopped queue; whatever it did "+
					"was done through a closed client, and any state it left "+
					"behind outlives the queue that took it", verb.name)
				continue
			}
			// AND IT REFUSES WITH THE CONTRACT'S SENTINEL, not only its
			// own. A seat release reads this to tell "the mailbox is
			// already down" from "the detach failed" — and it may not ask
			// which backend is running to find out. A backend that wrapped
			// its own error alone would send the seat host down the second
			// reading, which KEEPS THE LEASE.
			if !errors.Is(verb.err, queue.ErrNotLive) {
				t.Errorf("%s refused with %v, which is not queue.ErrNotLive; "+
					"a caller above the queue cannot tell a torn-down mailbox "+
					"from a failed teardown without branching on the backend",
					verb.name, verb.err)
			}
		}

		// AND THE REFUSAL LEFT NOTHING BEHIND, which the error alone does not
		// say. A backend can refuse with ErrNotLive and still have mutated
		// broker state on the way; checking only the error would let a hold
		// survive and call it a pass.
		//
		// The TAIL is capability-gated rather than the whole case, so the
		// verbs above run everywhere and a backend that cannot restart just
		// skips the second half. Gating the case would skip it on the one
		// backend that can observe the property.
		if !s.caps.Restartable {
			return
		}
		if err := q.Start(ctx); err != nil {
			t.Fatalf("restart after the refusals: %v", err)
		}
		j := newJournal()
		subscribe(ctx, t, q, "stopped.t", "g", recordingHandler(j))
		publish(ctx, t, q, "stopped.t", newEvent("after"))
		j.awaitLabels(t, "a restarted queue to deliver rather than stay gated "+
			"by a hold a refused call left behind", "after")
	})

	t.Run("start_stop_lifecycle", func(t *testing.T) {
		t.Parallel()
		if !s.caps.RequiresStart {
			t.Skip("backend accepts a publish before Start")
		}
		q := s.newQueue(t)
		if err := q.Publish(ctx, "t", newEvent("t")); err == nil {
			t.Fatalf("Publish before Start returned no error")
		}
		if err := q.Start(ctx); err != nil {
			t.Fatalf("Start: %v", err)
		}
		if err := q.Publish(ctx, "t", newEvent("t")); err != nil {
			t.Fatalf("Publish after Start: %v", err)
		}
		if err := q.Stop(ctx); err != nil {
			t.Fatalf("Stop: %v", err)
		}
		if err := q.Publish(ctx, "t", newEvent("t")); err == nil {
			t.Fatalf("Publish after Stop returned no error")
		}
	})

	t.Run("backend_name_is_stable_and_lowercase", func(t *testing.T) {
		t.Parallel()
		q := s.start(ctx, t)
		name := q.Backend()
		if name == "" {
			t.Fatalf("Backend() is empty; operators have nothing to display")
		}
		for _, r := range name {
			if r >= 'A' && r <= 'Z' {
				t.Fatalf("Backend() = %q, want lowercase", name)
			}
		}
	})

	t.Run("publish_listener_sees_every_publish", func(t *testing.T) {
		t.Parallel()
		q := s.start(ctx, t)
		seen := newJournal()
		q.AddPublishListener(func(_ context.Context, topic string, ev *events.Event) {
			seen.record(topic + "/" + labelOf(ev))
		})
		publish(ctx, t, q, "topic.listen", newEvent("e1"))
		// A topic with no subscription still reaches listeners: the event
		// store must record what was published, not what was consumed.
		publish(ctx, t, q, "nobody.listening", newEvent("e2"))

		seen.awaitLabels(t, "the listener to see both publishes",
			"topic.listen/e1", "nobody.listening/e2")
	})

	t.Run("publish_listener_failure_does_not_prevent_delivery", func(t *testing.T) {
		t.Parallel()
		q := s.start(ctx, t)
		j := newJournal()
		q.AddPublishListener(func(context.Context, string, *events.Event) {
			panic("listener crashed")
		})
		subscribe(ctx, t, q, "topic.listen", "grp", recordingHandler(j))
		publish(ctx, t, q, "topic.listen", newEvent("e1"))

		j.awaitLabels(t, "delivery to survive a broken listener", "e1")
	})
}

// verbResult is one contract method's answer at one point in a queue's life.
type verbResult struct {
	name string
	err  error
}

// second returns the error half of a (bool, error) verb, so the lifecycle
// table can hold every shape of the contract's methods in one list.
func second(_ bool, err error) error { return err }

// countErr is second for a count's shape.
func countErr(_ int, err error) error { return err }

// takesErr is second for a yes or no.
func takesErr(_ bool, err error) error { return err }

// listErr is second for the listing's shape.
func listErr(_ []queue.Subscription, err error) error { return err }

// topicsErr is second for the listing of the mail.
func topicsErr(_ []string, err error) error { return err }

// endErr is second for the place where the mail ends.
func endErr(_ queue.MailEnd, err error) error { return err }

// mailErr is second for a read of a mailbox.
func mailErr(_ []*events.Event, err error) error { return err }

// pageErr is second for a read of a mailbox from a place on.
func pageErr(_ []*events.Event, _ queue.MailPlace, err error) error { return err }

// waitingErr is second for the count of a mailbox's mail.
func waitingErr(_ queue.Waiting, err error) error { return err }

// lifecycleVerbs sends every publish, subscription, attachment, ephemeral and
// dead-letter verb once and reports what each answered.
//
// ALL OF THEM, in one list, because the property under test is that they AGREE
// — a helper that took a subset would be certifying the subset the author
// happened to think of, which is exactly how nine of them went unsent.
//
// The drain trio is absent on purpose: PauseDelivery, WaitForHandlers and
// InFlightCount exist to run around a stop, so they answer on a stopped queue
// and must. Backend and AddPublishListener return no error to refuse with.
func lifecycleVerbs(ctx context.Context, q queue.EventQueue, ns string) []verbResult {
	topic := ns + ".t"
	unsub, streamErr := q.SubscribeStream(ctx, topics.EventsPrefix+ns+".>", func(context.Context, string, *events.Event) {})
	if unsub != nil {
		// Released immediately: a subscription this probe left behind would
		// deliver into a handler the case has already returned from.
		_ = unsub(ctx)
	}
	stopHearing, hearErr := q.Hear(ctx, topic, func() {})
	if stopHearing != nil {
		_ = stopHearing(ctx)
	}
	stopServing, serveErr := q.Serve(ctx, topic, queue.ConcurrentAnswers, func(context.Context, []byte) ([]byte, error) {
		return nil, nil
	})
	if stopServing != nil {
		_ = stopServing(ctx)
	}
	// NOBODY SERVES IT BY NOW, which a live queue says at once and is no
	// refusal of the verb.
	_, askErr := q.Ask(ctx, topic, []byte("probe"), 1)
	if errors.Is(askErr, queue.ErrNobodyServes) {
		askErr = nil
	}
	stopListening, listenErr := q.Listen(ctx, ns+".>", func(string, []byte) {})
	if stopListening != nil {
		_ = stopListening(ctx)
	}
	// A DEAD-LETTER SUBJECT OF ITS OWN, and a drop of an entry nobody kept:
	// a live queue answers that drop nil, so what is read is again only
	// whether the verb refused.
	letters := topics.DeadLetter(topic, "g")
	// THE HOLD NAMES WHAT Attachment ANSWERED, so on a live queue the two
	// hold verbs are asked under the pair's own attachment and answer as a
	// hold does rather than as a refused attachment; on one that is not
	// live Attachment refuses, and so must they, with the zero one. Sent
	// BEFORE the Detach below, which ends that attachment.
	at, atErr := q.Attachment(ctx, topic, "g")
	pauseErr := q.PauseTopic(ctx, topic, "g", at, "test")
	resumeErr := q.ResumeTopic(ctx, topic, "g", at, "test")
	return []verbResult{
		{"Publish", q.Publish(ctx, topic, newEvent(topic))},
		{"Subscribe", q.Subscribe(ctx, topic, "g", func(context.Context, *events.Event) queue.Result {
			return queue.Ack()
		})},
		{"SubscribeBatch", q.SubscribeBatch(ctx, topic, "g", func(context.Context, []*events.Event) queue.Result {
			return queue.Ack()
		}, nil, nil)},
		{"Quiesce", second(q.Quiesce(ctx, topic, "g"))},
		{"Unquiesce", second(q.Unquiesce(ctx, topic, "g"))},
		{"Detach", second(q.Detach(ctx, topic, "g"))},
		{"EnsureSubscription", second(q.EnsureSubscription(ctx, topic, "g"))},
		{"DeleteSubscription", second(q.DeleteSubscription(ctx, topic, "g", 0))},
		{"MailEnd", endErr(q.MailEnd(ctx, topic))},
		{"ListSubscriptions", listErr(q.ListSubscriptions(ctx, ns+".>"))},
		{"MissingSubscriptions", listErr(q.MissingSubscriptions(ctx, []queue.Subscription{{Topic: topic, Group: "g"}}))},
		{"ListMail", topicsErr(q.ListMail(ctx, ns+".>"))},
		{"Backlog", mailErr(q.Backlog(ctx, topic, "g", backlogRead))},
		{"BacklogFrom", pageErr(q.BacklogFrom(ctx, topic, "g", queue.MailPlace{}, backlogRead))},
		{"Waiting", waitingErr(q.Waiting(ctx, topic, "g"))},
		{"SubscribeStream", streamErr},
		{"Hear", hearErr},
		{"Attachment", atErr},
		{"PauseTopic", pauseErr},
		{"ResumeTopic", resumeErr},
		{"Readmit", countErr(q.Readmit(ctx, topic, "g", "probe"))},
		{"TakesNew", takesErr(q.TakesNew(ctx, topic, "g"))},
		{"Serve", serveErr},
		{"Ask", askErr},
		{"Broadcast", q.Broadcast(ctx, topic, []byte("probe"))},
		{"Listen", listenErr},
		{"KeepDeadLetter", second(q.KeepDeadLetter(ctx, letters, "probe", []byte("probe"), []byte("probe")))},
		{"DeadLettersOn", keptErr(q.DeadLettersOn(ctx, letters))},
		{"DeadLetterFrame", frameErr(q.DeadLetterFrame(ctx, letters, absentLetter))},
		{"DeadLetterMarks", marksErr(q.DeadLetterMarks(ctx, topics.DeadLettersUnder(topic)))},
		{"DropDeadLetter", q.DropDeadLetter(ctx, letters, absentLetter)},
	}
}

// handlerFailureTriggersRedelivery is handler_failure_triggers_redelivery: a
// handler that fails twice is handed its event a third time, and once it
// succeeds the event stays handled. One of the cases [RunLagged] runs too.
func (s *suite) handlerFailureTriggersRedelivery(ctx context.Context, t *testing.T) {
	q := s.start(ctx, t)
	j := newJournal()
	var attempts int
	subscribe(ctx, t, q, "topic.flaky", "grp", func(context.Context, *events.Event) queue.Result {
		attempts++
		j.record("attempt")
		if attempts < 3 {
			return queue.Nak(errors.New("transient failure"))
		}
		return queue.Ack()
	})

	publish(ctx, t, q, "topic.flaky", newEvent("t"))

	j.await(t, "two failures and a success", func(seen []string) bool { return len(seen) == 3 })
	j.staysAt(ctx, t, 3, "an acknowledged event")
}
