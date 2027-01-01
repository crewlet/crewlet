package queuetest

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/queue"
)

// runAttachment covers the four attachment verbs and the exact destructiveness
// of each. They are separate verbs precisely because they differ: quiesce keeps
// the seat and the mail, unquiesce is its reversible inverse, detach drops the
// consumer and keeps the mail, and only DeleteSubscription destroys anything.
func (s *suite) runAttachment(t *testing.T) {
	ctx := t.Context()

	t.Run("detach_stops_delivery_for_group", func(t *testing.T) {
		t.Parallel()
		q := s.start(ctx, t)
		mine := newJournal()
		subscribe(ctx, t, q, "topic.a", "grp", recordingHandler(mine))

		publish(ctx, t, q, "topic.a", newEvent("e1"))
		mine.awaitLabels(t, "the first delivery", "e1")

		detached, err := q.Detach(ctx, "topic.a", "grp")
		if err != nil || !detached {
			t.Fatalf("Detach = (%v, %v), want (true, nil)", detached, err)
		}

		publish(ctx, t, q, "topic.a", newEvent("e2"))
		mine.staysAt(ctx, t, 1, "a detached pair kept receiving")

		backlog := s.backlog(ctx, t)
		// RETAINED for whoever attaches next — that is the whole
		// point of detach being non-destructive.
		awaitState(t, "e2 to be retained for the next attacher", func() bool {
			return equalStrings(labelsOf(backlog(q, "topic.a", "grp")), []string{"e2"})
		})

		// Re-attaching replays it: a seat that comes back finds its mail.
		subscribe(ctx, t, q, "topic.a", "grp", recordingHandler(mine))
		mine.awaitLabels(t, "the retained mail to replay on re-attach", "e1", "e2")

		// Idempotent, and it reports whether an attachment existed.
		if detached, err = q.Detach(ctx, "topic.a", "grp"); err != nil || !detached {
			t.Fatalf("Detach of a live attachment = (%v, %v), want (true, nil)", detached, err)
		}
		if detached, err = q.Detach(ctx, "topic.a", "grp"); err != nil || detached {
			t.Fatalf("Detach of a dropped attachment = (%v, %v), want (false, nil)", detached, err)
		}
		if detached, err = q.Detach(ctx, "nope", "grp"); err != nil || detached {
			t.Fatalf("Detach of an unknown pair = (%v, %v), want (false, nil)", detached, err)
		}
	})

	t.Run("detach_leaves_a_topics_other_group_receiving", func(t *testing.T) {
		t.Parallel()
		// A LOG'S TOPIC: a mailbox has one group.
		const topic = "crewlet.events.detached"
		q := s.start(ctx, t)
		mine, other := newJournal(), newJournal()
		subscribe(ctx, t, q, topic, "grp", recordingHandler(mine))
		subscribe(ctx, t, q, topic, "other-grp", recordingHandler(other))

		publish(ctx, t, q, topic, newEvent("e1"))
		mine.awaitLabels(t, "the first delivery", "e1")
		other.awaitLabels(t, "the other group's copy", "e1")

		if detached, err := q.Detach(ctx, topic, "grp"); err != nil || !detached {
			t.Fatalf("Detach = (%v, %v), want (true, nil)", detached, err)
		}

		publish(ctx, t, q, topic, newEvent("e2"))
		other.awaitLabels(t, "an untouched group to keep receiving", "e1", "e2")
		mine.staysAt(ctx, t, 1, "a detached pair kept receiving")
	})

	t.Run("a_detach_inside_a_handler_stops_the_next_delivery", func(t *testing.T) {
		t.Parallel()
		// THE SINGLE-DELIVERY HALF of
		// Batch/a_detach_taken_mid_batch_stops_the_rest: the paths answer
		// one condition through DIFFERENT mechanisms (batch: a flag on the
		// held consumer; here: the consumer gone from the member list), so
		// one can rot while the other passes. It detaches from INSIDE a
		// handler with the next event already waiting.
		//
		// IT HOLDS THE RULE, NOT A MECHANISM (measured): each backend
		// answers a detach here twice over (twin: flag and member removal;
		// JetStream: attachment.blocked() and the cancelled consume loop),
		// and removing either half leaves this GREEN. The batch case holds
		// the mechanisms.
		q := s.start(ctx, t)

		seen := newJournal()
		var detached bool
		subscribe(ctx, t, q, "topic.detach1", "grp",
			func(hctx context.Context, ev *events.Event) queue.Result {
				seen.record(labelOf(ev))
				// ONCE: the seat is released on the first delivery, and
				// a second call would mean the property under test has
				// already failed — reporting it as a Detach error would
				// bury that under the wrong message.
				if !detached {
					detached = true
					if _, err := q.Detach(hctx, "topic.detach1", "grp"); err != nil {
						t.Errorf("Detach: %v", err)
					}
				}
				return queue.Ack()
			})

		// Both events are in the mailbox before anything can be
		// delivered, so the second one is already waiting when the first
		// one's handler gives the seat up. Publishing them without the
		// hold would let the first be delivered and acked before the
		// second was even accepted, and the case would assert nothing;
		// publishing before the consumer took the hold in (Parked) would
		// let a fetch open across it take the first.
		s.holdTakenIn(ctx, t, q, "topic.detach1", "grp", "queuetest-fill")
		publish(ctx, t, q, "topic.detach1", newEvent("e1"))
		publish(ctx, t, q, "topic.detach1", newEvent("e2"))
		if err := q.ResumeTopic(ctx, "topic.detach1", "grp", attachmentOf(ctx, t, q, "topic.detach1", "grp"), "queuetest-fill"); err != nil {
			t.Fatalf("ResumeTopic: %v", err)
		}

		seen.awaitLabels(t, "only the first event to be handled", "e1")
		seen.staysAt(ctx, t, 1, "the detach did not stop the next delivery")

		backlog := s.backlog(ctx, t)
		awaitState(t, "the undelivered event to be retained", func() bool {
			return equalStrings(labelsOf(backlog(q, "topic.detach1", "grp")), []string{"e2"})
		})
	})

	t.Run("detach_removes_batch_subscription", func(t *testing.T) {
		t.Parallel()
		q := s.start(ctx, t)
		batches := newBatchJournal()
		subscribeBatch(ctx, t, q, "topic.b", "grp", recordingBatchHandler(batches),
			queue.NewBatchOptions(0, 10))

		publish(ctx, t, q, "topic.b", newConvEvent("e1", "k"))
		batches.await(t, "the first batch", func(got [][]string) bool { return len(got) == 1 })

		if _, err := q.Detach(ctx, "topic.b", "grp"); err != nil {
			t.Fatalf("Detach: %v", err)
		}
		publish(ctx, t, q, "topic.b", newConvEvent("e2", "k"))
		batches.staysAt(ctx, t, 1, "a detached batch consumer kept receiving")

		backlog := s.backlog(ctx, t)
		awaitState(t, "e2 to be retained", func() bool {
			return equalStrings(labelsOf(backlog(q, "topic.b", "grp")), []string{"e2"})
		})
	})

	t.Run("detach_releases_this_attachments_pause_holds", func(t *testing.T) {
		t.Parallel()
		// A hold is state about ONE attachment. One that outlived a
		// detach would leave a node that re-attached later silently deaf,
		// with nothing left to release it.
		q := s.start(ctx, t)
		j := newJournal()
		subscribe(ctx, t, q, "seat.inbox", "grp", recordingHandler(j))
		if err := q.PauseTopic(ctx, "seat.inbox", "grp", attachmentOf(ctx, t, q, "seat.inbox", "grp"), holdReason); err != nil {
			t.Fatalf("PauseTopic: %v", err)
		}
		if _, err := q.Detach(ctx, "seat.inbox", "grp"); err != nil {
			t.Fatalf("Detach: %v", err)
		}
		if holds := s.caps.PauseHolds; holds != nil {
			if got := holds(q, "seat.inbox", "grp"); len(got) != 0 {
				t.Fatalf("a pause hold survived the detach: %v", got)
			}
		}

		subscribe(ctx, t, q, "seat.inbox", "grp", recordingHandler(j))
		publish(ctx, t, q, "seat.inbox", newEvent("after-reattach"))
		j.awaitLabels(t, "a re-attached seat to receive again", "after-reattach")
	})

	t.Run("a_hold_taken_for_a_detached_attachment_does_not_pause_the_next", func(t *testing.T) {
		t.Parallel()
		// A HOLD IS TAKEN FOR ONE ATTACHMENT. A seat's release detaches its
		// inbox, and a hold decided while the seat was held can still be
		// asked after that detach. Keyed by the pair alone it was taken,
		// and the next attachment of the inbox on this client started
		// under it: the seat came back here and consumed nothing, with
		// nothing that knew of the hold left to lift it.
		q := s.start(ctx, t)
		j := newJournal()
		gone := attachmentOf(ctx, t, q, "seat.inbox", "grp")
		subscribe(ctx, t, q, "seat.inbox", "grp", recordingHandler(j))
		if _, err := q.Detach(ctx, "seat.inbox", "grp"); err != nil {
			t.Fatalf("Detach: %v", err)
		}

		err := q.PauseTopic(ctx, "seat.inbox", "grp", gone, holdReason)
		if !errors.Is(err, queue.ErrAttachmentGone) {
			t.Fatalf("PauseTopic for the detached attachment = %v, want queue.ErrAttachmentGone: "+
				"a hold its release already ended was taken anyway", err)
		}
		if err := q.PauseTopic(ctx, "seat.inbox", "grp", 0, holdReason); !errors.Is(err, queue.ErrAttachmentGone) {
			t.Fatalf("PauseTopic for the zero attachment = %v, want queue.ErrAttachmentGone", err)
		}
		if holds := s.caps.PauseHolds; holds != nil {
			if got := holds(q, "seat.inbox", "grp"); len(got) != 0 {
				t.Fatalf("a hold refused for a detached attachment is held: %v", got)
			}
		}

		// THE NEXT ATTACHMENT IS ANOTHER ONE, and a hold taken for it before
		// it attaches gates it, as a holder that knows its seat is busy
		// holds before attaching.
		next := attachmentOf(ctx, t, q, "seat.inbox", "grp")
		if next == gone || next == 0 {
			t.Fatalf("the attachment after a Detach is %d, beside the detached %d: "+
				"a hold asked for the one could not be told from the other", next, gone)
		}
		if err := q.PauseTopic(ctx, "seat.inbox", "grp", next, holdReason); err != nil {
			t.Fatalf("PauseTopic for the next attachment before it attaches: %v", err)
		}
		subscribe(ctx, t, q, "seat.inbox", "grp", recordingHandler(j))
		publish(ctx, t, q, "seat.inbox", newEvent("held"))
		j.staysAt(ctx, t, 0, "a hold taken for an attachment before it attached did not gate it")

		// AND A RESUME FOR THE DETACHED ONE LIFTS NOTHING: the reason is the
		// same, the hold is the next attachment's.
		if err := q.ResumeTopic(ctx, "seat.inbox", "grp", gone, holdReason); err != nil {
			t.Fatalf("ResumeTopic for the detached attachment = %v, want nil: the "+
				"detach already dropped every hold it carried", err)
		}
		j.staysAt(ctx, t, 0, "a resume for a detached attachment lifted the next one's hold")
		if err := q.ResumeTopic(ctx, "seat.inbox", "grp", next, holdReason); err != nil {
			t.Fatalf("ResumeTopic for the current attachment: %v", err)
		}
		j.awaitLabels(t, "the held mail once the current attachment's hold lifted", "held")
	})

	// A SEAT HOLDS ITS INBOX BEFORE IT ATTACHES AND LIFTS THE HOLD ONCE IT MAY RUN
	// TURNS. The mail that waited through it is handed over by the lift alone, with
	// nothing published and nobody's Unquiesce, and ON ITS FIRST DELIVERY: as many
	// are left as of a message published to the open consumer.
	//
	// A lease's renew goes on beside the hold, and neither verb does the other's
	// work: an Unquiesce lifts no hold, and a Quiesce made under one outlasts it.
	for _, attach := range []struct {
		name string
		to   func(t *testing.T, q queue.EventQueue, see func(context.Context, *events.Event))
	}{
		{"read_one_by_one", func(t *testing.T, q queue.EventQueue, see func(context.Context, *events.Event)) {
			subscribe(ctx, t, q, "seat.inbox", "grp", func(hctx context.Context, ev *events.Event) queue.Result {
				see(hctx, ev)
				return queue.Ack()
			})
		}},
		{"read_in_batches", func(t *testing.T, q queue.EventQueue, see func(context.Context, *events.Event)) {
			subscribeBatch(ctx, t, q, "seat.inbox", "grp", func(hctx context.Context, evs []*events.Event) queue.Result {
				for _, ev := range evs {
					see(hctx, ev)
				}
				return queue.Ack()
			}, queue.NewBatchOptions(0, 1))
		}},
	} {
		t.Run("mail_that_waited_for_a_held_attach_comes_with_the_lift_"+attach.name, func(t *testing.T) {
			t.Parallel()
			q := s.start(ctx, t)
			if _, err := q.EnsureSubscription(ctx, "seat.inbox", "grp"); err != nil {
				t.Fatalf("EnsureSubscription: %v", err)
			}
			publish(ctx, t, q, "seat.inbox", newEvent("waited"))
			at := attachmentOf(ctx, t, q, "seat.inbox", "grp")
			if err := q.PauseTopic(ctx, "seat.inbox", "grp", at, holdReason); err != nil {
				t.Fatalf("PauseTopic before the attach: %v", err)
			}
			j := newJournal()
			var mu sync.Mutex
			left := map[string]int{}
			attach.to(t, q, func(hctx context.Context, ev *events.Event) {
				n, ok := queue.DeliveriesLeftFor(hctx, ev.ID)
				if !ok {
					n = -1
				}
				mu.Lock()
				left[labelOf(ev)] = n
				mu.Unlock()
				j.record(labelOf(ev))
			})
			j.staysAt(ctx, t, 0, "an inbox held before its attach")

			if resumed, err := q.Unquiesce(ctx, "seat.inbox", "grp"); err != nil || resumed {
				t.Fatalf("Unquiesce of a held inbox = (%v, %v), want (false, nil): nothing quiesced it", resumed, err)
			}
			// WITH MAIL SENT SINCE, which a backend that hands over inside its
			// verbs is looked at through: there an Unquiesce that finds nothing
			// quiesced hands over nothing, whatever became of the hold.
			publish(ctx, t, q, "seat.inbox", newEvent("beside"))
			j.staysAt(ctx, t, 0, "a renew lifted the hold")

			if _, err := q.Quiesce(ctx, "seat.inbox", "grp"); err != nil {
				t.Fatalf("Quiesce: %v", err)
			}
			if err := q.ResumeTopic(ctx, "seat.inbox", "grp", at, holdReason); err != nil {
				t.Fatalf("ResumeTopic: %v", err)
			}
			j.staysAt(ctx, t, 0, "the lift ended a quiesce made under the hold")

			if resumed, err := q.Unquiesce(ctx, "seat.inbox", "grp"); err != nil || !resumed {
				t.Fatalf("Unquiesce = (%v, %v), want (true, nil)", resumed, err)
			}
			j.awaitLabels(t, "the mail that waited", "waited", "beside")
			publish(ctx, t, q, "seat.inbox", newEvent("after"))
			j.awaitLabels(t, "the mail after it", "waited", "beside", "after")
			mu.Lock()
			defer mu.Unlock()
			if left["waited"] != left["after"] || left["waited"] < 0 {
				t.Errorf("deliveries left = %v, want as many of the mail that waited: the hold spent one", left)
			}
		})
	}

	t.Run("quiesce_reports_whether_an_attachment_existed", func(t *testing.T) {
		t.Parallel()
		q := s.start(ctx, t)
		if quiesced, err := q.Quiesce(ctx, "seat.inbox", "grp"); err != nil || quiesced {
			t.Fatalf("Quiesce with nothing attached = (%v, %v), want (false, nil)", quiesced, err)
		}
		subscribe(ctx, t, q, "seat.inbox", "grp", recordingHandler(newJournal()))
		for range 2 {
			quiesced, err := q.Quiesce(ctx, "seat.inbox", "grp")
			if err != nil || !quiesced {
				t.Fatalf("Quiesce = (%v, %v), want (true, nil)", quiesced, err)
			}
		}
	})

	t.Run("unquiesce_resumes_and_delivers_what_was_held", func(t *testing.T) {
		t.Parallel()
		// Quiesce is not always followed by a detach. A node whose lease
		// store blipped keeps its seats and its consumers; only the proof
		// of ownership lapsed. Without an inverse it would come back
		// healthy and never read from them again — owned, attached, and
		// permanently deaf.
		q := s.start(ctx, t)
		j := newJournal()
		subscribe(ctx, t, q, "seat.inbox", "grp", recordingHandler(j))
		if quiesced, err := q.Quiesce(ctx, "seat.inbox", "grp"); err != nil || !quiesced {
			t.Fatalf("Quiesce = (%v, %v), want (true, nil)", quiesced, err)
		}

		publish(ctx, t, q, "seat.inbox", newEvent("held"))
		j.staysAt(ctx, t, 0, "a quiesced attachment took new work")
		backlog := s.backlog(ctx, t)
		awaitState(t, "the held event to stay in the mailbox", func() bool {
			return equalStrings(labelsOf(backlog(q, "seat.inbox", "grp")), []string{"held"})
		})

		resumed, err := q.Unquiesce(ctx, "seat.inbox", "grp")
		if err != nil || !resumed {
			t.Fatalf("Unquiesce = (%v, %v), want (true, nil)", resumed, err)
		}
		j.awaitLabels(t, "what the quiesce held back", "held")

		// It reports whether it WAS quiesced, so a caller can tell a
		// real resume from a no-op.
		if resumed, err = q.Unquiesce(ctx, "seat.inbox", "grp"); err != nil || resumed {
			t.Fatalf("second Unquiesce = (%v, %v), want (false, nil)", resumed, err)
		}
	})

	t.Run("unquiesce_leaves_pause_holds_alone", func(t *testing.T) {
		t.Parallel()
		// A seat resuming from a stale-renew window may still be
		// legitimately held (on a node with no turn engine, by the park's
		// own pause); lifting that would restart the requeue loop the hold
		// exists to stop.
		q := s.start(ctx, t)
		j := newJournal()
		subscribe(ctx, t, q, "seat.inbox", "grp", recordingHandler(j))
		if err := q.PauseTopic(ctx, "seat.inbox", "grp", attachmentOf(ctx, t, q, "seat.inbox", "grp"), holdReason); err != nil {
			t.Fatalf("PauseTopic: %v", err)
		}
		if _, err := q.Quiesce(ctx, "seat.inbox", "grp"); err != nil {
			t.Fatalf("Quiesce: %v", err)
		}

		publish(ctx, t, q, "seat.inbox", newEvent("held"))
		if _, err := q.Unquiesce(ctx, "seat.inbox", "grp"); err != nil {
			t.Fatalf("Unquiesce: %v", err)
		}

		if holds := s.caps.PauseHolds; holds != nil {
			if got := holds(q, "seat.inbox", "grp"); !equalStrings(got, []string{holdReason}) {
				t.Fatalf("pause holds after Unquiesce = %v, want [%s]", got, holdReason)
			}
		}
		j.staysAt(ctx, t, 0, "Unquiesce lifted a pause hold it does not own")
	})

	t.Run("re_attaching_clears_a_stale_quiesce", func(t *testing.T) {
		t.Parallel()
		// A quiesce that outlives its consumer strands the seat forever.
		// Detach clears the flag — but an in-flight handler abandoned by
		// that detach can still defer afterwards, and applying the
		// deferral puts the key straight back. From there nothing is
		// deliverable on that (topic, group) and there is no consumer
		// left to un-quiesce it, so the seat's next owner attaches to a
		// subscription that never hands it anything.
		backlog := s.backlog(ctx, t)
		q := s.start(ctx, t)

		entered := make(chan struct{})
		release := make(chan struct{})
		subscribe(ctx, t, q, "topic.q", "grp", func(context.Context, *events.Event) queue.Result {
			close(entered)
			<-release
			return queue.Defer(queue.DeferSeatMoved, "lease moved while this handler was running")
		})

		published := make(chan struct{})
		go func() {
			defer close(published)
			_ = q.Publish(ctx, "topic.q", newEvent("e0"))
		}()
		awaitSignal(t, entered, "the handler to start", func() {})

		// The fenced release: detach first, then let the abandoned handler
		// land its deferral. Detach must NOT wait for the in-flight
		// handler: a fenced detach abandons it (a quiesce lets it finish),
		// and joining would block a node that has LOST its lease behind a
		// handler that may run for minutes; here it deadlocks, since the
		// handler is released only once Detach returns.
		//
		// This decides only that Detach does not JOIN: one that did never
		// returns, and stallFor ends the wait as liveness. A join under a
		// shorter grace would return in time, and only a clock tells "at
		// once" from "after a grace", failing a healthy build on a paused
		// runner (#1204). That half is held in attach.go and the twin.
		detached := make(chan error, 1)
		go func() {
			_, err := q.Detach(ctx, "topic.q", "grp")
			detached <- err
		}()
		select {
		case err := <-detached:
			if err != nil {
				close(release)
				t.Fatalf("Detach: %v", err)
			}
		case <-time.After(stallFor): //fixedwait:liveness
			// Release the handler so the process can still exit: a
			// conformance suite that hangs a backend's test binary costs
			// its author ten minutes and a goroutine dump to learn what
			// one line could have told them.
			close(release)
			t.Fatalf("Detach blocked on an in-flight handler for %s.\n"+
				"A fenced detach abandons a running handler; only Quiesce waits for one.", stallFor)
		}
		close(release)
		awaitSignal(t, published, "the deferral to be applied", func() {})
		awaitState(t, "the deferred event to return to the mailbox", func() bool {
			return equalStrings(labelsOf(backlog(q, "topic.q", "grp")), []string{"e0"})
		})

		j := newJournal()
		subscribe(ctx, t, q, "topic.q", "grp", recordingHandler(j))
		publish(ctx, t, q, "topic.q", newEvent("e1"))
		// IN ANY ORDER. The subject here is that the re-attached seat is
		// deliverable at all — both events arrive. The deferred one is a
		// hand-back, which the contract returns at the head, but e1 is
		// published while the new attachment is still starting its first
		// fetch, so which of the two a broker-backed consumer sees first
		// is a race between that fetch and this publish rather than an
		// order anything states. Asserting it made this pass on an idle
		// machine and fail under load, which reads as a broker bug and is
		// not one. The return order the contract DOES state is certified
		// where nothing races, by
		// a_failure_returns_behind_waiting_mail_and_a_deferral_at_the_head.
		j.awaitLabelsInAnyOrder(t, "a new owner to receive on a re-attached seat",
			"e0", "e1")
	})
}

