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
	again map[string][]bool
	rooms []int
	seen  map[string]int
}

func newAsideJournal() *asideJournal {
	return &asideJournal{batchJournal: newBatchJournal(), left: map[string][]int{}, again: map[string][]bool{}, seen: map[string]int{}}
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
			j.again[labelOf(ev)] = append(j.again[labelOf(ev)], queue.HandedOverBefore(ctx))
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

// againOf is whether each delivery of label was said to have been handed over before.
func (j *asideJournal) againOf(label string) []bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return slices.Clone(j.again[label])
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

	t.Run("a_handler_is_told_what_was_handed_over_before", func(t *testing.T) {
		t.Parallel()
		// WHAT MAY HAVE BEEN WORKED ALREADY: a message back from aside, and one redelivered
		// to the next attachment, the first's settlement of it lost; a new one never is.
		// Mutation: say it of a counted redelivery alone, and a's second is new.
		q := s.start(ctx, t)
		j := newAsideJournal()
		attach := func() {
			subscribeBatch(ctx, t, q, "aside.again", "g", j.handler(func(_ context.Context, evs []*events.Event, before int) string {
				if labelOf(evs[0]) == "a" && before < 2 {
					return "k"
				}
				return ""
			}), nil)
		}
		attach()
		publish(ctx, t, q, "aside.again", newConvEvent("a", "ca"))
		j.awaitSizes(t, "a, set aside", 1)
		// How many it finds is not asserted: the handler may still be returning, and what it
		// then sets aside is handed back all the same.
		if _, err := q.Readmit(ctx, "aside.again", "g", "k"); err != nil {
			t.Fatalf("Readmit: %v", err)
		}
		j.awaitSizes(t, "a, set aside again", 1, 1)
		if _, err := q.Detach(ctx, "aside.again", "g"); err != nil {
			t.Fatalf("Detach: %v", err)
		}
		attach()
		j.awaitSizes(t, "a, redelivered", 1, 1, 1)
		publish(ctx, t, q, "aside.again", newConvEvent("b", "cb"))
		j.awaitSizes(t, "b", 1, 1, 1, 1)
		if a, b := j.againOf("a"), j.againOf("b"); !slices.Equal(a, []bool{false, true, true}) || !slices.Equal(b, []bool{false}) {
			t.Fatalf("handed over before: a %v and b %v, want a's second and third alone", a, b)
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

	t.Run("an_aside_past_the_bound_is_handed_back", func(t *testing.T) {
		t.Parallel()
		// The bound that keeps a handler that never readmits from pinning
		// every unacknowledged slot of its mailbox. The room each handler is
		// told falls by one per aside, and the one set aside past it comes back.
		//
		// Mutations: keep every aside, and the last never comes back; hand back
		// one within the bound, and fewer are readmitted.
		q := s.start(ctx, t)
		j := newAsideJournal()
		var (
			mu   sync.Mutex
			past string
		)
		subscribeBatch(ctx, t, q, "aside.t", "g", j.handler(func(ctx context.Context, evs []*events.Event, before int) string {
			mu.Lock()
			defer mu.Unlock()
			if room, _ := queue.AsideRoom(ctx); room == 0 && past == "" {
				past = labelOf(evs[0])
			}
			if labelOf(evs[0]) == past && before > 0 {
				return ""
			}
			return "k"
		}), nil)
		for i := range queue.MaxAside + 1 {
			label := "e" + strconv.Itoa(i)
			publish(ctx, t, q, "aside.t", newConvEvent(label, label))
		}
		// NOT AN EXACT COUNT: a runner that stalls past the harness's ack
		// window has the broker deliver an aside again, which is no hand-back.
		j.await(t, "every event, and the one past the bound again", func([][]string) bool {
			mu.Lock()
			label := past
			mu.Unlock()
			j.mu.Lock()
			defer j.mu.Unlock()
			return len(j.seen) == queue.MaxAside+1 && j.seen[label] > 1
		})
		if err := settleStarted(ctx, t); err != nil {
			t.Fatalf("the aside mail did not settle: %v", err)
		}
		j.mu.Lock()
		rooms, again := append([]int(nil), j.rooms...), 0
		for _, n := range j.seen {
			again += n - 1
		}
		j.mu.Unlock()
		mu.Lock()
		label := past
		mu.Unlock()
		if left := j.leftOf(label); left[1] != left[0]-1 {
			t.Fatalf("%s, set aside past the bound, had %v left, want one fewer the second time", label, left)
		}
		// The rooms as handlers were told them, until a message came again.
		if again == 1 {
			for i := range queue.MaxAside + 1 {
				if rooms[i] != queue.MaxAside-i {
					t.Fatalf("the rooms handlers were told = %v, want %d down to 0", rooms, queue.MaxAside)
				}
			}
		}
		// EACH OF THE REST ONCE, however often it was delivered.
		if n, err := q.Readmit(ctx, "aside.t", "g", "k"); err != nil || n != queue.MaxAside {
			t.Fatalf("Readmit = %d, %v, want each of the %d within the bound once and no error", n, err, queue.MaxAside)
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
