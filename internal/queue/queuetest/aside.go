package queuetest

import (
	"context"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/topics"
)

// asideJournal records each partition a batch handler is handed, how many
// deliveries each event had left at each delivery, and the room the attachment
// stated for aside mail, and sets aside every partition decide names a key for.
type asideJournal struct {
	*batchJournal
	mu    sync.Mutex
	left  map[string][]int
	rooms []int
	seen  map[string]int
}

func newAsideJournal() *asideJournal {
	return &asideJournal{batchJournal: newBatchJournal(), left: map[string][]int{}, seen: map[string]int{}}
}

// handler is a batch handler that journals each partition and answers what
// decide says for it: a key sets it aside, "" acknowledges it. decide is told
// how many times the partition's first event was handed over before.
func (j *asideJournal) handler(decide func(ctx context.Context, evs []*events.Event, before int) string) queue.BatchHandler {
	return func(ctx context.Context, evs []*events.Event) queue.Result {
		room, known := queue.AsideRoom(ctx)
		j.mu.Lock()
		before := j.seen[labelOf(evs[0])]
		for _, ev := range evs {
			j.seen[labelOf(ev)]++
			n, ok := queue.DeliveriesLeftFor(ctx, ev.ID)
			if !ok {
				n = -1
			}
			j.left[labelOf(ev)] = append(j.left[labelOf(ev)], n)
		}
		if !known {
			room = -1
		}
		j.rooms = append(j.rooms, room)
		j.mu.Unlock()
		key := decide(ctx, evs, before)
		j.record(evs)
		if key != "" {
			return queue.Aside(key, "the case sets it aside")
		}
		return queue.Ack()
	}
}

// leftOf is what each delivery of label had left, in order.
func (j *asideJournal) leftOf(label string) []int {
	j.mu.Lock()
	defer j.mu.Unlock()
	return append([]int(nil), j.left[label]...)
}

// asideFirst sets aside, under key, every partition on its first delivery.
func asideFirst(key string) func(context.Context, []*events.Event, int) string {
	return func(_ context.Context, _ []*events.Event, before int) string {
		if before == 0 {
			return key
		}
		return ""
	}
}