// runFleet asserts the seam between what a fleet SHARES — subscriptions and
// the mail in them — and what belongs to one node: its attachments, its pause
// holds, its quiesce flags and its drain state. For a single process the
// conflation is invisible; for two it inverts the property seat ownership
// rests on.
func (s *suite) runFleet(t *testing.T) {
	ctx := t.Context()

	t.Run("a_clients_detach_leaves_its_peers_attached", func(t *testing.T) {
		t.Parallel()
		peer := s.needPeer(t)
		if s.caps.Attachments == nil {
			t.Skip("backend cannot report which pairs a client is attached to")
		}
		a := s.start(ctx, t)
		b := s.startQueue(ctx, t, peer(t, a))

		gotA, gotB := newJournal(), newJournal()
		subscribe(ctx, t, a, "seat.inbox", "grp", recordingHandler(gotA))
		subscribe(ctx, t, b, "seat.inbox", "grp", recordingHandler(gotB))
		assertAttached(t, s.caps.Attachments(a), "seat.inbox", "grp")
		assertAttached(t, s.caps.Attachments(b), "seat.inbox", "grp")

		if _, err := a.Detach(ctx, "seat.inbox", "grp"); err != nil {
			t.Fatalf("Detach: %v", err)
		}
		if got := s.caps.Attachments(a); len(got) != 0 {
			t.Fatalf("the detaching client is still attached to %v", got)
		}
		assertAttached(t, s.caps.Attachments(b), "seat.inbox", "grp")

		publish(ctx, t, a, "seat.inbox", newEvent("after"))
		gotB.awaitLabels(t, "the surviving peer to keep serving the seat", "after")
		gotA.staysAt(ctx, t, 0, "the detached client kept receiving")
	})

	t.Run("a_clients_pause_does_not_gate_its_peers", func(t *testing.T) {
		t.Parallel()
		// A hold describes ONE node's attachment. Gating the subscription
		// instead would let one node's pause, or one node's shutdown, stop a
		// peer from serving the seat it owns.
		peer := s.needPeer(t)
		a := s.start(ctx, t)
		b := s.startQueue(ctx, t, peer(t, a))

		gotB := newJournal()
		subscribe(ctx, t, a, "seat.inbox", "grp", func(context.Context, *events.Event) queue.Result {
			t.Errorf("delivered to a paused attachment")
			return queue.Ack()
		})
		subscribe(ctx, t, b, "seat.inbox", "grp", recordingHandler(gotB))
		if err := a.PauseTopic(ctx, "seat.inbox", "grp", attachmentOf(ctx, t, a, "seat.inbox", "grp"), holdReason); err != nil {
			t.Fatalf("PauseTopic: %v", err)
		}

		if holds := s.caps.PauseHolds; holds != nil {
			if got := holds(a, "seat.inbox", "grp"); !equalStrings(got, []string{holdReason}) {
				t.Fatalf("the pausing client's holds = %v, want [%s]", got, holdReason)
			}
			if got := holds(b, "seat.inbox", "grp"); len(got) != 0 {
				t.Fatalf("a peer inherited the hold: %v", got)
			}
		}

		for range 4 {
			publish(ctx, t, b, "seat.inbox", newEvent("work"))
		}
		gotB.awaitLabels(t, "the unpaused peer to take the whole round robin",
			"work", "work", "work", "work")
	})

	t.Run("stopping_one_client_leaves_the_broker_and_its_peers", func(t *testing.T) {
		t.Parallel()
		peer := s.needPeer(t)
		a := s.start(ctx, t)
		b := s.startQueue(ctx, t, peer(t, a))

		gotB := newJournal()
		subscribe(ctx, t, b, "seat.inbox", "grp", recordingHandler(gotB))
		if err := a.Stop(ctx); err != nil {
			t.Fatalf("Stop: %v", err)
		}

		publish(ctx, t, b, "seat.inbox", newEvent("still-serving"))
		gotB.awaitLabels(t, "a peer to keep serving after another node stopped", "still-serving")
	})

	t.Run("a_stream_subscriber_sees_a_peers_publish", func(t *testing.T) {
		t.Parallel()
		// A broadcast is a BROKER fact, not a client one. A dashboard
		// attached to one node has to see what another node publishes,
		// or half the fleet's traffic is invisible on every screen —
		// and invisible in a way that looks exactly like a quiet company.
		peer := s.needPeer(t)
		a := s.start(ctx, t)
		b := s.startQueue(ctx, t, peer(t, a))

		watching := newJournal()
		streamTo(ctx, t, a, "crewlet.events.>", watching)
		publish(ctx, t, b, "crewlet.events.agent_phase_started", newEvent("agent_phase_started"))

		watching.awaitLabels(t, "a peer's publish to reach the stream",
			"crewlet.events.agent_phase_started/agent_phase_started")
	})

	t.Run("a_peer_can_delete_a_subscription_it_never_consumed", func(t *testing.T) {
		t.Parallel()
		// Decommissioning a role must not depend on which node happened
		// to run the seat.
		peer := s.needPeer(t)
		backlog := s.backlog(ctx, t)
		a := s.start(ctx, t)
		b := s.startQueue(ctx, t, peer(t, a))

		if _, err := a.EnsureSubscription(ctx, "seat.gone", "grp"); err != nil {
			t.Fatalf("EnsureSubscription: %v", err)
		}
		publish(ctx, t, a, "seat.gone", newEvent("e1"))
		awaitState(t, "the event to be retained", func() bool {
			return len(backlog(a, "seat.gone", "grp")) == 1
		})

		deleted, err := b.DeleteSubscription(ctx, "seat.gone", "grp", 0)
		if err != nil || !deleted {
			t.Fatalf("DeleteSubscription from a peer = (%v, %v), want (true, nil)", deleted, err)
		}
		if got := backlog(a, "seat.gone", "grp"); len(got) != 0 {
			t.Fatalf("the subscription survived a peer's delete: %v", labelsOf(got))
		}
	})
}

func assertAttached(t *testing.T, got [][2]string, topic, group string) {
	t.Helper()
	for _, pair := range got {
		if pair[0] == topic && pair[1] == group {
			return
		}
	}
	t.Fatalf("attachments = %v, want to contain (%s, %s)", got, topic, group)
}
