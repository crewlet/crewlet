package queuetest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/topics"
)

// runMailbox certifies what a mailbox is ([topics.IsMailbox]): letters that wait
// for their one group whenever it is made, at most [queue.LargestEvent] each, and
// heard of as they are stored. A SEAT'S INBOX where the lane has a part in it.
func (s *suite) runMailbox(t *testing.T) {
	ctx := t.Context()
	inbox := func() string { return topics.AgentInbox(uuid.New()) }
	person := func() *events.Event {
		ev := newEvent("person")
		queue.Prioritize(ev)
		return ev
	}

	t.Run("a_letter_waits_for_a_group_made_after_it", func(t *testing.T) {
		t.Parallel()
		// Mutation: keep a letter by the interest in it, and what was published
		// before the group is gone, with nothing to say so.
		q := s.start(ctx, t)
		topic := inbox()
		publish(ctx, t, q, topic, newEvent("a"))
		publish(ctx, t, q, topic, newEvent("b"))
		publish(ctx, t, q, topic, person())
		if made, err := q.EnsureSubscription(ctx, topic, "g"); err != nil || !made {
			t.Fatalf("EnsureSubscription = (%v, %v), want (true, nil)", made, err)
		}
		if got := labelsOf(s.backlog(ctx, t)(q, topic, "g")); !equalStrings(got, []string{"person", "a", "b"}) {
			t.Fatalf("the group made after them holds %v, want all three letters, the lane's first", got)
		}
		seen := newJournal()
		subscribe(ctx, t, q, topic, "g", recordingHandler(seen))
		seen.awaitLabelsInAnyOrder(t, "the letters published before the group", "person", "a", "b")
	})

	t.Run("a_mailbox_has_one_group", func(t *testing.T) {
		t.Parallel()
		// Mutations: accept the second group, and the two compete for letters each
		// believes to be its own; pass the broker's words on, and nobody learns
		// where several groups may read.
		q := s.start(ctx, t)
		topic := inbox()
		seen := newJournal()
		subscribe(ctx, t, q, topic, "g", recordingHandler(seen))
		why := queue.SecondGroup(topic, "other").Error()
		if _, err := q.EnsureSubscription(ctx, topic, "other"); err == nil || !strings.Contains(err.Error(), why) {
			t.Errorf("EnsureSubscription of a mailbox's second group = %v, want %q", err, why)
		}
		if err := q.Subscribe(ctx, topic, "other", recordingHandler(newJournal())); err == nil ||
			!strings.Contains(err.Error(), why) {
			t.Errorf("Subscribe of a mailbox's second group = %v, want %q", err, why)
		}
		publish(ctx, t, q, topic, newEvent("a"))
		seen.awaitLabels(t, "the first group's letter", "a")
		requireListed(ctx, t, q, topic, queue.Subscription{Topic: topic, Group: "g"})
	})

	t.Run("a_delete_takes_the_letters_of_a_mailbox_nobody_reads", func(t *testing.T) {
		t.Parallel()
		// What a retry of a delete that stopped half way has to do, and the sweep's
		// delete of mail that came for a seat after its mailbox had gone.
		//
		// Mutation: end where no subscription is found, and the letter stays.
		q := s.start(ctx, t)
		topic := inbox()
		publish(ctx, t, q, topic, newEvent("a"))
		publish(ctx, t, q, topic, person())
		if deleted, err := q.DeleteSubscription(ctx, topic, "g", 0); err != nil || deleted {
			t.Fatalf("DeleteSubscription = (%v, %v), want (false, nil): there was no subscription", deleted, err)
		}
		requireMail(ctx, t, q, topic)
		publish(ctx, t, q, topic, newEvent("later"))
		seen := newJournal()
		subscribe(ctx, t, q, topic, "g", recordingHandler(seen))
		seen.awaitLabels(t, "the letter published after the delete, alone", "later")
	})

	t.Run("a_delete_takes_no_letter_past_the_end_it_is_given", func(t *testing.T) {
		t.Parallel()
		// A mailbox is given up on what was known when its end was asked for, and a
		// letter that came since may be for whoever the topic is now. With a group
		// that reads it or none, in both of its boxes.
		//
		// Mutations: take the end as the delete finds it, and the later letters are
		// gone; take none at all, or the topic's alone, and an earlier one is read.
		for _, read := range []bool{true, false} {
			t.Run(fmt.Sprintf("read=%t", read), func(t *testing.T) {
				t.Parallel()
				q := s.start(ctx, t)
				topic := inbox()
				if read {
					if _, err := q.EnsureSubscription(ctx, topic, "g"); err != nil {
						t.Fatalf("EnsureSubscription: %v", err)
					}
				}
				publish(ctx, t, q, topic, newEvent("a"))
				publish(ctx, t, q, topic, person())
				end, err := q.MailEnd(ctx, topic)
				if err != nil || end == 0 {
					t.Fatalf("MailEnd = (%d, %v), want a place", end, err)
				}
				publish(ctx, t, q, topic, newEvent("later"))
				later := newEvent("later person")
				queue.Prioritize(later)
				publish(ctx, t, q, topic, later)

				if deleted, err := q.DeleteSubscription(ctx, topic, "g", end); err != nil || deleted != read {
					t.Fatalf("DeleteSubscription = (%v, %v), want (%t, nil)", deleted, err, read)
				}
				requireMail(ctx, t, q, topic, topic)
				seen := newJournal()
				subscribe(ctx, t, q, topic, "g", recordingHandler(seen))
				seen.awaitLabelsInAnyOrder(t, "the letters past the end, alone", "later", "later person")
			})
		}
	})

	t.Run("a_mailbox_that_never_had_a_letter_has_an_end", func(t *testing.T) {
		t.Parallel()
		// Mutation: answer the last letter's place, none for a stream that never had
		// one, and the delete takes what came since.
		q := s.start(ctx, t)
		topic := "never." + uuid.NewString()
		end, err := q.MailEnd(ctx, topic)
		if err != nil || end == 0 {
			t.Fatalf("MailEnd = (%d, %v), want a place", end, err)
		}
		publish(ctx, t, q, topic, newEvent("first"))
		if _, err := q.DeleteSubscription(ctx, topic, "g", end); err != nil {
			t.Fatalf("DeleteSubscription: %v", err)
		}
		requireMail(ctx, t, q, topic, topic)
	})

	t.Run("a_delete_by_a_group_that_does_not_read_it_takes_nothing", func(t *testing.T) {
		t.Parallel()
		// The letters are found by their topic, so whoever named the wrong group
		// would take the mail of the one that reads it.
		//
		// Mutation: discard whichever group was named, and both letters are gone.
		q := s.start(ctx, t)
		topic := inbox()
		if _, err := q.EnsureSubscription(ctx, topic, "g"); err != nil {
			t.Fatalf("EnsureSubscription: %v", err)
		}
		publish(ctx, t, q, topic, newEvent("a"))
		publish(ctx, t, q, topic, person())
		why := queue.AnothersMailbox(topic, "other", "g").Error()
		if deleted, err := q.DeleteSubscription(ctx, topic, "other", 0); deleted || err == nil ||
			!strings.Contains(err.Error(), why) {
			t.Errorf("DeleteSubscription by another group = (%v, %v), want (false, %q)", deleted, err, why)
		}
		requireListed(ctx, t, q, topic, queue.Subscription{Topic: topic, Group: "g"})
		seen := newJournal()
		subscribe(ctx, t, q, topic, "g", recordingHandler(seen))
		seen.awaitLabelsInAnyOrder(t, "the letters of the group that reads it", "person", "a")
	})

	t.Run("mail_is_listed_by_its_topic_read_or_not", func(t *testing.T) {
		t.Parallel()
		// Mutations: list the subjects as the broker holds them, and a lane's letter
		// names a topic no seat has; leave out a letter its group is at work on, and
		// one that comes back is found by nobody; leave out a namespace of its own.
		q := s.start(ctx, t)
		const elsewhere = "extension.listed"
		publish(ctx, t, q, elsewhere, newEvent("d"))
		unread, laned, held, taken := inbox(), inbox(), inbox(), inbox()
		publish(ctx, t, q, unread, newEvent("a"))
		publish(ctx, t, q, laned, person())
		if _, err := q.EnsureSubscription(ctx, held, "g"); err != nil {
			t.Fatalf("EnsureSubscription: %v", err)
		}
		publish(ctx, t, q, held, newEvent("b"))
		seen := newJournal()
		take := recordingHandler(seen)
		subscribe(ctx, t, q, taken, "g", func(ctx context.Context, ev *events.Event) queue.Result {
			if got, err := q.ListMail(ctx, taken); err != nil || !slices.Equal(got, []string{taken}) {
				t.Errorf("ListMail while a letter is worked on = %v, %v; want its topic", got, err)
			}
			return take(ctx, ev)
		})
		publish(ctx, t, q, taken, newEvent("c"))
		publish(ctx, t, q, "crewlet.events.listed", newEvent("logged"))
		seen.awaitLabels(t, "the letter that is taken", "c")
		want := []string{unread, laned, held, elsewhere}
		awaitState(t, "the letter taken to leave the listing", func() bool {
			got, err := q.ListMail(ctx, ">")
			return err == nil && !slices.Contains(got, taken)
		})
		requireMail(ctx, t, q, ">", want...)
		requireMail(ctx, t, q, laned, laned)
		requireMail(ctx, t, q, "nobody.>")
		if got, err := q.ListMail(ctx, ""); err == nil {
			t.Errorf("ListMail of no pattern answered %v and no error", got)
		}
	})

	t.Run("the_largest_letter_is_stored_and_read_back", func(t *testing.T) {
		t.Parallel()
		// Mutation: hold a mailbox to the transport's ceiling, and a letter is
		// stored that no answer can carry back across a link.
		q := s.start(ctx, t)
		topic := inbox()
		limit := queue.LargestEvent(topic)
		if largest := queue.LargestEvent("crewlet.events.largest"); limit >= largest {
			t.Fatalf("a letter may take %d bytes and an event on a log %d: a waiting letter is read "+
				"back in an answer a third larger than it", limit, largest)
		}
		// A DEADLINE OF ITS OWN: see the keep at the ceiling (deadletter.go).
		publishing, endPublishing := context.WithTimeout(ctx, keepFor)
		defer endPublishing()
		if err := q.Publish(publishing, topic, eventOfSize(t, limit)); err != nil {
			t.Fatalf("a letter of %d bytes was refused: %v", limit, err)
		}
		if err := q.Publish(publishing, topic, eventOfSize(t, limit+1)); !errors.Is(err, queue.ErrTooLarge) {
			t.Fatalf("a letter of %d bytes answered %v, want queue.ErrTooLarge", limit+1, err)
		}
		if _, err := q.EnsureSubscription(ctx, topic, "g"); err != nil {
			t.Fatalf("EnsureSubscription: %v", err)
		}
		if got := labelsOf(s.backlog(ctx, t)(q, topic, "g")); !equalStrings(got, []string{"sized"}) {
			t.Fatalf("the mailbox reads back %v, want the largest letter alone", got)
		}
		seen := newJournal()
		subscribe(ctx, t, q, topic, "g", recordingHandler(seen))
		seen.awaitLabels(t, "the largest letter's delivery", "sized")
	})

	t.Run("a_letter_is_heard_of_once_a_read_has_it", func(t *testing.T) {
		t.Parallel()
		// Published by ANOTHER client, on both of the inbox's boxes.
		//
		// Mutation: say it before the letter is stored, and the read made at the
		// call finds an empty mailbox; listen on the topic alone, and the lane's
		// letter is never heard of.
		peer := s.needPeer(t)
		q := s.start(ctx, t)
		from := s.startQueue(ctx, t, peer(t, q))
		topic := inbox()
		if _, err := q.EnsureSubscription(ctx, topic, "g"); err != nil {
			t.Fatalf("EnsureSubscription: %v", err)
		}
		reads := newJournal()
		stop, err := q.Hear(ctx, topic, func() {
			evs, err := q.Backlog(ctx, topic, "g", backlogRead)
			if err != nil {
				reads.record("error: " + err.Error())
				return
			}
			for _, label := range labelsOf(evs) {
				if !slices.Contains(reads.all(), label) {
					reads.record(label)
				}
			}
		})
		if err != nil {
			t.Fatalf("Hear: %v", err)
		}
		publish(ctx, t, from, topic, newEvent("a"))
		reads.awaitLabels(t, "a read at the call to have the letter", "a")
		publish(ctx, t, from, topic, person())
		reads.awaitLabels(t, "a read at the call to have the lane's letter", "a", "person")
		if err := stop(ctx); err != nil {
			t.Fatalf("stop hearing: %v", err)
		}
		publish(ctx, t, from, topic, newEvent("unheard"))
		reads.staysAt(ctx, t, 2, "a letter was heard of after the withdrawal")
	})

	t.Run("a_letter_stored_during_a_call_has_a_call_after_it", func(t *testing.T) {
		t.Parallel()
		// Calls come one at a time, and a read that is already under way may miss the
		// letter that was stored meanwhile. In the inbox's other box, whose letters are
		// told of apart.
		//
		// Mutation: let go of what comes while a call runs, and nothing reads it.
		q := s.start(ctx, t)
		topic := inbox()
		if _, err := q.EnsureSubscription(ctx, topic, "g"); err != nil {
			t.Fatalf("EnsureSubscription: %v", err)
		}
		hear := func(seen *journal, during func()) {
			stop, err := q.Hear(ctx, topic, func() {
				evs, err := q.Backlog(ctx, topic, "g", backlogRead)
				if err != nil {
					seen.record("error: " + err.Error())
					return
				}
				for _, label := range labelsOf(evs) {
					if !slices.Contains(seen.all(), label) {
						seen.record(label)
					}
				}
				during()
			})
			if err != nil {
				t.Fatalf("Hear: %v", err)
			}
			t.Cleanup(func() { _ = stop(context.WithoutCancel(ctx)) })
		}
		slow, beside, release := newJournal(), newJournal(), make(chan struct{})
		hear(slow, func() {
			select {
			case <-release:
			case <-t.Context().Done(): // This case's own: the suite's outlives it.
			}
		})
		// ANOTHER LISTENER says when this client has heard of the second letter: it
		// has read the first one before, so a call for that one can't say it.
		hear(beside, func() {})
		publish(ctx, t, q, topic, newEvent("a"))
		slow.awaitLabels(t, "the first call's read", "a")
		beside.awaitLabels(t, "the first letter to be heard of", "a")
		publish(ctx, t, q, topic, person())
		beside.awaitLabels(t, "the second letter to be heard of", "a", "person")
		close(release)
		slow.awaitLabels(t, "a call after the letter that came during one", "a", "person")
	})

	t.Run("a_call_that_panics_is_not_the_last", func(t *testing.T) {
		t.Parallel()
		// Mutation: let the panic through, and it ends the process.
		q := s.start(ctx, t)
		topic := inbox()
		if _, err := q.EnsureSubscription(ctx, topic, "g"); err != nil {
			t.Fatalf("EnsureSubscription: %v", err)
		}
		calls := newJournal()
		stop, err := q.Hear(ctx, topic, func() {
			calls.record("called")
			if len(calls.all()) == 1 {
				panic("this listener is broken")
			}
		})
		if err != nil {
			t.Fatalf("Hear: %v", err)
		}
		t.Cleanup(func() { _ = stop(context.WithoutCancel(ctx)) })
		publish(ctx, t, q, topic, newEvent("a"))
		calls.await(t, "the call that panics", func(seen []string) bool { return len(seen) >= 1 })
		publish(ctx, t, q, topic, newEvent("b"))
		calls.await(t, "a call after it", func(seen []string) bool { return len(seen) >= 2 })
	})

	t.Run("a_log_is_not_heard_and_a_mailbox_not_streamed", func(t *testing.T) {
		t.Parallel()
		// Mutation: let the broadcast through, and it is refused by one broker's
		// words or takes the group's letters on another's.
		q := s.start(ctx, t)
		if _, err := q.Hear(ctx, "crewlet.events.heard", func() {}); err == nil {
			t.Error("Hear took a log's topic, whose events a broadcast subscription reads")
		}
		if _, err := q.Hear(ctx, topics.AgentInboxPrefix+">", func() {}); err == nil {
			t.Error("Hear took a pattern, and a hearing names one mailbox")
		}
		for _, pattern := range []string{inbox(), topics.AgentInboxPrefix + ">", "extension.>", ">"} {
			if _, err := q.SubscribeStream(ctx, pattern,
				func(context.Context, string, *events.Event) {}); err == nil {
				t.Errorf("SubscribeStream(%q) reads mailboxes, whose letters are their group's", pattern)
			}
		}
	})
}

// requireMail holds ListMail's answer to want, in any order.
func requireMail(ctx context.Context, t *testing.T, q queue.EventQueue, pattern string, want ...string) {
	t.Helper()
	got, err := q.ListMail(ctx, pattern)
	if err != nil {
		t.Fatalf("ListMail(%q): %v", pattern, err)
	}
	slices.Sort(got)
	if want = slices.Sorted(slices.Values(want)); !slices.Equal(got, want) {
		t.Fatalf("ListMail(%q) = %v, want %v", pattern, got, want)
	}
}
