package memory_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/queue/queuetest"
)

// TestConformance is nearly the whole test surface of this package.
//
// Almost everything the twin does is the EventQueue contract, so a memory-only
// test is a weaker second statement that can drift from the suite the other
// backends answer to. Anything shared belongs in queuetest.
//
// "Nearly": this backend's DEFAULT delivery budget is its own, so the portable
// suite cannot assert it and configures the budget explicitly in every case
// that touches one. The default is exercised by nothing else, and once sat one
// attempt out of step with the broker it tracks with the suite passing.
func TestConformance(t *testing.T) {
	t.Parallel()
	queuetest.RunWith(t,
		func(_ *testing.T, opts ...queue.Option) queue.EventQueue {
			return memory.New(memory.Contract(opts...))
		},
		queuetest.Capabilities{
			// THE BROKER GOING IDLE, which is exact here: dispatch is
			// inline, so a handler runs only inside a drain, and once the
			// case's verbs have returned the drains left are the ones a
			// linger window's flush starts. Idle waits for both, broker-
			// wide, because a drain one client's verb starts runs every
			// member's handler.
			Settle: func(ctx context.Context, _ *testing.T, q queue.EventQueue) error {
				select {
				case <-q.(*memory.Queue).Broker().Idle():
					return nil
				case <-ctx.Done():
					return fmt.Errorf("the broker still had a drain running or a linger "+
						"window open: %w", ctx.Err())
				}
			},
			Peer: func(_ *testing.T, q queue.EventQueue) queue.EventQueue {
				return q.(*memory.Queue).Client()
			},
			// This backend's knob counts redeliveries after the first
			// delivery, so N attempts is a budget of N-1. The suite asks
			// for the observable and leaves the translation here, where
			// the convention actually lives.
			WithDeliveryAttempts: func(_ *testing.T, attempts int) queue.EventQueue {
				return memory.New(memory.WithMaxRedeliveries(attempts - 1))
			},
			// A started client beside q on its broker, as JetStream's admin
			// client is: a case reads the mail q left once stopped.
			Inspect: func(t *testing.T, q queue.EventQueue) queue.EventQueue {
				return inspectorOf(t, q.(*memory.Queue))
			},
			DeadLetters: func(_ *testing.T, q queue.EventQueue, topic, group string) []*events.Event {
				return q.(*memory.Queue).DeadLetters(topic, group)
			},
			Attachments: func(q queue.EventQueue) [][2]string {
				return q.(*memory.Queue).Attachments()
			},
			PauseHolds: func(q queue.EventQueue, topic, group string) []string {
				return q.(*memory.Queue).PauseHolds(topic, group)
			},
			Quiescing: func(q queue.EventQueue, topic, group string) bool {
				return q.(*memory.Queue).Quiescing(topic, group)
			},
			Lingering: func(q queue.EventQueue, topic, group string) bool {
				return q.(*memory.Queue).Lingering(topic, group)
			},
			InWindow: func(q queue.EventQueue, topic, group string) int {
				return q.(*memory.Queue).InWindow(topic, group)
			},
			// The window's timer, the twin's one timer, on the case's clock.
			LingerClock: func(_ *testing.T, clock *queuetest.Clock) queue.EventQueue {
				return memory.New(memory.WithLingerClock(clock))
			},
			// THE VERB ITSELF, and any handler it found running: the twin
			// reads its gates under the broker's lock at every dispatch and
			// every linger window's flush, so a gate the case's verb shut is
			// read by whatever comes next, and only a handler a drain had
			// already started is still to finish. What is checked first is
			// that there is a consumer to park, so a case naming a pair
			// nothing of q's is attached to fails rather than passing on
			// nothing.
			Parked: func(ctx context.Context, _ *testing.T, eq queue.EventQueue, topic, group string) error {
				q := eq.(*memory.Queue)
				if !slices.Contains(q.Attachments(), [2]string{topic, group}) {
					return fmt.Errorf("nothing of this client is attached to (%s, %s), so "+
						"there is no consumer to park", topic, group)
				}
				if running, err := q.WaitForHandlers(ctx, 0); err != nil {
					return fmt.Errorf("%d handler(s) still running: %w", running, err)
				}
				return nil
			},
			StreamSubscriptions: func(q queue.EventQueue) int {
				return q.(*memory.Queue).StreamSubscriptions()
			},
			ListenBarrier: func(ctx context.Context, t *testing.T, q queue.EventQueue) {
				t.Helper()
				if err := q.(*memory.Queue).ListenBarrier(ctx); err != nil {
					t.Fatalf("ListenBarrier: %v", err)
				}
			},
			Answering: func(q queue.EventQueue, subject string) (running, waiting int) {
				return q.(*memory.Queue).Answering(subject)
			},
			// Declared although a create here is a map insert rather than
			// a replicated write: what the case asserts is that the
			// second ensure never REACHED the create, which is the same
			// question on a twin as on a broker — and the twin is the
			// backend every other package's tests run on, so a regression
			// that only the broker could see is one the fleet suite would
			// certify green.
			ConsumerProposals: func(q queue.EventQueue) int {
				return q.(*memory.Queue).ConsumerProposals()
			},
			History: func(q queue.EventQueue) []*events.Event {
				return q.(*memory.Queue).History()
			},
			// The broker, not the client: every client of it loses it
			// at once, as every connection to a server that stopped
			// does on the backend that ships. Nothing to wait for — the
			// twin's clients read the flag under the broker's lock.
			BrokerDown: func(_ *testing.T, q queue.EventQueue) {
				q.(*memory.Queue).Broker().Fail()
			},
			// Publish drains before returning, so batch boundaries are
			// deterministic and a member rotation is exact. Both are
			// deliberate properties of the twin, and both are things a
			// backend with real fetch latency cannot promise.
			InlineDispatch:   true,
			StrictRoundRobin: true,
			// NEITHER THE DEFERRAL COST NOR THE NAK ORDER IS ON THIS LIST
			// ANY MORE, and that is the difference between a degradation
			// and a divergence. This twin used to declare a free deferral,
			// and then a failure replayed from the head (HeadReplayOnNak)
			// — two properties the only shipped broker does not have, so
			// the engine and node suites that run here certified a seat
			// production does not run: one whose handoffs were free, and
			// one that retried a failed message before its conversation's
			// newer mail. The twin spends a delivery on every return and
			// puts a failure behind the mail that was waiting, as
			// JetStream does, and both capabilities are gone.
			RequiresStart: true,
			// Stop is a client disconnect, not a teardown: the broker and
			// its mail outlive it, so Start serves again.
			Restartable: true,
		})
}

