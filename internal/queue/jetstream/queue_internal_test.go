package jetstream

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/queue"
)

// A FAILING MESSAGE BACKS OFF, and the budget outlives the outage.
//
// A flat spacing spent every one of a message's 25 attempts inside half a
// minute, so an LLM entry sitting out a spent plan, a vendor's rate-limit
// window or a database restarting all dead-lettered work that the
// next attempt would have handled, while sending the struggling dependency 25
// requests a second apart on the way there.
func TestAFailingMessageBacksOffToACeiling(t *testing.T) {
	t.Parallel()
	q := &Queue{cfg: Config{NakDelay: time.Second, NakCeiling: 8 * time.Second}}

	// THE FIRST FAILURE IS STILL FAST. A blip must not cost a seat ten
	// minutes of silence, which is the other half of this decision.
	if got := q.nakSpacing(1); got != time.Second {
		t.Errorf("first redelivery waits %v, want the base delay", got)
	}
	for n, want := range map[uint64]time.Duration{
		2: 2 * time.Second,
		3: 4 * time.Second,
		4: 8 * time.Second,
		5: 8 * time.Second,
	} {
		if got := q.nakSpacing(n); got != want {
			t.Errorf("delivery %d waits %v, want %v", n, got, want)
		}
	}

	// A DELIVERY COUNT IS A NUMBER OFF THE WIRE. Shifting a duration by
	// it is undefined past 63 and negative well before that, and the
	// answer to a nonsense count is the longest wait rather than an
	// immediate redelivery, which is the failure this whole change is
	// about.
	for _, n := range []uint64{0, 64, 1 << 40} {
		if got := q.nakSpacing(n); got <= 0 || got > 8*time.Second {
			t.Errorf("delivery %d waits %v, want a bounded positive wait", n, got)
		}
	}

	// A CEILING UNDER THE BASE IS THE CEILING, not a delay that ignores it.
	tight := &Queue{cfg: Config{NakDelay: time.Minute, NakCeiling: time.Second}}
	if got := tight.nakSpacing(1); got != time.Second {
		t.Errorf("a ceiling below the base gives %v, want the ceiling", got)
	}

	// AND THE SHIPPED DEFAULTS SPAN THE OUTAGE THEY EXIST FOR: a message's
	// whole budget must outlast the minute an LLM entry sits out after its
	// harness reports a spent plan with no reset instant
	// (internal/providers/llm/harness, bench.go) several times over — the
	// failure flat spacing consumed the budget on in 25 seconds.
	var total time.Duration
	shipped := &Queue{}
	for n := uint64(1); n <= uint64(maxDeliver); n++ {
		total += shipped.nakSpacing(n)
	}
	if total < 5*time.Minute {
		t.Errorf("the default budget spans %v, which does not outlast an LLM "+
			"entry's one-minute sit-out several times over", total)
	}
}

// A REDELIVERY IS SPREAD AROUND ITS SPACING, never past a fifth either way, so
// seats whose turns failed together do not all come back on one second.
func TestARedeliveryIsSpreadAroundItsSpacing(t *testing.T) {
	t.Parallel()
	q := &Queue{cfg: Config{NakDelay: time.Second, NakCeiling: 8 * time.Second}}
	spacing := q.nakSpacing(3)
	seen := map[time.Duration]bool{}
	for range 200 {
		got := q.nakBackoff(3)
		seen[got] = true
		if low, high := spacing-spacing/5, spacing+spacing/5; got < low || got > high {
			t.Fatalf("a redelivery spaced %v waits %v, outside [%v, %v]", spacing, got, low, high)
		}
	}
	if len(seen) < 2 {
		t.Errorf("200 redeliveries spaced %v all waited the same", spacing)
	}
}

// THE LEAST A FAILING MESSAGE IS CARRIED BEFORE ITS DEAD LETTER is its budget's
// returns, each at the floor of its jitter: at the defaults 1, 2, 4, 8 and 16 s,
// then nineteen at the 30 s ceiling, 601 s, and four fifths of that. A layer
// above holds a wait of its own under it (internal/sandbox's
// TestAJobsNextAnnouncementIsOutBeforeItsLastCanDeadLetter), so the figure is
// spelled out here apart from the spacing it is computed from, and every
// return the shipped spacing makes is held to its share of it.
//
// Mutation: count the dead-lettering delivery as one more return, or take each
// spacing whole rather than at its floor, and the figure is not the one spelled
// out.
func TestTheLeastTimeToADeadLetterIsTheBudgetsReturnsAtTheirFloor(t *testing.T) {
	t.Parallel()
	const returns = maxDeliver - 1
	whole := (1+2+4+8+16)*time.Second + (returns-5)*30*time.Second
	if got, want := LeastTimeToDeadLetter(), whole-whole/5; got != want {
		t.Fatalf("LeastTimeToDeadLetter = %v, want %v: %d returns spaced %v in all, at four fifths",
			got, want, returns, whole)
	}
	shipped := &Queue{}
	for n := uint64(1); n <= returns; n++ {
		spacing := shipped.nakSpacing(n)
		for range 50 {
			if got := shipped.nakBackoff(n); got < spacing-spacing/5 {
				t.Fatalf("return %d waited %v, under the floor of its %v spacing", n, got, spacing)
			}
		}
	}
}

