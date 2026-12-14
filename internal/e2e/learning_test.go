package e2e

import (
	"context"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/learning"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/topics"
)

// THE LEARNING WRITE SIDE, end to end.
//
// The claim being tested is not that the episodist works — the learning
// suite covers it against fakes. It is that a real node, having taken a real
// turn, ends up with the turn's episode in its store: the completed-turn event
// is published with the fields the episode is written from, the reflection
// wake reaches the seat's holder, and the episodist lands the row.
//
// Every one of those was once a wire that was not connected. The read side was,
// and it looked healthy: it queried, found nothing, and rendered nothing —
// which is indistinguishable from a company that is simply young.

// wakeWithMessage publishes a substantive trigger from the founder's chat
// account, which the recon gate does not skip.
func wakeWithMessage(t *testing.T, n *node, handle string) {
	t.Helper()
	body := "can you send the weekly numbers, plainly, no preamble"
	ev := events.New(types.ExternalNotification{
		NotificationSource: "slack", SourceEventType: "message",
		Sender: "Jane Doe", Subject: "weekly numbers",
		Body: body, SalientBody: &body,
		Metadata: map[string]string{
			notify.ActorField:       "U0FOUNDER",
			notify.ChannelKindField: string(types.ChannelDM),
		},
	}, events.TraceContext{})
	if err := n.engine.Backends().Queue.Publish(t.Context(),
		seatInbox(t, n, handle), ev); err != nil {
		t.Fatalf("wake %s: %v", handle, err)
	}
}

// awaitRows polls until the rows exist.
//
// Through the suite's own [waitFor] rather than a second deadline of its
// own: this is the longest path any of these tests drive — a turn completes,
// the event is published, the reflection wake is taken and the episodist
// writes — so a tighter budget here is the one that
// fails first when the machine is loaded, and a suite with two disagreeing
// timeouts fails in whichever place happens to hold the smaller one.
//
// A read error is FATAL rather than retried: it means the store is
// unreadable, which no amount of waiting fixes, and swallowing it would
// spend the whole budget to report a timeout instead of the real fault.
func awaitRows(t *testing.T, what string, found func() (int, error)) {
	t.Helper()
	waitFor(t, what, func() bool {
		n, err := found()
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		return n > 0
	})
}