// runAside covers [queue.OutcomeAside] and [queue.EventQueue.Readmit]: a
// delivery set aside waits in flight, spending nothing, while the mail behind
// it flows, until a Readmit of its key hands it back at the head of the next
// drain; a release or a stop hands it back at one delivery; and a Readmit
// racing the handler that sets it aside is not lost (a busy seat's mail
// waiting on one of its runs, internal/engine, ADR-0169).
func (s *suite) runAside(t *testing.T) {
	ctx := t.Context()

	t.Run("an_aside_spends_nothing_and_the_mail_behind_it_flows", func(t *testing.T) {
		t.Parallel()
		// Mutation: set aside by handing back, or let the aside lapse into a
		// redelivery, and a comes back before its Readmit or with less left.
		q := s.start(ctx, t)
		j := newAsideJournal()
		subscribeBatch(ctx, t, q, "aside.t", "g", j.handler(func(_ context.Context, evs []*events.Event, before int) string {
			if labelOf(evs[0]) == "a" && before == 0 {
				return "k"
			}
			return ""
		}), nil)
		publish(ctx, t, q, "aside.t", newConvEvent("a", "ca"))
		j.awaitSizes(t, "a, set aside", 1)
		publish(ctx, t, q, "aside.t", newConvEvent("b", "cb"))
		j.awaitSizes(t, "b, past the aside a", 1, 1)
		j.staysAt(ctx, t, 2, "an aside delivery came back before its Readmit")
		n, err := q.Readmit(ctx, "aside.t", "g", "k")
		if err != nil || n != 1 {
			t.Fatalf("Readmit = %d, %v, want 1 and no error", n, err)
		}
		j.awaitSizes(t, "a, readmitted", 1, 1, 1)
		if got := j.all()[2]; !equalStrings(got, []string{"a"}) {
			t.Fatalf("the readmitted partition is %v, want [a]", got)
		}
		if left := j.leftOf("a"); len(left) != 2 || left[0] != left[1] {
			t.Fatalf("a's deliveries left = %v, want the same at both: an aside spends nothing", left)
		}
	})

	t.Run("a_readmit_hands_back_its_key_at_the_head_in_one_partition_in_order", func(t *testing.T) {
		t.Parallel()
		// What a seat's run leaving leans on: the conversation's waiting
		// wakes run as one turn, ahead of the mail that came after them, and
		// another key's stay aside.
		//
		// Mutation: readmit at the tail, or readmit every key, and x runs
		// first or b runs too.
		q := s.start(ctx, t)
		j := newAsideJournal()
		subscribeBatch(ctx, t, q, "aside.t", "g", j.handler(func(_ context.Context, evs []*events.Event, before int) string {
			switch {
			case before > 0:
				return ""
			case labelOf(evs[0]) == "b":
				return "other"
			case labelOf(evs[0]) == "x":
				return ""
			}
			return "k"
		}), nil)
		publish(ctx, t, q, "aside.t", newConvEvent("a1", "c"))
		j.awaitSizes(t, "a1, set aside", 1)
		publish(ctx, t, q, "aside.t", newConvEvent("a2", "c"))
		j.awaitSizes(t, "a2, set aside", 1, 1)
		publish(ctx, t, q, "aside.t", newConvEvent("b", "cb"))
		j.awaitSizes(t, "b, set aside under its own key", 1, 1, 1)
		s.holdTakenIn(ctx, t, q, "aside.t", "g", holdReason)
		publish(ctx, t, q, "aside.t", newConvEvent("x", "cx"))
		n, err := q.Readmit(ctx, "aside.t", "g", "k")
		if err != nil || n != 2 {
			t.Fatalf("Readmit = %d, %v, want 2 and no error", n, err)
		}
		if err := q.ResumeTopic(ctx, "aside.t", "g", attachmentOf(ctx, t, q, "aside.t", "g"), holdReason); err != nil {
			t.Fatalf("ResumeTopic: %v", err)
		}
		j.awaitSizes(t, "the readmitted partition, then x", 1, 1, 1, 2, 1)
		got := j.all()[3:]
		if !equalStrings(got[0], []string{"a1", "a2"}) || !equalStrings(got[1], []string{"x"}) {
			t.Fatalf("after the readmit the handler saw %v, want [[a1 a2] [x]]", got)
		}
		j.staysAt(ctx, t, 5, "a delivery aside under another key was readmitted")
	})

	// A PERSON'S MESSAGE FOLLOWS ITS OWN CONVERSATION'S KEPT MAIL, however many drains
	// that takes, and goes ahead of every other's, but where another person who wrote
	// earlier or has older mail waits on that. Neither spends a delivery on it. OLDER
	// IS BY THE EVENTS' INSTANTS, never the mailbox's places: one put back and published
	// again, last in the lane, goes ahead of the newer mail kept.
	//
	// Mutations: gather nothing of what is kept, and it overtakes b; run it with what had
	// room, and it overtakes d; have it wait for everything kept, and the other
	// conversation's runs last; gather in the order the mail reached the mailbox, and the
	// one published again runs behind a and b.
	for name, tc := range map[string]struct {
		kept   []string
		people []string // the conversation of each message in the lane, p1, p2 …
		again  bool     // those are older than what is kept, published again since
		want   []string
	}{
		"its_own_waits_its_turn":     {[]string{"a", "b"}, []string{"c"}, false, []string{"a", "b", "p1"}},
		"its_own_waits_past_a_drain": {[]string{"a", "b", "d"}, []string{"c"}, false, []string{"a", "b", "d", "p1"}},
		"its_own_published_again":    {[]string{"a", "b", "d"}, []string{"c"}, true, []string{"p1", "a", "b", "d"}},
		"anothers_goes_ahead":        {[]string{"a", "b"}, []string{"other"}, false, []string{"p1", "a", "b"}},
		"anothers_is_later_than_all_of_it": {[]string{"a", "b", "d"}, []string{"c", "other"}, false,
			[]string{"a", "b", "d", "p1", "p2"}},
	} {
		t.Run("a_persons_message_beside_a_readmit/"+name, func(t *testing.T) {
			t.Parallel()
			var people, waiting []*events.Event
			if tc.again {
				people = peoplesMail(tc.people...)
			}
			for _, label := range tc.kept {
				waiting = append(waiting, newConvEvent(label, "c"))
			}
			if !tc.again {
				people = peoplesMail(tc.people...)
			}
			j, resume := s.keptBesidePeople(ctx, t, waiting, people, nil)
			resume()
			j.await(t, "all of it to run", func(all [][]string) bool {
				return len(slices.Concat(all...)) >= len(tc.kept)+len(tc.want)
			})
			if got := slices.Concat(j.all()...)[len(tc.kept):]; !slices.Equal(got, tc.want) {
				t.Errorf("the turns after the readmit ran %v, want %v", got, tc.want)
			}
			first := j.leftOf("p1")
			for _, label := range tc.kept {
				if got := j.leftOf(label); !slices.Equal(got, slices.Repeat(first, 2)) {
					t.Errorf("%s had %v deliveries left, a person's message %v: waiting spent one", label, got, first)
				}
			}
		})
	}

	// NOBODY WAITS FOR AS LONG AS OTHERS WRITE: a person with more than a turn of older
	// mail has it, and their own message, run before what others wrote since, though one
	// writes at every turn.
	//
	// Mutation: put a turn a person waits on behind every one that holds a person's
	// message, and the others' run first.
	t.Run("a_persons_older_mail_while_others_write", func(t *testing.T) {
		t.Parallel()
		const others = 12
		var wrote atomic.Int32
		j, resume := s.keptBesidePeople(ctx, t, []*events.Event{newConvEvent("a", "c"), newConvEvent("b", "c"),
			newConvEvent("d", "c"), newConvEvent("e", "c"), newConvEvent("f", "c")}, peoplesMail("c"),
			func(hctx context.Context, q queue.EventQueue, topic, _ string) {
				if n := wrote.Add(1); n <= others {
					other := newConvEvent("other", "other"+strconv.Itoa(int(n)))
					queue.Prioritize(other)
					if err := q.Publish(hctx, topic, other); err != nil {
						t.Errorf("publish another person's message: %v", err)
					}
				}
			})
		resume()
		j.await(t, "all of it to run", func(all [][]string) bool { return len(slices.Concat(all...)) >= 5+6+others })
		if got, want := slices.Concat(j.all()...)[5:11], []string{"a", "b", "d", "e", "f", "p1"}; !slices.Equal(got, want) {
			t.Errorf("the turns after the readmit began with %v, want %v", got, want)
		}
	})

	// MAIL HANDED BACK WHILE A DRAIN IS UNDER WAY GOES WITH ITS CONVERSATION, though the
	// drain already holds what came after it: b's turn hands a1 back, and a2 waits for it.
	//
	// Mutation: gather what is kept as the drain begins alone, and a2 runs ahead of a1.
	for name, person := range map[string]bool{"a_persons": true, "background": false} {
		t.Run("a_readmit_during_a_turn/"+name, func(t *testing.T) {
			t.Parallel()
			s.readmitDuringATurn(ctx, t, person)
		})
	}

	// A PERSON WAITS FOR THEIR OWN CONVERSATION'S OLDER MAIL ALONE, however much of others'
	// is kept ahead of it: the first turn is theirs, with the older message.
	//
	// Mutation: take what is kept in its order, and their turn comes after the others'.
	for _, others := range []int{20, 40, 63} {
		t.Run("a_person_behind_others_kept_mail/"+strconv.Itoa(others), func(t *testing.T) {
			t.Parallel()
			s.personBehindOthers(ctx, t, others)
		})
	}

	// KEPT UNTIL IT RUNS: a drain that takes kept mail and is stopped again before that
	// runs leaves it its place ahead of the person's message, unspent, though the second
	// stop is one that charges what is no kept mail. x's turn holds the topic and y's
	// quiesces it, a and b in hand for the turn after y's.
	//
	// Mutation: end a message's being kept as a drain takes it, and what is kept is
	// charged, or overtaken.
	t.Run("a_persons_message_beside_mail_stopped_twice", func(t *testing.T) {
		t.Parallel()
		stop := func(hctx context.Context, q queue.EventQueue, topic, label string) {
			switch label {
			case "x":
				if err := q.PauseTopic(hctx, topic, "g", attachmentOf(hctx, t, q, topic, "g"), holdReason); err != nil {
					t.Errorf("PauseTopic: %v", err)
				}
			case "y":
				if _, err := q.Quiesce(hctx, topic, "g"); err != nil {
					t.Errorf("Quiesce: %v", err)
				}
			}
		}
		j, resume := s.keptBesidePeople(ctx, t, []*events.Event{newConvEvent("x", "x"), newConvEvent("y", "y"),
			newConvEvent("a", "c"), newConvEvent("b", "c")}, peoplesMail("x", "y", "c"), stop)
		resume()
		for n, label := range []string{"x", "y"} {
			j.await(t, label+" to run and stop the topic", func(all [][]string) bool {
				return len(slices.Concat(all...)) >= 4+2*(n+1)
			})
			resume()
		}
		j.await(t, "all of it to run", func(all [][]string) bool { return len(slices.Concat(all...)) >= 11 })
		if got, want := slices.Concat(j.all()...)[4:], []string{"x", "p1", "y", "p2", "a", "b", "p3"}; !slices.Equal(got, want) {
			t.Errorf("the turns after the readmit ran %v, want %v", got, want)
		}
		if a, b := j.leftOf("a"), j.leftOf("b"); a[0] != a[1] || b[0] != b[1] {
			t.Errorf("a had %v deliveries left and b %v, want none spent by the stops", a, b)
		}
	})

	t.Run("a_readmit_with_nothing_aside_hands_back_nothing", func(t *testing.T) {
		t.Parallel()
		q := s.start(ctx, t)
		if n, err := q.Readmit(ctx, "aside.none", "g", "k"); err != nil || n != 0 {
			t.Fatalf("Readmit of a pair nothing attaches = %d, %v, want 0 and no error", n, err)
		}
		j := newAsideJournal()
		subscribeBatch(ctx, t, q, "aside.t", "g", j.handler(asideFirst("k")), nil)
		if n, err := q.Readmit(ctx, "aside.t", "g", "k"); err != nil || n != 0 {
			t.Fatalf("Readmit with nothing aside = %d, %v, want 0 and no error", n, err)
		}
	})

	t.Run("a_readmit_while_the_handler_runs_readmits_what_it_sets_aside", func(t *testing.T) {
		t.Parallel()
		// The race a seat's run leaving meets: the run leaves, and its
		// conversation is readmitted, between the screen finding it busy and
		// the backend setting the delivery aside.
		//
		// Mutation: decide the readmit only on what is aside when it lands,
		// and a waits aside for ever.
		q := s.start(ctx, t)
		j := newAsideJournal()
		subscribeBatch(ctx, t, q, "aside.t", "g", j.handler(func(ctx context.Context, _ []*events.Event, before int) string {
			if before > 0 {
				return ""
			}
			if _, err := q.Readmit(ctx, "aside.t", "g", "k"); err != nil {
				t.Errorf("Readmit inside the handler: %v", err)
			}
			return "k"
		}), nil)
		publish(ctx, t, q, "aside.t", newConvEvent("a", "ca"))
		j.awaitSizes(t, "a, set aside under a key readmitted while it ran, and handed back", 1, 1)
		if left := j.leftOf("a"); len(left) != 2 || left[0] != left[1] {
			t.Fatalf("a's deliveries left = %v, want the same at both", left)
		}
	})

	t.Run("a_readmit_leaves_the_events_it_names_aside", func(t *testing.T) {
		t.Parallel()
		// What a run that hands one of its messages back leans on: the others it
		// read wait on for it, whether they were aside already or their handler
		// was still running.
		//
		// Mutation: readmit the whole key, idle or under a running handler, and b
		// comes back with a.
		for name, running := range map[string]bool{"aside already": false, "their handler running": true} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				q := s.start(ctx, t)
				j := newAsideJournal()
				a, b := newConvEvent("a", "c"), newConvEvent("b", "c")
				subscribeBatch(ctx, t, q, "aside.t", "g", j.handler(func(ctx context.Context, evs []*events.Event, before int) string {
					if before > 0 || labelOf(evs[0]) == "z" {
						return ""
					}
					if running && labelOf(evs[len(evs)-1]) == "b" {
						if _, err := q.Readmit(ctx, "aside.t", "g", "k", b.ID); err != nil {
							t.Errorf("Readmit inside the handler: %v", err)
						}
					}
					return "k"
				}), nil)
				s.holdTakenIn(ctx, t, q, "aside.t", "g", holdReason)
				publish(ctx, t, q, "aside.t", a)
				publish(ctx, t, q, "aside.t", b)
				if err := q.ResumeTopic(ctx, "aside.t", "g", attachmentOf(ctx, t, q, "aside.t", "g"), holdReason); err != nil {
					t.Fatalf("ResumeTopic: %v", err)
				}
				at := 1 // a's second partition
				if !running {
					// z PAST THEM: their handler's answer has been taken by then.
					j.awaitSizes(t, "a and b, set aside", 2)
					publish(ctx, t, q, "aside.t", newConvEvent("z", "cz"))
					j.awaitSizes(t, "z, past a and b", 2, 1)
					at = 2
					if n, err := q.Readmit(ctx, "aside.t", "g", "k", b.ID); err != nil || n != 1 {
						t.Fatalf("Readmit but b = %d, %v, want 1 and no error", n, err)
					}
				}
				j.awaitSizes(t, "a, readmitted", []int{2, 1, 1}[:at+1]...)
				if got := j.all()[at]; !equalStrings(got, []string{"a"}) {
					t.Fatalf("the readmitted partition is %v, want [a]", got)
				}
				j.staysAt(ctx, t, at+1, "an event the Readmit left aside came back")
				if n, err := q.Readmit(ctx, "aside.t", "g", "k"); err != nil || n != 1 {
					t.Fatalf("Readmit = %d, %v, want b, still aside", n, err)
				}
			})
		}
	})

	t.Run("a_handler_reads_the_room_as_it_stands", func(t *testing.T) {
		t.Parallel()
		// What a seat that hands its own waiting mail back leans on: it holds its
		// mailbox only while the list is full, and its own Readmit empties it.
		//
		// Mutation: state the room once, as the handler begins, and the Readmit
		// makes none.
		q := s.start(ctx, t)
		j := newAsideJournal()
		var (
			mu    sync.Mutex
			rooms []int
		)
		subscribeBatch(ctx, t, q, "aside.t", "g", j.handler(func(ctx context.Context, evs []*events.Event, before int) string {
			if labelOf(evs[0]) == "a" {
				return asideFirst("k")(ctx, evs, before)
			}
			was, _ := queue.AsideRoom(ctx)
			if _, err := q.Readmit(ctx, "aside.t", "g", "k"); err != nil {
				t.Errorf("Readmit inside the handler: %v", err)
			}
			now, _ := queue.AsideRoom(ctx)
			mu.Lock()
			defer mu.Unlock()
			rooms = append(rooms, was, now)
			return ""
		}), nil)
		publish(ctx, t, q, "aside.t", newConvEvent("a", "ca"))
		j.awaitSizes(t, "a, set aside", 1)
		publish(ctx, t, q, "aside.t", newConvEvent("b", "cb"))
		j.awaitSizes(t, "b, and a, which b's handler readmitted", 1, 1, 1)
		mu.Lock()
		defer mu.Unlock()
		if len(rooms) != 2 || rooms[0] != queue.MaxAside-1 || rooms[1] != queue.MaxAside {
			t.Fatalf("b's handler read the rooms %v, want %d with a aside and %d once it was handed back", rooms,
				queue.MaxAside-1, queue.MaxAside)
		}
	})

	t.Run("a_release_hands_aside_mail_back_at_one_delivery", func(t *testing.T) {
		t.Parallel()
		// Mutation: forget aside mail at the detach, and a waits out its ack
		// window; hand it back without charging it, and it arrives unspent.
		q := s.start(ctx, t)
		first := newAsideJournal()
		subscribeBatch(ctx, t, q, "aside.t", "g", first.handler(asideFirst("k")), nil)
		publish(ctx, t, q, "aside.t", newConvEvent("a", "ca"))
		first.awaitSizes(t, "a, set aside", 1)
		if _, err := q.Detach(ctx, "aside.t", "g"); err != nil {
			t.Fatalf("Detach: %v", err)
		}
		next := newAsideJournal()
		subscribeBatch(ctx, t, q, "aside.t", "g", next.handler(func(context.Context, []*events.Event, int) string {
			return ""
		}), nil)
		next.awaitSizes(t, "a, handed back by the release", 1)
		was, now := first.leftOf("a"), next.leftOf("a")
		if len(was) != 1 || len(now) != 1 || now[0] != was[0]-1 {
			t.Fatalf("a had %v left aside and %v after the release, want one fewer", was, now)
		}
	})

	t.Run("a_stopped_client_hands_aside_mail_to_its_peer_at_one_delivery", func(t *testing.T) {
		t.Parallel()
		if s.caps.Peer == nil {
			t.Skip("backend declares no Peer")
		}
		// THE PEER HOLDS IT AND STOPS, never the queue the suite started: on
		// the backend that ships, that queue owns its broker and stops it.
		q := s.start(ctx, t)
		peer := s.startQueue(ctx, t, s.caps.Peer(t, q))
		first := newAsideJournal()
		subscribeBatch(ctx, t, peer, "aside.t", "g", first.handler(asideFirst("k")), nil)
		publish(ctx, t, q, "aside.t", newConvEvent("a", "ca"))
		first.awaitSizes(t, "a, set aside", 1)
		if err := peer.Stop(ctx); err != nil {
			t.Fatalf("Stop: %v", err)
		}
		next := newAsideJournal()
		subscribeBatch(ctx, t, q, "aside.t", "g", next.handler(func(context.Context, []*events.Event, int) string {
			return ""
		}), nil)
		next.awaitSizes(t, "a, handed back by the stop", 1)
		was, now := first.leftOf("a"), next.leftOf("a")
		if len(was) != 1 || len(now) != 1 || now[0] != was[0]-1 {
			t.Fatalf("a had %v left aside and %v after the stop, want one fewer", was, now)
		}
	})

	t.Run("a_drain_waits_for_no_aside_mail", func(t *testing.T) {
		t.Parallel()
		// A leaving node waits for its handlers, and a handler that set its
		// delivery aside has returned: what waits aside may wait for hours.
		//
		// Mutation: count an aside delivery's handler until its Readmit, and the
		// drain is told that one still runs.
		q := s.start(ctx, t)
		j := newAsideJournal()
		subscribeBatch(ctx, t, q, "aside.t", "g", j.handler(asideFirst("k")), nil)
		publish(ctx, t, q, "aside.t", newConvEvent("a", "ca"))
		j.awaitSizes(t, "a, set aside", 1)
		if left, err := q.WaitForHandlers(ctx, quietFor); err != nil || left != 0 {
			t.Fatalf("WaitForHandlers = %d, %v, want none running beside the aside", left, err)
		}
		if n, err := q.Readmit(ctx, "aside.t", "g", "k"); err != nil || n != 1 {
			t.Fatalf("Readmit = %d, %v, want the delivery still aside", n, err)
		}
	})

	t.Run("past_the_bound_an_aside_waits_as_any_does_and_no_new_mail_is_taken", func(t *testing.T) {
		t.Parallel()
		s.asidePastTheBound(ctx, t, func(q queue.EventQueue, topic string, h queue.BatchHandler) {
			subscribeBatch(ctx, t, q, topic, "g", h, nil)
		})
	})

	t.Run("one_at_a_time_past_the_bound_an_aside_waits_and_no_new_mail_is_taken", func(t *testing.T) {
		t.Parallel()
		s.asidePastTheBound(ctx, t, func(q queue.EventQueue, topic string, h queue.BatchHandler) {
			subscribe(ctx, t, q, topic, "g", func(hctx context.Context, ev *events.Event) queue.Result {
				return h(hctx, []*events.Event{ev})
			})
		})
	})

	t.Run("at_the_bound_mail_that_waits_for_nothing_runs", func(t *testing.T) {
		t.Parallel()
		// What keeps a seat answering a new conversation beside as many waiting
		// as its inbox keeps.
		//
		// Mutation: take no new mail with as many aside as the bound, and the
		// free one never runs.
		q := s.start(ctx, t)
		j := newAsideJournal()
		subscribeBatch(ctx, t, q, "aside.t", "g", j.handler(func(_ context.Context, evs []*events.Event, _ int) string {
			if labelOf(evs[0]) == "free" {
				return ""
			}
			return "k"
		}), nil)
		for i := range queue.MaxAside {
			publish(ctx, t, q, "aside.t", newConvEvent("e"+strconv.Itoa(i), strconv.Itoa(i)))
		}
		j.awaitHanded(t, queue.MaxAside)
		publish(ctx, t, q, "aside.t", newConvEvent("free", "free"))
		j.await(t, "the one that waits for nothing", func([][]string) bool { return len(j.leftOf("free")) == 1 })
	})

	t.Run("a_client_says_whether_its_mailbox_takes_new_mail", func(t *testing.T) {
		t.Parallel()
		// What a seat's router goes by where a slot is free: mail left to a mailbox
		// that takes none is read by nobody. A hold is no answer to it, and a client
		// that is not attached has none.
		//
		// Mutations: answer yes past the bound, or no at it; answer for a mailbox this
		// client is not on.
		topic := topics.AgentInbox(uuid.New())
		q := s.start(ctx, t)
		if takes, err := q.TakesNew(ctx, topic, "g"); err == nil {
			t.Errorf("TakesNew of a mailbox this client is not on = %t, want an error", takes)
		}
		j := newAsideJournal()
		subscribeBatch(ctx, t, q, topic, "g", j.handler(func(_ context.Context, evs []*events.Event, before int) string {
			if before > 0 {
				return ""
			}
			return labelOf(evs[0])
		}), nil)
		says := func(want bool, when string) {
			t.Helper()
			takes, err := q.TakesNew(ctx, topic, "g")
			if err != nil {
				t.Fatalf("TakesNew %s: %v", when, err)
			}
			if takes != want {
				t.Errorf("TakesNew %s = %t, want %t", when, takes, want)
			}
		}
		says(true, "with nothing aside")
		for i := range queue.MaxAside {
			publish(ctx, t, q, topic, newConvEvent("e"+strconv.Itoa(i), strconv.Itoa(i)))
		}
		becomes := func(want bool, what string) {
			t.Helper()
			awaitState(t, what, func() bool { takes, err := q.TakesNew(ctx, topic, "g"); return err == nil && takes == want })
		}
		j.awaitHanded(t, queue.MaxAside)
		says(true, "at the bound")
		publish(ctx, t, q, topic, newConvEvent("one more", "one more"))
		becomes(false, "the mailbox to take no new mail past the bound")
		if _, err := q.Readmit(ctx, topic, "g", "e0"); err != nil {
			t.Fatalf("Readmit: %v", err)
		}
		becomes(true, "the mailbox to take new mail once one has run")
		s.holdTakenIn(ctx, t, q, topic, "g", holdReason)
		says(true, "under a hold")
	})

	t.Run("a_drain_past_the_bound_sets_all_of_it_aside_and_new_mail_waits_for_the_last_of_them", func(t *testing.T) {
		t.Parallel()
		// A drain in hand as the bound is passed is handed over, so the list may
		// be past it by more than one, and each that leaves makes no room yet.
		//
		// Mutation: take new mail as soon as one of them has run, and the
		// person's message runs before the last has.
		const past = 6
		topic := topics.AgentInbox(uuid.New())
		q := s.start(ctx, t)
		j := newAsideJournal()
		subscribeBatch(ctx, t, q, topic, "g", j.handler(func(_ context.Context, evs []*events.Event, before int) string {
			if before > 0 || queue.Prioritized(evs[0]) {
				return ""
			}
			return labelOf(evs[0])
		}), queue.NewBatchOptions(0, 20))
		label := func(i int) string { return "e" + strconv.Itoa(i) }
		for i := range queue.MaxAside {
			publish(ctx, t, q, topic, newConvEvent(label(i), label(i)))
		}
		j.awaitHanded(t, queue.MaxAside)
		s.holdTakenIn(ctx, t, q, topic, "g", holdReason)
		for i := range past {
			publish(ctx, t, q, topic, newConvEvent(label(queue.MaxAside+i), label(queue.MaxAside+i)))
		}
		if err := q.ResumeTopic(ctx, topic, "g", attachmentOf(ctx, t, q, topic, "g"), holdReason); err != nil {
			t.Fatalf("ResumeTopic: %v", err)
		}
		j.awaitHanded(t, queue.MaxAside+1)
		person := newConvEvent("person", "person")
		queue.Prioritize(person)
		publish(ctx, t, q, topic, person)
		// WHAT OF THE SIX WAS NOT IN THAT DRAIN waits behind the person's.
		for i := 0; len(j.leftOf("person")) == 0; i++ {
			if i == past {
				j.await(t, "the person's message", func([][]string) bool { return len(j.leftOf("person")) > 0 })
				break
			}
			aside := j.handed() - i // each of those before i has run
			if _, err := q.Readmit(ctx, topic, "g", label(i)); err != nil {
				t.Fatalf("Readmit: %v", err)
			}
			j.await(t, label(i)+" to run", func([][]string) bool { return len(j.leftOf(label(i))) == 2 })
			if aside-1 > queue.MaxAside && len(j.leftOf("person")) > 0 {
				t.Fatalf("new mail was taken with %d aside", aside-1)
			}
		}
	})

	t.Run("waiting_counts_aside_mail_and_its_holders_backlog_skips_it", func(t *testing.T) {
		t.Parallel()
		// What a seat's router leans on: it reads the inbox through the client
		// that holds it, and mail already decided aside is not read again.
		//
		// Mutation: read aside mail into the holder's backlog, or leave it
		// out of Waiting.
		q := s.start(ctx, t)
		j := newAsideJournal()
		subscribeBatch(ctx, t, q, "aside.t", "g", j.handler(asideFirst("k")), nil)
		publish(ctx, t, q, "aside.t", newConvEvent("a", "ca"))
		j.awaitSizes(t, "a, set aside", 1)
		s.holdTakenIn(ctx, t, q, "aside.t", "g", holdReason)
		publish(ctx, t, q, "aside.t", newConvEvent("b", "cb"))
		awaitState(t, "Waiting to count the aside a and the held b", func() bool {
			w, err := q.Waiting(ctx, "aside.t", "g")
			return err == nil && w.Total() == 2
		})
		held, err := q.Backlog(ctx, "aside.t", "g", backlogRead)
		if err != nil {
			t.Fatalf("Backlog: %v", err)
		}
		if got := labelsOf(held); !equalStrings(got, []string{"b"}) {
			t.Fatalf("the holder's backlog = %v, want [b]: mail it holds aside is decided", got)
		}
	})
}