// A HANDOFF IS NOT A FAILURE, and the backoff must not treat it as one.
//
// The wait doubled per DELIVERY, and this package's own budget comment says
// what a delivery counts: "poison, node-death AND HANDOFF — the last because
// a deferred delivery returns via Nak and that increments the count". Every
// healthy return goes through the same counter — a lease moving, a hold or a
// pause landing between the fetch and the dispatch — so a message handed back
// five times for nobody's fault met its first genuine failure already five
// steps up the curve, which at the shipped values is straight at the ceiling.
// "THE FIRST FAILURE IS STILL FAST" is the other half of the decision above,
// and it was not true.
func TestAHandoffDoesNotAgeAMessagesBackoff(t *testing.T) {
	t.Parallel()
	a := &attachment{}

	// Five handoffs of sequence 7: nothing here failed, so nothing is
	// recorded against it.
	const seq = 7
	if got, _ := a.failed(seq, true); got != 1 {
		t.Fatalf("the first failure counted as %d", got)
	}
	a.settled(seq)

	// After the message is settled its first failure is a first failure
	// again, which is what a redelivery landing on a fresh attachment
	// gets.
	if got, _ := a.failed(seq, true); got != 1 {
		t.Errorf("a settled message carried %d failures into its next life", got)
	}
}

// AND A REAL SEQUENCE OF FAILURES STILL AGES, or the fix above would be a way
// of retrying a poisoned message at full speed for ever.
func TestRepeatedFailuresOfOneMessageAge(t *testing.T) {
	t.Parallel()
	a := &attachment{}
	for want := uint64(1); want <= 4; want++ {
		if got, _ := a.failed(11, want%2 == 0); got != want {
			t.Fatalf("failure %d counted as %d", want, got)
		}
	}
	// AND THEY ARE PER MESSAGE. One seat failing on one message must not
	// slow the next message down.
	if got, _ := a.failed(12, true); got != 1 {
		t.Errorf("a different message started at %d", got)
	}
}

// NOTHING IS REMEMBERED FOR A MESSAGE THAT WILL NOT COME BACK, or the map
// grows for the life of the seat.
func TestASettledMessageIsForgotten(t *testing.T) {
	t.Parallel()
	a := &attachment{}
	a.failed(1, true)
	a.failed(2, false)
	a.settled(1)
	a.settled(2)

	a.failuresMu.Lock()
	defer a.failuresMu.Unlock()
	if len(a.failures) != 0 {
		t.Errorf("the failure map holds %d settled message(s)", len(a.failures))
	}
}

// AND A BATCH THAT ACKS AFTER FAILING IS FORGOTTEN TOO, or the map grows for
// the life of the attachment on the path every seat inbox actually runs.
//
// [attachment.apply] settles in its ack branch for this reason and the batch
// path did not, so a partition that failed once and succeeded on its
// redelivery left its sequence behind for ever. That is ordinary operation:
// an answer to a parked executor this node could not hand over is NAKed
// and acked on a later pass. Driven through a real partition, because the
// verbs were already right: what was missing was the CALL.
func TestABatchThatAcksAfterFailingIsForgotten(t *testing.T) {
	t.Parallel()
	q := openForTest(t, Config{})
	ctx := t.Context()
	topic, group := seatInbox("erin"), seatGroup("erin")
	if _, err := q.EnsureSubscription(ctx, topic, group); err != nil {
		t.Fatalf("EnsureSubscription: %v", err)
	}

	var calls int // the consume loop is one goroutine, so this is its own
	observed := make(chan int, 4)
	if err := q.SubscribeBatch(ctx, topic, group,
		func(context.Context, []*events.Event) queue.Result {
			calls++
			if calls == 1 {
				return queue.Nak(errors.New("the seat is still owed this answer"))
			}
			// READ FROM INSIDE THE HANDLER, the one moment the order
			// is guaranteed: the NAK has been applied and this
			// partition's ack has not. It is what stops the case
			// passing vacuously on a map that was never written.
			observed <- failureEntries(q, topic, group)
			return queue.Ack()
		},
		func(*events.Event) string { return "one-conversation" },
		queue.DefaultBatchOptions(),
	); err != nil {
		t.Fatalf("SubscribeBatch: %v", err)
	}

	if err := q.Publish(ctx, topic, ev(1)); err != nil {
		t.Fatalf("Publish: %v", err)
	}

	select {
	case held := <-observed:
		if held != 1 {
			t.Fatalf("the failure map held %d entries when the redelivery ran, "+
				"want the 1 its NAK recorded — this case never drove the hazard", held)
		}
	case <-time.After(20 * time.Second): //fixedwait:liveness
		t.Fatal("the redelivery never reached the handler")
	}

	deadline := time.Now().Add(10 * time.Second)
	for failureEntries(q, topic, group) != 0 {
		if time.Until(deadline) <= 0 { //fixedwait:measure a poll's own deadline
			t.Fatalf("the failure map still holds %d settled message(s) after the "+
				"partition acked", failureEntries(q, topic, group))
		}
		time.Sleep(5 * time.Millisecond) //fixedwait:liveness
	}
}