// ONE TURN, AND WHAT REFLECTION LEARNS FROM IT.
//
// Two claims about one turn, each under its own name, and one turn rather
// than two: both read the outcome of an identical boot and an identical turn,
// so two turns would buy two copies of one premise.
func TestACompletedTurnLeavesWhatReflectionLearnsFrom(t *testing.T) {
	t.Parallel()
	n := start(t)
	waitForSeat(t, n, "ceo")
	// THE FOUNDER, EMPLOYED, asks: a turn woken by a sender the company does
	// not know may write nothing (the requester ceiling), and a turn that
	// only reads has engaged with nothing: see scriptedModel.engages.
	employFounder(t, n)
	n.model.engageOnExecute()

	// SUBSCRIBED BEFORE THE WAKE, or the event the first claim reads could
	// be published before anything listened and the claim would assert
	// nothing at all.
	completed := make(chan types.TurnCompleted, 4)
	if err := n.engine.Backends().Queue.Subscribe(t.Context(),
		topics.Event(types.TurnCompleted{}.EventType()), "e2e-turn-watch",
		queueHandler(completed)); err != nil {
		t.Fatalf("subscribe: %v", err)
	}

	wakeWithMessage(t, n, "ceo")
	waitForTurn(t, n)

	// THE EPISODE IS WRITTEN FROM FIELDS THE ENGINE HAS TO PUBLISH. Every
	// one of these was once absent from the completed-turn event, and their
	// absence failed OPEN-LOOKING: an empty tool sequence reads as "the agent
	// engaged with nothing", which writes no episode for exactly the
	// successful turns worth recalling — silently.
	t.Run("TheCompletedTurnEventCarriesWhatReflectionGatesOn", func(t *testing.T) {
		// THE TURN THAT SETTLED, not the segment that parked: the executor
		// is a detached run, so the turn publishes a completion as it parks
		// on the launch — marked suspended, before the run has done
		// anything — and the one that carries what reflection learns from
		// when the collected run's review ends it.
		var tc types.TurnCompleted
		for deadline := time.After(waitBudget); ; {
			select {
			case tc = <-completed:
			case <-deadline:
				t.Fatalf("no turn was completed within %s", waitBudget)
			}
			if !tc.Suspended {
				break
			}
		}
		if len(tc.ToolSequence) == 0 && tc.ReviewOutcome == "done" {
			t.Error("a done turn published no tool sequence, which every " +
				"engagement gate reads as 'the agent did nothing'")
		}
		if tc.Outcome == "" {
			t.Error("no outcome, so nothing records what the agent said it did")
		}
		if tc.TurnID == "" {
			t.Error("no turn id, so the episode cannot be deduped")
		}
		// THE ENGAGEMENT GATE'S INPUT: the work item the executor filed is a
		// call that reached outside the engine.
		if !tc.Acted {
			t.Errorf("the turn filed a work item and did not act (tally %+v)", tc.Turn)
		}
		// AND ITS OUTCOME IS SETTLED BY ITS RUN'S WRITES, which land after the
		// turn parked on the launch.
		if tc.Turn == nil || tc.Turn.Outcome != types.OutcomeMoved {
			t.Errorf("the executor filed a work item and the tally is %+v, want moved", tc.Turn)
		}
		// FATAL, because the two claims after it read the first entry: an
		// error here went on to index an empty list and panicked the case.
		if len(tc.Interactions) == 0 {
			t.Fatal("no interactions, so the turn names nobody as having asked")
		}
		if tc.Interactions[0].Sender.ExternalID != "U0FOUNDER" {
			t.Errorf("sender = %+v, want the resolved actor",
				tc.Interactions[0].Sender)
		}
		if tc.Interactions[0].ChannelKind != types.ChannelDM {
			t.Errorf("channel kind = %q, want the canonical dm the parser stamped",
				tc.Interactions[0].ChannelKind)
		}
	})

	t.Run("ACompletedTurnLeavesAnEpisodeBehind", func(t *testing.T) {
		episodes := learning.NewEpisodes(n.engine.Backends().Store)
		awaitRows(t, "the turn's episode", func() (int, error) {
			rows, err := episodes.Recent(context.Background(), "ceo", 10)
			return len(rows), err
		})

		rows, err := episodes.Recent(context.Background(), "ceo", 10)
		if err != nil {
			t.Fatalf("Recent: %v", err)
		}
		ep := rows[0]
		if ep.Role != "CEO" {
			t.Errorf("role = %q, want the seat's", ep.Role)
		}
		if ep.ReviewOutcome != "done" {
			t.Errorf("review outcome = %q, want the turn's decision", ep.ReviewOutcome)
		}
		// THE WORK KEY IS WHAT DEDUPES, and it only reaches the row if the
		// turn event carried it: an episode keyed on nothing lands twice the
		// first time two nodes complete one trigger.
		if ep.WorkKey == "" {
			t.Error("the episode carries no work key, so nothing dedupes it")
		}
		if ep.TaskSummary == "" {
			t.Error("the episode carries no task summary, so recall can never match it")
		}
	})
}

// queueHandler forwards completed turns to a test channel.
//
// NON-BLOCKING on a full buffer, and it always acks: a handler that blocked
// would hold the consumer's goroutine for the rest of the run, and a nak
// would redeliver a turn the test has already read.
func queueHandler(out chan<- types.TurnCompleted) queue.Handler {
	return func(_ context.Context, ev *events.Event) queue.Result {
		if tc, ok := events.DataAs[*types.TurnCompleted](ev); ok {
			select {
			case out <- *tc:
			default:
			}
		}
		return queue.Ack()
	}
}