// A COPY A PASS RETIRED AT THE TRANSPORT'S CEILING IS KEPT WHOLE WHERE ITS
// GROUP FINDS IT, on the twin: queuetest's ceiling case, which every backend
// runs apart from the parallel suite (queuetest.RunCeilingCopy). The twin keeps
// no ack window, so its queue already outlasts a keep.
//
// Mutation: count a pass as a failure of its message, and its copy is kept
// with the pair's poison while the unhandled subject holds nothing.
func TestAPassedCopyAtTheTransportsCeilingIsKeptWhole(t *testing.T) {
	queuetest.RunCeilingCopy(t, func(_ *testing.T, attempts int) queue.EventQueue {
		return memory.New(memory.WithMaxRedeliveries(attempts - 1))
	})
}

// A FULL ASIDE LIST IS SAID ONCE AND ITS ROOM ONCE ([queuetest.RunAsideLines]).
func TestAFullAsideListIsSaidOnce(t *testing.T) {
	queuetest.RunAsideLines(t, func(_ *testing.T, opts ...queue.Option) queue.EventQueue {
		return memory.New(memory.Contract(opts...))
	})
}

// TestDefaultDeliveryBudgetMatchesJetStream pins the DEFAULT budget, which the
// conformance suite cannot: the value is one backend's, so the suite sets it
// explicitly in every case.
//
// Twenty-five TOTAL attempts, matching internal/queue/jetstream's maxDeliver.
// This backend counts redeliveries after the first and JetStream total
// deliveries, so they agree at 24 and 25; 25 and 25 is the bug caught. Asserted
// on the OBSERVABLE (handler runs), since the constant can read correct while
// wrong. Every path back (deferral, hold, pause, detach through Nak) spends an
// attempt on BOTH backends, so a differently sized twin calibrates tests to a
// broker nobody runs. This test alone holds the value: internal/node's fleet
// suite, the default's one consumer, never Naks (redelivery depth 0 there).
func TestDefaultDeliveryBudgetMatchesJetStream(t *testing.T) {
	t.Parallel()
	const jetstreamTotalAttempts = 25

	q := memory.New()
	if err := q.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = q.Stop(context.Background()) })

	var mu sync.Mutex
	var attempts int
	err := q.Subscribe(context.Background(), "topic", "grp",
		func(context.Context, *events.Event) queue.Result {
			mu.Lock()
			attempts++
			mu.Unlock()
			return queue.Nak(errors.New("permanent failure"))
		})
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}

	if err := q.Publish(context.Background(), "topic", &events.Event{
		ID:        uuid.New(),
		Type:      "poison",
		Timestamp: time.Now().UTC(),
		Source:    "memory_test",
	}); err != nil {
		t.Fatalf("Publish: %v", err)
	}

	mu.Lock()
	got := attempts
	mu.Unlock()
	if got != jetstreamTotalAttempts {
		t.Errorf("default budget ran the handler %d times, want %d "+
			"(JetStream's maxDeliver; see defaultMaxRedeliveries)", got, jetstreamTotalAttempts)
	}
	if dl := q.DeadLetters("topic", "grp"); len(dl) != 1 {
		t.Errorf("exhausted event reached the dead-letter subject %d times, want 1", len(dl))
	}
}

