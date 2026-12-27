package engine

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/agent/inbox"
	"github.com/crewlet/crewlet/internal/agent/ledger/ledgerstore"
	"github.com/crewlet/crewlet/internal/agent/turn"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/node"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/seat"
)

// WHAT A TURN SAYS OF ITS MESSAGES IS WHAT THE DISPATCHER DOES WITH THEM, however
// it ended: the completion is published before the dispatcher decides, so a rule
// that drifted from it would take work a later turn finishes for work that failed,
// or work nobody tries again for work that goes on.
//
// Mutations, each red: say it of a turn that did not break; leave out the person's
// stop; leave out [turn.Abandon]; leave out a wait for the box, which spends no
// delivery; leave out the last delivery, or judge it by the
// smallest count of the delivery instead of the turn's own messages.
func TestAMessageGoesBackWhereTheDispatcherHandsItBack(t *testing.T) {
	t.Parallel()
	broke := errors.New("the model's provider broke off")
	for name, tc := range map[string]struct {
		res        turn.Result
		err        error
		left, done int
		want       queue.Outcome
		back       bool
	}{
		"it decided":                          {left: 7, done: 7, want: queue.OutcomeAck},
		"a person stopped it":                 {err: fmt.Errorf("runner: %w", turn.ErrStoppedByPerson), left: 7, done: 7, want: queue.OutcomeAck},
		"it panicked":                         {err: &turn.PanicError{Value: "boom"}, left: 7, done: 7, want: queue.OutcomeAck},
		"a retry would be refused":            {err: fmt.Errorf("runner: %w", turn.ErrPermanent), left: 7, done: 7, want: queue.OutcomeAck},
		"it had acted":                        {res: turn.Result{Acted: true}, err: broke, left: 7, done: 7, want: queue.OutcomeAck},
		"it broke":                            {err: broke, left: 7, done: 7, want: queue.OutcomeNak, back: true},
		"its seat moved":                      {err: fmt.Errorf("runner: %w", seat.ErrSeatMoved), left: 7, done: 7, want: queue.OutcomeDefer, back: true},
		"its node drained":                    {err: fmt.Errorf("runner: %w", node.ErrDraining), left: 7, done: 7, want: queue.OutcomeDefer, back: true},
		"on its last delivery":                {err: broke, done: 7, want: queue.OutcomeNak},
		"beside one already settled":          {err: broke, left: 7, want: queue.OutcomeNak, back: true},
		"its box waits, on its last delivery": {err: errSealedAway, done: 7, want: queue.OutcomeAside, back: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			// A DELIVERY OF TWO, one of them worked by an earlier turn: the turn
			// is run for the other alone.
			worked, asked := taskWake("task-8", "ENG-8"), taskWake("task-9", "ENG-9")
			ctx := queue.WithHeadroom(t.Context(),
				[]queue.Headroom{{ID: worked.ID, Left: tc.done}, {ID: asked.ID, Left: tc.left}})
			var given, said bool
			d := &Dispatcher{Ledgered: inbox.Ledgered, Completions: ledgerstore.NewMemoryCompletions(),
				Conditions: func(string) inbox.Conditions {
					return inbox.Conditions{Owned: true, TurnEngineReady: true, AdmitsTriggers: true}
				},
				SealedWaits: func(string, string, []*events.Event, error) besideAnswer {
					return besideAnswer{Key: sandbox.SealedKey("chat:C2"), Rule: ruleSealed}
				},
				Turn: func(ctx context.Context, req Request) (turn.Result, error) {
					if len(req.Events) != 1 || req.Events[0].ID != asked.ID {
						return turn.Result{}, nil
					}
					given, said = true, goesBack(ctx, req, tc.res, tc.err)
					return tc.res, tc.err
				}}
			if got := d.Dispatch(t.Context(), "swe", []*events.Event{worked}); got.Outcome != queue.OutcomeAck {
				t.Fatalf("the premise: an earlier turn's message was answered %s, want it settled", got.Outcome)
			}
			got := d.Dispatch(ctx, "swe", []*events.Event{worked, asked})
			if !given {
				t.Fatal("the premise: no turn ran for the message nobody had worked")
			}
			if got.Outcome != tc.want || said != tc.back {
				t.Errorf("the dispatcher answered %s and the turn said its message goes back: %v, want %s and %v",
					got.Outcome, said, tc.want, tc.back)
			}
		})
	}
}

// A FAILED TURN'S COMPLETION SAYS WHETHER ITS MESSAGES GO BACK, on the record a
// real turn publishes: broken with deliveries to spare they do, and on the last one
// they do not; a turn the engine refused is settled; and one a meet's start runs
// had its message settled before it ran.
//
// Mutations, each red: leave the flag off either of [Engine.runTurn]'s two ends;
// take every turn for the dispatcher's; leave the flag off the event.
func TestAFailedTurnsCompletionSaysWhetherItsMessagesGoBack(t *testing.T) {
	t.Parallel()
	viaInbox := func(e *Engine, ctx context.Context, ev *events.Event) {
		d := &Dispatcher{Ledgered: inbox.Ledgered, Turn: e.runTurn}
		d.Dispatch(ctx, "swe", []*events.Event{ev})
	}
	asAMeetsStart := func(e *Engine, ctx context.Context, ev *events.Event) {
		_, _ = e.runTurn(ctx, Request{Handle: "swe", RunID: newRunID(), WorkKey: "wk-1",
			WorkSince: time.Now().UTC(), Events: []*events.Event{ev}})
	}
	for name, tc := range map[string]struct {
		run              func(e *Engine, ctx context.Context, ev *events.Event)
		left, depth      int
		modelless, wants bool
	}{
		"its run would not start":       {run: viaInbox, left: 7, wants: true},
		"nor on its last delivery":      {run: viaInbox},
		"its company has no model":      {run: viaInbox, left: 7, modelless: true, wants: true},
		"refused at the depth cap":      {run: viaInbox, left: 7, depth: 2},
		"started by a colleague's meet": {run: asAMeetsStart, left: 7},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, _ := loggingEngine(t)
			rigRuns(t, e, halfwayPlay).runners["claude-code"].StartErr = errors.New("the box refused to start its job")
			if tc.modelless {
				e.Company().Models = nil
			}
			var ended []types.AgentTurnCompleted
			e.backends.Queue.AddPublishListener(func(_ context.Context, _ string, ev *events.Event) {
				if done, ok := events.DataAs[*types.AgentTurnCompleted](ev); ok {
					ended = append(ended, *done)
				}
			})
			ev := taskWake("task-9", "ENG-9")
			ev.DelegationDepth = tc.depth
			tc.run(e, queue.WithHeadroom(t.Context(), []queue.Headroom{{ID: ev.ID, Left: tc.left}}), ev)
			if len(ended) != 1 || !ended[0].Failed {
				t.Fatalf("the premise: the turn published %+v, want one completion of a failed turn", ended)
			}
			if ended[0].WillRetry != tc.wants {
				t.Errorf("a turn that ended %q says its messages go back: %v, want %v",
					ended[0].Error, ended[0].WillRetry, tc.wants)
			}
		})
	}
}
