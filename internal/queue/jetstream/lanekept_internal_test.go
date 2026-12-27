package jetstream

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/topics"
)

// heldAside is how many deliveries a holds aside.
func heldAside(a *attachment) int {
	a.asideMu.Lock()
	defer a.asideMu.Unlock()
	return len(a.aside)
}

// LANE MAIL THAT WAITS HOLDS UP NO PERSON OF ANOTHER CONVERSATION though a read brings
// no more than it: with older mail kept for a whole turn it is kept behind that, and the
// message behind it in the lane has its place by age all the same. Here that is the
// first, for "another" is older than what is kept.
//
// Mutation: read the lane once before a turn, and that one waits for the turn.
func TestTheLaneIsReadPastWhatFollowsKeptMail(t *testing.T) {
	t.Parallel()
	a := spacingAttachment(t, &scriptedConsumer{t: t, answers: []pullAnswer{{}}})
	a.lane = &scriptedConsumer{t: t, answers: []pullAnswer{
		{delivered: []mail{conversationMsg(t, "follows", "c", 4, 4, true)}}, {},
		{delivered: []mail{conversationMsg(t, "another", "other", 5, 0, true)}}, {}}}
	for n, label := range []string{"a", "b", "c"} {
		d, ok := a.toDelivery(conversationMsg(t, label, "c", uint64(n+1), n+1, false))
		if !ok {
			t.Fatal("a kept delivery does not decode")
		}
		a.keepForNextDrain([]delivery{d})
	}
	var got []string
	opts := queue.NewBatchOptions(0, 3)
	a.dispatchBatch(t.Context(), a.drain(t.Context(), opts), func(_ context.Context, evs []*events.Event) queue.Result {
		for _, ev := range evs {
			got = append(got, ev.Type)
		}
		return queue.Ack()
	}, func(ev *events.Event) string { c, _ := ev.Payload["conversation"].(string); return c }, opts)
	if want := []string{"another", "a", "b", "c"}; !slices.Equal(got, want) {
		t.Errorf("the drain's turns ran %v, want %v", got, want)
	}
	var kept []string
	for _, d := range a.keeps() {
		kept = append(kept, d.ev.Type)
	}
	if want := []string{"follows"}; !slices.Equal(kept, want) {
		t.Errorf("%v is kept for the next drain, want %v", kept, want)
	}
}

// A NODE KEEPS TWO DRAINS' WORTH OF ONE LANE AT MOST, however much is written into a
// conversation whose older mail waits; and the lane never stands still for it, a person
// of another conversation behind all of it being answered though the older mail's turn is
// deferred time and again.
//
// Mutation: read the lane whatever is kept of it, and all of it is taken in hand.
func TestANodeKeepsNoMoreThanTwoDrainsOfTheLane(t *testing.T) {
	t.Parallel()
	const batch, people, deferrals = 2, 9, 3
	q := openForTest(t, Config{})
	ctx := t.Context()
	topic, group := topics.AgentInbox(uuid.New()), "grp"
	if _, err := q.EnsureSubscription(ctx, topic, group); err != nil {
		t.Fatalf("EnsureSubscription: %v", err)
	}
	message := func(n int, label, conv string) *events.Event {
		e := ev(n)
		e.Payload = map[string]any{"label": label, "conversation": conv}
		return e
	}
	publish := func(e *events.Event) {
		t.Helper()
		if err := q.Publish(ctx, topic, e); err != nil {
			t.Fatalf("Publish: %v", err)
		}
	}
	const older = 3
	for n := range older {
		publish(message(n+1, fmt.Sprint("older", n), "c"))
	}
	var mu sync.Mutex
	aside, ran, deferred, most := map[string]bool{}, map[string]bool{}, 0, 0
	read := func(f func() bool) func() bool {
		return func() bool { mu.Lock(); defer mu.Unlock(); return f() }
	}
	handler := func(_ context.Context, evs []*events.Event) queue.Result {
		mu.Lock()
		defer mu.Unlock()
		a := q.lookup(topic, group)[0]
		kept := slices.DeleteFunc(a.keeps(), func(d delivery) bool { return !queue.Prioritized(d.ev) })
		most = max(most, len(kept))
		first, _ := evs[0].Payload["label"].(string)
		if strings.HasPrefix(first, "older") && !aside[first] {
			for _, e := range evs {
				label, _ := e.Payload["label"].(string)
				aside[label] = true
			}
			return queue.Aside("k", "the case sets it aside")
		}
		if first == "older0" && deferred < deferrals {
			deferred++
			return queue.Defer(queue.DeferSeatMoved, "the case defers it")
		}
		for _, e := range evs {
			label, _ := e.Payload["label"].(string)
			ran[label] = true
		}
		return queue.Ack()
	}
	if err := q.SubscribeBatch(ctx, topic, group, handler,
		func(e *events.Event) string { c, _ := e.Payload["conversation"].(string); return c },
		queue.NewBatchOptions(0, batch)); err != nil {
		t.Fatalf("SubscribeBatch: %v", err)
	}
	waitUntil(t, "the older mail to be set aside", func() bool { return heldAside(q.lookup(topic, group)[0]) == older })
	at, err := q.Attachment(ctx, topic, group)
	if err != nil {
		t.Fatalf("Attachment: %v", err)
	}
	if err := q.PauseTopic(ctx, topic, group, at, "case"); err != nil {
		t.Fatalf("PauseTopic: %v", err)
	}
	for n := range people {
		person := message(older+n+1, fmt.Sprint("person", n), "c")
		queue.Prioritize(person)
		publish(person)
	}
	another := message(older+people+1, "another", "other")
	queue.Prioritize(another)
	publish(another)
	if n, err := q.Readmit(ctx, topic, group, "k"); err != nil || n != older {
		t.Fatalf("Readmit = %d, %v, want %d and no error", n, err, older)
	}
	if err := q.ResumeTopic(ctx, topic, group, at, "case"); err != nil {
		t.Fatalf("ResumeTopic: %v", err)
	}
	a := q.lookup(topic, group)[0]
	for n := 1; n <= deferrals; n++ {
		waitUntil(t, "the older mail's turn to be deferred", read(func() bool { return deferred == n }))
		waitUntil(t, "the deferral to land", a.quiesced.Load)
		if resumed, err := q.Unquiesce(ctx, topic, group); err != nil || !resumed {
			t.Fatalf("Unquiesce = %v, %v, want true and no error", resumed, err)
		}
	}
	waitUntil(t, "all of it to run", read(func() bool { return len(ran) == older+people+1 }))
	mu.Lock()
	defer mu.Unlock()
	if most > 2*batch {
		t.Errorf("the node kept %d of the lane's messages at once, want %d at most", most, 2*batch)
	}
}