// TestPublishRefusesAnUnencodablePayloadWithoutRecordingIt covers the twin's
// serialization boundary, which the conformance suite cannot reach: every
// payload it publishes is a string, so json.Marshal succeeds in every shared
// case and the failure branch is pinned only here. Returning nil on a marshal
// failure passes BOTH packages, yet the caller would see a successful publish
// that is never delivered.
//
// Two observables, because refusing and mutating are independent: a publish
// that errors but already recorded the event leaves it behind, and only the
// second assertion sees that. It is why the serialization sits above the lock
// in Publish, and this holds it there.
func TestPublishRefusesAnUnencodablePayloadWithoutRecordingIt(t *testing.T) {
	t.Parallel()
	q := memory.New()
	if err := q.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = q.Stop(context.Background()) })

	delivered := make(chan struct{}, 1)
	err := q.Subscribe(context.Background(), "topic", "grp",
		func(context.Context, *events.Event) queue.Result {
			delivered <- struct{}{}
			return queue.Ack()
		})
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}

	// Three triggers, because they are not equally instructive. A channel
	// has no JSON representation at all, which is the obvious case and the
	// one nobody hits by accident. The json.Number pair is the case that
	// actually happens: meta assembled from previously decoded JSON carries
	// json.Number as a matter of course, so anything built from config can
	// hold one, and an overflowing or malformed number reaches this branch
	// through ordinary data. Probed: they also take different routes inside
	// Event.MarshalJSON — the malformed number fails marshalling the
	// envelope, the overflowing one fails remapping it — so the three
	// together cover the encode failure modes rather than one of them
	// three times.
	for _, tc := range []struct {
		name    string
		payload map[string]any
	}{
		{"unencodable_type", map[string]any{"ch": make(chan int)}},
		{"number_overflows_float64", map[string]any{"n": json.Number("1e1000")}},
		{"malformed_number", map[string]any{"n": json.Number("not-a-number")}},
	} {
		ev := &events.Event{
			ID:        uuid.New(),
			Type:      tc.name,
			Timestamp: time.Now().UTC(),
			Source:    "memory_test",
			Payload:   tc.payload,
		}
		if err := q.Publish(context.Background(), "topic", ev); err == nil {
			t.Errorf("%s: Publish accepted an unencodable payload; a dropped event must "+
				"never report success — the caller has no other way to learn it was lost",
				tc.name)
		}
	}

	if got := q.History(); len(got) != 0 {
		t.Errorf("a refused publish recorded %d events in history, want 0; "+
			"serialization must happen before anything is mutated", len(got))
	}
	if got := mailOf(t, q, "topic", "grp"); len(got) != 0 {
		t.Errorf("a refused publish left %d events in the subscription mail, want 0", len(got))
	}
	select {
	case <-delivered:
		t.Error("a refused publish still reached a handler")
	default:
	}
}