// failureEntries counts what this pair's attachments remember about messages
// that have failed.
func failureEntries(q *Queue, topic, group string) int {
	total := 0
	for _, a := range q.lookup(topic, group) {
		a.failuresMu.Lock()
		total += len(a.failures)
		a.failuresMu.Unlock()
	}
	return total
}

// A FETCH ASKS THE BROKER TO STAND EXACTLY ITS WAIT, AND A STOP ENDS IT AT
// ONCE: the two halves of [attachment.fetch].
//
// The expiry is read off the request the broker receives, never the machine's
// clock (a measured fetch failed on a slow runner and passed one never sent).
// A stop must not spend the grace on an idle fetch, so the test waits for the
// request to reach the broker.
//
// Mutation: send the request with another expiry, or as a no-wait one, and the
// first fails; ask on a context the stop does not end and the loop is still in
// its fetch when Stop returns.
func TestAFetchExpiresAfterItsWaitAndAStopEndsItAtOnce(t *testing.T) {
	t.Parallel()

	t.Run("a fetch asks the broker to stand its wait", func(t *testing.T) {
		t.Parallel()
		const wait = 700 * time.Millisecond
		q := newQueueWith(t, Config{FetchWait: wait})
		topic, group := seatInbox("expiring"), seatGroup("expiring")
		inFetch := fetchSent(t, q, topic, group)
		if err := q.Subscribe(t.Context(), topic, group,
			func(context.Context, *events.Event) queue.Result { return queue.Ack() }); err != nil {
			t.Fatal(err)
		}
		var req server.JSApiConsumerGetNextRequest
		if err := json.Unmarshal(inFetch().Data, &req); err != nil {
			t.Fatalf("decode the pull request: %v", err)
		}
		if req.Expires != wait || req.NoWait || req.Batch != 1 {
			t.Errorf("a fetch asked to wait %v for one message asked the broker for %+v", wait, req)
		}
	})

	t.Run("a stop ends an idle fetch at once", func(t *testing.T) {
		t.Parallel()
		// A POLL OF A MINUTE, so a fetch the stop did not reach is still
		// outstanding long after the stop's own grace.
		q := newQueueWith(t, Config{FetchWait: time.Minute})
		topic, group := seatInbox("stopping"), seatGroup("stopping")
		inFetch := fetchSent(t, q, topic, group)
		if err := q.Subscribe(t.Context(), topic, group,
			func(context.Context, *events.Event) queue.Result { return queue.Ack() }); err != nil {
			t.Fatal(err)
		}
		atts := q.lookup(topic, group)
		if len(atts) != 1 {
			t.Fatalf("%d attachments, want 1", len(atts))
		}
		// THE LOOP PARKED IN ITS FETCH, waited for rather than slept
		// toward: once its request is at the broker, only the stop can
		// end that fetch inside the minute, however late the runner
		// scheduled the loop.
		inFetch()
		if err := q.Stop(context.WithoutCancel(t.Context())); err != nil {
			t.Fatal(err)
		}
		select {
		case <-atts[0].done:
		default:
			t.Fatal("the consume loop was still parked in its fetch when Stop " +
				"returned, so the stop waited out its grace for a loop it then " +
				"abandoned")
		}
	})
}

// fetchSent subscribes to the requests the fetches of topic's consumer for
// group send the broker, and returns the wait for the first: the moment a
// consume loop's fetch is at the broker, with the loop parked in it.
//
// ON THE SUBJECT THE BROKER'S JETSTREAM SERVES, which a domain's own form is
// mapped to before any subscriber reads it, and ON THE QUEUE'S OWN CONNECTION,
// whose protocol the broker reads in order: subscribed before the queue
// fetches, the subscription is in place before any fetch's request arrives.
func fetchSent(t *testing.T, q *Queue, topic, group string) func() *nats.Msg {
	t.Helper()
	subject := "$JS.API.CONSUMER.MSG.NEXT." + q.mustStream(t, topic) + "." + consumerName(topic, group)
	sub, err := q.nc.SubscribeSync(subject)
	if err != nil {
		t.Fatalf("subscribe to %s: %v", subject, err)
	}
	return func() *nats.Msg {
		t.Helper()
		// LIVENESS: a loop that never fetches never sends a request, and
		// the bound only ends that case's wait; a loop that fetches late
		// is waited for.
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		defer cancel()
		req, err := sub.NextMsgWithContext(ctx)
		if err != nil {
			t.Fatalf("no fetch reached the broker on %s: %v", subject, err)
		}
		if err := sub.Unsubscribe(); err != nil {
			t.Fatalf("unsubscribe from %s: %v", subject, err)
		}
		return req
	}
}