// awaitHanded waits until n events were handed over, each at least once.
func (j *asideJournal) awaitHanded(t *testing.T, n int) {
	t.Helper()
	j.await(t, strconv.Itoa(n)+" events, each handed over", func([][]string) bool { return j.handed() >= n })
}

// handed is how many events were handed over, however often.
func (j *asideJournal) handed() int {
	j.mu.Lock()
	defer j.mu.Unlock()
	return len(j.seen)
}

// asidePastTheBound sets one more aside than an attachment takes new mail beside, hands two
// of them back more often than a message has deliveries, each to wait again, and then the
// one past the bound to run: ALL OF IT COSTS NO MESSAGE A DELIVERY, and a person's new one
// is taken only once that has run.
//
// Mutations, each red: hand the one past the bound back; take new mail past it, from the
// lane alone too; count what was handed back as gone while it is tried.
func (s *suite) asidePastTheBound(ctx context.Context, t *testing.T,
	attach func(q queue.EventQueue, topic string, h queue.BatchHandler)) {

	t.Helper()
	const tries = 30
	topic := topics.AgentInbox(uuid.New())
	q := s.start(ctx, t)
	j := newAsideJournal()
	last := "e" + strconv.Itoa(queue.MaxAside)
	attach(q, topic, j.handler(func(_ context.Context, evs []*events.Event, before int) string {
		switch label := labelOf(evs[0]); {
		case label == "e0" || label == "e1":
			return "again"
		case label == "new" || label == last && before > 0:
			return ""
		default:
			return label
		}
	}))
	for i := range queue.MaxAside + 1 {
		label := "e" + strconv.Itoa(i)
		publish(ctx, t, q, topic, newConvEvent(label, label))
	}
	j.awaitHanded(t, queue.MaxAside+1)
	person := newConvEvent("new", "new")
	queue.Prioritize(person)
	publish(ctx, t, q, topic, person)
	for n := range tries {
		if _, err := q.Readmit(ctx, topic, "g", "again"); err != nil {
			t.Fatalf("Readmit: %v", err)
		}
		j.await(t, "both handed back, try "+strconv.Itoa(n+1), func([][]string) bool {
			return len(j.leftOf("e0")) == n+2 && len(j.leftOf("e1")) == n+2
		})
	}
	if n, err := q.Readmit(ctx, topic, "g", last); err != nil || n != 1 {
		t.Fatalf("Readmit of the one past the bound = %d, %v, want it alone and no error", n, err)
	}
	j.await(t, "the person's message", func([][]string) bool { return len(j.leftOf("new")) == 1 })
	all := slices.Concat(j.all()...)
	if ran, taken := slices.Index(all[queue.MaxAside+1:], last), slices.Index(all[queue.MaxAside+1:], "new"); taken < ran {
		t.Errorf("the person's message was taken with more aside than the bound: %v", all[queue.MaxAside+1:])
	}
	full := j.leftOf("new")[0]
	for i := range queue.MaxAside + 1 {
		label := "e" + strconv.Itoa(i)
		if left := j.leftOf(label); slices.ContainsFunc(left, func(n int) bool { return n != full }) {
			t.Errorf("%s had %v deliveries left, want %d each time: no wait spends one", label, left, full)
		}
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if slices.ContainsFunc(j.rooms, func(room int) bool { return room < 0 }) {
		t.Errorf("the rooms handlers were told = %v, want none below zero", j.rooms)
	}
}

// peoplesMail is a person's message in each of convs, p1, p2 …, one made after the other.
func peoplesMail(convs ...string) []*events.Event {
	out := make([]*events.Event, len(convs))
	for n, conv := range convs {
		out[n] = newConvEvent("p"+strconv.Itoa(n+1), conv)
		queue.Prioritize(out[n])
	}
	return out
}

// keptBesidePeople has a consumer, two messages a drain, that set waiting aside and,
// held, had it readmitted with people's mail in the lane. It answers the journal and what
// lifts the hold, or a quiesce. ran is told of each of waiting as it runs again.
func (s *suite) keptBesidePeople(ctx context.Context, t *testing.T, waiting, people []*events.Event,
	ran func(ctx context.Context, q queue.EventQueue, topic, label string)) (*asideJournal, func()) {

	t.Helper()
	topic, opts := topics.AgentInbox(uuid.New()), queue.NewBatchOptions(0, 2)
	q := s.start(ctx, t)
	queueBacklog(ctx, t, q, topic, "g", waiting...)
	j := newAsideJournal()
	subscribeBatch(ctx, t, q, topic, "g", j.handler(func(hctx context.Context, evs []*events.Event, before int) string {
		label := labelOf(evs[0])
		if before == 0 && !queue.Prioritized(evs[0]) {
			return "k"
		}
		if ran != nil {
			ran(hctx, q, topic, label)
		}
		return ""
	}), opts)
	j.await(t, "all of it to be set aside", func(all [][]string) bool {
		return len(slices.Concat(all...)) == len(waiting)
	})
	s.holdTakenIn(ctx, t, q, topic, "g", holdReason)
	for _, person := range people {
		publish(ctx, t, q, topic, person)
	}
	s.awaitLane(ctx, t, q, topic, len(people))
	if n, err := q.Readmit(ctx, topic, "g", "k"); err != nil || n != len(waiting) {
		t.Fatalf("Readmit = %d, %v, want %d and no error", n, err, len(waiting))
	}
	return j, func() {
		t.Helper()
		s.awaitParked(ctx, t, q, topic, "g")
		if err := q.ResumeTopic(ctx, topic, "g", attachmentOf(ctx, t, q, topic, "g"), holdReason); err != nil {
			t.Fatalf("ResumeTopic: %v", err)
		}
		if _, err := q.Unquiesce(ctx, topic, "g"); err != nil {
			t.Fatalf("Unquiesce: %v", err)
		}
	}
}

// readmitDuringATurn sets a1 aside, has one drain take b and a2, a person's or not, and
// b's turn hand a1 back.
func (s *suite) readmitDuringATurn(ctx context.Context, t *testing.T, person bool) {
	topic := topics.AgentInbox(uuid.New())
	q := s.start(ctx, t)
	queueBacklog(ctx, t, q, topic, "g", newConvEvent("a1", "a"))
	j := newAsideJournal()
	subscribeBatch(ctx, t, q, topic, "g", j.handler(func(hctx context.Context, evs []*events.Event, before int) string {
		switch label := labelOf(evs[0]); {
		case label == "a1" && before == 0:
			return "k"
		case label == "b":
			if n, err := q.Readmit(hctx, topic, "g", "k"); err != nil || n != 1 {
				t.Errorf("Readmit = %d, %v, want 1 and no error", n, err)
			}
		}
		return ""
	}), queue.NewBatchOptions(0, 20))
	j.await(t, "a1 to be set aside", func(all [][]string) bool { return len(all) == 1 })
	s.holdTakenIn(ctx, t, q, topic, "g", holdReason)
	for _, ev := range []*events.Event{newConvEvent("b", "b"), newConvEvent("a2", "a")} {
		if person {
			queue.Prioritize(ev)
		}
		publish(ctx, t, q, topic, ev)
	}
	if person {
		s.awaitLane(ctx, t, q, topic, 2)
	}
	s.awaitParked(ctx, t, q, topic, "g")
	if err := q.ResumeTopic(ctx, topic, "g", attachmentOf(ctx, t, q, topic, "g"), holdReason); err != nil {
		t.Fatalf("ResumeTopic: %v", err)
	}
	j.await(t, "all of it to run", func(all [][]string) bool { return len(slices.Concat(all...)) >= 4 })
	want := [][]string{{"b"}, {"a1", "a2"}}
	if got := j.all()[1:]; !slices.EqualFunc(got, want, slices.Equal[[]string]) {
		t.Errorf("the turns after a1 waited ran %v, want %v", got, want)
	}
}

// personBehindOthers has a consumer keep one message of each of others conversations and
// then one of a person's, whose new message waits in the lane.
func (s *suite) personBehindOthers(ctx context.Context, t *testing.T, others int) {
	topic := topics.AgentInbox(uuid.New())
	q := s.start(ctx, t)
	waiting := make([]*events.Event, 0, others+1)
	for n := range others {
		waiting = append(waiting, newConvEvent("other"+strconv.Itoa(n), "other"+strconv.Itoa(n)))
	}
	waiting = append(waiting, newConvEvent("older", "person"))
	queueBacklog(ctx, t, q, topic, "g", waiting...)
	j := newAsideJournal()
	subscribeBatch(ctx, t, q, topic, "g", j.handler(func(_ context.Context, evs []*events.Event, before int) string {
		if before == 0 && !queue.Prioritized(evs[len(evs)-1]) {
			return "k"
		}
		return ""
	}), queue.NewBatchOptions(0, 20))
	j.await(t, "all of it to be set aside", func(all [][]string) bool { return len(all) == len(waiting) })
	s.holdTakenIn(ctx, t, q, topic, "g", holdReason)
	person := newConvEvent("new", "person")
	queue.Prioritize(person)
	publish(ctx, t, q, topic, person)
	s.awaitLane(ctx, t, q, topic, 1)
	if n, err := q.Readmit(ctx, topic, "g", "k"); err != nil || n != len(waiting) {
		t.Fatalf("Readmit = %d, %v, want %d and no error", n, err, len(waiting))
	}
	s.awaitParked(ctx, t, q, topic, "g")
	if err := q.ResumeTopic(ctx, topic, "g", attachmentOf(ctx, t, q, topic, "g"), holdReason); err != nil {
		t.Fatalf("ResumeTopic: %v", err)
	}
	j.await(t, "the first turn after the readmit", func(all [][]string) bool { return len(all) > len(waiting) })
	if got, want := j.all()[len(waiting)], []string{"older", "new"}; !slices.Equal(got, want) {
		t.Errorf("the first turn after the readmit ran %v, want %v", got, want)
	}
}