// TestHistoryTrimKeepsTheNewestEntries covers WithMaxHistory and the trim
// branch, a third twin-only path the portable suite cannot reach: History is a
// memory-only inspection, and the measured high-water mark of the buffer across
// a full conformance run is 5 against a default ceiling of 10000, so the branch
// never executes there. Before this, no test in internal/queue referred to
// WithMaxHistory or the trim at all.
//
// Two observables again, and the second is the load-bearing one. A trim that
// keeps the WRONG END satisfies the length assertion perfectly while making the
// buffer useless — history exists to answer "what just happened", so dropping
// the newest entries inverts its only purpose and a size check cannot see it.
func TestHistoryTrimKeepsTheNewestEntries(t *testing.T) {
	t.Parallel()
	const ceiling = 3
	q := memory.New(memory.WithMaxHistory(ceiling))
	if err := q.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = q.Stop(context.Background()) })

	for _, label := range []string{"e1", "e2", "e3", "e4", "e5"} {
		if err := q.Publish(context.Background(), "topic", &events.Event{
			ID:        uuid.New(),
			Type:      label,
			Timestamp: time.Now().UTC(),
			Source:    "memory_test",
		}); err != nil {
			t.Fatalf("Publish %s: %v", label, err)
		}
	}

	got := q.History()
	if len(got) != ceiling {
		t.Fatalf("history holds %d events, want the ceiling of %d", len(got), ceiling)
	}
	var types []string
	for _, ev := range got {
		types = append(types, ev.Type)
	}
	want := []string{"e3", "e4", "e5"}
	if !slices.Equal(types, want) {
		t.Errorf("history kept %v, want the NEWEST %d (%v); a trim that drops the newest "+
			"entries satisfies the size check while inverting what the buffer is for",
			types, ceiling, want)
	}
}

// TestABlockedDrainRestoresBeforeAFailureNotBehindIt pins the one twin
// mechanism the shared return-order case cannot reach: a batch drain whose
// earlier partition FAILED (or PASSED) and whose later one DEFERRED, on an
// otherwise empty mailbox. Undispatched partitions go back at the head, behind
// the deferred one, and the retry BEHIND everything waiting; the splice scans
// the leading events for this chunk's own, so a failed partition counted into
// the run would put c behind a retry. Three conversations published while
// held (a fails or passes, b defers, c undispatched) leave b, c, a.
//
// Mutation: leave a passed partition in the chunk's set, and c is spliced in
// behind the passed a.
func TestABlockedDrainRestoresBeforeAFailureNotBehindIt(t *testing.T) {
	t.Parallel()
	for name, retry := range map[string]queue.Result{
		"a failure": queue.Nak(errors.New("a fails once")),
		"a pass":    queue.Pass("newer_record", errors.New("a peer reads a")),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			q := memory.New()
			if err := q.Start(ctx); err != nil {
				t.Fatalf("Start: %v", err)
			}
			t.Cleanup(func() { _ = q.Stop(ctx) })

			key := func(ev *events.Event) string { return ev.Type }
			var mu sync.Mutex
			var seen []string
			first := map[string]bool{}
			err := q.SubscribeBatch(ctx, "topic", "grp", func(_ context.Context, evs []*events.Event) queue.Result {
				mu.Lock()
				defer mu.Unlock()
				label := evs[0].Type
				seen = append(seen, label)
				if first[label] {
					return queue.Ack()
				}
				first[label] = true
				switch label {
				case "a":
					return retry
				case "b":
					return queue.Defer(queue.DeferSeatMoved, "b is handed back once")
				}
				return queue.Ack()
			}, key, queue.NewBatchOptions(0, 10))
			if err != nil {
				t.Fatalf("SubscribeBatch: %v", err)
			}
			at, err := q.Attachment(ctx, "topic", "grp")
			if err != nil {
				t.Fatalf("Attachment: %v", err)
			}
			if err := q.PauseTopic(ctx, "topic", "grp", at, "test"); err != nil {
				t.Fatalf("PauseTopic: %v", err)
			}
			base := time.Now().UTC()
			for i, label := range []string{"a", "b", "c"} {
				if err := q.Publish(ctx, "topic", &events.Event{
					ID: uuid.New(), Type: label, Source: "memory_test",
					// Oldest first, so the drain dispatches a, then b, then c.
					Timestamp: base.Add(time.Duration(i) * time.Millisecond),
				}); err != nil {
					t.Fatalf("Publish(%s): %v", label, err)
				}
			}
			if err := q.ResumeTopic(ctx, "topic", "grp", at, "test"); err != nil {
				t.Fatalf("ResumeTopic: %v", err)
			}
			if got := mailOf(t, q, "topic", "grp"); !slices.EqualFunc(got, []string{"b", "c", "a"},
				func(ev *events.Event, label string) bool { return ev.Type == label }) {
				labels := make([]string, 0, len(got))
				for _, ev := range got {
					labels = append(labels, ev.Type)
				}
				t.Fatalf("mailbox after the deferral = %v, want [b c a]: the deferral at the head, "+
					"the undispatched partition handed back behind it, and the retry behind both", labels)
			}
			if _, err := q.Unquiesce(ctx, "topic", "grp"); err != nil {
				t.Fatalf("Unquiesce: %v", err)
			}
			// The next drain carries all three in ONE call each, ordered by
			// their own timestamps (queue.OrderForDispatch) — the mailbox
			// order above is what decides which DRAIN a message is in, not
			// which call goes first.
			if got := mailOf(t, q, "topic", "grp"); len(got) != 0 {
				t.Fatalf("%d message(s) still waiting after the attachment resumed", len(got))
			}
		})
	}
}

// mailOf is what a twin's subscription holds, read through the contract's
// [queue.EventQueue.Backlog]: a refused read fails the case rather than reading
// as an empty mailbox.
func mailOf(t *testing.T, q *memory.Queue, topic, group string) []*events.Event {
	t.Helper()
	evs, err := q.Backlog(t.Context(), topic, group, 1<<12)
	if err != nil {
		t.Fatalf("Backlog(%s, %s): %v", topic, group, err)
	}
	return evs
}

// inspectors is each queue's inspection client ([inspectorOf]).
var inspectors sync.Map

// inspectorOf is a started client on q's broker, made once per queue and
// stopped with the test that first asked for it.
func inspectorOf(t *testing.T, q *memory.Queue) *memory.Queue {
	t.Helper()
	if c, ok := inspectors.Load(q); ok {
		return c.(*memory.Queue)
	}
	c := q.Client()
	if err := c.Start(context.WithoutCancel(t.Context())); err != nil {
		t.Fatalf("start the inspection client: %v", err)
	}
	if held, loaded := inspectors.LoadOrStore(q, c); loaded {
		_ = c.Stop(context.WithoutCancel(t.Context()))
		return held.(*memory.Queue)
	}
	t.Cleanup(func() {
		inspectors.Delete(q)
		_ = c.Stop(context.Background())
	})
	return c
}
